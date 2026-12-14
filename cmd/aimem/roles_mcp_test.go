package main

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"aimem/internal/access"
	"aimem/internal/mcp"
	"aimem/internal/server"
	"aimem/internal/store"
)

const rolesMCPTeam = "0190a1b2-c3d4-7e5f-8a9b-0c1d2e3f4a5b"

// The role tools through the hub's own /mcp facade, as the hub serves it
// (main.go): an ordinary token's calls are dispatched in-process under its
// own identity, so each role tool must reach its route there.
func TestRoleToolsThroughHubMCP(t *testing.T) {
	root := t.TempDir()
	reg, err := store.NewRegistry(root)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { reg.Close() })
	s := server.New(reg, slog.New(slog.NewTextHandler(io.Discard, nil)))
	t.Cleanup(func() { s.Close() })
	if _, err := reg.Open("alpha"); err != nil {
		t.Fatal(err)
	}
	instance, err := reg.ProjectAccessID("alpha")
	if err != nil {
		t.Fatal(err)
	}
	db, err := access.Open(root)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	hub, err := db.HubID()
	if err != nil {
		t.Fatal(err)
	}
	if err := db.RegisterIdentityPeer("admin", access.IdentityPeer{ServiceID: "aicrew-example", HubID: hub,
		Endpoint: "https://aicrew.example/v1/crew/introspect", TLSMode: "ca_dns", TLSValue: "aicrew.example"}); err != nil {
		t.Fatal(err)
	}
	profile, err := db.CreateTeamProfile("admin", "aicrew-example", rolesMCPTeam)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.SetTeamGrant("admin", instance, profile.ID, true); err != nil {
		t.Fatal(err)
	}
	token := map[string]string{}
	for _, name := range []string{"marked", "plain"} {
		u, err := db.CreateUser("admin", name)
		if err != nil {
			t.Fatal(err)
		}
		if err := db.SetGrant("admin", instance, "user", u.ID, true); err != nil {
			t.Fatal(err)
		}
		_, secret, err := db.IssueScoped("admin", u.ID, name, access.ScopeUser, "", time.Now().Add(time.Hour))
		if err != nil {
			t.Fatal(err)
		}
		token[name] = secret
		if name == "marked" {
			if err := db.SetMayTakeRoles("admin", u.ID, true); err != nil {
				t.Fatal(err)
			}
			// The marked user's other credentials: neither takes a role.
			for label, scope := range map[string]access.TokenScope{"marked-project": access.ScopeProject, "marked-read": access.ScopeReadOnly} {
				project := ""
				if scope == access.ScopeProject {
					project = instance
				}
				_, secret, err := db.IssueScoped("admin", u.ID, label, scope, project, time.Now().Add(time.Hour))
				if err != nil {
					t.Fatal(err)
				}
				token[label] = secret
			}
		}
	}
	h := s.TCPHandler("admin-secret-for-the-mcp-rig", map[string]http.Handler{"/mcp": mcp.NewHTTPHandler(&http.Client{},
		func(r *http.Request) (mcp.TaskCallFunc, bool) { return s.MCPPrincipal(r) })})
	ts := httptest.NewServer(h)
	t.Cleanup(ts.Close)

	rpc := func(bearer, method string, params any) map[string]any {
		t.Helper()
		body, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": method, "params": params})
		req, _ := http.NewRequestWithContext(context.Background(), "POST", ts.URL+"/mcp", strings.NewReader(string(body)))
		req.Header.Set("Authorization", "Bearer "+bearer)
		req.Header.Set("Content-Type", "application/json")
		resp, err := ts.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var out map[string]any
		if resp.StatusCode != 200 || json.NewDecoder(resp.Body).Decode(&out) != nil {
			t.Fatalf("%s: HTTP %d", method, resp.StatusCode)
		}
		return out
	}
	listed := func(bearer string) []string {
		var names []string
		for _, tool := range rpc(bearer, "tools/list", map[string]any{})["result"].(map[string]any)["tools"].([]any) {
			if n := tool.(map[string]any)["name"].(string); strings.Contains(n, "role") {
				names = append(names, n)
			}
		}
		slices.Sort(names)
		return names
	}
	call := func(bearer, name string, args map[string]any) (string, bool) {
		t.Helper()
		res := rpc(bearer, "tools/call", map[string]any{"name": name, "arguments": args})["result"].(map[string]any)
		text := res["content"].([]any)[0].(map[string]any)["text"].(string)
		return text, res["isError"] == true
	}

	if got := listed(token["marked"]); !slices.Equal(got, []string{"end_team_role", "my_roles", "take_team_role"}) {
		t.Fatalf("marked user's role tools: %v", got)
	}
	if got := listed(token["plain"]); !slices.Equal(got, []string{"my_roles"}) {
		t.Fatalf("unmarked user's role tools: %v", got)
	}
	if text, isErr := call(token["plain"], "my_roles", nil); isErr || !strings.Contains(text, `"roles": []`) {
		t.Fatalf("my_roles: %v %s", isErr, text)
	}
	if text, isErr := call(token["plain"], "take_team_role", map[string]any{"service_id": "aicrew-example", "team_id": rolesMCPTeam,
		"role": "reviewer", "minutes": 30}); !isErr || !strings.Contains(text, "role_taking_not_allowed") {
		t.Fatalf("an unmarked user's take by name: %v %s", isErr, text)
	}
	text, isErr := call(token["marked"], "take_team_role", map[string]any{"service_id": "aicrew-example", "team_id": rolesMCPTeam,
		"role": "reviewer", "minutes": 30})
	var taken struct {
		Created bool `json:"created"`
		Role    struct {
			TakingID string `json:"taking_id"`
		} `json:"role"`
	}
	if isErr || json.Unmarshal([]byte(text), &taken) != nil || !taken.Created || taken.Role.TakingID == "" {
		t.Fatalf("take: %v %s", isErr, text)
	}
	if text, isErr := call(token["marked"], "my_roles", nil); isErr || !strings.Contains(text, `"source": "taken"`) {
		t.Fatalf("my_roles after the take: %v %s", isErr, text)
	}
	// The marked user's project-scoped and read-only tokens read its roles, are not
	// listed the taking tools and, calling them by name, neither take nor end one.
	for _, label := range []string{"marked-project", "marked-read"} {
		if got := listed(token[label]); !slices.Equal(got, []string{"my_roles"}) {
			t.Fatalf("%s role tools: %v", label, got)
		}
		if text, isErr := call(token[label], "my_roles", nil); isErr || !strings.Contains(text, `"source": "taken"`) || !strings.Contains(text, `"may_take_roles": false`) {
			t.Fatalf("%s my_roles: %v %s", label, isErr, text)
		}
		if text, isErr := call(token[label], "take_team_role", map[string]any{"service_id": "aicrew-example", "team_id": rolesMCPTeam,
			"role": "architect", "minutes": 30}); !isErr || !strings.Contains(text, "role_taking_not_allowed") {
			t.Fatalf("%s take: %v %s", label, isErr, text)
		}
		if text, isErr := call(token[label], "end_team_role", map[string]any{"taking_id": taken.Role.TakingID}); !isErr || !strings.Contains(text, "role_taking_not_found") {
			t.Fatalf("%s end: %v %s", label, isErr, text)
		}
	}
	if text, isErr := call(token["marked"], "end_team_role", map[string]any{"taking_id": taken.Role.TakingID}); isErr || !strings.Contains(text, `"ended": true`) {
		t.Fatalf("end: %v %s", isErr, text)
	}
}

const reviewsMCPTeam = "0190a1b2-c3d4-7e5f-8a9b-0c1d2e3f4a5d"

// The review record tools through the hub's own /mcp facade (01a263fc): an
// ordinary token's calls reach the three task routes in-process, and each
// token scope gets the answer the contract gives it.
func TestReviewToolsThroughHubMCP(t *testing.T) {
	root := t.TempDir()
	reg, err := store.NewRegistry(root)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { reg.Close() })
	s := server.New(reg, slog.New(slog.NewTextHandler(io.Discard, nil)))
	t.Cleanup(func() { s.Close() })
	if alpha, err := reg.Open("alpha"); err != nil {
		t.Fatal(err)
	} else if err := alpha.SetMeta(store.TasksMetaKey, "on"); err != nil {
		t.Fatal(err)
	}
	instance, err := reg.ProjectAccessID("alpha")
	if err != nil {
		t.Fatal(err)
	}
	db, err := access.Open(root)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	hub, err := db.HubID()
	if err != nil {
		t.Fatal(err)
	}
	if err := db.RegisterIdentityPeer("admin", access.IdentityPeer{ServiceID: "aicrew-example", HubID: hub,
		Endpoint: "https://aicrew.example/v1/crew/introspect", TLSMode: "ca_dns", TLSValue: "aicrew.example"}); err != nil {
		t.Fatal(err)
	}
	profile, err := db.CreateTeamProfile("admin", "aicrew-example", reviewsMCPTeam)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.SetTeamGrant("admin", instance, profile.ID, true); err != nil {
		t.Fatal(err)
	}
	token := map[string]string{}
	// The holder's grant on alpha is read: a reviewer needs no write
	// grant. The author writes the task.
	for _, name := range []string{"holder", "plain", "author"} {
		u, err := db.CreateUser("admin", name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := db.SetGrantAccess("admin", instance, "user", u.ID, map[bool]access.GrantAccess{true: access.GrantWrite, false: access.GrantRead}[name == "author"]); err != nil {
			t.Fatal(err)
		}
		_, secret, err := db.IssueScoped("admin", u.ID, name, access.ScopeUser, "", time.Now().Add(time.Hour))
		if err != nil {
			t.Fatal(err)
		}
		token[name] = secret
		if name == "holder" {
			if _, err := db.SetTeamRoles("admin", "aicrew-example", reviewsMCPTeam, u.ID, []string{"reviewer"}); err != nil {
				t.Fatal(err)
			}
			for label, scope := range map[string]access.TokenScope{"holder-project": access.ScopeProject, "holder-read": access.ScopeReadOnly} {
				project := ""
				if scope == access.ScopeProject {
					project = instance
				}
				_, secret, err := db.IssueScoped("admin", u.ID, label, scope, project, time.Now().Add(time.Hour))
				if err != nil {
					t.Fatal(err)
				}
				token[label] = secret
			}
		}
	}
	h := s.TCPHandler("admin-secret-for-the-mcp-rig", map[string]http.Handler{"/mcp": mcp.NewHTTPHandler(&http.Client{},
		func(r *http.Request) (mcp.TaskCallFunc, bool) { return s.MCPPrincipal(r) })})
	ts := httptest.NewServer(h)
	t.Cleanup(ts.Close)

	rpc := func(bearer, method string, params any) map[string]any {
		t.Helper()
		body, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": method, "params": params})
		req, _ := http.NewRequestWithContext(context.Background(), "POST", ts.URL+"/mcp", strings.NewReader(string(body)))
		req.Header.Set("Authorization", "Bearer "+bearer)
		req.Header.Set("Content-Type", "application/json")
		resp, err := ts.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var out map[string]any
		if resp.StatusCode != 200 || json.NewDecoder(resp.Body).Decode(&out) != nil {
			t.Fatalf("%s: HTTP %d", method, resp.StatusCode)
		}
		return out
	}
	listed := func(bearer string) []string {
		var names []string
		for _, tool := range rpc(bearer, "tools/list", map[string]any{})["result"].(map[string]any)["tools"].([]any) {
			if n := tool.(map[string]any)["name"].(string); strings.Contains(n, "review") {
				names = append(names, n)
			}
		}
		slices.Sort(names)
		return names
	}
	call := func(bearer, name string, args map[string]any) (string, bool) {
		t.Helper()
		res := rpc(bearer, "tools/call", map[string]any{"name": name, "arguments": args})["result"].(map[string]any)
		text := res["content"].([]any)[0].(map[string]any)["text"].(string)
		return text, res["isError"] == true
	}

	// The hub's /mcp lists both tools to every task caller; the hub decides.
	for _, label := range []string{"holder", "plain", "holder-read"} {
		if got := listed(token[label]); !slices.Equal(got, []string{"add_task_review", "list_task_reviews", "project_review_gates"}) {
			t.Fatalf("%s review tools: %v", label, got)
		}
	}
	text, isErr := call(token["author"], "create_task", map[string]any{"project": "alpha", "title": "reviewed", "objective": "carry records", "idempotency_key": "c1"})
	var task struct {
		ID string `json:"id"`
	}
	if isErr || json.Unmarshal([]byte(text), &task) != nil || task.ID == "" {
		t.Fatalf("create_task: %v %s", isErr, text)
	}
	review := func(label, key string) (string, bool) {
		return call(token[label], "add_task_review", map[string]any{"id": task.ID, "pull_request": "https://forge.example/o/r/pull/9",
			"head": strings.Repeat("cd", 20), "verdict": "RETURN_TO_IMPLEMENTATION", "level": "medium", "body": "Two findings.", "idempotency_key": key})
	}
	for _, label := range []string{"holder", "holder-project"} {
		if text, isErr := review(label, label); isErr || !strings.Contains(text, `"mode": "personal"`) || !strings.Contains(text, reviewsMCPTeam) {
			t.Fatalf("%s write: %v %s", label, isErr, text)
		}
	}
	if text, isErr := review("plain", "plain"); !isErr || !strings.Contains(text, "not_a_team_member") {
		t.Fatalf("a write without a role: %v %s", isErr, text)
	}
	if text, isErr := review("holder-read", "holder-read"); !isErr || !strings.Contains(text, "a read-only token does not write review records") {
		t.Fatalf("a read-only token's write: %v %s", isErr, text)
	}
	for _, label := range []string{"plain", "holder-read", "author"} {
		if text, isErr := call(token[label], "list_task_reviews", map[string]any{"id": task.ID}); isErr || strings.Count(text, `"task_sequence"`) != 2 {
			t.Fatalf("%s list: %v %s", label, isErr, text)
		}
	}
}
