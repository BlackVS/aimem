package mcp

import (
	"bytes"
	"context"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"aimem/internal/adapter"
	"aimem/internal/hubtest"
	"aimem/internal/taskcred"
)

// The standalone facade reads the review gates with a project-local
// credential whose grant was reduced to read: the hub authorizes the read,
// and the write check before task calls is not made for it. A task call
// with the same credential is still refused.
func TestReviewGatesReadWithAReadGrant(t *testing.T) {
	f := newHub(t)
	admin := func(method, path, body string) {
		t.Helper()
		r := httptest.NewRequest(method, path, bytes.NewReader([]byte(body)))
		r.Header.Set("Authorization", "Bearer "+f.env)
		w := httptest.NewRecorder()
		f.h.ServeHTTP(w, r)
		if w.Code != 200 {
			t.Fatalf("admin %s %s: %d %s", method, path, w.Code, w.Body)
		}
	}
	admin("PUT", "/v1/projects/alpha/review-gates", `{"external_review":"none"}`)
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
	admin("PUT", "/v1/projects/alpha/access/user/"+f.aliceID+"?access=read", "")
	s := &srv{project: "alpha", taskSetup: func() (TaskCallFunc, error) { return taskCallerIn(dir, root) }}
	text, err := s.taskTool(context.Background(), "project_review_gates", []byte(`{}`))
	if err != nil || !strings.Contains(text, `"external_review": "none"`) {
		t.Fatalf("review gates with a read grant: %v %s", err, text)
	}
	if _, err := s.taskTool(context.Background(), "list_tasks", []byte(`{}`)); err == nil || !strings.Contains(err.Error(), "write access") {
		t.Fatalf("a task call with a read grant: %v", err)
	}
	for path, want := range map[string]bool{
		"/v1/projects/alpha/review-gates":           true,
		"/v1/projects/alpha/review-gates?history=1": false,
		"/v1/projects/alpha/repository":             false,
		"/v1/projects//review-gates":                false,
		"/v1/projects/a/b/review-gates":             false,
	} {
		if reviewGatesPath(path) != want {
			t.Errorf("reviewGatesPath(%q) = %v", path, !want)
		}
	}
}
