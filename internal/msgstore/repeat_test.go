package msgstore

import (
	"database/sql"
	"fmt"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

// The rows of the table in task 01a2474c (comment 810, with the
// architect's changes in 811): a message that asks for a reply, put in
// whole in a turn and unanswered at its end, is brought back once there.

func ask(t *testing.T, s *Store, from, to, subject string) Message {
	t.Helper()
	return send(t, s, from, SendRequest{To: []string{to}, Subject: subject, Text: "the text of " + subject, ReplyRequired: true})
}

func dueRows(t *testing.T, s *Store, name string) int {
	t.Helper()
	var n int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM due_replies WHERE name = ?`, name).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func deliverReq(t *testing.T, s *Store, name string, req DeliverRequest) Delivery {
	t.Helper()
	d, err := s.Deliver(name, "s-"+name, req)
	if err != nil {
		t.Fatalf("deliver to %s %+v: %v", name, req, err)
	}
	return d
}

// repeated checks a delivery at the end of a turn that brings back exactly
// the given messages: refused, opened as every delivery is, each as its
// header and the one sentence, and no text of theirs.
func repeated(t *testing.T, d Delivery, ms ...Message) {
	t.Helper()
	if len(d.Repeated) != len(ms) {
		t.Fatalf("repeated %v, want %d:\n%s", d.Repeated, len(ms), d.Text)
	}
	if !d.Refuse || !strings.HasPrefix(d.Text, DeliveryOpening+"\n") {
		t.Fatalf("not a refused delivery: %+v", d)
	}
	for i, m := range ms {
		if d.Repeated[i] != m.Address {
			t.Fatalf("repeated %v, want %s at %d", d.Repeated, m.Address, i)
		}
		want := m.Address + " from " + Address(m.From) + " at " + m.At + "\nreply required\nsubject: " + m.Subject +
			"\naimem put this message in whole earlier in this turn, and it has no reply from you yet; its text is above."
		if !strings.Contains(d.Text, want) {
			t.Fatalf("missing the repeat of %s:\n%s", m.Address, d.Text)
		}
		if strings.Contains(d.Text, "the text of "+m.Subject) {
			t.Fatalf("the text of %s was put in again:\n%s", m.Address, d.Text)
		}
	}
}

func nothingAtEnd(t *testing.T, s *Store, name string) {
	t.Helper()
	if d := deliver(t, s, name, PointStop); d.Text != "" || d.Refuse || len(d.Repeated) != 0 {
		t.Fatalf("the end of the turn gave:\n%+v", d)
	}
}

// Row 1: put in whole at a start, a prompt or before a model request, a
// message gets the mark; put in at the end of a turn, it does not.
func TestRepeatRow1MarkOnlyBeforeTheEnd(t *testing.T) {
	for _, req := range []DeliverRequest{{Point: PointStart}, {Point: PointPrompt}, {Point: PointPrompt, Turn: TurnContext}, {Point: PointStop}} {
		s := world(t, "a", "b")
		m := ask(t, s, "a", "b", "q")
		d := deliverReq(t, s, "b", req)
		if len(d.Read) != 1 || statusOf(t, s, m, "b") != "read" {
			t.Fatalf("%+v: %+v", req, d)
		}
		want := 1
		if req.Point == PointStop {
			want = 0
		}
		if got := dueRows(t, s, "b"); got != want {
			t.Fatalf("%+v: %d marks", req, got)
		}
	}
	// A message that asks for no reply gets no mark.
	s := world(t, "a", "b")
	send(t, s, "a", SendRequest{To: []string{"b"}, Subject: "fyi", Text: "t", Important: true})
	deliver(t, s, "b", PointPrompt)
	if dueRows(t, s, "b") != 0 {
		t.Fatal("a message asking no reply got a mark")
	}
}

// Row 2: put in whole in this turn and unanswered, it comes back once at
// that turn's end; its status stays read, and the mark is gone.
func TestRepeatRow2BroughtBackOnce(t *testing.T) {
	for _, first := range []DeliverRequest{{Point: PointStart}, {Point: PointPrompt}} {
		s := world(t, "a", "b")
		m := ask(t, s, "a", "b", "q")
		deliverReq(t, s, "b", first)
		if first.Point == PointStart {
			deliver(t, s, "b", PointPrompt) // the start's delivery is read with the first prompt
		}
		deliverReq(t, s, "b", DeliverRequest{Point: PointPrompt, Turn: TurnContext}) // a model request: no new turn
		repeated(t, deliver(t, s, "b", PointStop), m)
		if statusOf(t, s, m, "b") != "read" || dueRows(t, s, "b") != 0 {
			t.Fatalf("after the repeat: %s, %d marks", statusOf(t, s, m, "b"), dueRows(t, s, "b"))
		}
	}
}

// Row 3: replied in the turn, it is not brought back, and its mark goes.
func TestRepeatRow3RepliedIsNotBroughtBack(t *testing.T) {
	s := world(t, "a", "b")
	m := ask(t, s, "a", "b", "q")
	deliver(t, s, "b", PointPrompt)
	send(t, s, "b", SendRequest{Conversation: m.Conversation, ReplyTo: m.Seq, Subject: "re", Text: "8080"})
	nothingAtEnd(t, s, "b")
	if dueRows(t, s, "b") != 0 {
		t.Fatal("the mark of a replied message stayed")
	}
}

// Row 4: put in an earlier turn, it is not brought back: a person's prompt
// ends the earlier turn's marks, whether that turn ended with a stop or
// not (an interrupt), and so does a start.
func TestRepeatRow4EarlierTurnIsNotBroughtBack(t *testing.T) {
	for _, next := range []string{PointPrompt, PointStart} {
		s := world(t, "a", "b")
		ask(t, s, "a", "b", "q")
		deliver(t, s, "b", PointPrompt) // the turn is interrupted: no stop
		deliver(t, s, "b", next)
		nothingAtEnd(t, s, "b")
	}
	// An older plugin's ask before a model request comes as a plain prompt
	// (no context): it ends the marks too, so there is no repeat.
	s := world(t, "a", "b")
	ask(t, s, "a", "b", "q")
	deliver(t, s, "b", PointPrompt)
	deliver(t, s, "b", PointPrompt)
	nothingAtEnd(t, s, "b")
}

// Row 5: brought back once, it never comes back: not at a second end of
// the same turn (OpenCode's resumed turn asks again), nor later.
func TestRepeatRow5NeverTwice(t *testing.T) {
	s := world(t, "a", "b")
	m := ask(t, s, "a", "b", "q")
	deliver(t, s, "b", PointPrompt)
	repeated(t, deliver(t, s, "b", PointStop), m)
	nothingAtEnd(t, s, "b")
	for _, p := range []string{PointPrompt, PointStart, PointPrompt} {
		if d := deliver(t, s, "b", p); d.Text != "" {
			t.Fatalf("%s:\n%s", p, d.Text)
		}
		nothingAtEnd(t, s, "b")
	}
}

// Row 6: a message too long to show is a line that says it asks for a
// reply; it was not put in whole, so it gets no mark and does not come
// back.
func TestRepeatRow6LineSaysReplyRequired(t *testing.T) {
	s := world(t, "a", "b")
	big := send(t, s, "a", SendRequest{To: []string{"b"}, Subject: "lines", Text: strings.Repeat("\n", 5997) + "end", ReplyRequired: true})
	d := deliver(t, s, "b", PointPrompt)
	if !strings.Contains(d.Text, big.Address+" from local:a (too long to show here, reply required), subject: lines; read it with find") {
		t.Fatalf("%s", d.Text)
	}
	if statusOf(t, s, big, "b") != "noticed" || dueRows(t, s, "b") != 0 {
		t.Fatalf("%s, %d marks", statusOf(t, s, big, "b"), dueRows(t, s, "b"))
	}
	nothingAtEnd(t, s, "b")
	// A line of a message to all that asks no reply has no flag.
	note := send(t, s, "a", SendRequest{Conversation: big.Conversation, To: []string{"all"}, Subject: "note", Text: "t"})
	if d := deliver(t, s, "b", PointPrompt); !strings.Contains(d.Text, note.Address+" from local:a (to all), subject") {
		t.Fatalf("%s", d.Text)
	}
}

// Row 7: while its conversation is held a message is not brought back,
// since its reply would be refused; its mark goes with the turn, so it
// does not come back after the release either.
func TestRepeatRow7HeldIsNotBroughtBack(t *testing.T) {
	s := world(t, "a", "b")
	m := ask(t, s, "a", "b", "q")
	deliver(t, s, "b", PointPrompt)
	if err := s.write(func(tx *sql.Tx) error {
		return s.hold(tx, s.now(), convNum(m), boundNamed("chain depth"), m.Conversation, "a")
	}); err != nil {
		t.Fatal(err)
	}
	d := deliver(t, s, "b", PointStop) // only the hold's notice, which refuses no stop
	if len(d.Repeated) != 0 || d.Refuse {
		t.Fatalf("held: %+v", d)
	}
	if _, err := s.Release(m.Conversation, "operator"); err != nil {
		t.Fatal(err)
	}
	deliver(t, s, "b", PointPrompt)
	nothingAtEnd(t, s, "b")
}

// Row 8: a message whose sender is no longer a participant, or no longer
// active, is not brought back: a reply could not reach it. A recipient no
// longer a participant is not asked either.
func TestRepeatRow8NoOneToReplyTo(t *testing.T) {
	cases := map[string]func(s *Store, m Message) error{
		"sender removed": func(s *Store, m Message) error { _, err := s.Remove(m.Conversation, "a"); return err },
		"sender disabled": func(s *Store, m Message) error {
			_, err := s.SetState("a", "disabled")
			return err
		},
		"recipient removed": func(s *Store, m Message) error { _, err := s.Remove(m.Conversation, "b"); return err },
	}
	for name, change := range cases {
		s := world(t, "a", "b")
		m := ask(t, s, "a", "b", "q")
		deliver(t, s, "b", PointPrompt)
		if err := change(s, m); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if d := deliver(t, s, "b", PointStop); len(d.Repeated) != 0 {
			t.Fatalf("%s: %+v", name, d)
		}
		if dueRows(t, s, "b") != 0 {
			t.Fatalf("%s: the mark stayed", name)
		}
	}
}

// A message read with find gets no mark: only a delivery that put it in
// whole sets one.
func TestRepeatFindSetsNoMark(t *testing.T) {
	s := world(t, "a", "b")
	m := ask(t, s, "a", "b", "q")
	if _, err := s.Find("b", "s-b", FindRequest{Message: m.Address}); err != nil {
		t.Fatal(err)
	}
	if statusOf(t, s, m, "b") != "read" || dueRows(t, s, "b") != 0 {
		t.Fatal("find set a mark")
	}
	deliver(t, s, "b", PointPrompt)
	nothingAtEnd(t, s, "b")
}

// The second end of a turn: Claude Code and Codex pass it without asking
// (stop_hook_active), and OpenCode's resumed turn asks again. A message
// put in whole between the two ends (OpenCode's ask before a model request
// of the resumed turn) comes back at the second; one put in at the first
// end does not.
func TestRepeatSecondEndOfATurn(t *testing.T) {
	s := world(t, "a", "b")
	first := ask(t, s, "a", "b", "first")
	if d := deliver(t, s, "b", PointStop); len(d.Read) != 1 || len(d.Repeated) != 0 {
		t.Fatalf("%+v", d)
	}
	second := ask(t, s, "a", "b", "second")
	deliverReq(t, s, "b", DeliverRequest{Point: PointPrompt, Turn: TurnContext})
	repeated(t, deliver(t, s, "b", PointStop), second)
	if statusOf(t, s, first, "b") != "read" {
		t.Fatal(first.Address)
	}
}

// The mark survives a restart of the service.
func TestRepeatMarkSurvivesRestart(t *testing.T) {
	s, root := open(t)
	for _, n := range []string{"a", "b"} {
		register(t, s, n, "k-"+n)
		s.Claim(n, "k-"+n, "s-"+n, false)
	}
	m := ask(t, s, "a", "b", "q")
	deliver(t, s, "b", PointPrompt)
	s.Close()
	s, err := Open(root)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	repeated(t, deliver(t, s, "b", PointStop), m)
}

// Two recipients: each has its own mark, and a reply ends only the
// replier's.
func TestRepeatTwoRecipientsOneReplied(t *testing.T) {
	s := world(t, "a", "b", "c")
	m := send(t, s, "a", SendRequest{To: []string{"b", "c"}, Subject: "q", Text: "the text of q", ReplyRequired: true})
	deliver(t, s, "b", PointPrompt)
	deliver(t, s, "c", PointPrompt)
	send(t, s, "c", SendRequest{Conversation: m.Conversation, ReplyTo: m.Seq, To: []string{"a"}, Subject: "re", Text: "yes"})
	nothingAtEnd(t, s, "c")
	repeated(t, deliver(t, s, "b", PointStop), m)
}

// A late hook's answer commits nothing, the marks included: a late prompt
// sets none, and a late end of a turn leaves them for the next end.
func TestRepeatLateHookRollsBackTheMark(t *testing.T) {
	s := world(t, "a", "b")
	m := ask(t, s, "a", "b", "q")
	now := time.Date(2026, 12, 6, 10, 0, 0, 0, time.UTC)
	s.clock = func() time.Time { return now }
	late := now.Format(time.RFC3339Nano)
	inTime := now.Add(time.Second).Format(time.RFC3339Nano)
	if d := deliverReq(t, s, "b", DeliverRequest{Point: PointPrompt, Deadline: late}); d.Text != "" || dueRows(t, s, "b") != 0 || statusOf(t, s, m, "b") != "accepted" {
		t.Fatalf("a late prompt: %+v", d)
	}
	deliverReq(t, s, "b", DeliverRequest{Point: PointPrompt, Deadline: inTime})
	if d := deliverReq(t, s, "b", DeliverRequest{Point: PointStop, Deadline: late}); d.Text != "" || dueRows(t, s, "b") != 1 {
		t.Fatalf("a late end: %+v, %d marks", d, dueRows(t, s, "b"))
	}
	repeated(t, deliverReq(t, s, "b", DeliverRequest{Point: PointStop, Deadline: inTime}), m)
}

// Several repeats beside new messages at the end of a turn, within the
// limit: the repeats come first, and a new message that then has no room
// for its text goes out as its line. A repeat is no message: nothing is
// stored and no bound counts it.
func TestRepeatSeveralBesideNewMessages(t *testing.T) {
	s := world(t, "a", "b")
	var asks []Message
	for _, sub := range []string{"q1", "q2", "q3"} {
		asks = append(asks, ask(t, s, "a", "b", sub))
	}
	deliver(t, s, "b", PointPrompt)
	big := send(t, s, "a", SendRequest{To: []string{"b"}, Subject: "big", Text: strings.Repeat("x"+string(rune(10)), 2099) + "x", Important: true})
	small := send(t, s, "a", SendRequest{To: []string{"b"}, Subject: "small", Text: "small text", Important: true})
	stored := count(t, s, "messages")
	d := deliver(t, s, "b", PointStop)
	repeated(t, d, asks...)
	if utf8.RuneCountInString(d.Text) > DeliveryLimit {
		t.Fatalf("%d characters", utf8.RuneCountInString(d.Text))
	}
	at := func(sub string) int { return strings.Index(d.Text, sub) }
	if !(at(asks[2].Address+" from") < at(big.Address)) {
		t.Fatalf("the repeats do not come first:\n%s", d.Text)
	}
	if statusOf(t, s, big, "b") != "noticed" || statusOf(t, s, small, "b") != "read" {
		t.Fatalf("big %s, small %s:\n%s", statusOf(t, s, big, "b"), statusOf(t, s, small, "b"), d.Text)
	}
	if count(t, s, "messages") != stored {
		t.Fatal("a repeat stored a message")
	}
}

// The plugin's label: prompt or context, never at a stop, never another
// value; context may come with a start (the first ask after OpenCode's
// restart, before a model request).
func TestRepeatTurnLabel(t *testing.T) {
	s := world(t, "a", "b")
	for _, req := range []DeliverRequest{{Point: PointStop, Turn: TurnContext}, {Point: PointStop, Turn: TurnPrompt}, {Point: PointPrompt, Turn: "other"}} {
		if _, err := s.Deliver("b", "s-b", req); kind(err) != "invalid" {
			t.Fatalf("%+v: %v", req, err)
		}
	}
	for _, req := range []DeliverRequest{{Point: PointStart, Turn: TurnPrompt}, {Point: PointStart, Turn: TurnContext}, {Point: PointPrompt, Turn: TurnPrompt}} {
		if _, err := s.Deliver("b", "s-b", req); err != nil {
			t.Fatalf("%+v: %v", req, err)
		}
	}
}

// A store of version 4 with messages in every status: after the migration
// nothing is lost and nothing comes back.
func TestMigrationToVersion5(t *testing.T) {
	s, root := open(t)
	for _, n := range []string{"a", "b"} {
		register(t, s, n, "k-"+n)
		s.Claim(n, "k-"+n, "s-"+n, false)
	}
	read := ask(t, s, "a", "b", "read")
	deliver(t, s, "b", PointPrompt)                                                                                        // read, marked
	noticed := send(t, s, "a", SendRequest{Conversation: read.Conversation, To: []string{"all"}, Subject: "n", Text: "t"}) // a line
	deliver(t, s, "b", PointPrompt)
	replied := ask(t, s, "a", "b", "replied")
	deliver(t, s, "b", PointPrompt)
	send(t, s, "b", SendRequest{Conversation: replied.Conversation, ReplyTo: replied.Seq, Subject: "re", Text: "t"})
	accepted := send(t, s, "a", SendRequest{To: []string{"b", "nobody"}, Subject: "accepted", Text: "t", ReplyRequired: true})
	before := map[string]string{}
	rows, _ := s.db.Query(`SELECT conv || '#' || seq || ' ' || name, status FROM recipients`)
	for rows.Next() {
		var k, v string
		rows.Scan(&k, &v)
		before[k] = v
	}
	rows.Close()
	if _, err := s.db.Exec(rollBack6 + rollBack5 + `PRAGMA user_version = 4`); err != nil {
		t.Fatal(err)
	}
	s.Close()
	s, err := Open(root)
	if err != nil {
		t.Fatalf("open of a version 4 file: %v", err)
	}
	t.Cleanup(func() { s.Close() })
	var v int
	s.db.QueryRow("PRAGMA user_version").Scan(&v)
	if v != schemaVersion || count(t, s, "due_replies") != 0 {
		t.Fatalf("version %d, %d marks", v, count(t, s, "due_replies"))
	}
	after := map[string]string{}
	rows, _ = s.db.Query(`SELECT conv || '#' || seq || ' ' || name, status FROM recipients`)
	for rows.Next() {
		var k, v string
		rows.Scan(&k, &v)
		after[k] = v
	}
	rows.Close()
	if len(after) != len(before) {
		t.Fatalf("%v\n%v", before, after)
	}
	for k, v := range before {
		if after[k] != v {
			t.Fatalf("%s: %s, was %s", k, after[k], v)
		}
	}
	for st, m := range map[string]Message{"noticed": noticed, "replied": replied, "accepted": accepted} {
		if statusOf(t, s, m, "b") != st {
			t.Fatalf("%s: %s", m.Address, statusOf(t, s, m, "b"))
		}
	}
	if statusOf(t, s, accepted, "nobody") != "undeliverable" {
		t.Fatal(accepted.Address)
	}
	// The message read before the upgrade does not come back; the one
	// still waiting is delivered as before, at the end of a turn.
	d := deliver(t, s, "b", PointStop)
	if len(d.Repeated) != 0 || len(d.Read) != 1 || d.Read[0] != accepted.Address {
		t.Fatalf("%+v", d)
	}
}

// More repeats than one delivery holds: those that fit come, the rest are
// left out, and every mark goes, so none comes at a later end.
func TestRepeatMoreThanFit(t *testing.T) {
	s := world(t, "a", "b")
	deliver(t, s, "b", PointPrompt)
	n := 0
	for round := range 4 {
		for i := range 20 {
			ask(t, s, "a", "b", fmt.Sprintf("question %d of round %d", i, round))
			n++
		}
		deliverReq(t, s, "b", DeliverRequest{Point: PointPrompt, Turn: TurnContext})
	}
	marks := dueRows(t, s, "b")
	d := deliver(t, s, "b", PointStop)
	if len(d.Repeated) == 0 || len(d.Repeated) >= marks || utf8.RuneCountInString(d.Text) > DeliveryLimit {
		t.Fatalf("%d marks, %d repeated, %d characters", marks, len(d.Repeated), utf8.RuneCountInString(d.Text))
	}
	if dueRows(t, s, "b") != 0 {
		t.Fatal("marks stayed")
	}
	nothingAtEnd(t, s, "b")
	t.Logf("%d sent, %d marked, %d brought back, %d characters", n, marks, len(d.Repeated), utf8.RuneCountInString(d.Text))
}

// B1 of the first external review: a recipient removed and admitted again
// without the history cannot answer a message from before its admission,
// so the message is not brought back; admitted again with the history, it
// is.
func TestRepeatReadmitted(t *testing.T) {
	for _, history := range []bool{false, true} {
		s := world(t, "a", "b", "c")
		m := send(t, s, "a", SendRequest{To: []string{"b", "c"}, Subject: "q", Text: "the text of q", ReplyRequired: true})
		deliver(t, s, "b", PointPrompt)
		if _, err := s.Remove(m.Conversation, "b"); err != nil {
			t.Fatal(err)
		}
		if _, err := s.Admit(m.Conversation, "b", history); err != nil {
			t.Fatal(err)
		}
		d := deliver(t, s, "b", PointStop)
		if history {
			repeated(t, d, m)
		} else if len(d.Repeated) != 0 {
			t.Fatalf("admitted without the history: %+v", d)
		}
		if dueRows(t, s, "b") != 0 {
			t.Fatal("the mark stayed")
		}
	}
}

// B2 and B3: a name registered for OpenCode. The plugin asks the first
// prompt of its process as a start labelled prompt; its marks are a
// prompt's, so an interrupted first turn's mark ends at the next prompt.
// An older plugin labels nothing, and gets no mark and no repeat.
func TestRepeatOpenCodeFirstPrompt(t *testing.T) {
	first := DeliverRequest{Point: PointStart, Turn: TurnPrompt}
	model := DeliverRequest{Point: PointPrompt, Turn: TurnContext}
	next := DeliverRequest{Point: PointPrompt, Turn: TurnPrompt}

	// The first turn, answered by nothing: brought back at its end.
	s := worldOf(t, "opencode", "a", "b")
	m := ask(t, s, "a", "b", "q")
	deliverReq(t, s, "b", first)
	deliverReq(t, s, "b", model)
	repeated(t, deliver(t, s, "b", PointStop), m)

	// The first turn interrupted (no stop): the next prompt ends its mark.
	s = worldOf(t, "opencode", "a", "b")
	ask(t, s, "a", "b", "q")
	deliverReq(t, s, "b", first)
	deliverReq(t, s, "b", model)
	deliverReq(t, s, "b", next)
	deliverReq(t, s, "b", model)
	nothingAtEnd(t, s, "b")

	// OpenCode restarted in a turn: its first ask is a start before a model
	// request; what it puts in is this turn's.
	s = worldOf(t, "opencode", "a", "b")
	m = ask(t, s, "a", "b", "q")
	deliverReq(t, s, "b", DeliverRequest{Point: PointStart, Turn: TurnContext})
	repeated(t, deliver(t, s, "b", PointStop), m)

	// An older plugin: no label at the first prompt, at a model request or
	// at a later prompt, so no mark and no repeat.
	s = worldOf(t, "opencode", "a", "b")
	ask(t, s, "a", "b", "q1")
	deliver(t, s, "b", PointStart)
	deliver(t, s, "b", PointPrompt)
	nothingAtEnd(t, s, "b")
	ask(t, s, "a", "b", "q2")
	deliver(t, s, "b", PointPrompt)
	deliver(t, s, "b", PointPrompt)
	if dueRows(t, s, "b") != 0 {
		t.Fatal("an older plugin's ask set a mark")
	}
	nothingAtEnd(t, s, "b")

	// Claude Code and Codex label nothing and keep their marks.
	for _, client := range []string{"claude-code", "codex"} {
		s = worldOf(t, client, "a", "b")
		m = ask(t, s, "a", "b", "q")
		deliver(t, s, "b", PointStart)
		deliver(t, s, "b", PointPrompt)
		repeated(t, deliver(t, s, "b", PointStop), m)
	}
}

// X1 of the second external review: a session that takes the name over
// inside its turn did not have the turn in which the other session was
// given the message, so its end of the turn brings nothing back, and the
// mark goes. The session that was given it keeps it across its own claim
// made again.
func TestRepeatOnlyToTheSessionGivenIt(t *testing.T) {
	s := world(t, "a", "b")
	ask(t, s, "a", "b", "q")
	deliver(t, s, "b", PointPrompt)
	if _, err := s.Claim("b", "k-b", "s-b2", true); err != nil {
		t.Fatal(err)
	}
	d, err := s.Deliver("b", "s-b2", DeliverRequest{Point: PointStop})
	if err != nil {
		t.Fatal(err)
	}
	if d.Text != "" || d.Refuse || len(d.Repeated) != 0 {
		t.Fatalf("the new holder got:\n%+v", d)
	}
	if dueRows(t, s, "b") != 0 {
		t.Fatal("the mark stayed")
	}

	s = world(t, "a", "b")
	m := ask(t, s, "a", "b", "q")
	deliver(t, s, "b", PointPrompt)
	if _, err := s.Claim("b", "k-b", "s-b", false); err != nil {
		t.Fatal(err)
	}
	repeated(t, deliver(t, s, "b", PointStop), m)

	// The third external review: the name taken away and taken back
	// inside one session. Its hooks were refused meanwhile, so nothing
	// ended the mark; the claim it took back is a new generation, and the
	// end of its later turn brings nothing back.
	s = world(t, "a", "b")
	ask(t, s, "a", "b", "q")
	deliver(t, s, "b", PointPrompt)
	if _, err := s.Claim("b", "k-b", "s-b2", true); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{PointStop, PointPrompt} {
		if _, err := s.Deliver("b", "s-b", DeliverRequest{Point: p}); kind(err) != "not_holder" {
			t.Fatalf("%s: %v", p, err)
		}
	}
	if dueRows(t, s, "b") != 1 {
		t.Fatal("a refused hook touched the mark")
	}
	if _, err := s.Claim("b", "k-b", "s-b", true); err != nil {
		t.Fatal(err)
	}
	nothingAtEnd(t, s, "b")
	if dueRows(t, s, "b") != 0 {
		t.Fatal("the mark stayed")
	}
}

// Comment 812 of task 01a2456b: the end of a turn reads the repeats'
// header fields in its one query. The header it writes is the one the
// whole message gives, with every field the header shows: a reply, an
// important message, a reply asked by a time.
func TestRepeatHeaderFromOneQuery(t *testing.T) {
	s := world(t, "a", "b")
	first := ask(t, s, "b", "a", "first")
	reply := send(t, s, "a", SendRequest{Conversation: first.Conversation, ReplyTo: first.Seq, Subject: "the reply",
		Text: "the text of the reply", ReplyRequired: true, Important: true, ReplyBy: "2026-12-31T18:00:00Z"})
	deliver(t, s, "b", PointPrompt)
	conv, seq := convNum(reply), reply.Seq
	whole, err := message(s.db, LocalReg, conv, seq, false)
	if err != nil {
		t.Fatal(err)
	}
	d := deliver(t, s, "b", PointStop)
	if len(d.Repeated) != 1 || !strings.Contains(d.Text, repeatText(whole)) {
		t.Fatalf("want the repeat\n%s\nin\n%s", repeatText(whole), d.Text)
	}
}
