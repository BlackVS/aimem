package mcp

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"aimem/internal/adapter"
)

// Strict clients (OpenCode) validate the tools list as JSON Schema and
// reject the whole thing over one invalid field. "required": null (a nil
// slice marshaled) took the aimem server down for every tool.
func TestToolDefsAreValidSchema(t *testing.T) {
	b, err := json.Marshal(toolDefs)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(b), `"required":null`) {
		t.Fatal(`toolDefs contain "required": null — omit the field instead`)
	}
	for _, td := range toolDefs {
		schema, ok := td["inputSchema"].(map[string]any)
		if !ok {
			t.Fatalf("tool %v has no inputSchema object", td["name"])
		}
		if req, present := schema["required"]; present {
			if _, ok := req.([]string); !ok {
				t.Fatalf("tool %v: required must be a string slice, got %T", td["name"], req)
			}
		}
	}
}

func TestUpdateDocRewritesBoundFile(t *testing.T) {
	// DESIGN-shared-docs §4b: a successful update_doc on a bound doc is a
	// push followed by a pull — the local file and the sidecar rev/hash
	// must match the write, or the next checkpoint's hash-publish fights
	// the agent's own edit with a spurious conflict.
	mux := http.NewServeMux()
	mux.HandleFunc("PUT /v1/projects/{p}/docs/{name}", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Body    string `json:"body"`
			BaseRev int64  `json:"base_rev"`
		}
		json.NewDecoder(r.Body).Decode(&body)
		json.NewEncoder(w).Encode(map[string]any{"rev": body.BaseRev + 1})
	})
	hub := httptest.NewServer(mux)
	defer hub.Close()

	root := t.TempDir()
	t.Setenv("AIMEM_STATE_DIR", root)
	if err := adapter.SaveHubs(root, map[string]*adapter.HubConfig{
		"home": {URL: hub.URL, Token: "t"},
	}, "home"); err != nil {
		t.Fatal(err)
	}
	proj := t.TempDir()
	os.MkdirAll(filepath.Join(proj, "docs"), 0o755)
	os.WriteFile(filepath.Join(proj, ".aimem.json"), []byte(`{"docs":["docs/RUNBOOK.md"]}`), 0o600)
	os.WriteFile(filepath.Join(proj, "docs", "RUNBOOK.md"), []byte("old\n"), 0o644)
	t.Chdir(proj)
	c := adapter.NewClient(root)
	c.DocSyncRecord("projX", proj, "RUNBOOK", 3, adapter.DocBodyHash([]byte("old\n")))

	s := &srv{project: "projX"}
	var p toolParams
	p.Name = "update_doc"
	p.Arguments.Name = "RUNBOOK"
	p.Arguments.Body = "new body\n"
	p.Arguments.BaseRev = 3
	msg, err := s.docTool(&p)
	if err != nil {
		t.Fatal(err)
	}
	got, _ := os.ReadFile(filepath.Join(proj, "docs", "RUNBOOK.md"))
	if string(got) != "new body\n" {
		t.Fatalf("bound file not rewritten: %q (msg %q)", got, msg)
	}
	if rev := c.DocSyncRev("projX", proj, "RUNBOOK"); rev != 4 {
		t.Fatalf("sidecar rev = %d, want 4", rev)
	}
	if c.DocSyncHash("projX", proj, "RUNBOOK") != adapter.DocBodyHash([]byte("new body\n")) {
		t.Fatal("sidecar hash not recorded")
	}
	// A bound file with text the hub does not have is never overwritten,
	// and its record stays, so the sync merges the two.
	for _, local := range []string{"edited here\n", "<<<<<<< local (docs/RUNBOOK.md)\nx\n=======\ny\n>>>>>>> hub rev 4 by z\n"} {
		os.WriteFile(filepath.Join(proj, "docs", "RUNBOOK.md"), []byte(local), 0o644)
		if local[0] == '<' {
			c.DocSyncRecordMarkers("projX", proj, "RUNBOOK", c.DocSyncOf("projX", proj, "RUNBOOK"), 4, adapter.DocBodyHash([]byte(local)))
		}
		p.Arguments.Body, p.Arguments.BaseRev = "from the agent\n", 4
		msg, err := s.docTool(&p)
		if err != nil {
			t.Fatal(err)
		}
		if got, _ := os.ReadFile(filepath.Join(proj, "docs", "RUNBOOK.md")); string(got) != local || !strings.Contains(msg, "NOT rewritten") {
			t.Fatalf("update_doc overwrote local text %q: %q (msg %q)", local, got, msg)
		}
		if rev := c.DocSyncRev("projX", proj, "RUNBOOK"); rev != 4 {
			t.Fatalf("the record moved past the kept local text: rev %d", rev)
		}
	}
	p.Arguments.BaseRev = 3

	// An unbound doc name leaves the filesystem alone.
	p.Arguments.Name = "ELSEWHERE"
	if _, err := s.docTool(&p); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(proj, "docs", "ELSEWHERE.md")); !os.IsNotExist(err) {
		t.Fatal("unbound doc conjured a local file")
	}
}

func TestUpdateDocRefusesSessionState(t *testing.T) {
	// The handoff is file-only by ruling: update_doc must refuse it and
	// point at the file flow, even with a hub configured.
	hub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Error("SESSION-STATE refusal must happen before any hub call")
	}))
	defer hub.Close()
	root := t.TempDir()
	t.Setenv("AIMEM_STATE_DIR", root)
	if err := adapter.SaveHubs(root, map[string]*adapter.HubConfig{
		"home": {URL: hub.URL, Token: "t"},
	}, "home"); err != nil {
		t.Fatal(err)
	}
	t.Chdir(t.TempDir())

	s := &srv{project: "projX"}
	var p toolParams
	p.Name = "update_doc"
	p.Arguments.Name = "SESSION-STATE"
	p.Arguments.Body = "x"
	if _, err := s.docTool(&p); err == nil ||
		!strings.Contains(err.Error(), "file-only") {
		t.Fatalf("SESSION-STATE not refused: %v", err)
	}
}

// TestUpdateDocRefusesALikelySecretLocally: update_doc applies the document
// policy before any hub call, names the project, the document and the rule
// (never the text), and says what to do; a stand-in publishes with a warning
// that names the project.
func TestUpdateDocRefusesALikelySecretLocally(t *testing.T) {
	puts := 0
	mux := http.NewServeMux()
	mux.HandleFunc("PUT /v1/projects/{p}/docs/{name}", func(w http.ResponseWriter, r *http.Request) {
		puts++
		json.NewEncoder(w).Encode(map[string]any{"rev": 1})
	})
	hub := httptest.NewServer(mux)
	defer hub.Close()
	root := t.TempDir()
	t.Setenv("AIMEM_STATE_DIR", root)
	if err := adapter.SaveHubs(root, map[string]*adapter.HubConfig{
		"home": {URL: hub.URL, Token: "t"},
	}, "home"); err != nil {
		t.Fatal(err)
	}
	t.Chdir(t.TempDir())

	s := &srv{project: "projX"}
	var p toolParams
	p.Name = "update_doc"
	p.Arguments.Name = "RUNBOOK"
	value := strings.Join([]string{"a1b2c3d4e5", "f6g7h8i9j0"}, "")
	p.Arguments.Body = "api_key = " + value
	_, err := s.docTool(&p)
	if err == nil || puts != 0 {
		t.Fatalf("a long mixed credential was not refused locally: %v (puts %d)", err, puts)
	}
	for _, want := range []string{"project projX", "RUNBOOK", "credential assignment", "placeholder"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("the refusal does not name %q: %v", want, err)
		}
	}
	if strings.Contains(err.Error(), value) {
		t.Fatalf("the refusal carries the matched text: %v", err)
	}

	p.Arguments.Body = "call with Bearer hub-admin-token-value"
	msg, err := s.docTool(&p)
	if err != nil || puts != 1 || !strings.Contains(msg, "WARNING: project projX") {
		t.Fatalf("a stand-in: msg %q err %v puts %d", msg, err, puts)
	}
}

func TestUpdateDocConflictHandsBackBothSides(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("PUT /v1/projects/{p}/docs/{name}", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusConflict)
		json.NewEncoder(w).Encode(map[string]any{
			"error": "stale base_rev", "rev": 9, "updated_by": "laptop/opencode",
			"body": "the hub's current text",
		})
	})
	hub := httptest.NewServer(mux)
	defer hub.Close()
	root := t.TempDir()
	t.Setenv("AIMEM_STATE_DIR", root)
	if err := adapter.SaveHubs(root, map[string]*adapter.HubConfig{
		"home": {URL: hub.URL, Token: "t"},
	}, "home"); err != nil {
		t.Fatal(err)
	}
	t.Chdir(t.TempDir())

	s := &srv{project: "projX"}
	var p toolParams
	p.Name = "update_doc"
	p.Arguments.Name = "RUNBOOK"
	p.Arguments.Body = "mine"
	p.Arguments.BaseRev = 3
	_, err := s.docTool(&p)
	if err == nil {
		t.Fatal("conflict swallowed")
	}
	// The error is the agent's merge input: new rev, the other writer,
	// and the current body must all be present.
	for _, want := range []string{"CONFLICT", "rev 9", "laptop/opencode", "the hub's current text", "base_rev 9"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("conflict message missing %q: %v", want, err)
		}
	}
}

// TestRecallBudgetIsPooledAcrossScopes: architecture review S7 — the
// token budget must bound the WHOLE recall answer, not each scope.
// Before the fix, scope "both" with two groups returned up to 4x the
// requested budget into the agent's context.
func TestRecallBudgetIsPooledAcrossScopes(t *testing.T) {
	// Fake service: every scope returns 20 memories of ~40 tokens each.
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/projects/{p}/memories/recall", func(w http.ResponseWriter, r *http.Request) {
		var mems []map[string]any
		for i := 0; i < 20; i++ {
			mems = append(mems, map[string]any{
				"id":   fmt.Sprintf("%s-%02d", r.PathValue("p"), i),
				"text": strings.Repeat("word ", 30), "kind": "fact",
				"confidence": 0.7, "created_at": "2026-09-01T00:00:00Z",
			})
		}
		json.NewEncoder(w).Encode(map[string]any{"memories": mems})
	})
	svc := httptest.NewServer(mux)
	defer svc.Close()

	s := &srv{
		api:     svc.Client(),
		project: "projA",
		groups:  []string{"group-g1", "group-g2"},
	}
	// Route the fake through the srv's fixed http://aimem host.
	s.api.Transport = &rewriteHost{to: svc.URL[len("http://"):], rt: http.DefaultTransport}

	const budget = 300
	var p toolParams
	p.Name = "recall_memory"
	p.Arguments.Query = "anything"
	p.Arguments.Scope = "both"
	p.Arguments.TokenBudget = budget
	out, err := s.run(&p)
	if err != nil {
		t.Fatal(err)
	}
	if est := len(out) / 4; est > budget+40 { // one-hit overshoot allowed
		t.Fatalf("pooled budget exceeded: ~%d tokens for budget %d", est, budget)
	}
	if !strings.Contains(out, "projA-00") {
		t.Fatal("first (project-scope) hit missing — trim must keep priority order")
	}
	if strings.Contains(out, "user-") {
		t.Fatal("user-scope hits present despite budget exhausted by nearer scopes")
	}
}

type rewriteHost struct {
	to string
	rt http.RoundTripper
}

func (h *rewriteHost) RoundTrip(r *http.Request) (*http.Response, error) {
	r.URL.Host = h.to
	return h.rt.RoundTrip(r)
}

// update_doc whose PUT is open while the checkout is rebound to another hub
// neither rewrites the bound file nor records the first hub's answer.
func TestUpdateDocRebindDuringItsRequest(t *testing.T) {
	root := t.TempDir()
	t.Setenv("AIMEM_STATE_DIR", root)
	proj := t.TempDir()
	bind := func(hub string) {
		os.WriteFile(filepath.Join(proj, ".aimem.json"), []byte(`{"project":"projX","hub":"`+hub+`","docs":["docs/RUNBOOK.md"]}`), 0o600)
	}
	hub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPut {
			bind("two")
			w.Write([]byte(`{"name":"RUNBOOK","rev":4}`))
			return
		}
		http.NotFound(w, r)
	}))
	defer hub.Close()
	other := httptest.NewServer(http.NotFoundHandler())
	defer other.Close()
	if err := adapter.SaveHubs(root, map[string]*adapter.HubConfig{"one": {URL: hub.URL, Token: "t"}, "two": {URL: other.URL, Token: "t"}}, "one"); err != nil {
		t.Fatal(err)
	}
	os.MkdirAll(filepath.Join(proj, "docs"), 0o755)
	bind("one")
	os.WriteFile(filepath.Join(proj, "docs", "RUNBOOK.md"), []byte("old\n"), 0o644)
	t.Chdir(proj)
	c := adapter.NewClient(root)
	c.DocSyncRecord("projX", proj, "RUNBOOK", 3, adapter.DocBodyHash([]byte("old\n")))
	s := &srv{project: "projX"}
	var p toolParams
	p.Name = "update_doc"
	p.Arguments.Name, p.Arguments.Body, p.Arguments.BaseRev = "RUNBOOK", "new body\n", 3
	msg, err := s.docTool(&p)
	if err != nil || !strings.Contains(msg, "NOT rewritten") || !strings.Contains(msg, "changed while aimem worked on it") {
		t.Fatalf("the answer: %v %q", err, msg)
	}
	if got, _ := os.ReadFile(filepath.Join(proj, "docs", "RUNBOOK.md")); string(got) != "old\n" {
		t.Fatalf("the file was rewritten: %q", got)
	}
	bind("one")
	if st := c.DocSyncOf("projX", proj, "RUNBOOK"); st.Rev != 3 {
		t.Fatalf("the first hub's answer was recorded: %+v", st)
	}
}
