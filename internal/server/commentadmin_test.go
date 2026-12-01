package server

import (
	"encoding/json"
	"strings"
	"testing"
)

// The comment routes take only the hub administrator's credential, answer
// no body, and the change is what every reader then sees: the line in the
// body, `changed`, and no search hit for a removed word.
func TestAdminCommentRoutes(t *testing.T) {
	f := newTaskFixture(t)
	h := f.h
	decode := func(t *testing.T, body string) map[string]any {
		t.Helper()
		var m map[string]any
		if err := json.Unmarshal([]byte(body), &m); err != nil {
			t.Fatalf("%v: %s", err, body)
		}
		return m
	}
	w := taskReq(t, h, "POST", "/v1/projects/alpha/tasks", f.alice, "t1", taskBody)
	if w.Code != 201 {
		t.Fatalf("create: %d %s", w.Code, w.Body)
	}
	task := decode(t, w.Body.String())["id"].(string)
	w = taskReq(t, h, "POST", "/v1/tasks/"+task+"/comments", f.alice, "c1", `{"body":"the vorpalinth figure of another project"}`)
	if w.Code != 201 {
		t.Fatalf("comment: %d %s", w.Code, w.Body)
	}
	created := decode(t, w.Body.String())
	id := created["id"].(string)
	find, change := "/v1/admin/comments/"+id, "/v1/admin/comments/"+id+"/change"
	redact := `{"form":"redacted","reason":"another project's data"}`

	// Refused to everyone but the hub administrator, with today's refusals.
	for _, c := range []struct {
		name, token string
		code        int
		says        string
	}{
		{"a member with a write grant", f.alice, 403, "ordinary token is not authorized"},
		{"a reader", f.bob, 403, "ordinary token is not authorized"},
		{"a user without a grant", f.stranger, 403, "ordinary token is not authorized"},
		{"a writer token", f.writer, 403, "needs an admin token"},
		{"no credential", "", 401, ""},
	} {
		for _, r := range []struct{ method, path, body string }{{"GET", find, ""}, {"POST", change, redact}} {
			w := taskReq(t, h, r.method, r.path, c.token, "", r.body)
			if w.Code != c.code || !strings.Contains(w.Body.String(), c.says) {
				t.Fatalf("%s %s by %s: %d %s", r.method, r.path, c.name, w.Code, w.Body)
			}
		}
	}

	// The lookup: where the comment is, never its body.
	w = taskReq(t, h, "GET", find, f.admin, "", "")
	got := decode(t, w.Body.String())
	if w.Code != 200 || got["project"] != "alpha" || got["task_id"] != task || got["sequence"] != created["sequence"] ||
		got["body_bytes"] != float64(len(created["body"].(string))) || got["body"] != nil || got["changed"] != nil {
		t.Fatalf("lookup: %d %v", w.Code, got)
	}
	if strings.Contains(w.Body.String(), "vorpalinth") {
		t.Fatalf("the lookup carries the body: %s", w.Body)
	}
	if w := taskReq(t, h, "GET", "/v1/admin/comments/01a00000-0000-7000-8000-000000000000", f.admin, "", ""); w.Code != 404 {
		t.Fatalf("unknown id: %d", w.Code)
	}

	// The redaction, then the same again.
	w = taskReq(t, h, "POST", change, f.admin, "", redact)
	got = decode(t, w.Body.String())
	if w.Code != 200 || got["written"] != true || got["body"] != nil || got["changed"].(map[string]any)["by"] != "host-admin" {
		t.Fatalf("redact: %d %v", w.Code, got)
	}
	if w := taskReq(t, h, "POST", change, f.env, "", redact); w.Code != 200 || decode(t, w.Body.String())["written"] != false {
		t.Fatalf("again: %d %s", w.Code, w.Body)
	}
	if w := taskReq(t, h, "POST", change, f.admin, "", `{"form":"edited","text":" "}`); w.Code != 400 {
		t.Fatalf("an empty edit: %d %s", w.Code, w.Body)
	}

	// What a reader sees.
	w = taskReq(t, h, "GET", "/v1/tasks/"+task+"/comments/"+id, f.bob, "", "")
	read := decode(t, w.Body.String())
	body, _ := read["body"].(string)
	if w.Code != 200 || !strings.HasPrefix(body, "[redacted by a hub administrator (host-admin) on ") || read["changed"] == nil ||
		read["sequence"] != created["sequence"] || read["created_at"] != created["created_at"] {
		t.Fatalf("read: %d %v", w.Code, read)
	}
	if w := taskReq(t, h, "GET", "/v1/tasks/"+task+"/comments", f.bob, "", ""); strings.Contains(w.Body.String(), "vorpalinth") {
		t.Fatalf("the list carries the removed text: %s", w.Body)
	}
	if w := taskReq(t, h, "GET", "/v1/projects/alpha/tasks?q=vorpalinth", f.bob, "", ""); w.Code != 200 || strings.Contains(w.Body.String(), task) {
		t.Fatalf("the search still finds the removed word: %d %s", w.Code, w.Body)
	}
}

// The local socket's caller is the hub administrator (the access design's
// permissions table): through the socket's own handler chain it changes a
// comment with no token, and the line names the hub host.
func TestAdminCommentChangeOverTheSocket(t *testing.T) {
	f := newTaskFixture(t)
	w := taskReq(t, f.h, "POST", "/v1/projects/alpha/tasks", f.alice, "t1", taskBody)
	if w.Code != 201 {
		t.Fatalf("create: %d %s", w.Code, w.Body)
	}
	var task, comment struct {
		ID string `json:"id"`
	}
	json.Unmarshal(w.Body.Bytes(), &task)
	w = taskReq(t, f.h, "POST", "/v1/tasks/"+task.ID+"/comments", f.alice, "c1", `{"body":"a private note"}`)
	if w.Code != 201 {
		t.Fatalf("comment: %d %s", w.Code, w.Body)
	}
	json.Unmarshal(w.Body.Bytes(), &comment)
	socket := f.s.localTeamGate(f.s.Handler())
	w = taskReq(t, socket, "POST", "/v1/admin/comments/"+comment.ID+"/change", "", "", `{"form":"redacted"}`)
	if w.Code != 200 {
		t.Fatalf("over the socket: %d %s", w.Code, w.Body)
	}
	w = taskReq(t, f.h, "GET", "/v1/tasks/"+task.ID+"/comments/"+comment.ID, f.alice, "", "")
	if !strings.Contains(w.Body.String(), "redacted by a hub administrator (the hub host) on ") {
		t.Fatalf("the line: %s", w.Body)
	}
}
