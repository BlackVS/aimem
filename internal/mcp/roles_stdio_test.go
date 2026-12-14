package mcp

import (
	"bytes"
	"context"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"aimem/internal/access"
	"aimem/internal/adapter"
	"aimem/internal/hubtest"
	"aimem/internal/taskcred"
)

func (f *hubFixture) admin(t *testing.T, method, path, body string) {
	t.Helper()
	r := httptest.NewRequest(method, path, bytes.NewReader([]byte(body)))
	r.Header.Set("Authorization", "Bearer "+f.env)
	w := httptest.NewRecorder()
	f.h.ServeHTTP(w, r)
	if w.Code != 200 {
		t.Fatalf("admin %s %s: %d %s", method, path, w.Code, w.Body)
	}
}

// The role mark is the user's, not the project's: a personal stdio session
// in a checkout whose project the hub does not know still lists the taking
// tools for a marked user, from one identity read without the project.
func TestStdioRoleMarkWithoutTheProject(t *testing.T) {
	f := newHub(t)
	f.admin(t, "PUT", "/v1/access/users/"+f.aliceID+"/role-taking", `{"allowed":true}`)
	acc, err := access.Open(f.reg.Root())
	if err != nil {
		t.Fatal(err)
	}
	defer acc.Close()
	_, user, err := acc.IssueScoped("admin", f.aliceID, "alice-personal", access.ScopeUser, "", time.Now().Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	ts := hubtest.NewServer(f.h)
	defer ts.Close()
	root := t.TempDir()
	if err := adapter.SaveHubs(root, map[string]*adapter.HubConfig{"home": {URL: ts.URL, Pin: hubtest.Pin(ts), Token: f.env, TaskToken: user}}, "home"); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		project, state string
	}{{"alpha", taskStateEnabled}, {"ghost", taskStateUnknown}} {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, ".aimem.json"), []byte(`{"project":"`+c.project+`","hub":"home"}`), 0o600); err != nil {
			t.Fatal(err)
		}
		if state, facts := probeStart(dir, root, c.project); state != c.state || !facts.may {
			t.Fatalf("%s: state %q, may take %v", c.project, state, facts.may)
		}
	}
	// Unmarked, the fallback read answers false.
	f.admin(t, "PUT", "/v1/access/users/"+f.aliceID+"/role-taking", `{"allowed":false}`)
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, ".aimem.json"), []byte(`{"project":"ghost","hub":"home"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if state, facts := probeStart(dir, root, "ghost"); state != taskStateUnknown || facts.may {
		t.Fatalf("unmarked: state %q, may take %v", state, facts.may)
	}
}

// A project-local credential whose grant was reduced to read still reads its
// user's roles: the role calls make no write check of their own, and the hub
// decides. A task call with the same credential is still refused.
func TestStdioRolesWithAReadGrant(t *testing.T) {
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
	f.admin(t, "PUT", "/v1/projects/alpha/access/user/"+f.aliceID+"?access=read", "")
	s := &srv{project: "alpha", taskSetup: func() (TaskCallFunc, error) { return taskCallerIn(dir, root) }}
	text, err := s.roleTool(context.Background(), myRolesTool, nil)
	if err != nil || !strings.Contains(text, `"user_id": "`+f.aliceID+`"`) || !strings.Contains(text, `"may_take_roles": false`) {
		t.Fatalf("my_roles with a read grant: %v %s", err, text)
	}
	if _, err := s.taskTool(context.Background(), "list_tasks", []byte(`{}`)); err == nil || !strings.Contains(err.Error(), "write access") {
		t.Fatalf("a task call with a read grant: %v", err)
	}
	for _, c := range []struct {
		method, path string
		want         bool
	}{
		{"GET", "/v1/access/roles", true},
		{"POST", "/v1/access/roles/takings", true},
		{"DELETE", "/v1/access/roles/takings/01a2", true},
		{"GET", "/v1/access/roles/takings", false},
		{"POST", "/v1/access/roles", false},
		{"DELETE", "/v1/access/roles/takings/", false},
		{"DELETE", "/v1/access/roles/takings/a/b", false},
		{"DELETE", "/v1/access/roles/takings/a?x=1", false},
		{"GET", "/v1/access/identity", false},
	} {
		if rolePath(c.method, c.path) != c.want {
			t.Errorf("rolePath(%s %s) = %v", c.method, c.path, !c.want)
		}
	}
}
