package mcp

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"aimem/internal/access"
	"aimem/internal/adapter"
	"aimem/internal/hubtest"
)

const reviewsStdioTeam = "0190a1b2-c3d4-7e5f-8a9b-0c1d2e3f4a5c"

// The review record tools on the stdio facade (01a263fc, the architect's
// decision (b)): a personal session lists them only when the hub answered
// holds_roles at its start, also for a project the hub does not know; by
// name they are served to every session, and the hub decides: a user
// without a role is refused the write and served the read its grant allows.
func TestStdioReviewToolsListedForARoleHolder(t *testing.T) {
	f := newHub(t)
	acc, err := access.Open(f.reg.Root())
	if err != nil {
		t.Fatal(err)
	}
	defer acc.Close()
	hub, err := acc.HubID()
	if err != nil {
		t.Fatal(err)
	}
	if err := acc.RegisterIdentityPeer("admin", access.IdentityPeer{ServiceID: "aicrew-example", HubID: hub,
		Endpoint: "https://aicrew.example/v1/crew/introspect", TLSMode: "ca_dns", TLSValue: "aicrew.example"}); err != nil {
		t.Fatal(err)
	}
	profile, err := acc.CreateTeamProfile("admin", "aicrew-example", reviewsStdioTeam)
	if err != nil {
		t.Fatal(err)
	}
	instance, err := f.reg.ProjectAccessID("alpha")
	if err != nil {
		t.Fatal(err)
	}
	if err := acc.SetTeamGrant("admin", instance, profile.ID, true); err != nil {
		t.Fatal(err)
	}
	// Alice holds a reviewer role; Bob holds none and reads alpha.
	if _, err := acc.SetTeamRoles("admin", "aicrew-example", reviewsStdioTeam, f.aliceID, []string{"reviewer"}); err != nil {
		t.Fatal(err)
	}
	if _, err := acc.SetGrantAccess("admin", instance, "user", f.bobID, access.GrantRead); err != nil {
		t.Fatal(err)
	}
	userToken := func(userID, label string) string {
		_, secret, err := acc.IssueScoped("admin", userID, label, access.ScopeUser, "", time.Now().Add(time.Hour))
		if err != nil {
			t.Fatal(err)
		}
		return secret
	}
	ts := hubtest.NewServer(f.h)
	defer ts.Close()
	session := func(token, project string) *srv {
		t.Helper()
		root, dir := t.TempDir(), t.TempDir()
		if err := adapter.SaveHubs(root, map[string]*adapter.HubConfig{"home": {URL: ts.URL, Pin: hubtest.Pin(ts), Token: f.env, TaskToken: token}}, "home"); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, ".aimem.json"), []byte(`{"project":"`+project+`","hub":"home"}`), 0o600); err != nil {
			t.Fatal(err)
		}
		state, facts := probeStart(dir, root, project)
		return &srv{project: project, taskSetup: func() (TaskCallFunc, error) { return taskCallerIn(dir, root) },
			taskState: state, mayTake: &facts.may, holdsRoles: &facts.holds, local: &localCheckout{dir: dir, root: root}}
	}
	listsReviews := func(s *srv) (add, list bool) {
		for _, raw := range listedTools(t, s) {
			var d struct {
				Name string `json:"name"`
			}
			if err := json.Unmarshal(raw, &d); err != nil {
				t.Fatal(err)
			}
			add = add || d.Name == addReviewTool
			list = list || d.Name == listReviewsTool
		}
		return add, list
	}
	alice, bob := userToken(f.aliceID, "alice-user"), userToken(f.bobID, "bob-user")
	for _, c := range []struct {
		name, token, project string
		want                 bool
	}{
		{"holder", alice, "alpha", true},
		{"holder, a project the hub does not know", alice, "ghost", true},
		{"no role", bob, "alpha", false},
	} {
		if add, list := listsReviews(session(c.token, c.project)); add != c.want || list != c.want {
			t.Errorf("%s: add_task_review %v, list_task_reviews %v, want %v", c.name, add, list, c.want)
		}
	}

	holder, plain := session(alice, "alpha"), session(bob, "alpha")
	ctx := context.Background()
	text, err := holder.taskTool(ctx, "create_task", []byte(`{"title":"reviewed work","objective":"carry a record","idempotency_key":"rv-create"}`))
	if err != nil {
		t.Fatal(err)
	}
	var task struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal([]byte(text), &task); err != nil || task.ID == "" {
		t.Fatalf("create_task: %v %s", err, text)
	}
	args := func(key string) []byte {
		b, _ := json.Marshal(map[string]any{"id": task.ID, "pull_request": "https://forge.example/o/r/pull/7",
			"head": strings.Repeat("ab", 20), "verdict": "READY_FOR_HUMAN_MERGE", "level": "high", "body": "Reviewed.", "idempotency_key": key})
		return b
	}
	if text, err := holder.taskTool(ctx, addReviewTool, args("rv-1")); err != nil || !strings.Contains(text, `"team_id": "`+reviewsStdioTeam+`"`) {
		t.Fatalf("the holder's write: %v %s", err, text)
	}
	if _, err := plain.taskTool(ctx, addReviewTool, args("rv-2")); err == nil || !strings.Contains(err.Error(), "not_a_team_member") {
		t.Fatalf("a write by name without a role: %v", err)
	}
	text, err = plain.taskTool(ctx, listReviewsTool, []byte(`{"id":"`+task.ID+`"}`))
	if err != nil || strings.Count(text, `"task_sequence"`) != 1 {
		t.Fatalf("a read by name without a role: %v %s", err, text)
	}
}
