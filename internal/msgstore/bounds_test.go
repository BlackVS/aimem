package msgstore

import (
	"errors"
	"slices"
	"strings"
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

// Each rate bound: the send that makes its count equal passes, the next
// is refused and holds the conversation, with one notice.
func TestBoundsEachRateHoldsAtItsNumber(t *testing.T) {
	cases := []struct {
		bound string
		step  time.Duration
		// next is the i-th send of the case: its sender and recipient
		next func(i int) (from, to string)
	}{
		{"pair per minute", 0, func(int) (string, string) { return "a", "b" }},
		{"sender per minute", 0, func(i int) (string, string) { return "a", []string{"b", "c", "d", "e"}[i%4] }},
		{"conversation per minute", 0, func(i int) (string, string) {
			n := []string{"a", "b", "c", "d", "e"}
			return n[i%5], n[(i+1)%5]
		}},
		{"pair per hour", 20 * time.Second, func(int) (string, string) { return "a", "b" }},
		// every minute and every other key stays below its bound
		{"sender per hour", 20 * time.Second, func(i int) (string, string) { return "a", []string{"b", "c", "d", "e"}[i%4] }},
		{"conversation per hour", 20 * time.Second, func(i int) (string, string) {
			n := []string{"a", "b", "c", "d", "e"}
			return n[i%5], n[(i+1)%5]
		}},
	}
	for _, c := range cases {
		t.Run(c.bound, func(t *testing.T) {
			s, now := bounded(t, "a", "b", "c", "d", "e")
			send(t, s, "a", SendRequest{To: []string{"b", "c", "d", "e"}, Subject: "open", Text: "t"})
			*now = now.Add(time.Hour + time.Minute) // the opening message out of every window
			b := boundNamed(c.bound)
			for i := range b.Limit {
				from, to := c.next(i)
				if _, err := trySend(s, from, SendRequest{Conversation: "local:c1", To: []string{to}, Subject: "m" + string(rune('A'+i/26)) + string(rune('a'+i%26)), Text: "t"}); err != nil {
					t.Fatalf("send %d of %d: %v", i+1, b.Limit, err)
				}
				*now = now.Add(c.step)
			}
			from, to := c.next(b.Limit)
			_, err := trySend(s, from, SendRequest{Conversation: "local:c1", To: []string{to}, Subject: "over", Text: "t"})
			reason := mustRefuse(t, err, "on_hold")
			if want := holdReason(LocalReg, 1, b.Name, b.Limit); reason != want || len(reason) >= 300 {
				t.Fatalf("reason %q, want %q under 300", reason, want)
			}
			h := held(t, s)
			if len(h) != 1 || h[0].Bound != b.Name || h[0].Refused != 1 || h[0].By != Address(from) {
				t.Fatalf("held = %+v", h)
			}
			if n := notices(t, s, "b"); len(n) != 1 || len(n[0].Text) >= 400 || !strings.Contains(n[0].Text, b.Name) {
				t.Fatalf("notices = %+v", n)
			}
			var stored int
			s.db.QueryRow(`SELECT COUNT(*) FROM messages WHERE subject = 'over'`).Scan(&stored)
			if stored != 0 {
				t.Fatal("the refused message was stored")
			}
		})
	}
}

// While held, every send is refused with the same sentence and counted;
// the hold has one notice, whatever the number of refusals.
func TestHeldRefusesEverySendAndCountsThem(t *testing.T) {
	s, _ := bounded(t, "a", "b")
	for i := range 5 {
		trySend(s, "a", SendRequest{To: []string{"b"}, Subject: "m" + string(rune('a'+i)), Text: "t", Conversation: map[bool]string{true: "", false: "local:c1"}[i == 0]})
	}
	for _, from := range []string{"a", "b", "b"} {
		to := map[string]string{"a": "b", "b": "a"}[from]
		_, err := trySend(s, from, SendRequest{Conversation: "local:c1", To: []string{to}, Subject: "again " + from, Text: "t"})
		mustRefuse(t, err, "on_hold")
	}
	h := held(t, s)
	if len(h) != 1 || h[0].Refused != 4 || h[0].LastRefused == "" {
		t.Fatalf("held = %+v", h)
	}
	if n := notices(t, s, "a"); len(n) != 1 {
		t.Fatalf("notices = %d", len(n))
	}
	// reading is not held
	if ms := find(t, s, "b", FindRequest{Conversation: "local:c1"}); len(ms) == 0 {
		t.Fatal("the held conversation could not be read")
	}
}

// A name that is not a participant, and a conversation that does not
// exist, get their own refusals: the hold is never told.
func TestHoldIsNotToldOutside(t *testing.T) {
	s, _ := bounded(t, "a", "b", "x")
	for i := range 5 {
		trySend(s, "a", SendRequest{To: []string{"b"}, Subject: "m" + string(rune('a'+i)), Text: "t", Conversation: map[bool]string{true: "", false: "local:c1"}[i == 0]})
	}
	if len(held(t, s)) != 1 {
		t.Fatal("not held")
	}
	_, err := trySend(s, "x", SendRequest{Conversation: "local:c1", To: []string{"a"}, Subject: "in", Text: "t"})
	if r := mustRefuse(t, err, "not_admitted"); strings.Contains(r, "held") {
		t.Fatalf("a non-participant was told: %q", r)
	}
	_, err = trySend(s, "a", SendRequest{Conversation: "local:c9", To: []string{"b"}, Subject: "none", Text: "t"})
	mustRefuse(t, err, "not_found")
	if h := held(t, s); h[0].Refused != 1 {
		t.Fatalf("refusals outside the conversation were counted: %+v", h)
	}
}

// A retry of a message stored before the hold returns it; it is not
// refused and not counted.
func TestRetryOfStoredMessageWhileHeld(t *testing.T) {
	s, _ := bounded(t, "a", "b")
	for i := range 5 {
		trySend(s, "a", SendRequest{To: []string{"b"}, Subject: "m" + string(rune('a'+i)), Text: "t", Conversation: map[bool]string{true: "", false: "local:c1"}[i == 0]})
	}
	m, err := trySend(s, "a", SendRequest{Conversation: "local:c1", To: []string{"b"}, Subject: "mb", Text: "t"})
	if err != nil || !m.Repeated {
		t.Fatalf("the retry = %+v, %v", m, err)
	}
	if h := held(t, s); h[0].Refused != 1 {
		t.Fatalf("the retry was counted: %+v", h)
	}
}

// A new conversation refused at a sender's or a pair's bound is refused
// without a hold: there is no conversation to hold, and nothing is stored.
func TestNewConversationAtABoundIsRefusedWithoutHold(t *testing.T) {
	s, _ := bounded(t, "a", "b")
	for i := range 4 {
		send(t, s, "a", SendRequest{To: []string{"b"}, Subject: "new" + string(rune('a'+i)), Text: "t"})
	}
	before := count(t, s, "conversations")
	_, err := trySend(s, "a", SendRequest{To: []string{"b"}, Subject: "fifth", Text: "t"})
	reason := mustRefuse(t, err, "bound")
	if !strings.Contains(reason, "pair per minute (4)") || !strings.Contains(reason, "window") {
		t.Fatalf("reason %q", reason)
	}
	if count(t, s, "conversations") != before || len(held(t, s)) != 0 || count(t, s, "holds") != 0 {
		t.Fatal("a refused new conversation left a record")
	}
}

// The sender's count spans its conversations; the conversation the
// refused send names is the one held.
func TestSenderBoundHoldsTheNamedConversation(t *testing.T) {
	s, _ := bounded(t, "a", "b", "c", "d")
	for i, to := range []string{"b", "c", "d"} {
		send(t, s, "a", SendRequest{To: []string{to}, Subject: "open" + string(rune('a'+i)), Text: "t"})
	}
	for i, to := range []string{"b", "c", "d"} {
		send(t, s, "a", SendRequest{Conversation: ConversationAddress(int64(i + 1)), To: []string{to}, Subject: "more" + string(rune('a'+i)), Text: "t"})
	}
	_, err := trySend(s, "a", SendRequest{Conversation: "local:c2", To: []string{"c"}, Subject: "seventh", Text: "t"})
	mustRefuse(t, err, "on_hold")
	h := held(t, s)
	if len(h) != 1 || h[0].Conversation != "local:c2" || h[0].Bound != "sender per minute" {
		t.Fatalf("held = %+v", h)
	}
	// the other conversations are not held; their senders other than a still write
	send(t, s, "b", SendRequest{Conversation: "local:c1", To: []string{"a"}, Subject: "b writes", Text: "t"})
}

// The chain's depth: the reply at the bound passes, the next is held; after
// the release, the next reply counts from 1.
func TestChainDepth(t *testing.T) {
	s, now := bounded(t, "a", "b")
	limit := boundNamed("chain depth").Limit
	m := send(t, s, "a", SendRequest{To: []string{"b"}, Subject: "root", Text: "t"})
	parent := m.Seq
	who := []string{"a", "b"}
	for i := 1; i <= limit; i++ {
		*now = now.Add(61 * time.Second) // out of the minute windows
		r := send(t, s, who[i%2], SendRequest{Conversation: "local:c1", ReplyTo: parent, Subject: "r" + string(rune('A'+i/26)) + string(rune('a'+i%26)), Text: "t"})
		parent = r.Seq
	}
	*now = now.Add(61 * time.Second)
	_, err := trySend(s, who[(limit+1)%2], SendRequest{Conversation: "local:c1", ReplyTo: parent, Subject: "too deep", Text: "t"})
	reason := mustRefuse(t, err, "on_hold")
	if strings.Contains(reason, "depth 2") || !strings.Contains(reason, "chain depth (20)") {
		t.Fatalf("reason %q", reason) // the bound and its number only, never the chain's own depth
	}
	if _, err := s.Release("local:c1", "operator"); err != nil {
		t.Fatal(err)
	}
	r := send(t, s, who[(limit+1)%2], SendRequest{Conversation: "local:c1", ReplyTo: parent, Subject: "after release", Text: "t"})
	var depth int
	s.db.QueryRow(`SELECT depth FROM messages WHERE conv = 1 AND seq = ?`, r.Seq).Scan(&depth)
	if depth != 1 {
		t.Fatalf("depth after the release = %d, want 1", depth)
	}
}

// A new message without reply_to starts a chain at depth 0: a ping-pong of
// new messages is stopped by the rates, not by the depth.
func TestNewMessagesEscapeDepthButNotRates(t *testing.T) {
	s, _ := bounded(t, "a", "b")
	send(t, s, "a", SendRequest{To: []string{"b"}, Subject: "open", Text: "t"})
	var err error
	for i := 0; err == nil && i < 50; i++ {
		from, to := "a", "b"
		if i%2 == 0 {
			from, to = "b", "a"
		}
		_, err = trySend(s, from, SendRequest{Conversation: "local:c1", To: []string{to}, Subject: "p" + string(rune('A'+i/26)) + string(rune('a'+i%26)), Text: "t"})
	}
	mustRefuse(t, err, "on_hold")
	if h := held(t, s); h[0].Bound == "chain depth" {
		t.Fatalf("held by %q", h[0].Bound)
	}
}

// A release lets the next send through, for each kind of rate bound,
// within the window that held, and leaves the other kinds' counts alone.
func TestReleaseInsideTheWindow(t *testing.T) {
	for _, name := range []string{"pair per minute", "sender per minute", "conversation per minute", "pair per hour"} {
		t.Run(name, func(t *testing.T) {
			s, now := bounded(t, "a", "b", "c", "d", "e")
			send(t, s, "a", SendRequest{To: []string{"b", "c", "d", "e"}, Subject: "open", Text: "t"})
			*now = now.Add(time.Hour + time.Minute)
			n := []string{"a", "b", "c", "d", "e"}
			next := map[string]func(int) (string, string){
				"pair per minute":         func(int) (string, string) { return "a", "b" },
				"pair per hour":           func(int) (string, string) { return "a", "b" },
				"sender per minute":       func(i int) (string, string) { return "a", n[1+i%4] },
				"conversation per minute": func(i int) (string, string) { return n[i%5], n[(i+1)%5] },
			}[name]
			step := map[bool]time.Duration{true: 20 * time.Second}[name == "pair per hour"]
			var err error
			i := 0
			for ; err == nil; i++ {
				from, to := next(i)
				_, err = trySend(s, from, SendRequest{Conversation: "local:c1", To: []string{to}, Subject: "m" + string(rune('A'+i/26)) + string(rune('a'+i%26)), Text: "t"})
				*now = now.Add(step)
			}
			mustRefuse(t, err, "on_hold")
			if h := held(t, s); h[0].Bound != name {
				t.Fatalf("held by %q, want %q", h[0].Bound, name)
			}
			// The release counts what is stored at its own microsecond or later,
			// so it comes a second after the sends that made the hold.
			*now = now.Add(time.Second)
			if _, err := s.Release("local:c1", "operator"); err != nil {
				t.Fatal(err)
			}
			from, to := next(i - 1)
			if _, err := trySend(s, from, SendRequest{Conversation: "local:c1", To: []string{to}, Subject: "after", Text: "t"}); err != nil {
				t.Fatalf("the first send after the release: %v", err)
			}
			var starts int
			s.db.QueryRow(`SELECT COUNT(*) FROM count_starts`).Scan(&starts)
			if starts != 1 {
				t.Fatalf("count_starts rows = %d, want only the key that held", starts)
			}
		})
	}
}

// A conversation at two bounds of different kinds: the release frees the
// one that held, and the next send can be held again by the other.
func TestReleaseThenHeldByAnotherKind(t *testing.T) {
	s, now := bounded(t, "a", "b")
	send(t, s, "a", SendRequest{To: []string{"b"}, Subject: "open", Text: "t"})
	// a sends 3 more to b: the pair stands at 4, the sender at 4
	for i := range 3 {
		send(t, s, "a", SendRequest{Conversation: "local:c1", To: []string{"b"}, Subject: "m" + string(rune('a'+i)), Text: "t"})
	}
	_, err := trySend(s, "a", SendRequest{Conversation: "local:c1", To: []string{"b"}, Subject: "fifth", Text: "t"})
	mustRefuse(t, err, "on_hold") // pair per minute
	// The release counts what is stored at its own microsecond or later, so
	// it comes a second after the sends that made the hold, as it would.
	*now = now.Add(time.Second)
	s.Release("local:c1", "operator")
	// the pair starts again; the sender's count (4) does not
	send(t, s, "a", SendRequest{Conversation: "local:c1", To: []string{"b"}, Subject: "fifth", Text: "t"})
	send(t, s, "a", SendRequest{Conversation: "local:c1", To: []string{"b"}, Subject: "sixth", Text: "t"})
	_, err = trySend(s, "a", SendRequest{Conversation: "local:c1", To: []string{"b"}, Subject: "seventh", Text: "t"})
	mustRefuse(t, err, "on_hold")
	h := held(t, s)
	if len(h) != 1 || h[0].Bound != "sender per minute" {
		t.Fatalf("held = %+v", h)
	}
	// One notice per hold, and one of the release, to a, whose send the
	// first hold refused.
	var subjects []string
	for _, m := range notices(t, s, "b") {
		subjects = append(subjects, m.Subject)
	}
	if !slices.Equal(subjects, []string{"conversation held", "conversation released", "conversation held"}) {
		t.Fatalf("notices = %q, want one per hold and one of the release", subjects)
	}
	var holds, released int
	s.db.QueryRow(`SELECT COUNT(*), COUNT(NULLIF(released_at, '')) FROM holds`).Scan(&holds, &released)
	if holds != 2 || released != 1 {
		t.Fatalf("records: %d holds, %d released", holds, released)
	}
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
	for i := range 5 {
		trySend(s, "a", SendRequest{To: []string{"b"}, Subject: "m" + string(rune('a'+i)), Text: "t", Conversation: map[bool]string{true: "", false: "local:c1"}[i == 0]})
	}
	s.Release("local:c1", "operator")
	notice := notices(t, s, "b")[0]
	_, err := trySend(s, "b", SendRequest{Conversation: "local:c1", ReplyTo: notice.Seq, Subject: "re", Text: "t"})
	if r := mustRefuse(t, err, "invalid"); r != "a reply to the service's notice names its recipients in to" {
		t.Fatalf("reason %q", r)
	}
	r := send(t, s, "b", SendRequest{Conversation: "local:c1", ReplyTo: notice.Seq, To: []string{"a"}, Subject: "re", Text: "t"})
	var depth int
	s.db.QueryRow(`SELECT depth FROM messages WHERE conv = 1 AND seq = ?`, r.Seq).Scan(&depth)
	if depth != 1 {
		t.Fatalf("a reply to the notice has depth %d", depth)
	}
}

// The hold, its notice and its record are one write: a failure between
// them leaves none, and the next send makes the whole hold.
func TestInterruptedHold(t *testing.T) {
	s, _ := bounded(t, "a", "b")
	for i := range 4 {
		trySend(s, "a", SendRequest{To: []string{"b"}, Subject: "m" + string(rune('a'+i)), Text: "t", Conversation: map[bool]string{true: "", false: "local:c1"}[i == 0]})
	}
	boom := errors.New("injected")
	s.fault = func(at string) error {
		if at == "hold" {
			return boom
		}
		return nil
	}
	_, err := trySend(s, "a", SendRequest{Conversation: "local:c1", To: []string{"b"}, Subject: "fifth", Text: "t"})
	if !errors.Is(err, boom) {
		t.Fatalf("send = %v, want the failure", err)
	}
	if count(t, s, "holds") != 0 || len(notices(t, s, "b")) != 0 {
		t.Fatal("a part of the hold was left")
	}
	s.fault = nil
	_, err = trySend(s, "a", SendRequest{Conversation: "local:c1", To: []string{"b"}, Subject: "fifth", Text: "t"})
	mustRefuse(t, err, "on_hold")
	if len(held(t, s)) != 1 || len(notices(t, s, "b")) != 1 {
		t.Fatal("the next send did not make the whole hold")
	}
}

// The hold is stored: a restart of the service keeps it.
func TestHoldSurvivesRestart(t *testing.T) {
	s, root := open(t)
	for _, n := range []string{"a", "b"} {
		register(t, s, n, "k-"+n)
		s.Claim(n, "k-"+n, "s-"+n, false)
	}
	s.unbounded = false
	for i := range 5 {
		trySend(s, "a", SendRequest{To: []string{"b"}, Subject: "m" + string(rune('a'+i)), Text: "t", Conversation: map[bool]string{true: "", false: "local:c1"}[i == 0]})
	}
	s.Close()
	s, err := Open(root)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	_, err = trySend(s, "b", SendRequest{Conversation: "local:c1", To: []string{"a"}, Subject: "after restart", Text: "t"})
	mustRefuse(t, err, "on_hold")
}

// A store written before version 4: its messages get depth 0, so a reply
// to one has depth 1; an empty store gets the column and the tables only.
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
	var maxDepth int
	s.db.QueryRow(`SELECT MAX(depth) FROM messages`).Scan(&maxDepth)
	if maxDepth != 0 {
		t.Fatalf("an existing message has depth %d", maxDepth)
	}
	r := send(t, s, "a", SendRequest{Conversation: "local:c1", ReplyTo: m.Seq, Subject: "new", Text: "t"}) // m is b's
	var depth int
	s.db.QueryRow(`SELECT depth FROM messages WHERE conv = 1 AND seq = ?`, r.Seq).Scan(&depth)
	if depth != 1 {
		t.Fatalf("a reply to an existing message has depth %d", depth)
	}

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
	_, err := trySend(s, "a", SendRequest{Conversation: "local:c1", To: []string{"b"}, Subject: "fifth", Text: "t"})
	mustRefuse(t, err, "on_hold") // pair per minute, with its notice
	if _, err := s.Release("local:c1", "operator"); err != nil {
		t.Fatal(err)
	}
	// four messages and the notice are in the minute; six more make ten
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

// A failure while counting a refused send rolls back: the caller gets the
// failure, never the refusal, and the count is unchanged.
func TestInterruptedRefusedCount(t *testing.T) {
	s, _ := bounded(t, "a", "b")
	for i := range 5 {
		trySend(s, "a", SendRequest{To: []string{"b"}, Subject: "m" + string(rune('a'+i)), Text: "t", Conversation: map[bool]string{true: "", false: "local:c1"}[i == 0]})
	}
	boom := errors.New("injected")
	s.fault = func(at string) error {
		if at == "refused" {
			return boom
		}
		return nil
	}
	_, err := trySend(s, "b", SendRequest{Conversation: "local:c1", To: []string{"a"}, Subject: "while held", Text: "t"})
	if !errors.Is(err, boom) {
		t.Fatalf("send = %v, want the failure", err)
	}
	if h := held(t, s); h[0].Refused != 1 {
		t.Fatalf("refused = %d after a failed count", h[0].Refused)
	}
	s.fault = nil
	_, err = trySend(s, "b", SendRequest{Conversation: "local:c1", To: []string{"a"}, Subject: "while held", Text: "t"})
	mustRefuse(t, err, "on_hold")
	if h := held(t, s); h[0].Refused != 2 {
		t.Fatalf("refused = %d", h[0].Refused)
	}
}

// A send stored in the same microsecond as the release counts: after the
// release, the bound's number of sends pass, the first at the release's own
// instant, and the next is held by the same bound. For each kind.
func TestSendAtTheReleaseInstantCounts(t *testing.T) {
	n := []string{"a", "b", "c", "d", "e"}
	cases := map[string]func(int) (string, string){
		"pair per minute":         func(int) (string, string) { return "a", "b" },
		"sender per minute":       func(i int) (string, string) { return "a", n[1+i%4] },
		"conversation per minute": func(i int) (string, string) { return n[i%5], n[(i+1)%5] },
	}
	for name, next := range cases {
		t.Run(name, func(t *testing.T) {
			s, now := bounded(t, n...)
			send(t, s, "a", SendRequest{To: []string{"b", "c", "d", "e"}, Subject: "open", Text: "t"})
			*now = now.Add(61 * time.Second)
			var err error
			for i := 0; err == nil; i++ {
				from, to := next(i)
				_, err = trySend(s, from, SendRequest{Conversation: "local:c1", To: []string{to}, Subject: "h" + string(rune('A'+i/26)) + string(rune('a'+i%26)), Text: "t"})
			}
			if h := held(t, s); len(h) != 1 || h[0].Bound != name {
				t.Fatalf("held = %+v", h)
			}
			// The hold stays until the sends that made it leave the minute,
			// so only the sends after the release are in any minute's count.
			*now = now.Add(61 * time.Second)
			if _, err := s.Release("local:c1", "operator"); err != nil {
				t.Fatal(err)
			}
			limit := boundNamed(name).Limit
			for i := range limit { // the first at the release's own instant
				from, to := next(i)
				if _, err := trySend(s, from, SendRequest{Conversation: "local:c1", To: []string{to}, Subject: "r" + string(rune('A'+i/26)) + string(rune('a'+i%26)), Text: "t"}); err != nil {
					t.Fatalf("send %d after the release: %v", i+1, err)
				}
				*now = now.Add(time.Second)
			}
			from, to := next(limit)
			_, err = trySend(s, from, SendRequest{Conversation: "local:c1", To: []string{to}, Subject: "over", Text: "t"})
			mustRefuse(t, err, "on_hold")
			if h := held(t, s); h[0].Bound != name {
				t.Fatalf("held again by %q, want %q", h[0].Bound, name)
			}
		})
	}
}

// A count at its number survives a restart: the next send after it is
// held.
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
	if len(held(t, s)) != 0 {
		t.Fatal("held before the restart")
	}
	s.Close()
	s, err := Open(root)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	_, err = trySend(s, "a", SendRequest{Conversation: "local:c1", To: []string{"b"}, Subject: "after restart", Text: "t"})
	mustRefuse(t, err, "on_hold")
}
