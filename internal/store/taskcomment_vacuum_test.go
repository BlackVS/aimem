package store

import (
	"strings"
	"testing"
)

// The rewrite renumbers the implicit rowids of the journal's and the
// memories' tables, whose search indexes are keyed on them (architecture
// review C5): after a comment change, both searches still find the right
// rows.
func TestCommentChangeKeepsTheOtherSearchesTrue(t *testing.T) {
	_, db := taskDB(t)
	var ids []string
	for _, text := range []string{"first fact gimbleworth", "second fact snickerlode", "third fact brandlewisp"} {
		id, _, err := db.Remember(text, "test", RememberOpts{})
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, id)
	}
	// A gap before the others, as any store that has lived for a while has.
	if _, err := db.sql.Exec(`DELETE FROM memories WHERE id = ?`, ids[0]); err != nil {
		t.Fatal(err)
	}
	task := mustCreate(t, db, "neutral task", "t1")
	c, err := db.AddTaskComment(task.ID, "a private note", aliceActor, "c1")
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := db.ChangeTaskComment(t.Context(), c.ID, CommentRedacted, "", "host-admin", ""); err != nil {
		t.Fatal(err)
	}
	for word, want := range map[string]string{"snickerlode": "second fact", "brandlewisp": "third fact"} {
		got, err := db.Recall(word, RecallOpts{})
		if err != nil {
			t.Fatal(err)
		}
		if len(got) != 1 || !strings.HasPrefix(got[0].Text, want) {
			t.Fatalf("recall %q after the rewrite: %+v", word, got)
		}
	}
}

// The rebuild ran: a memory and a journal event taken out of their search
// indexes before a comment change are found again after it, which only a
// rebuild of both indexes does.
func TestCommentChangeRebuildsTheOtherIndexes(t *testing.T) {
	_, db := taskDB(t)
	if _, _, err := db.Remember("a fact about quorbleflax", "test", RememberOpts{}); err != nil {
		t.Fatal(err)
	}
	ev := testEvent("c:s:1", "1")
	ev.UserRequest = "a request about wimbletrove"
	if _, _, err := db.Append(ev); err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{
		`INSERT INTO memories_fts(memories_fts, rowid, text) SELECT 'delete', rowid, text FROM memories`,
		`INSERT INTO events_fts(events_fts, rowid, user_request, assistant_response) SELECT 'delete', rowid, user_request, assistant_response FROM events`,
	} {
		if _, err := db.sql.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	found := func() (memories, events int) {
		t.Helper()
		m, err := db.Recall("quorbleflax", RecallOpts{})
		if err != nil {
			t.Fatal(err)
		}
		e, err := db.Search("wimbletrove", 20)
		if err != nil {
			t.Fatal(err)
		}
		return len(m), len(e)
	}
	if m, e := found(); m != 0 || e != 0 {
		t.Fatalf("before: the indexes still hold the rows (%d, %d): the check would prove nothing", m, e)
	}
	task := mustCreate(t, db, "neutral task", "t1")
	c, err := db.AddTaskComment(task.ID, "a private note", aliceActor, "c1")
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := db.ChangeTaskComment(t.Context(), c.ID, CommentRedacted, "", "host-admin", ""); err != nil {
		t.Fatal(err)
	}
	if m, e := found(); m != 1 || e != 1 {
		t.Fatalf("after the change: memories %d, events %d; both indexes must have been rebuilt", m, e)
	}
}
