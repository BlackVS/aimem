package msgstore

import (
	"errors"
	"testing"
	"time"
)

// bounded is a world with the flood control on and a clock the test moves.
func bounded(t *testing.T, names ...string) (*Store, *time.Time) {
	t.Helper()
	s := world(t, names...)
	s.unbounded = false
	now := time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC)
	s.clock = func() time.Time { return now }
	return s, &now
}

func trySend(s *Store, from string, req SendRequest) (Message, error) {
	if req.IdempotencyKey == "" {
		req.IdempotencyKey = from + "-" + req.Subject
	}
	return s.Send(from, "s-"+from, req)
}

// mustRefuse fails unless err is a refusal of kind k, and returns its reason.
func mustRefuse(t *testing.T, err error, k string) string {
	t.Helper()
	var r *Refusal
	if !errors.As(err, &r) || r.Kind != k {
		t.Fatalf("want a %s refusal, got %v", k, err)
	}
	return r.Reason
}

func held(t *testing.T, s *Store) []Hold {
	t.Helper()
	h, err := s.Held()
	if err != nil {
		t.Fatal(err)
	}
	return h
}

func notices(t *testing.T, s *Store, name string) []Message {
	t.Helper()
	var out []Message
	for _, m := range find(t, s, name, FindRequest{Conversation: "local:c1"}) {
		if m.From == ServiceSender {
			whole := find(t, s, name, FindRequest{Conversation: "local:c1", Seq: m.Seq})
			out = append(out, whole[0])
		}
	}
	return out
}

func boundNamed(name string) Bound {
	for _, b := range Bounds {
		if b.Name == name {
			return b
		}
	}
	panic(name)
}

func TestReleaseRefusals(t *testing.T) {
	s, _ := bounded(t, "a", "b")
	send(t, s, "a", SendRequest{To: []string{"b"}, Subject: "open", Text: "t"})
	_, err := s.Release("local:c1", "operator")
	if r := mustRefuse(t, err, "not_found"); r != "local:c1 is not held" {
		t.Fatalf("reason %q", r)
	}
	_, err = s.Release("local:c9", "operator")
	mustRefuse(t, err, "not_found")
	_, err = s.Release("c1x", "operator")
	mustRefuse(t, err, "invalid")
}

// The notice's sender is reserved: no name can be it, and a reply to the
// notice must name its recipients.
func TestTheReservedSender(t *testing.T) {
	if ValidName(ServiceSender) == nil {
		t.Fatal("the reserved sender is a valid name")
	}
	if _, err := ParseAddress("local:" + ServiceSender); err == nil {
		t.Fatal("the reserved sender parses as an address")
	}
	s, _ := bounded(t, "a", "b")
	send(t, s, "a", SendRequest{To: []string{"b"}, Subject: "open", Text: "t"})
	oldHold(t, s, 1, boundNamed("pair per minute"), "a>b", "a")
	s.Release("local:c1", "operator")
	notice := notices(t, s, "b")[0]
	_, err := trySend(s, "b", SendRequest{Conversation: "local:c1", ReplyTo: notice.Seq, Subject: "re", Text: "t"})
	if r := mustRefuse(t, err, "invalid"); r != "a reply to the service's notice names its recipients in to" {
		t.Fatalf("reason %q", r)
	}
	send(t, s, "b", SendRequest{Conversation: "local:c1", ReplyTo: notice.Seq, To: []string{"a"}, Subject: "re", Text: "t"})
}

// A store written before version 4: a reply to one of its messages is
// stored; an empty store gets the column and the tables only.
func TestMigrationToVersion4(t *testing.T) {
	s, root := open(t)
	for _, n := range []string{"a", "b"} {
		register(t, s, n, "k-"+n)
		s.Claim(n, "k-"+n, "s-"+n, false)
	}
	m := send(t, s, "a", SendRequest{To: []string{"b"}, Subject: "old", Text: "t"})
	for i := range 3 {
		m = send(t, s, []string{"b", "a"}[i%2], SendRequest{Conversation: "local:c1", ReplyTo: m.Seq, Subject: "old" + string(rune('a'+i)), Text: "t"})
	}
	if _, err := s.db.Exec(rollBack6 + rollBack5 + rollBack4 + `PRAGMA user_version = 3`); err != nil {
		t.Fatal(err)
	}
	s.Close()
	s, err := Open(root)
	if err != nil {
		t.Fatalf("open of a version 3 file: %v", err)
	}
	t.Cleanup(func() { s.Close() })
	send(t, s, "a", SendRequest{Conversation: "local:c1", ReplyTo: m.Seq, Subject: "new", Text: "t"}) // m is b's

	// an empty store
	e, eroot := open(t)
	if _, err := e.db.Exec(rollBack6 + rollBack5 + rollBack4 + `PRAGMA user_version = 3`); err != nil {
		t.Fatal(err)
	}
	e.Close()
	if e, err = Open(eroot); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { e.Close() })
	if count(t, e, "holds") != 0 || count(t, e, "count_starts") != 0 || count(t, e, "messages") != 0 {
		t.Fatal("the migration of an empty store wrote rows")
	}
}

// The service's notice is counted by no bound: after a release, the
// conversation's count holds only the agents' messages.
func TestNoticeIsNotCounted(t *testing.T) {
	s, _ := bounded(t, "a", "b", "c", "d", "e")
	send(t, s, "a", SendRequest{To: []string{"b", "c", "d", "e"}, Subject: "open", Text: "t"})
	for i := range 3 {
		send(t, s, "a", SendRequest{Conversation: "local:c1", To: []string{"b"}, Subject: "m" + string(rune('a'+i)), Text: "t"})
	}
	oldHold(t, s, 1, boundNamed("pair per minute"), "a>b", "a")
	if _, err := s.Release("local:c1", "operator"); err != nil {
		t.Fatal(err)
	}
	// four messages and the two notices are in the minute; six more make ten
	for i, p := range [][2]string{{"c", "d"}, {"d", "e"}, {"e", "c"}, {"c", "e"}, {"d", "c"}, {"e", "d"}} {
		if _, err := trySend(s, p[0], SendRequest{Conversation: "local:c1", To: []string{p[1]}, Subject: "n" + string(rune('a'+i)), Text: "t"}); err != nil {
			t.Fatalf("send %d: %v", i+1, err)
		}
	}
}

// A name a message did not reach adds nothing to its pair's count.
func TestUndeliverableAddsNoPairCount(t *testing.T) {
	s, _ := bounded(t, "a", "b", "c", "x")
	send(t, s, "a", SendRequest{To: []string{"b", "c"}, Subject: "open", Text: "t"})
	for i := range 4 {
		m := send(t, s, "a", SendRequest{Conversation: "local:c1", To: []string{[]string{"b", "c"}[i%2], "x"}, Subject: "m" + string(rune('a'+i)), Text: "t"})
		if status(m, "x") != "undeliverable" {
			t.Fatalf("x = %q", status(m, "x"))
		}
	}
	if _, err := s.Admit("local:c1", "x", false); err != nil {
		t.Fatal(err)
	}
	if _, err := trySend(s, "a", SendRequest{Conversation: "local:c1", To: []string{"x"}, Subject: "to x", Text: "t"}); err != nil {
		t.Fatalf("the first message that reaches x: %v", err)
	}
}

// A count at its number survives a restart: the next send after it is
// refused.
func TestCountAtItsNumberSurvivesRestart(t *testing.T) {
	s, root := open(t)
	for _, n := range []string{"a", "b"} {
		register(t, s, n, "k-"+n)
		s.Claim(n, "k-"+n, "s-"+n, false)
	}
	for i := range 4 {
		s.unbounded = false
		if _, err := trySend(s, "a", SendRequest{To: []string{"b"}, Subject: "m" + string(rune('a'+i)), Text: "t", Conversation: map[bool]string{true: "", false: "local:c1"}[i == 0]}); err != nil {
			t.Fatal(err)
		}
	}
	s.Close()
	s, err := Open(root)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	_, err = trySend(s, "a", SendRequest{Conversation: "local:c1", To: []string{"b"}, Subject: "after restart", Text: "t"})
	mustRefuse(t, err, "bound")
}
