package server

import (
	"encoding/json"
	"strings"
	"testing"
)

// The process and repository reads follow the review gates record's rules:
// their history and who selected are admin reads (the local socket passes,
// a legacy writer is refused like a user), and a write refuses a body it
// did not expect, changing neither the record nor its history.
func TestProcessAndRepositoryAdminReadsAndBodies(t *testing.T) {
	f := newTaskFixture(t)
	c1 := strings.Repeat("1", 40)
	put := func(token, path, body string) (int, string) {
		w := taskReq(t, f.h, "PUT", path, token, "", body)
		return w.Code, w.Body.String()
	}
	get := func(token, path string) (int, string) {
		w := taskReq(t, f.h, "GET", path, token, "", "")
		return w.Code, w.Body.String()
	}
	socket := func(path string) (int, string) {
		w := taskReq(t, f.s.Handler(), "GET", path, "", "", "")
		return w.Code, w.Body.String()
	}
	if code, body := put(f.admin, "/v1/projects/alpha/process", withSet(t, `{"repo":"https://example.com/p.git","commit":"`+c1+`","manifest":"m.json","expected_commit":""}`, "rules")); code != 200 {
		t.Fatalf("select: %d %s", code, body)
	}
	if code, body := put(f.admin, "/v1/projects/alpha/repository", `{"kind":"github","url":"https://github.com/example/example.git"}`); code != 200 {
		t.Fatalf("set the repository: %d %s", code, body)
	}

	// Who selected: the local socket and an admin only.
	for name, read := range map[string]func(string) (int, string){
		"socket": socket,
		"admin":  func(p string) (int, string) { return get(f.admin, p) },
	} {
		if code, body := read("/v1/projects/alpha/process"); code != 200 || !strings.Contains(body, `"selected_by":"host-admin"`) {
			t.Fatalf("%s's read of the selection: %d %s", name, code, body)
		}
	}
	for name, token := range map[string]string{"writer": f.writer, "user": f.alice} {
		if code, body := get(token, "/v1/projects/alpha/process"); code != 200 || !strings.Contains(body, c1) || strings.Contains(body, "selected_by") {
			t.Fatalf("%s's read of the selection: %d %s", name, code, body)
		}
	}

	// The two histories: the local socket and an admin only.
	for _, path := range []string{"/v1/projects/alpha/process?history=1", "/v1/projects/alpha/repository?history=1"} {
		if code, body := socket(path); code != 200 || !strings.Contains(body, `"history":`) {
			t.Fatalf("socket %s: %d %s", path, code, body)
		}
		if code, body := get(f.admin, path); code != 200 || !strings.Contains(body, `"history":`) {
			t.Fatalf("admin %s: %d %s", path, code, body)
		}
		for name, token := range map[string]string{"writer": f.writer, "user": f.alice, "read-only user": f.bob} {
			if code, body := get(token, path); code != 403 || strings.Contains(body, `"history"`) {
				t.Fatalf("%s %s: %d %s", name, path, code, body)
			}
		}
	}
	// A writer's plain reads are what they were.
	if code, body := get(f.writer, "/v1/projects/alpha/repository"); code != 200 || !strings.Contains(body, "example/example.git") {
		t.Fatalf("writer's plain repository read: %d %s", code, body)
	}

	repo := func() (string, int) {
		code, body := socket("/v1/projects/alpha/repository?history=1")
		var b struct {
			Repository *struct{ URL string } `json:"repository"`
			History    []json.RawMessage     `json:"history"`
		}
		if code != 200 || json.Unmarshal([]byte(body), &b) != nil || b.Repository == nil {
			t.Fatalf("repository read: %d %s", code, body)
		}
		return b.Repository.URL, len(b.History)
	}
	for _, bad := range []string{
		`{"clear":true}{"clear":true}`,
		`{"clear":true} {}`,
		`{"clear":true} x`,
		`{"clear":true,"kind":""}`,
		`{"clear":true,"url":""}`,
		`{"clear":true,"access":""}`,
		`{"clear":true,"kind":null}`,
		`{"clear":false}`,
		`{"clear":false,"kind":"github","url":"https://github.com/example/other.git"}`,
		`{"clear":null}`,
		`{"clear":"yes"}`,
		`{"kind":null,"url":"https://github.com/example/other.git"}`,
		`{"kind":"github","url":"https://github.com/example/other.git","access":null}`,
		`{"kind":"github","url":"https://github.com/example/other.git","access":""}`,
		`{"kind":"github","url":"https://github.com/example/other.git"}{"clear":true}`,
		`{"kind":"github","url":"https://github.com/example/other.git"} x`,
		`{"kind":"github","url":5}`,
		`{}`,
		`null`,
		`[]`,
		`"x"`,
		``,
	} {
		if code, body := put(f.admin, "/v1/projects/alpha/repository", bad); code != 400 {
			t.Fatalf("malformed repository body accepted: %d %s (%s)", code, body, bad)
		}
		if url, n := repo(); url != "https://github.com/example/example.git" || n != 1 {
			t.Fatalf("a refused body (%s) changed the repository or its history: %s, %d entries", bad, url, n)
		}
	}

	proc := func() (string, int) {
		code, body := socket("/v1/projects/alpha/process?history=1")
		var b struct {
			Current *struct{ Commit string } `json:"current"`
			History []json.RawMessage        `json:"history"`
		}
		if code != 200 || json.Unmarshal([]byte(body), &b) != nil || b.Current == nil {
			t.Fatalf("process read: %d %s", code, body)
		}
		return b.Current.Commit, len(b.History)
	}
	_, before := proc()
	for _, bad := range []string{
		`{"clear":true,"expected_commit":"` + c1 + `"} {}`,
		`{"clear":true,"expected_commit":"` + c1 + `"}{"clear":true,"expected_commit":"` + c1 + `"}`,
		`{"clear":true,"expected_commit":"` + c1 + `"} x`,
	} {
		if code, body := put(f.admin, "/v1/projects/alpha/process", bad); code != 400 {
			t.Fatalf("process body with data after it accepted: %d %s (%s)", code, body, bad)
		}
		if commit, n := proc(); commit != c1 || n != before {
			t.Fatalf("a refused body (%s) changed the selection or its history: %s, %d entries", bad, commit, n)
		}
	}
	// The plain bodies still work: a clear, then the repository's clear.
	if code, body := put(f.admin, "/v1/projects/alpha/process", `{"clear":true,"expected_commit":"`+c1+`"}`+"\n"); code != 200 {
		t.Fatalf("clear the selection: %d %s", code, body)
	}
	if code, body := put(f.admin, "/v1/projects/alpha/repository", `{"clear":true}`); code != 200 {
		t.Fatalf("clear the repository: %d %s", code, body)
	}
}
