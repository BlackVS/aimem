package store

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"

	"aimem/internal/uuidv7"
)

const (
	head40 = "0123456789abcdef0123456789abcdef01234567"
	head64 = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
)

var (
	reviewTeam     = ReviewTeam{ServiceID: "aicrew-example", TeamID: "team-a"}
	reviewTeamMode = ReviewContext{Mode: ReviewModeTeam, Role: "worker"}
)

func goodRecord() ReviewRecord {
	return ReviewRecord{
		PullRequest: "https://forge.example/owner/repo/pull/7",
		Subject:     ReviewSubject{Kind: "head", Value: head40},
		Verdict:     "READY_FOR_HUMAN_MERGE",
		Level:       "high",
		Body:        "No blocker.",
	}
}

// V6: every malformed record is refused as invalid and writes nothing.
func TestTaskReviewValidation(t *testing.T) {
	_, db := taskDB(t)
	task := mustCreate(t, db, "reviewed", "t1")
	cases := map[string]func(*ReviewRecord){
		"an abbreviated head":       func(r *ReviewRecord) { r.Subject.Value = head40[:12] },
		"an uppercase head":         func(r *ReviewRecord) { r.Subject.Value = strings.ToUpper(head40) },
		"a 41-digit head":           func(r *ReviewRecord) { r.Subject.Value = head40 + "a" },
		"a head without a PR":       func(r *ReviewRecord) { r.PullRequest = "" },
		"an unknown kind":           func(r *ReviewRecord) { r.Subject.Kind = "artifact" },
		"a verdict outside the set": func(r *ReviewRecord) { r.Verdict = "LGTM" },
		"a level outside the set":   func(r *ReviewRecord) { r.Level = "extreme" },
		"no level":                  func(r *ReviewRecord) { r.Level = "" },
		"a PR that is no URL":       func(r *ReviewRecord) { r.PullRequest = "owner/repo#7" },
		"a PR with credentials":     func(r *ReviewRecord) { r.PullRequest = "https://u:p@forge.example/o/r/pull/7" },
		"a two-line PR":             func(r *ReviewRecord) { r.PullRequest += "\nhttps://forge.example/o/r/pull/8" },
		"an owner risk without its prefix": func(r *ReviewRecord) {
			r.OwnerRisk = &ReviewOwnerRisk{Line: "the risk"}
		},
		"an empty body":       func(r *ReviewRecord) { r.Body = " " },
		"a body over 64 KiB":  func(r *ReviewRecord) { r.Body = strings.Repeat("x", MaxTaskReviewBodyBytes+1) },
		"a two-line attempt":  func(r *ReviewRecord) { r.AttemptID = "a\nb" },
		"an oversize attempt": func(r *ReviewRecord) { r.AttemptID = strings.Repeat("a", 129) },
	}
	for name, mutate := range cases {
		r := goodRecord()
		mutate(&r)
		if _, err := db.AddTaskReview(task.ID, r, reviewTeam, reviewTeamMode, aliceActor, "k-"+name); !errors.Is(err, ErrTaskInvalid) {
			t.Errorf("%s: %v", name, err)
		}
	}
	for name, c := range map[string]struct {
		team ReviewTeam
		ctx  ReviewContext
	}{
		"no team":                    {ReviewTeam{}, reviewTeamMode},
		"team mode without a role":   {reviewTeam, ReviewContext{Mode: ReviewModeTeam}},
		"personal mode with a role":  {reviewTeam, ReviewContext{Mode: ReviewModePersonal, Role: "worker"}},
		"an unknown mode":            {reviewTeam, ReviewContext{Mode: "other"}},
		"a team id over the bound":   {ReviewTeam{ServiceID: "s", TeamID: strings.Repeat("t", 129)}, reviewTeamMode},
		"a two-line service id":      {ReviewTeam{ServiceID: "s\nx", TeamID: "t"}, reviewTeamMode},
		"no service id":              {ReviewTeam{TeamID: "t"}, reviewTeamMode},
		"a personal mode, no team":   {ReviewTeam{}, ReviewContext{Mode: ReviewModePersonal}},
		"a team mode, blank team id": {ReviewTeam{ServiceID: "s", TeamID: " "}, reviewTeamMode},
	} {
		if _, err := db.AddTaskReview(task.ID, goodRecord(), c.team, c.ctx, aliceActor, "k-"+name); !errors.Is(err, ErrTaskInvalid) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if n := countRows(t, db, "task_reviews", "1=1"); n != 0 {
		t.Fatalf("%d records written", n)
	}
	// The accepted forms: a 64-digit head, an owner risk, an attempt id.
	r := goodRecord()
	r.Subject.Value, r.AttemptID, r.OwnerRisk = head64, "attempt-1", &ReviewOwnerRisk{Line: "OWNER-RISK: the cache stays stale"}
	if _, err := db.AddTaskReview(task.ID, r, reviewTeam, ReviewContext{Mode: ReviewModePersonal}, aliceActor, "ok"); err != nil {
		t.Fatal(err)
	}
}

// Records of a task have a total order (848 point 2): per-task sequence
// from 1, independent across tasks; a retry with the same key answers the
// same record; a second token of the same user is its own writer (V9).
func TestTaskReviewOrderAndRetry(t *testing.T) {
	_, db := taskDB(t)
	a := mustCreate(t, db, "a", "ta")
	b := mustCreate(t, db, "b", "tb")
	first, err := db.AddTaskReview(a.ID, goodRecord(), reviewTeam, reviewTeamMode, aliceActor, "k1")
	if err != nil || first.TaskSequence != 1 {
		t.Fatalf("first: %+v %v", first, err)
	}
	again, err := db.AddTaskReview(a.ID, goodRecord(), reviewTeam, reviewTeamMode, aliceActor, "k1")
	if err != nil || again.ID != first.ID {
		t.Fatalf("retry: %+v %v", again, err)
	}
	other := goodRecord()
	other.Verdict = "RETURN_TO_IMPLEMENTATION"
	if _, err := db.AddTaskReview(a.ID, other, reviewTeam, reviewTeamMode, aliceActor, "k1"); !errors.Is(err, ErrTaskRetryConflict) {
		t.Fatalf("a different record under the same key: %v", err)
	}
	if v, err := db.AddTaskReview(b.ID, goodRecord(), reviewTeam, reviewTeamMode, aliceActor, "k2"); err != nil || v.TaskSequence != 1 {
		t.Fatalf("another task: %+v %v", v, err)
	}
	secondToken := aliceActor
	secondToken.TokenID = uuidv7.New()
	second, err := db.AddTaskReview(a.ID, goodRecord(), reviewTeam, reviewTeamMode, secondToken, "k1")
	if err != nil || second.TaskSequence != 2 || second.Writer.TokenID != secondToken.TokenID || second.Writer.UserID != aliceActor.UserID {
		t.Fatalf("second token: %+v %v", second, err)
	}
	list, err := db.TaskReviews(a.ID)
	if err != nil || len(list) != 2 || list[0].ID != first.ID || list[1].ID != second.ID {
		t.Fatalf("list: %+v %v", list, err)
	}
	feed, last, err := db.ReviewsAfter(0, 10)
	if err != nil || len(feed) != 3 || last != feed[2].Sequence || feed[0].Sequence >= feed[1].Sequence {
		t.Fatalf("feed: %+v %v", feed, err)
	}
	if rest, _, err := db.ReviewsAfter(feed[1].Sequence, 10); err != nil || len(rest) != 1 || rest[0].ID != second.ID {
		t.Fatalf("feed after: %+v %v", rest, err)
	}
	if _, err := db.GetTaskReview(b.ID, first.ID); !errors.Is(err, ErrTaskNotFound) {
		t.Fatalf("wrong parent: %v", err)
	}
	if _, err := db.TaskReviews(uuidv7.New()); !errors.Is(err, ErrTaskNotFound) {
		t.Fatalf("unknown task: %v", err)
	}
}

// V14: an archived task takes no record. V15: a reserved one does.
func TestTaskReviewArchivedAndBound(t *testing.T) {
	_, db := taskDB(t)
	task := mustCreate(t, db, "bounded", "t1")
	for i := range MaxTaskReviews {
		if _, err := db.AddTaskReview(task.ID, goodRecord(), reviewTeam, reviewTeamMode, aliceActor, "k"+strings.Repeat("x", i%7)+string(rune('a'+i%26))+uuidv7.New()); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.AddTaskReview(task.ID, goodRecord(), reviewTeam, reviewTeamMode, aliceActor, "one-more"); !errors.Is(err, ErrTaskReviewLimit) {
		t.Fatalf("past the bound: %v", err)
	}
	done := content("bounded")
	done.State, done.Archived = "DONE", true
	if _, err := db.UpdateTask(task.ID, done, 1, adminActor, "k-archive"); err != nil {
		t.Fatal(err)
	}
	other := mustCreate(t, db, "other", "t2")
	if _, err := db.UpdateTask(other.ID, func() TaskContent { c := content("other"); c.State, c.Archived = "CANCELLED", true; return c }(), 1, adminActor, "k-archive2"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.AddTaskReview(other.ID, goodRecord(), reviewTeam, reviewTeamMode, aliceActor, "late"); !errors.Is(err, ErrTaskArchived) {
		t.Fatalf("archived: %v", err)
	}
}

// V8 and D4: the administrator's change rewrites the body only; the typed
// fields, the writer, the team and the context stay, the record keeps its
// place in the feed, a retry of the original write conflicts, and the
// removed text is in no file of the store.
func TestChangeTaskReview(t *testing.T) {
	r, db := taskDB(t)
	task := mustCreate(t, db, "changed", "t1")
	rec := goodRecord()
	rec.Body = "the zanzibarite secret"
	v, err := db.AddTaskReview(task.ID, rec, reviewTeam, reviewTeamMode, aliceActor, "k1")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.sql.Exec(`PRAGMA wal_checkpoint(TRUNCATE)`); err != nil {
		t.Fatal(err)
	}
	if b, err := os.ReadFile(db.path); err != nil || !bytes.Contains(b, []byte("zanzibarite")) {
		t.Fatalf("the marker is in no file before the change: the check would prove nothing (%v)", err)
	}
	got, wrote, err := db.ChangeTaskReview(t.Context(), v.ID, CommentRedacted, "", "host-admin", "not ours")
	if err != nil || !wrote {
		t.Fatalf("redact: %v %v", wrote, err)
	}
	want := "[redacted by a hub administrator (host-admin) on " + got.Changed.At + "; reason: not ours]"
	read, err := db.GetTaskReview(task.ID, v.ID)
	if err != nil || read.Record.Body != want || read.Changed == nil || read.Changed.Form != CommentRedacted {
		t.Fatalf("read: %+v %v", read, err)
	}
	rest := read.Record
	rest.Body = rec.Body
	if rest.PullRequest != rec.PullRequest || rest.Subject != rec.Subject || rest.Verdict != rec.Verdict || rest.Level != rec.Level || rest.AttemptID != rec.AttemptID || rest.OwnerRisk != rec.OwnerRisk {
		t.Fatalf("typed fields changed: %+v", read.Record)
	}
	if read.Writer != v.Writer || read.Team != v.Team || read.Context != v.Context || read.Sequence != v.Sequence || read.TaskSequence != v.TaskSequence || read.At != v.At {
		t.Fatalf("stamp changed: %+v vs %+v", read, v)
	}
	if _, wrote, err := db.ChangeTaskReview(t.Context(), v.ID, CommentRedacted, "", "host-admin", "not ours"); err != nil || wrote {
		t.Fatalf("same change again: %v %v", wrote, err)
	}
	if _, err := db.AddTaskReview(task.ID, rec, reviewTeam, reviewTeamMode, aliceActor, "k1"); !errors.Is(err, ErrTaskRetryConflict) {
		t.Fatalf("retry of the original write: %v", err)
	}
	if feed, _, err := db.ReviewsAfter(0, 10); err != nil || len(feed) != 1 || feed[0].Sequence != v.Sequence {
		t.Fatalf("feed: %+v %v", feed, err)
	}
	edited, _, err := db.ChangeTaskReview(t.Context(), v.ID, CommentEdited, "a cleaned note", "host-admin", "")
	if err != nil || !strings.HasSuffix(edited.Record.Body, "\n\na cleaned note") || edited.Changed.Form != CommentEdited {
		t.Fatalf("edit: %+v %v", edited, err)
	}
	if _, _, err := db.ChangeTaskReview(t.Context(), v.ID, CommentEdited, strings.Repeat("y", MaxTaskReviewBodyBytes), "host-admin", ""); !errors.Is(err, ErrTaskInvalid) {
		t.Fatalf("an edit over the bound: %v", err)
	}
	if _, _, err := db.ChangeTaskReview(t.Context(), uuidv7.New(), CommentRedacted, "", "host-admin", ""); !errors.Is(err, ErrTaskNotFound) {
		t.Fatalf("unknown record: %v", err)
	}
	p, _, found, err := r.LocateReview(v.ID)
	if err != nil || p != "proj-a" || found.ID != v.ID {
		t.Fatalf("locate: %q %+v %v", p, found, err)
	}
	for _, p := range []string{db.path, db.path + "-wal", db.path + "-shm"} {
		b, err := os.ReadFile(p)
		if err != nil && (p == db.path || !os.IsNotExist(err)) {
			t.Fatalf("read %s: %v", p, err)
		}
		if bytes.Contains(b, []byte("zanzibarite")) {
			t.Fatalf("%s still holds the removed text", p)
		}
	}
}

// v28 is one-way and keeps every earlier row: a store of schema 27 gains
// the table, and an older binary (a schema below the store's) refuses it.
func TestSchema28AddsTaskReviews(t *testing.T) {
	r, db := taskDB(t)
	task := mustCreate(t, db, "kept", "t1")
	if _, err := db.AddTaskComment(task.ID, "kept comment", aliceActor, "c1"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.sql.Exec(`DROP TABLE task_reviews; UPDATE meta SET value='27' WHERE key='schema_version'`); err != nil {
		t.Fatal(err)
	}
	root := r.Root()
	r.Close()
	r2, err := NewRegistry(root)
	if err != nil {
		t.Fatal(err)
	}
	defer r2.Close()
	db2, err := r2.OpenExisting("proj-a")
	if err != nil {
		t.Fatal(err)
	}
	if v, _ := db2.GetMeta("schema_version"); v != fmt.Sprint(currentSchema) {
		t.Fatalf("schema %s", v)
	}
	if _, err := db2.GetTask(task.ID); err != nil {
		t.Fatal(err)
	}
	if n := countRows(t, db2, "task_comments", "task_id=?", task.ID); n != 1 {
		t.Fatalf("comments %d", n)
	}
	if _, err := db2.AddTaskReview(task.ID, goodRecord(), reviewTeam, reviewTeamMode, aliceActor, "k"); err != nil {
		t.Fatal(err)
	}
}
