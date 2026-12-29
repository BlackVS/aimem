package server

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"aimem/internal/msgstore"
)

// The guard of the member routes: an agent's session may read and check,
// and neither announces a write nor writes.
func TestMemberRoutesGuard(t *testing.T) {
	s, _ := testServer(t)
	conn, other := net.Pipe()
	defer conn.Close()
	defer other.Close()
	req := msgstore.MemberRequest{Name: "arch", Client: "codex", Project: "demo", Hub: "team", Dir: filepath.Join(t.TempDir(), "x"), Role: "architect", Sole: true, KeyDigest: msgstore.Digest("k")}
	call := func(person bool, method, path string, body any) (int, string) {
		t.Helper()
		defer CallerForTests(person)()
		raw, _ := json.Marshal(body)
		if s, ok := body.(string); ok {
			raw = []byte(s)
		}
		r := httptest.NewRequest(method, path, strings.NewReader(string(raw)))
		w := httptest.NewRecorder()
		s.LocalHandler().ServeHTTP(w, r.WithContext(withConn(context.Background(), conn)))
		return w.Code, w.Body.String()
	}
	check := func(write bool) map[string]any {
		return map[string]any{"write": write, "members": []msgstore.MemberRequest{req}}
	}
	const refused = "setting up a project's members is the operator's command"
	for _, c := range []struct {
		what, method, path string
		body               any
	}{
		{"a check before a write", "POST", "/v1/members/check", check(true)},
		{"the write", "PUT", "/v1/members/arch", req},
		{"a write that is no valid request", "PUT", "/v1/members/arch", "{"},
	} {
		if code, body := call(false, c.method, c.path, c.body); code != http.StatusForbidden || !strings.Contains(body, refused) || !strings.Contains(body, "do not look for another way") {
			t.Fatalf("%s from a session: %d %s", c.what, code, body)
		}
	}
	for _, person := range []bool{false, true} {
		if code, body := call(person, "POST", "/v1/members/check", check(false)); code != http.StatusOK || !strings.Contains(body, `"registered":true`) {
			t.Fatalf("a check: %d %s", code, body)
		}
		if code, body := call(person, "GET", "/v1/members", ""); code != http.StatusOK || !strings.Contains(body, `"members":[]`) {
			t.Fatalf("the list, with nothing written yet: %d %s", code, body)
		}
	}
	for _, c := range []struct {
		what, method, path string
		body               any
		code               int
		says               string
	}{
		{"another name in the path", "PUT", "/v1/members/work", req, http.StatusBadRequest, "the body names another member than the path"},
		{"an unknown field", "PUT", "/v1/members/arch", `{"nam":"arch"}`, http.StatusBadRequest, "not valid"},
		{"an unknown field of a check", "POST", "/v1/members/check", `{"member":[]}`, http.StatusBadRequest, "not valid"},
		{"the write", "PUT", "/v1/members/arch", req, http.StatusOK, `"recorded":true`},
	} {
		if code, body := call(true, c.method, c.path, c.body); code != c.code || !strings.Contains(body, c.says) {
			t.Fatalf("%s: %d %s", c.what, code, body)
		}
	}
	if code, body := call(false, "GET", "/v1/members", ""); code != http.StatusOK || !strings.Contains(body, `"address":"local:arch"`) || strings.Contains(body, req.KeyDigest) {
		t.Fatalf("the list: %d %s", code, body)
	}
	// Not on the hub's API.
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, httptest.NewRequest("GET", "/v1/members", nil))
	if strings.Contains(w.Body.String(), "local:arch") {
		t.Fatalf("the hub answers it: %d %s", w.Code, w.Body)
	}
}
