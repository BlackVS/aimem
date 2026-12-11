package mcp

import (
	"context"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"aimem/internal/adapter"
	"aimem/internal/hubtest"
	"aimem/internal/taskcred"
	"aimem/internal/teamsession"
)

// D9: a hub before review records answers the review routes from its route
// mux (a plain 404 or 405) or, for an ordinary token, with the gate's 403.
// Both tools then name the upgrade, and nothing else is read as one.
func TestReviewToolsAgainstAnOlderHub(t *testing.T) {
	for _, c := range []struct {
		name   string
		status int
		body   string
		older  bool
	}{
		{"mux 404", http.StatusNotFound, "404 page not found\n", true},
		{"mux 405", http.StatusMethodNotAllowed, "Method Not Allowed\n", true},
		{"ordinary token gate", http.StatusForbidden, `{"error":"ordinary token is not authorized for this endpoint"}`, true},
		// v0.20.0's team gate, as a disposable v0.20.0 hub answered both review routes in team mode.
		{"v0.20.0 team gate", http.StatusForbidden, `{"code":"team_operation_unsupported","message":"This operation is not available in team mode.","active_mode":"team","retryable":false,"next_action":"Use the aicrew flow for this work; team mode does not serve this operation.","correlation_id":"01a26630-840c-7000-a165-f358a00b8b93"}`, true},
		{"another team refusal", http.StatusForbidden, `{"code":"grant_denied","message":"x","active_mode":"team","retryable":false}`, false},
		{"the new hub's task 404", http.StatusNotFound, `{"error":"task not found"}`, false},
		{"the new hub's refusal", http.StatusForbidden, `{"error":"not_a_team_member: the caller holds no role in this team and is not in its team conversation"}`, false},
	} {
		s := &srv{tasks: func(_ context.Context, _, _ string, _ map[string]string, _ []byte) (int, []byte, error) {
			return c.status, []byte(c.body), nil
		}}
		for name, args := range map[string]string{
			addReviewTool:   `{"id":"01a2","pull_request":"https://forge.example/o/r/pull/1","head":"` + strings.Repeat("ab", 20) + `","verdict":"READY_FOR_HUMAN_MERGE","level":"high","body":"x","idempotency_key":"k"}`,
			listReviewsTool: `{"id":"01a2"}`,
		} {
			_, err := s.taskTool(context.Background(), name, []byte(args))
			if err == nil {
				t.Fatalf("%s %s: no error", c.name, name)
			}
			if got := err.Error() == errOlderReviewHub; got != c.older {
				t.Errorf("%s %s: %q", c.name, name, err)
			}
		}
	}
}

// The tools' arguments: an unknown one is refused before any call, the
// write needs its key, and owner_risk travels as the record's object.
func TestReviewToolArguments(t *testing.T) {
	var sent []string
	s := &srv{tasks: func(_ context.Context, method, path string, headers map[string]string, body []byte) (int, []byte, error) {
		sent = append(sent, method+" "+path+" "+headers["Idempotency-Key"]+" "+string(body))
		return 201, []byte(`{}`), nil
	}}
	ctx := context.Background()
	if _, err := s.taskTool(ctx, addReviewTool, []byte(`{"id":"01a2","writer":"carol","idempotency_key":"k"}`)); err == nil || !strings.Contains(err.Error(), "unknown field") {
		t.Fatalf("an unknown argument: %v", err)
	}
	if _, err := s.taskTool(ctx, addReviewTool, []byte(`{"id":"01a2"}`)); err == nil || !strings.Contains(err.Error(), "idempotency_key") {
		t.Fatalf("no key: %v", err)
	}
	if len(sent) != 0 {
		t.Fatalf("a refused call reached the hub: %v", sent)
	}
	if _, err := s.taskTool(ctx, addReviewTool, []byte(`{"id":"01a2","pull_request":"u","head":"h","verdict":"v","level":"l","owner_risk":"OWNER-RISK: r","team_id":"T","body":"b","idempotency_key":"k"}`)); err != nil {
		t.Fatal(err)
	}
	if len(sent) != 1 || !strings.HasPrefix(sent[0], "POST /v1/tasks/01a2/reviews k ") || !strings.Contains(sent[0], `"owner_risk":{"line":"OWNER-RISK: r"}`) ||
		!strings.Contains(sent[0], `"subject":{"kind":"head","value":"h"}`) || !strings.Contains(sent[0], `"team_id":"T"`) || strings.Contains(sent[0], "service_id") {
		t.Fatalf("the write's request: %v", sent)
	}
}

// A project-local credential whose grant was reduced to read reaches the
// review routes: a reviewer needs no write grant (D6), so the facade makes
// no write check of its own and the hub decides.
func TestStdioReviewsWithAReadGrant(t *testing.T) {
	f := newHub(t)
	ts := hubtest.NewServer(f.h)
	defer ts.Close()
	root, dir := t.TempDir(), t.TempDir()
	if err := adapter.SaveHubs(root, map[string]*adapter.HubConfig{"home": {URL: ts.URL, Pin: hubtest.Pin(ts), Token: f.env}}, "home"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".aimem.json"), []byte(`{"project":"alpha","hub":"home"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := taskcred.Set(context.Background(), dir, root, f.alice); err != nil {
		t.Fatal(err)
	}
	s := &srv{project: "alpha", taskSetup: func() (TaskCallFunc, error) { return taskCallerIn(dir, root) }}
	text, err := s.taskTool(context.Background(), "create_task", []byte(`{"title":"t","objective":"o","idempotency_key":"rg"}`))
	if err != nil {
		t.Fatal(err)
	}
	id := text[strings.Index(text, `"id": "`)+7:]
	id = id[:strings.Index(id, `"`)]
	f.admin(t, "PUT", "/v1/projects/alpha/access/user/"+f.aliceID+"?access=read", "")
	if text, err := s.taskTool(context.Background(), listReviewsTool, []byte(`{"id":"`+id+`"}`)); err != nil || !strings.Contains(text, `"reviews": []`) {
		t.Fatalf("list with a read grant: %v %s", err, text)
	}
	// Alice holds no role: the hub, not the facade, refuses the write.
	_, err = s.taskTool(context.Background(), addReviewTool, []byte(`{"id":"`+id+`","pull_request":"https://forge.example/o/r/pull/1","head":"`+
		strings.Repeat("ab", 20)+`","verdict":"READY_FOR_HUMAN_MERGE","level":"high","body":"x","idempotency_key":"k"}`))
	if err == nil || !strings.Contains(err.Error(), "not_a_team_member") {
		t.Fatalf("write with a read grant and no role: %v", err)
	}
	for _, c := range []struct {
		method, path string
		want         bool
	}{
		{"GET", "/v1/tasks/01a2/reviews", true},
		{"POST", "/v1/tasks/01a2/reviews", true},
		{"GET", "/v1/tasks/01a2/reviews/r1", false},
		{"PUT", "/v1/tasks/01a2/reviews", false},
		{"GET", "/v1/tasks//reviews", false},
		{"GET", "/v1/tasks/01a2/reviews?x=1", false},
		{"GET", "/v1/tasks/01a2/comments", false},
		{"GET", "/v1/tasks/01a2", false},
	} {
		if reviewPath(c.method, c.path) != c.want {
			t.Errorf("reviewPath(%s %s) = %v", c.method, c.path, !c.want)
		}
	}
}

// The CLI's team path (aimem task review under AIMEM_TEAM_SESSION): the
// call goes as that verified team conversation, carrying its handle and
// never a team of its own; a session that cannot be used sends nothing.
func TestReviewCommandTeam(t *testing.T) {
	h := newTeamHub(t)
	root := teamRoot(t, h, nil)
	h.addSession(teamHandle('R'), "sess-rv")
	var sent string
	h.custom = func(w http.ResponseWriter, r *http.Request, _ string) bool {
		if r.Method != http.MethodPost || r.URL.Path != "/v1/tasks/t-1/reviews" {
			return false
		}
		raw, _ := io.ReadAll(r.Body)
		sent = string(raw)
		w.WriteHeader(http.StatusCreated)
		w.Write([]byte(`{"id":"r-1","task_sequence":1,"context":{"mode":"team","role":"worker"}}`))
		return true
	}
	s := newTeamSrv(writeSession(t, root, h.ts.URL, "sess-rv", teamHandle('R')), root, "")
	out, err := reviewCommand(context.Background(), s, addReviewTool, map[string]any{"id": "t-1", "pull_request": "https://forge.example/o/r/pull/1",
		"head": strings.Repeat("ab", 20), "verdict": "READY_FOR_HUMAN_MERGE", "level": "high", "body": "x", "idempotency_key": "k"})
	if err != nil || !strings.Contains(out, `"mode": "team"`) || sent == "" || strings.Contains(sent, "team_id") {
		t.Fatalf("team write: %v %s (sent %s)", err, out, sent)
	}
	for _, rec := range h.requests() {
		if rec.handle != teamHandle('R') {
			t.Fatalf("a team CLI call went without the session's handle: %+v", rec)
		}
	}
	// A v0.20.0 hub refuses the review routes to a team conversation with
	// its team gate's code: the caller is told to upgrade the hub.
	h.custom = func(w http.ResponseWriter, r *http.Request, _ string) bool {
		if r.URL.Path != "/v1/tasks/t-1/reviews" {
			return false
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusForbidden)
		w.Write([]byte(`{"code":"team_operation_unsupported","message":"This operation is not available in team mode.","active_mode":"team","retryable":false,"next_action":"Use the aicrew flow for this work; team mode does not serve this operation.","correlation_id":"c"}`))
		return true
	}
	for name, args := range map[string]map[string]any{
		listReviewsTool: {"id": "t-1"},
		addReviewTool: {"id": "t-1", "pull_request": "https://forge.example/o/r/pull/1", "head": strings.Repeat("ab", 20),
			"verdict": "READY_FOR_HUMAN_MERGE", "level": "high", "body": "x", "idempotency_key": "k2"},
	} {
		if _, err := reviewCommand(context.Background(), s, name, args); err == nil || err.Error() != errOlderReviewHub {
			t.Fatalf("%s against v0.20.0's team gate: %v", name, err)
		}
	}
	// D5 through the team tool: a selector the call carries reaches the hub
	// as given, "" and null too, so the hub refuses it (its 400 and the
	// absent record are TestTaskReviewTeamMode's, on the same bodies).
	var bodies []string
	h.custom = func(w http.ResponseWriter, r *http.Request, _ string) bool {
		if r.Method != http.MethodPost || r.URL.Path != "/v1/tasks/t-1/reviews" {
			return false
		}
		raw, _ := io.ReadAll(r.Body)
		bodies = append(bodies, string(raw))
		w.WriteHeader(http.StatusBadRequest)
		w.Write([]byte(`{"error":"service_id and team_id: a team conversation writes for its own verified team; leave them out"}`))
		return true
	}
	for _, c := range []struct{ arg, want string }{
		{`"team_id":""`, `"team_id":""`}, {`"team_id":null`, `"team_id":null`},
		{`"service_id":""`, `"service_id":""`}, {`"Service_ID":null`, `"service_id":null`},
	} {
		bodies = nil
		raw := `{"id":"t-1","pull_request":"https://forge.example/o/r/pull/1","head":"` + strings.Repeat("ab", 20) +
			`","verdict":"READY_FOR_HUMAN_MERGE","level":"high","body":"x","idempotency_key":"k-sel",` + c.arg + `}`
		_, err := s.teamToolCall(context.Background(), addReviewTool, []byte(raw))
		if err == nil || !strings.Contains(err.Error(), "leave them out") || len(bodies) != 1 || !strings.Contains(bodies[0], c.want) {
			t.Fatalf("%s through the team tool: %v (sent %v)", c.arg, err, bodies)
		}
	}
	before := len(h.requests())
	t.Setenv("AIMEM_STATE_DIR", t.TempDir())
	t.Setenv(teamsession.EnvVar, filepath.Join(t.TempDir(), "missing-session.json"))
	if _, err := ReviewCommand(context.Background(), listReviewsTool, map[string]any{"id": "t-1"}); err == nil {
		t.Fatal("an unusable team session answered")
	}
	if len(h.requests()) != before {
		t.Fatal("an unusable team session reached a hub")
	}
}
