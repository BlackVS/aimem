package msgstore

import (
	"slices"
	"strings"
	"testing"
	"time"
)

// status is a recipient's status of a message, read from the store.
func recipStatus(t *testing.T, s *Store, m Message, name string) string {
	t.Helper()
	var st string
	if err := s.db.QueryRow(`SELECT status FROM recipients WHERE conv = ? AND seq = ? AND name = ?`, convNum(m), m.Seq, name).Scan(&st); err != nil {
		t.Fatal(err)
	}
	return st
}

// msgDepth is a message's depth in its chain, read from the store.
func msgDepth(t *testing.T, s *Store, m Message) int {
	t.Helper()
	var d int
	if err := s.db.QueryRow(`SELECT depth FROM messages WHERE conv = ? AND seq = ?`, convNum(m), m.Seq).Scan(&d); err != nil {
		t.Fatal(err)
	}
	return d
}

// wakeCount is the name's wakes that count toward W3 in the last hour.
func wakeCount(t *testing.T, s *Store, name string) int {
	t.Helper()
	var n int
	if err := s.db.QueryRow(`SELECT COUNT(DISTINCT wake) FROM wakes WHERE name = ? AND reason = 'woke'`, name).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// Criterion 2: more messages than the hourly bound meet the session in a
// turn; none wakes it and none counts, so the next one, with the session
// idle, wakes it at once.
func TestWakeInATurnCountsNothing(t *testing.T) {
	s := world(t, "a", "b")
	wakeOn(t, s, "b", 0) // the default bound, 20
	var asked []Message
	for i := range WakeBound + 5 {
		asked = append(asked, ask(t, s, "a", "b", "mid-turn "+string(rune('a'+i))))
		a, err := s.Wake("b", "s-b", func() bool { return true })
		if err != nil || a != WakeNothing {
			t.Fatalf("message %d in a turn: %v %v", i, a, err)
		}
	}
	for _, r := range records(t, s, "b") {
		if !strings.HasSuffix(r, " in_turn") {
			t.Fatalf("records: %v", records(t, s, "b"))
		}
	}
	if n := len(records(t, s, "b")); n != len(asked) || wakeCount(t, s, "b") != 0 {
		t.Fatalf("%d records, %d counted", n, wakeCount(t, s, "b"))
	}
	// The turn's end gives them.
	if _, err := s.Deliver("b", "s-b", DeliverRequest{Point: PointStop}); err != nil {
		t.Fatal(err)
	}
	next := ask(t, s, "a", "b", "after the turn")
	if a := woken(t, s, "b"); a != WakeYes {
		t.Fatalf("the next message with the session idle: %v", a)
	}
	if wakeCount(t, s, "b") != 1 || !slices.Contains(records(t, s, "b"), next.Address+" woke") {
		t.Fatalf("counted %d: %v", wakeCount(t, s, "b"), records(t, s, "b"))
	}
}

// A message met by a turn that the turn's end did not give (an interrupted
// turn) still wakes the idle session later: its record is replaced, once.
func TestWakeInATurnIsNotFinal(t *testing.T) {
	s := world(t, "a", "b")
	wakeOn(t, s, "b", 0)
	m := ask(t, s, "a", "b", "q")
	if a, err := s.Wake("b", "s-b", func() bool { return true }); err != nil || a != WakeNothing {
		t.Fatal(a, err)
	}
	if a := woken(t, s, "b"); a != WakeYes || !slices.Equal(records(t, s, "b"), []string{m.Address + " woke"}) {
		t.Fatalf("%v %v", a, records(t, s, "b"))
	}
	// Final now: a later turn does not turn it back.
	if a, err := s.Wake("b", "s-b", func() bool { return true }); err != nil || a != WakeNothing || !slices.Equal(records(t, s, "b"), []string{m.Address + " woke"}) {
		t.Fatalf("%v %v %v", a, err, records(t, s, "b"))
	}
}

// At the bound, a message met by a turn is still "in a turn": the turn's
// end gives it, so it does not wait for an ordinary point as "over" says.
func TestWakeInATurnAtTheBound(t *testing.T) {
	s := world(t, "a", "b")
	wakeOn(t, s, "b", 1)
	ask(t, s, "a", "b", "first")
	if woken(t, s, "b") != WakeYes {
		t.Fatal("the first wake")
	}
	m := ask(t, s, "a", "b", "second")
	if a, err := s.Wake("b", "s-b", func() bool { return true }); err != nil || a != WakeNothing || !slices.Contains(records(t, s, "b"), m.Address+" in_turn") {
		t.Fatalf("%v %v %v", a, err, records(t, s, "b"))
	}
	if a := woken(t, s, "b"); a != WakeNothing || !slices.Contains(records(t, s, "b"), m.Address+" over") {
		t.Fatalf("idle at the bound: %v %v", a, records(t, s, "b"))
	}
}

// heldPair holds local:c1 at "pair per minute": a sends 4 to b, and the
// fifth is refused. It returns the hold's notice.
func heldPair(t *testing.T, s *Store, now *time.Time) Message {
	t.Helper()
	send(t, s, "a", SendRequest{To: []string{"b"}, Subject: "open", Text: "t"})
	for i := range 3 {
		send(t, s, "a", SendRequest{Conversation: "local:c1", To: []string{"b"}, Subject: "m" + string(rune('a'+i)), Text: "t"})
	}
	_, err := trySend(s, "a", SendRequest{Conversation: "local:c1", To: []string{"b"}, Subject: "fifth", Text: "t"})
	mustRefuse(t, err, "on_hold")
	*now = now.Add(time.Second)
	n := serviceNotices(t, s, "conversation held")
	if len(n) != 1 {
		t.Fatalf("notices: %+v", n)
	}
	return n[0]
}

// serviceNotices is the service's messages of a subject in local:c1, read
// from the store without find, which would mark them read.
func serviceNotices(t *testing.T, s *Store, subject string) []Message {
	t.Helper()
	rows, err := s.db.Query(`SELECT seq, body, important FROM messages WHERE sender = ? AND subject = ? ORDER BY seq`, ServiceSender, subject)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []Message
	for rows.Next() {
		m := Message{Conversation: "local:c1", From: ServiceSender, Subject: subject}
		if err := rows.Scan(&m.Seq, &m.Text, &m.Important); err != nil {
			t.Fatal(err)
		}
		m.Address = MessageAddress(1, m.Seq)
		out = append(out, m)
	}
	return out
}

// Criterion 3: the hold's notice never wakes, not while the hold stands
// and not after the release, and a release expires it where it was not
// read, so nobody reads "held" about a conversation that is not.
func TestHoldNoticeNeverWakes(t *testing.T) {
	s, now := bounded(t, "a", "b")
	wakeOn(t, s, "a", 0)
	wakeOn(t, s, "b", 0)
	notice := heldPair(t, s, now)
	// The four messages from a were ordinary; only the notice may wake.
	if a := woken(t, s, "b"); a != WakeNothing {
		t.Fatalf("held: %v", a)
	}
	if _, err := s.Release("local:c1", "operator"); err != nil {
		t.Fatal(err)
	}
	if a := woken(t, s, "b"); a != WakeNothing || len(records(t, s, "b")) != 0 {
		t.Fatalf("released: %v %v", a, records(t, s, "b"))
	}
	for _, n := range []string{"a", "b"} {
		if st := recipStatus(t, s, notice, n); st != "expired" {
			t.Fatalf("%s's notice after the release: %s", n, st)
		}
	}
	d, err := s.Deliver("b", "s-b", DeliverRequest{Point: PointPrompt})
	if err != nil || strings.Contains(d.Text, "is held") {
		t.Fatalf("the notice was given after the release: %+v %v", d, err)
	}
}

// A notice that a release of 0.18.0 or earlier left unread, in a store
// moved to this version, still never wakes.
func TestHoldNoticeLeftByAnOlderRelease(t *testing.T) {
	s, now := bounded(t, "a", "b")
	wakeOn(t, s, "b", 0)
	notice := heldPair(t, s, now)
	if _, err := s.Release("local:c1", "operator"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE recipients SET status = 'accepted', reason = '' WHERE conv = ? AND seq = ?`, convNum(notice), notice.Seq); err != nil {
		t.Fatal(err)
	}
	if a := woken(t, s, "b"); a != WakeNothing || len(records(t, s, "b")) != 0 {
		t.Fatalf("the older notice: %v %v", a, records(t, s, "b"))
	}
}

// A notice read while the hold stood is not expired: it was true then.
func TestHoldNoticeReadStaysRead(t *testing.T) {
	s, now := bounded(t, "a", "b")
	notice := heldPair(t, s, now)
	if _, err := s.Deliver("b", "s-b", DeliverRequest{Point: PointPrompt}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Release("local:c1", "operator"); err != nil {
		t.Fatal(err)
	}
	if st := recipStatus(t, s, notice, "b"); st != "read" {
		t.Fatalf("b read the notice while held; after the release it is %s", st)
	}
}

// Criterion 4: the release's notice goes to each name whose send the hold
// refused and that is still a participant, and to nobody else; it wakes
// within the name's bound, like any important message.
func TestReleaseNoticeToTheRefused(t *testing.T) {
	s, now := bounded(t, "a", "b")
	wakeOn(t, s, "a", 0)
	wakeOn(t, s, "b", 0)
	heldPair(t, s, now)
	if _, err := s.Release("local:c1", "operator"); err != nil {
		t.Fatal(err)
	}
	rel := serviceNotices(t, s, "conversation released")
	if len(rel) != 1 || !strings.Contains(rel[0].Text, "Your send to it was refused while it was held") || !rel[0].Important || msgDepth(t, s, rel[0]) != 0 {
		t.Fatalf("release notices: %+v", rel)
	}
	var to []string
	rows, err := s.db.Query(`SELECT name FROM recipients WHERE conv = ? AND seq = ?`, convNum(rel[0]), rel[0].Seq)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var n string
		rows.Scan(&n)
		to = append(to, n)
	}
	rows.Close()
	if !slices.Equal(to, []string{"a"}) {
		t.Fatalf("the release notice went to %v, want only a, whose send was refused", to)
	}
	if a := woken(t, s, "a"); a != WakeYes || !slices.Equal(records(t, s, "a"), []string{rel[0].Address + " woke"}) || wakeCount(t, s, "a") != 1 {
		t.Fatalf("a: %v %v", a, records(t, s, "a"))
	}
	if a := woken(t, s, "b"); a != WakeNothing || len(records(t, s, "b")) != 0 {
		t.Fatalf("b, with nothing refused: %v %v", a, records(t, s, "b"))
	}
}

// A name whose send came while the conversation was held gets the
// release's notice too, beside the name that reached the bound.
func TestReleaseNoticeToEachRefusedName(t *testing.T) {
	s, now := bounded(t, "a", "b")
	heldPair(t, s, now)
	_, err := trySend(s, "b", SendRequest{Conversation: "local:c1", To: []string{"a"}, Subject: "while held", Text: "t"})
	mustRefuse(t, err, "on_hold")
	if _, err := s.Release("local:c1", "operator"); err != nil {
		t.Fatal(err)
	}
	rel := serviceNotices(t, s, "conversation released")
	if len(rel) != 1 {
		t.Fatalf("release notices: %+v", rel)
	}
	var to []string
	rows, err := s.db.Query(`SELECT name FROM recipients WHERE conv = ? AND seq = ? ORDER BY name`, convNum(rel[0]), rel[0].Seq)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var n string
		rows.Scan(&n)
		to = append(to, n)
	}
	rows.Close()
	if !slices.Equal(to, []string{"a", "b"}) {
		t.Fatalf("the release notice went to %v", to)
	}
}

// The release's notice is bounded like any message: over the name's bound
// it wakes nobody, and with waking off it is recorded so.
func TestReleaseNoticeWithinTheBound(t *testing.T) {
	s, now := bounded(t, "a", "b")
	wakeOn(t, s, "a", 1)
	ask(t, s, "b", "a", "use the bound") // b asks a in local:c1's sibling conversation
	if woken(t, s, "a") != WakeYes {
		t.Fatal("the one wake of the hour")
	}
	*now = now.Add(time.Second)
	send(t, s, "a", SendRequest{To: []string{"b"}, Subject: "open", Text: "t"})
	conv := "local:c2"
	for i := range 3 {
		send(t, s, "a", SendRequest{Conversation: conv, To: []string{"b"}, Subject: "m" + string(rune('a'+i)), Text: "t"})
	}
	_, err := trySend(s, "a", SendRequest{Conversation: conv, To: []string{"b"}, Subject: "fifth", Text: "t"})
	mustRefuse(t, err, "on_hold")
	*now = now.Add(time.Second)
	if _, err := s.Release(conv, "operator"); err != nil {
		t.Fatal(err)
	}
	if a := woken(t, s, "a"); a != WakeNothing {
		t.Fatalf("over the bound: %v", a)
	}
	rs := records(t, s, "a")
	if len(rs) != 2 || !strings.HasSuffix(rs[0], " over") {
		t.Fatalf("records: %v", rs)
	}
}

// A release with no refused name still a participant writes no notice.
func TestReleaseNoticeNobodyLeft(t *testing.T) {
	s, now := bounded(t, "a", "b")
	heldPair(t, s, now)
	if _, err := s.db.Exec(`INSERT INTO admissions(conv, name, action, from_seq, actor, at) SELECT conv, 'a', 'removed', 0, 'b', ? FROM admissions WHERE name = 'a' LIMIT 1`, s.now()); err != nil {
		t.Fatal(err)
	}
	var before int
	s.db.QueryRow(`SELECT COUNT(*) FROM messages WHERE sender = ?`, ServiceSender).Scan(&before)
	if _, err := s.Release("local:c1", "operator"); err != nil {
		t.Fatal(err)
	}
	var after int
	s.db.QueryRow(`SELECT COUNT(*) FROM messages WHERE sender = ?`, ServiceSender).Scan(&after)
	if after != before {
		t.Fatalf("service messages: %d before the release, %d after", before, after)
	}
}

// Version 8 from a version 7 file: the old records read woke or over, and
// a standing hold knows the name that hit its bound, so its release
// notifies that name.
func TestMigrationToVersion8(t *testing.T) {
	s, root := open(t)
	for _, n := range []string{"a", "b"} {
		register(t, s, n, "k-"+n)
		if _, err := s.Claim(n, "k-"+n, "s-"+n, false); err != nil {
			t.Fatal(err)
		}
	}
	s.unbounded = false
	at := time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC)
	now := &at
	s.clock = func() time.Time { return *now }
	wakeOn(t, s, "b", 1)
	ask(t, s, "a", "b", "one")
	woken(t, s, "b")
	ask(t, s, "a", "b", "two")
	woken(t, s, "b") // over the bound
	send(t, s, "a", SendRequest{Conversation: "local:c1", To: []string{"b"}, Subject: "m1", Text: "t"})
	send(t, s, "a", SendRequest{Conversation: "local:c1", To: []string{"b"}, Subject: "m2", Text: "t"})
	_, err := trySend(s, "a", SendRequest{Conversation: "local:c1", To: []string{"b"}, Subject: "m3", Text: "t"})
	mustRefuse(t, err, "on_hold")
	*now = now.Add(time.Second)
	if _, err := s.db.Exec(rollBack8 + `PRAGMA user_version = 7`); err != nil {
		t.Fatal(err)
	}
	s.Close()
	s2, err := Open(root)
	if err != nil {
		t.Fatalf("open of a version 7 file: %v", err)
	}
	t.Cleanup(func() { s2.Close() })
	var v int
	s2.db.QueryRow("PRAGMA user_version").Scan(&v)
	if v != schemaVersion {
		t.Fatalf("version %d", v)
	}
	rs := records(t, s2, "b")
	if len(rs) != 2 || !strings.HasSuffix(rs[0], " over") || !strings.HasSuffix(rs[1], " woke") {
		t.Fatalf("records after the migration: %v", rs)
	}
	var names []string
	rows, err := s2.db.Query(`SELECT name FROM hold_refused`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var n string
		rows.Scan(&n)
		names = append(names, n)
	}
	rows.Close()
	if !slices.Equal(names, []string{"a"}) {
		t.Fatalf("hold_refused after the migration: %v", names)
	}
}

// X1 of the first external review: the release's notice, like the hold's,
// is never given at the end of a turn. A refused name in a turn at the
// release gets nothing at the stop; when it is idle, the notice wakes it
// once, and that wake counts.
func TestReleaseNoticeInATurn(t *testing.T) {
	s, now := bounded(t, "a", "b")
	wakeOn(t, s, "a", 0)
	heldPair(t, s, now)
	if _, err := s.Release("local:c1", "operator"); err != nil {
		t.Fatal(err)
	}
	rel := serviceNotices(t, s, "conversation released")
	if len(rel) != 1 {
		t.Fatalf("release notices: %+v", rel)
	}
	if a, err := s.Wake("a", "s-a", func() bool { return true }); err != nil || a != WakeNothing || !slices.Equal(records(t, s, "a"), []string{rel[0].Address + " in_turn"}) {
		t.Fatalf("in a turn: %v %v %v", a, err, records(t, s, "a"))
	}
	d, err := s.Deliver("a", "s-a", DeliverRequest{Point: PointStop})
	if err != nil || strings.Contains(d.Text, "conversation released") || recipStatus(t, s, rel[0], "a") != "accepted" {
		t.Fatalf("the stop gave the release notice: %+v %v", d, err)
	}
	if a := woken(t, s, "a"); a != WakeYes || wakeCount(t, s, "a") != 1 || !slices.Equal(records(t, s, "a"), []string{rel[0].Address + " woke"}) {
		t.Fatalf("idle after the turn: %v counted %d %v", a, wakeCount(t, s, "a"), records(t, s, "a"))
	}
}
