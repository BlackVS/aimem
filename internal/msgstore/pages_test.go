package msgstore

import (
	"strings"
	"testing"
)

// A page of replies: the asked message comes as a row and sets no status;
// the replies after the position come oldest first, each one read whole
// sets read, and the cursor moves to the last text returned whole, never
// past a row given on the same page.
func TestPageOfReplies(t *testing.T) {
	s := world(t, "arch", "worker")
	send(t, s, "worker", SendRequest{To: []string{"arch"}, Subject: "asked", Text: "a"}) // #1, to arch
	tall := "x" + strings.Repeat("y"+string(rune(10)), TextLimit/2-1) + "z"
	for i, text := range []string{"one", "two", tall, tall, tall, "six"} { // #2 to #7, replies to #1
		send(t, s, "worker", SendRequest{Conversation: "local:c1", ReplyTo: 1, To: []string{"arch"}, Subject: "r" + string(rune('1'+i)), Text: text})
	}
	stored := func(seq int) string {
		t.Helper()
		var st string
		if err := s.db.QueryRow(`SELECT status FROM recipients WHERE conv = 1 AND seq = ? AND name = 'arch'`, seq).Scan(&st); err != nil {
			t.Fatal(err)
		}
		return st
	}
	cursor := func() int64 {
		t.Helper()
		var c int64
		if err := s.db.QueryRow(`SELECT COALESCE((SELECT seq FROM cursors WHERE conv = 1 AND name = 'arch'), 0)`).Scan(&c); err != nil {
			t.Fatal(err)
		}
		return c
	}

	th, err := s.Find("arch", "s-arch", FindRequest{Message: "local:c1#2", Thread: true, After: "local:c1#1"})
	if err == nil {
		t.Fatalf("an after that is the parent of the asked message, not a reply to it, was taken: %+v", th)
	}

	th, err = s.Find("arch", "s-arch", FindRequest{Message: "local:c1#1", Thread: true, After: "local:c1#2"})
	if err != nil {
		t.Fatal(err)
	}
	var seqs []int64
	for _, m := range th.Messages {
		seqs = append(seqs, m.Seq)
	}
	// #1 as a row; #3 and two tall texts (#4, #5, about 12,000 characters each) whole; the third
	// tall (#6) does not fit, so it and #7 are rows
	if th.After != 2 || th.Asked != 1 || len(seqs) != 6 || seqs[0] != 1 || seqs[1] != 3 || seqs[5] != 7 || th.RepliesNotListed != 0 || th.UpNotListed != 0 {
		t.Fatalf("page = after %d, asked %d, seqs %v, %d below, %d up", th.After, th.Asked, seqs, th.RepliesNotListed, th.UpNotListed)
	}
	if r := th.Messages[0]; !r.TextWithheld || r.Text != "" || r.Recipients != nil {
		t.Fatalf("the asked message on a page = %+v", r)
	}
	if stored(1) != "accepted" || stored(2) != "accepted" {
		t.Fatalf("the asked row set %s, the reply before the page %s; want accepted for both", stored(1), stored(2))
	}
	var whole, rows []int64
	for _, m := range th.Messages[1:] {
		if m.TextWithheld {
			rows = append(rows, m.Seq)
			if st := stored(int(m.Seq)); st != "accepted" {
				t.Fatalf("the row #%d set %s", m.Seq, st)
			}
			continue
		}
		whole = append(whole, m.Seq)
		if st := stored(int(m.Seq)); st != "read" {
			t.Fatalf("#%d came whole and is %s", m.Seq, st)
		}
	}
	if len(rows) == 0 || cursor() != whole[len(whole)-1] || cursor() >= rows[0] {
		t.Fatalf("whole %v, rows %v, cursor %d: the cursor stops at the last text returned whole, before the first row", whole, rows, cursor())
	}

	// the page after #6 gives #7 whole: the cursor moves to 7, past #6, a row
	// of the page before that was never given whole. The cursor is the
	// highest seq given whole, not a record that all below it was read: #6
	// keeps accepted (task comment 784).
	th, err = s.Find("arch", "s-arch", FindRequest{Message: "local:c1#1", Thread: true, After: "local:c1#6"})
	if err != nil || len(th.Messages) != 2 || th.Messages[1].Seq != 7 || th.Messages[1].TextWithheld {
		t.Fatalf("the page after #6 = %+v, %v", th, err)
	}
	if cursor() != 7 || stored(6) != "accepted" || stored(7) != "read" {
		t.Fatalf("cursor %d, #6 %s, #7 %s; want 7, accepted, read", cursor(), stored(6), stored(7))
	}

	// the page after the last reply is empty and says so: nothing below
	th, err = s.Find("arch", "s-arch", FindRequest{Message: "local:c1#1", Thread: true, After: "local:c1#7"})
	if err != nil || len(th.Messages) != 1 || th.Messages[0].Seq != 1 || th.RepliesNotListed != 0 {
		t.Fatalf("the page after the last reply = %+v, %v", th, err)
	}
	if stored(1) != "accepted" {
		t.Fatalf("an empty page set the asked message %s", stored(1))
	}
}
