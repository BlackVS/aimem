package main

import (
	"bytes"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"aimem/internal/store"
)

func (g *identityCLIRig) admin(t *testing.T, stdin string, terminal bool, args ...string) (string, error) {
	t.Helper()
	full := append(append([]string{"comments"}, args...), "--hub", g.ts.URL, "--admin-token-file", g.tokenFile, "--hub-ca-file", g.caFile)
	var out bytes.Buffer
	err := runAdmin(full, strings.NewReader(stdin), &out, terminal)
	return out.String(), err
}

// The command shows the list first, never a body; it changes nothing
// without a confirmation; a batch with an unknown id changes the others on
// confirmation and reports the unknown one; the same batch again changes
// nothing; edit keeps the file's text after the line.
func TestAdminCommentsCLI(t *testing.T) {
	g := newIdentityCLIRig(t, nil)
	db, err := g.reg.Open("alpha")
	if err != nil {
		t.Fatal(err)
	}
	if err := db.SetMeta(store.TasksMetaKey, "on"); err != nil {
		t.Fatal(err)
	}
	actor := store.TaskActor{Kind: "admin", Name: "author"}
	task, err := db.CreateTask(store.TaskContent{Title: "neutral", State: "READY"}, actor, "t1")
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for i, body := range []string{"one jabberwick note", "two jabberwick note", "keep this and jabberwick"} {
		c, err := db.AddTaskComment(task.ID, body, actor, "c"+string(rune('1'+i)))
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, c.ID)
	}
	unknown := "01a00000-0000-7000-8000-000000000000"
	body := func(id string) string {
		t.Helper()
		c, err := db.GetTaskComment(task.ID, id)
		if err != nil {
			t.Fatal(err)
		}
		return c.Body
	}

	out, err := g.admin(t, "", false, "find", ids[0], unknown)
	if err == nil || !strings.Contains(out, ids[0]+"  project alpha  task "+task.ID) || !strings.Contains(out, unknown+"  not found") || strings.Contains(out, "jabberwick") {
		t.Fatalf("find: %v\n%s", err, out)
	}

	// No terminal and no --yes: a dry run.
	out, err = g.admin(t, "", false, "redact", "--reason", "another project's data", ids[0], ids[1], unknown)
	if err != nil || !strings.Contains(out, "Nothing changed") || body(ids[0]) != "one jabberwick note" {
		t.Fatalf("dry run: %v\n%s", err, out)
	}
	// At a terminal, any answer but yes changes nothing.
	if out, err := g.admin(t, "no\n", true, "redact", ids[0]); err != nil || !strings.Contains(out, "Nothing changed.") || body(ids[0]) != "one jabberwick note" {
		t.Fatalf("declined: %v\n%s", err, out)
	}
	// Confirmed: the two are redacted, the unknown one is reported.
	out, err = g.admin(t, "yes\n", true, "redact", "--reason", "another project's data", ids[0], ids[1], unknown)
	if err == nil || !strings.Contains(err.Error(), "1 of 3 comments not found") || !strings.Contains(out, ids[0]+"  redacted") || !strings.Contains(out, ids[1]+"  redacted") {
		t.Fatalf("redact: %v\n%s", err, out)
	}
	for _, id := range ids[:2] {
		if b := body(id); !strings.HasPrefix(b, "[redacted by a hub administrator (") || !strings.HasSuffix(b, "; reason: another project's data]") {
			t.Fatalf("%s: %q", id, b)
		}
	}
	// Again: nothing changes.
	out, err = g.admin(t, "", false, "redact", "--yes", "--reason", "another project's data", ids[0], ids[1])
	if err != nil || !strings.Contains(out, ids[0]+"  already so, unchanged") || !strings.Contains(out, "(redacted)") {
		t.Fatalf("again: %v\n%s", err, out)
	}

	// edit, with the text from a file.
	text := filepath.Join(t.TempDir(), "text.md")
	if err := os.WriteFile(text, []byte("keep this\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if out, err := g.admin(t, "", false, "edit", "--text-file", text, "--yes", ids[2]); err != nil || !strings.Contains(out, ids[2]+"  edited") {
		t.Fatalf("edit: %v\n%s", err, out)
	}
	if b := body(ids[2]); !strings.HasPrefix(b, "[edited by a hub administrator (") || !strings.HasSuffix(b, "]\n\nkeep this") {
		t.Fatalf("edited: %q", b)
	}
	if _, err := g.admin(t, "", false, "edit", "--text-file", text, ids[0], ids[1]); err == nil {
		t.Fatal("edit of two comments")
	}
}

// A batch that loses the hub in the middle names what was changed, what
// was already so and what is not confirmed; the same command again
// finishes it. The batch starts with a comment that is already redacted,
// which must not be reported as changed.
func TestAdminCommentsCLIInterrupted(t *testing.T) {
	var changes atomic.Int64
	g := newIdentityCLIRig(t, func(h http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if strings.HasSuffix(r.URL.Path, "/change") && changes.Add(1) == 2 {
				conn, _, err := w.(http.Hijacker).Hijack()
				if err == nil {
					conn.Close()
				}
				return
			}
			h.ServeHTTP(w, r)
		})
	})
	db, err := g.reg.Open("alpha")
	if err != nil {
		t.Fatal(err)
	}
	if err := db.SetMeta(store.TasksMetaKey, "on"); err != nil {
		t.Fatal(err)
	}
	actor := store.TaskActor{Kind: "admin", Name: "author"}
	task, err := db.CreateTask(store.TaskContent{Title: "neutral", State: "READY"}, actor, "t1")
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for i := range 3 {
		c, err := db.AddTaskComment(task.ID, "private note", actor, "c"+string(rune('1'+i)))
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, c.ID)
	}
	if _, _, err := db.ChangeTaskComment(t.Context(), ids[0], store.CommentRedacted, "", "admin", ""); err != nil {
		t.Fatal(err)
	}
	_, err = g.admin(t, "", false, append([]string{"redact", "--yes"}, ids...)...)
	if err == nil || !strings.Contains(err.Error(), "\nchanged: none\n") || !strings.Contains(err.Error(), "\nalready so: "+ids[0]+"\n") ||
		!strings.Contains(err.Error(), "\nnot confirmed: "+ids[1]+" "+ids[2]+"\n") {
		t.Fatalf("interrupted: %v", err)
	}
	out, err := g.admin(t, "", false, append([]string{"redact", "--yes"}, ids...)...)
	if err != nil || !strings.Contains(out, ids[0]+"  already so, unchanged") || !strings.Contains(out, ids[1]+"  redacted") || !strings.Contains(out, ids[2]+"  redacted") {
		t.Fatalf("again: %v\n%s", err, out)
	}
}

// A lookup that fails in the preview stops the run before any change, and
// the error says so.
func TestAdminCommentsCLILookupFails(t *testing.T) {
	var lookups atomic.Int64
	g := newIdentityCLIRig(t, func(h http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/v1/admin/comments/") && lookups.Add(1) >= 2 {
				conn, _, err := w.(http.Hijacker).Hijack()
				if err == nil {
					conn.Close()
				}
				return
			}
			h.ServeHTTP(w, r)
		})
	})
	db, err := g.reg.Open("alpha")
	if err != nil {
		t.Fatal(err)
	}
	if err := db.SetMeta(store.TasksMetaKey, "on"); err != nil {
		t.Fatal(err)
	}
	actor := store.TaskActor{Kind: "admin", Name: "author"}
	task, err := db.CreateTask(store.TaskContent{Title: "neutral", State: "READY"}, actor, "t1")
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for i := range 2 {
		c, err := db.AddTaskComment(task.ID, "private note", actor, "c"+string(rune('1'+i)))
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, c.ID)
	}
	_, err = g.admin(t, "", false, append([]string{"redact", "--yes"}, ids...)...)
	if err == nil || !strings.HasSuffix(err.Error(), "no change was attempted in this run") {
		t.Fatalf("lookup failure: %v", err)
	}
	for _, id := range ids {
		if c, err := db.GetTaskComment(task.ID, id); err != nil || c.Changed != nil {
			t.Fatalf("%s changed: %+v %v", id, c, err)
		}
	}
}
