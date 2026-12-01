package store

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"os"
	"strings"
	"testing"
)

// search returns the ids of the tasks a search finds.
func search(t *testing.T, db *DB, terms string) []string {
	t.Helper()
	page, err := db.ListTasks(TaskFilter{Query: terms})
	if err != nil {
		t.Fatalf("search %q: %v", terms, err)
	}
	var ids []string
	for _, s := range page.Tasks {
		ids = append(ids, s.ID)
	}
	return ids
}

// A redaction replaces the body with the line, keeps the comment's id,
// sequence, author and time, and takes the removed words out of the search;
// another comment of the task with the same body stays found.
func TestRedactTaskComment(t *testing.T) {
	_, db := taskDB(t)
	task := mustCreate(t, db, "neutral task", "t1")
	c, err := db.AddTaskComment(task.ID, "the zanzibarite figure", aliceActor, "c1")
	if err != nil {
		t.Fatal(err)
	}
	twin, err := db.AddTaskComment(task.ID, "the zanzibarite figure", aliceActor, "c2")
	if err != nil {
		t.Fatal(err)
	}
	other, err := db.AddTaskComment(task.ID, "a quokkaline note", aliceActor, "c3")
	if err != nil {
		t.Fatal(err)
	}
	if got := search(t, db, "zanzibarite"); len(got) != 1 {
		t.Fatalf("before: %v", got)
	}

	got, wrote, err := db.ChangeTaskComment(t.Context(), c.ID, CommentRedacted, "", "host-admin", "another project's data")
	if err != nil || !wrote {
		t.Fatalf("redact: %v %v", wrote, err)
	}
	want := "[redacted by a hub administrator (host-admin) on " + got.Changed.At + "; reason: another project's data]"
	if got.Body != want || got.Changed.Form != CommentRedacted || got.Changed.By != "host-admin" {
		t.Fatalf("redacted: %+v", got)
	}
	read, err := db.GetTaskComment(task.ID, c.ID)
	if err != nil {
		t.Fatal(err)
	}
	if read.Body != want || read.ID != c.ID || read.Sequence != c.Sequence || read.CreatedAt != c.CreatedAt || read.Actor != c.Actor || read.Changed == nil {
		t.Fatalf("read back: %+v, created %+v", read, c)
	}
	page, err := db.TaskComments(task.ID, 0, 10)
	if err != nil || len(page.Comments) != 3 || page.Comments[0].Body != want || page.Comments[1].Body != twin.Body || page.Comments[1].Changed != nil {
		t.Fatalf("listed: %+v %v", page.Comments, err)
	}

	// The twin keeps the task found; once it is redacted too, the word is gone.
	if got := search(t, db, "zanzibarite"); len(got) != 1 {
		t.Fatalf("the twin's body is still searchable: %v", got)
	}
	if _, _, err := db.ChangeTaskComment(t.Context(), twin.ID, CommentRedacted, "", "host-admin", ""); err != nil {
		t.Fatal(err)
	}
	if got := search(t, db, "zanzibarite"); len(got) != 0 {
		t.Fatalf("a removed word is still found: %v", got)
	}
	if got := search(t, db, "quokkaline"); len(got) != 1 {
		t.Fatalf("another comment's word: %v", got)
	}
	if got := search(t, db, "redacted"); len(got) != 1 {
		t.Fatalf("the line is searchable: %v", got)
	}
	_ = other

	// A rebuild of the index agrees with the trigger.
	if err := db.RebuildFTS(); err != nil {
		t.Fatal(err)
	}
	if got := search(t, db, "zanzibarite"); len(got) != 0 {
		t.Fatalf("after a rebuild: %v", got)
	}
}

// The same redaction again writes nothing; a new reason rewrites the line;
// a redaction takes no text; an unknown id is not found.
func TestRedactTaskCommentIdempotent(t *testing.T) {
	_, db := taskDB(t)
	task := mustCreate(t, db, "neutral task", "t1")
	c, err := db.AddTaskComment(task.ID, "private text", aliceActor, "c1")
	if err != nil {
		t.Fatal(err)
	}
	first, wrote, err := db.ChangeTaskComment(t.Context(), c.ID, CommentRedacted, "", "host-admin", "")
	if err != nil || !wrote {
		t.Fatal(wrote, err)
	}
	again, wrote, err := db.ChangeTaskComment(t.Context(), c.ID, CommentRedacted, "", "host-admin", "")
	if err != nil || wrote || again.Body != first.Body || again.Changed.At != first.Changed.At {
		t.Fatalf("again: wrote %v, %+v, %v", wrote, again, err)
	}
	reasoned, wrote, err := db.ChangeTaskComment(t.Context(), c.ID, CommentRedacted, "", "host-admin", "a mistake")
	if err != nil || !wrote || !strings.HasSuffix(reasoned.Body, "; reason: a mistake]") {
		t.Fatalf("a corrected reason: wrote %v, %+v, %v", wrote, reasoned, err)
	}
	for _, bad := range []struct{ form, text, by, reason string }{
		{CommentRedacted, "some text", "host-admin", ""},
		{CommentEdited, "  ", "host-admin", ""},
		{"deleted", "", "host-admin", ""},
		{CommentRedacted, "", "", ""},
		{CommentRedacted, "", "host-admin", "two\nlines"},
		{CommentRedacted, "", "host-admin", "a ] bracket"},
	} {
		if _, _, err := db.ChangeTaskComment(t.Context(), c.ID, bad.form, bad.text, bad.by, bad.reason); !errors.Is(err, ErrTaskInvalid) {
			t.Fatalf("%+v: %v", bad, err)
		}
	}
	if _, _, err := db.ChangeTaskComment(t.Context(), "01a00000-0000-7000-8000-000000000000", CommentRedacted, "", "host-admin", ""); !errors.Is(err, ErrTaskNotFound) {
		t.Fatalf("unknown: %v", err)
	}
}

// An edit keeps the person's text after the line; the removed part is no
// longer found; the same edit again writes nothing.
func TestEditTaskComment(t *testing.T) {
	_, db := taskDB(t)
	task := mustCreate(t, db, "neutral task", "t1")
	c, err := db.AddTaskComment(task.ID, "keep this part; drop the wombatial secret", aliceActor, "c1")
	if err != nil {
		t.Fatal(err)
	}
	got, wrote, err := db.ChangeTaskComment(t.Context(), c.ID, CommentEdited, "keep this part", "host-admin", "")
	if err != nil || !wrote {
		t.Fatal(wrote, err)
	}
	line := "[edited by a hub administrator (host-admin) on " + got.Changed.At + "]"
	if got.Body != line+"\n\nkeep this part" || got.Actor != c.Actor {
		t.Fatalf("edited: %+v", got)
	}
	if got := search(t, db, "wombatial"); len(got) != 0 {
		t.Fatalf("the removed part is found: %v", got)
	}
	if got := search(t, db, "keep"); len(got) != 1 {
		t.Fatalf("the kept part: %v", got)
	}
	if _, wrote, err := db.ChangeTaskComment(t.Context(), c.ID, CommentEdited, "keep this part", "host-admin", ""); err != nil || wrote {
		t.Fatalf("again: %v %v", wrote, err)
	}
}

// The comment's retry receipt is rewritten: a retry with the original key
// and text conflicts and inserts nothing; a retry with the body as it now
// is replays the changed comment.
func TestRedactedCommentRetry(t *testing.T) {
	_, db := taskDB(t)
	task := mustCreate(t, db, "neutral task", "t1")
	c, err := db.AddTaskComment(task.ID, "the private text", aliceActor, "c1")
	if err != nil {
		t.Fatal(err)
	}
	red, _, err := db.ChangeTaskComment(t.Context(), c.ID, CommentRedacted, "", "host-admin", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.AddTaskComment(task.ID, "the private text", aliceActor, "c1"); !errors.Is(err, ErrTaskRetryConflict) {
		t.Fatalf("a retry with the original text: %v", err)
	}
	replay, err := db.AddTaskComment(task.ID, red.Body, aliceActor, "c1")
	if err != nil || replay.ID != c.ID || replay.Body != red.Body || replay.Changed == nil {
		t.Fatalf("a retry with the body as it is: %+v %v", replay, err)
	}
	if n := countRows(t, db, "task_comments", "task_id=?", task.ID); n != 1 {
		t.Fatalf("%d comments", n)
	}
	if n := countRows(t, db, "task_requests", "operation='comment' AND instr(result, 'private text') > 0"); n != 0 {
		t.Fatalf("a receipt still holds the text")
	}
}

// residueStore is a store with a history: two comments hold a marker string,
// thirty more fill pages, and the search index was rebuilt and checkpointed,
// so pages that held the marker were freed before the change, as on any
// store that has lived for a while. The marker is one search term, and the search is for its
// tail, which is what the index stores of it whatever prefix it shares with
// the term before it (the index stores terms prefix-compressed).
func residueStore(t *testing.T) (db *DB, ids []string, holds func() []string) {
	t.Helper()
	_, db = taskDB(t)
	const marker, tail = "zzqxv7741removedmarker", "qxv7741removedmarker"
	task := mustCreate(t, db, "neutral task", "t1")
	for i, body := range []string{"redact " + marker + " whole", "keep this; and " + marker + " out"} {
		c, err := db.AddTaskComment(task.ID, body, aliceActor, "c"+string(rune('1'+i)))
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, c.ID)
	}
	for i := range 30 {
		if _, err := db.AddTaskComment(task.ID, "an ordinary comment with ordinary words", aliceActor, "f"+string(rune('a'+i))); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.RebuildFTS(); err != nil {
		t.Fatal(err)
	}
	if _, err := db.sql.Exec(`PRAGMA wal_checkpoint(TRUNCATE)`); err != nil {
		t.Fatal(err)
	}
	// The database file must be read; only a WAL or shm file that does not
	// exist is skipped.
	holds = func() []string {
		t.Helper()
		var in []string
		for _, p := range []string{db.path, db.path + "-wal", db.path + "-shm"} {
			b, err := os.ReadFile(p)
			if err != nil && (p == db.path || !os.IsNotExist(err)) {
				t.Fatalf("read %s: %v", p, err)
			}
			if bytes.Contains(b, []byte(tail)) {
				in = append(in, p)
			}
		}
		return in
	}
	if len(holds()) == 0 {
		t.Fatal("the marker is in no file before the change: the check would prove nothing")
	}
	return db, ids, holds
}

// The removed text is in none of the store's files after the change: the
// database, the WAL and the shm file are searched for the marker, on a store
// whose index was rebuilt before the change.
func TestRedactedTextLeavesNoResidue(t *testing.T) {
	db, ids, holds := residueStore(t)
	if _, _, err := db.ChangeTaskComment(t.Context(), ids[0], CommentRedacted, "", "host-admin", ""); err != nil {
		t.Fatal(err)
	}
	if _, _, err := db.ChangeTaskComment(t.Context(), ids[1], CommentEdited, "keep this", "host-admin", ""); err != nil {
		t.Fatal(err)
	}
	if in := holds(); len(in) != 0 {
		t.Fatalf("the removed text is still in %v", in)
	}
}

// A change stopped between its write and the residue steps stands, says
// that the removed text may remain, and the same change again writes
// nothing and completes the removal.
func TestRedactionInterruptedBeforeTheRewrite(t *testing.T) {
	db, ids, holds := residueStore(t)
	// The other comment that holds the marker is changed first, so that
	// only the repeat below can clear what the stopped change left.
	if _, _, err := db.ChangeTaskComment(t.Context(), ids[1], CommentRedacted, "", "host-admin", ""); err != nil {
		t.Fatal(err)
	}
	orig := scrubResidue
	scrubResidue = func(context.Context, *sql.Conn) error { return errors.New("stopped") }
	c, wrote, err := db.ChangeTaskComment(t.Context(), ids[0], CommentRedacted, "", "host-admin", "")
	scrubResidue = orig
	if !errors.Is(err, ErrCommentResidue) || !wrote || c.Changed == nil || !strings.Contains(err.Error(), "may remain") {
		t.Fatalf("stopped: wrote %v, %v", wrote, err)
	}
	if got, _ := db.FindTaskComment(ids[0]); got.Changed == nil {
		t.Fatal("the write did not stand")
	}
	if len(holds()) == 0 {
		t.Fatal("the stopped change left no residue: the repeat would prove nothing")
	}
	_, wrote, err = db.ChangeTaskComment(t.Context(), ids[0], CommentRedacted, "", "host-admin", "")
	if err != nil || wrote {
		t.Fatalf("repeat: wrote %v, %v", wrote, err)
	}
	if in := holds(); len(in) != 0 {
		t.Fatalf("the removed text is still in %v", in)
	}
}

// A comment is found by its id alone.
func TestFindTaskComment(t *testing.T) {
	_, db := taskDB(t)
	task := mustCreate(t, db, "neutral task", "t1")
	c, err := db.AddTaskComment(task.ID, "a note", aliceActor, "c1")
	if err != nil {
		t.Fatal(err)
	}
	got, err := db.FindTaskComment(c.ID)
	if err != nil || got.TaskID != task.ID || got.Sequence != c.Sequence {
		t.Fatalf("%+v %v", got, err)
	}
	if _, err := db.FindTaskComment(task.ID); !errors.Is(err, ErrTaskNotFound) {
		t.Fatalf("a task id: %v", err)
	}
}
