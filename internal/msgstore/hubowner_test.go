package msgstore

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"
)

// hubOwners is a hub store with a and b of hubOwner and x of hubOther,
// each claimed by "hs-NAME"; a's message to b opens hub:c1. It answers the
// claims' handles.
func hubOwners(t *testing.T) (*Store, map[string]string) {
	t.Helper()
	s, h, _ := hubOwnersAt(t)
	return s, h
}

// hubOwnersAt is hubOwners with a clock the test moves.
func hubOwnersAt(t *testing.T) (*Store, map[string]string, *time.Time) {
	t.Helper()
	s, _ := openHub(t)
	s.unbounded = true
	now := time.Date(2026, 12, 17, 9, 0, 0, 0, time.UTC)
	s.clock = func() time.Time { return now }
	h := claimHub(t, s, "a", "b")
	h["x"] = claimOther(t, s, "x")
	if _, err := s.HubSend("a", "hs-a", h["a"], hubOwner, SendRequest{To: []string{"b"}, Subject: "first", Text: "t", IdempotencyKey: "first"}); err != nil {
		t.Fatal(err)
	}
	return s, h, &now
}

// claimOther registers name for hubOther, sets its key and claims it with
// the session "hs-NAME"; it answers the handle.
func claimOther(t *testing.T, s *Store, name string) string {
	t.Helper()
	if _, err := s.HubRegister(name, "codex", "another owner's agent", hubOther.UserID, hubAdmin); err != nil {
		t.Fatal(err)
	}
	if _, err := s.HubSetKey(name, Digest(hubKey), hubOther); err != nil {
		t.Fatal(err)
	}
	c, err := s.HubClaim(name, hubKey, "hs-"+name, false, hubOther)
	if err != nil {
		t.Fatal(err)
	}
	return c.Handle
}

func countConversations(t *testing.T, s *Store) int {
	t.Helper()
	cs, err := s.Conversations()
	if err != nil {
		t.Fatal(err)
	}
	return len(cs)
}

// TestHubRecipientOfAnotherOwner holds section 2 of comment 910: a name of
// another owner is a name that is not registered, byte for byte, alone and
// beside a reachable recipient, in a new conversation and in an existing
// one; a disabled name of the owner is as locally.
func TestHubRecipientOfAnotherOwner(t *testing.T) {
	t.Run("alone in a new conversation: refused, nothing stored, the same bytes as a name never registered", func(t *testing.T) {
		s, h := hubOwners(t)
		before := countConversations(t, s)
		_, other := s.HubSend("a", "hs-a", h["a"], hubOwner, SendRequest{To: []string{"x"}, Subject: "s", Text: "t", IdempotencyKey: "k-x"})
		_, never := s.HubSend("a", "hs-a", h["a"], hubOwner, SendRequest{To: []string{"nobody"}, Subject: "s", Text: "t", IdempotencyKey: "k-n"})
		if refusalKind(other) != "undeliverable" || refusalKind(never) != "undeliverable" {
			t.Fatalf("refusals: %v / %v", other, never)
		}
		if got, want := other.Error(), strings.ReplaceAll(never.Error(), "nobody", "x"); got != want {
			t.Fatalf("another owner's name answers otherwise than one never registered:\n%s\n%s", got, want)
		}
		if n := countConversations(t, s); n != before {
			t.Fatalf("a refused send stored a conversation: %d, was %d", n, before)
		}
	})
	t.Run("beside a reachable recipient: stored, and marked as a name never registered", func(t *testing.T) {
		s, h := hubOwners(t)
		keyedHub(t, s, "c")
		m, err := s.HubSend("a", "hs-a", h["a"], hubOwner, SendRequest{To: []string{"b", "x", "nobody"}, Subject: "s", Text: "t", IdempotencyKey: "k-bx"})
		if err != nil {
			t.Fatal(err)
		}
		got := map[string]Recipient{}
		for _, r := range m.Recipients {
			got[r.Name] = r
		}
		if got["b"].Status != "accepted" || got["x"].Status != "undeliverable" || got["x"].Reason != "no name x is registered" ||
			got["x"].Reason != strings.ReplaceAll(got["nobody"].Reason, "nobody", "x") {
			t.Fatalf("recipients: %+v", m.Recipients)
		}
		c, err := s.ShowConversation(m.Conversation)
		if err != nil {
			t.Fatal(err)
		}
		for _, p := range c.Participants {
			if p.Name == "x" {
				t.Fatalf("another owner's name was admitted: %+v", c.Participants)
			}
		}
	})
	t.Run("in an existing conversation: the same text, never \"not a participant\"", func(t *testing.T) {
		s, h := hubOwners(t)
		for _, to := range [][]string{{"x"}, {"b", "x"}} {
			m, err := s.HubSend("a", "hs-a", h["a"], hubOwner, SendRequest{Conversation: "hub:c1", To: to, Subject: "s", Text: "t", IdempotencyKey: "k-c1-" + strings.Join(to, "-")})
			if len(to) == 1 {
				if refusalKind(err) != "undeliverable" || err.Error() != "no recipient can be reached, so nothing was stored: no name x is registered" {
					t.Fatalf("alone: %v", err)
				}
				continue
			}
			if err != nil {
				t.Fatal(err)
			}
			for _, r := range m.Recipients {
				if r.Name == "x" && (r.Status != "undeliverable" || r.Reason != "no name x is registered") {
					t.Fatalf("beside b: %+v", r)
				}
			}
		}
	})
	t.Run("a disabled name of the owner: as locally", func(t *testing.T) {
		s, h := hubOwners(t)
		keyedHub(t, s, "d")
		if _, err := s.HubSetState("d", "disabled", hubAdmin); err != nil {
			t.Fatal(err)
		}
		m, err := s.HubSend("a", "hs-a", h["a"], hubOwner, SendRequest{To: []string{"b", "d"}, Subject: "s", Text: "t", IdempotencyKey: "k-d"})
		if err != nil {
			t.Fatal(err)
		}
		for _, r := range m.Recipients {
			if r.Name == "d" && (r.Status != "undeliverable" || r.Reason != "the name d is disabled") {
				t.Fatalf("disabled: %+v", r)
			}
		}
	})
}

// TestHubConversationOfAnotherOwner holds point (b) of comment 910: a
// conversation of another owner answers as one that does not exist, in a
// send, a read, a thread, a search by conversation and a search's after; a
// name of the same owner that is not admitted keeps "not a participant".
func TestHubConversationOfAnotherOwner(t *testing.T) {
	s, h := hubOwners(t)
	// hub:c2 does not exist: its answers, with the number changed, are what
	// another owner's name must get for hub:c1.
	absent := func(err error) string { return strings.ReplaceAll(err.Error(), "hub:c2", "hub:c1") }
	calls := map[string]func(conv string) error{
		"a send into it": func(conv string) error {
			_, err := s.HubSend("x", "hs-x", h["x"], hubOther, SendRequest{Conversation: conv, To: []string{"a"}, Subject: "s", Text: "t", IdempotencyKey: "k-" + conv})
			return err
		},
		"a reply in it": func(conv string) error {
			_, err := s.HubSend("x", "hs-x", h["x"], hubOther, SendRequest{Conversation: conv, ReplyTo: 1, Subject: "s", Text: "t", IdempotencyKey: "r-" + conv})
			return err
		},
		"the read of a message": func(conv string) error {
			_, err := s.HubFind("x", "hs-x", h["x"], hubOther, FindRequest{Message: conv + "#1"})
			return err
		},
		"a thread with after": func(conv string) error {
			_, err := s.HubFind("x", "hs-x", h["x"], hubOther, FindRequest{Conversation: conv, Seq: 1, Thread: true, After: conv + "#1"})
			return err
		},
		"a search by conversation": func(conv string) error {
			_, err := s.HubFind("x", "hs-x", h["x"], hubOther, FindRequest{Conversation: conv})
			return err
		},
	}
	for label, call := range calls {
		t.Run(label, func(t *testing.T) {
			got, want := call("hub:c1"), call("hub:c2")
			if refusalKind(got) != "not_found" || refusalKind(want) != "not_found" || got.Error() != absent(want) {
				t.Fatalf("another owner's conversation: %v; one that does not exist: %v", got, want)
			}
		})
	}
	t.Run("a search's after names a message of another owner's conversation", func(t *testing.T) {
		got := func(addr string) error {
			_, err := s.HubFind("x", "hs-x", h["x"], hubOther, FindRequest{Text: "first", After: addr})
			return err
		}
		a, b := got("hub:c1#1"), got("hub:c2#1")
		if refusalKind(a) != "not_found" || a.Error() != absent(b) {
			t.Fatalf("after: %v / %v", a, b)
		}
	})
	t.Run("a search without a conversation shows nothing of it", func(t *testing.T) {
		th, err := s.HubFind("x", "hs-x", h["x"], hubOther, FindRequest{Text: "first"})
		if err != nil || len(th.Messages) != 0 {
			t.Fatalf("%+v, %v", th, err)
		}
	})
	t.Run("a name of the same owner that is not admitted keeps its answer", func(t *testing.T) {
		keyedHub(t, s, "c")
		hc, err := s.HubClaim("c", hubKey, "hs-c", false, hubOwner)
		if err != nil {
			t.Fatal(err)
		}
		_, err = s.HubFind("c", "hs-c", hc.Handle, hubOwner, FindRequest{Message: "hub:c1#1"})
		if refusalKind(err) != "not_admitted" || !strings.HasPrefix(err.Error(), "hub:c is not a participant of hub:c1") {
			t.Fatalf("%v", err)
		}
	})
}

// TestHubAdmitByOwner holds section 3 of comment 909 with point (a) of
// comment 910: the owner of a conversation is its creator's owner, also
// when every name was removed; another owner's name without its owner's
// right is refused, naming the reason (H4); a name never registered is
// refused as unknown.
func TestHubAdmitByOwner(t *testing.T) {
	s, _ := hubOwners(t)
	keyedHub(t, s, "c")
	if _, err := s.HubAdmit("hub:c1", "x", false, hubAdmin); refusalKind(err) != "invalid" ||
		err.Error() != "the name hub:x belongs to another hub user than hub:c1's, and its owner gave hub:a no right to write to it" {
		t.Fatalf("another owner's name: %v", err)
	}
	if _, err := s.HubAdmit("hub:c1", "nobody", false, hubAdmin); refusalKind(err) != "not_found" || err.Error() != "no name nobody is registered" {
		t.Fatalf("a name never registered: %v", err)
	}
	if _, err := s.HubAdmit("local:c1", "c", false, hubAdmin); refusalKind(err) != "invalid" || !strings.Contains(err.Error(), "this hub knows only") {
		t.Fatalf("a local address: %v", err)
	}
	c, err := s.HubAdmit("c1", "hub:c", true, hubAdmin)
	if err != nil {
		t.Fatal(err)
	}
	if c.Participants[len(c.Participants)-1].FromSeq != 1 {
		t.Fatalf("with history: %+v", c.Participants)
	}
	for _, n := range []string{"a", "b", "c"} {
		if _, err := s.HubRemove("hub:c1", n, hubAdmin); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.HubAdmit("hub:c1", "x", false, hubAdmin); refusalKind(err) != "invalid" || !strings.Contains(err.Error(), "belongs to another hub user") {
		t.Fatalf("every name removed, then another owner's: %v", err)
	}
	c, err = s.HubAdmit("hub:c1", "b", false, hubAdmin)
	if err != nil {
		t.Fatal(err)
	}
	if len(c.Participants) != 1 || c.Participants[0].Name != "b" || c.Participants[0].FromSeq != 2 {
		t.Fatalf("admitted again without history: %+v", c.Participants)
	}
	if _, err := s.HubAdmit("hub:c1", "b", false, hubAdmin); refusalKind(err) != "exists" {
		t.Fatalf("admitted twice: %v", err)
	}
	if _, err := s.HubRemove("hub:c1", "x", hubAdmin); refusalKind(err) != "not_found" || err.Error() != "hub:x is not a participant of hub:c1" {
		t.Fatalf("remove another owner's name: %v", err)
	}
	if _, err := s.HubAdmit("hub:c9", "b", false, hubAdmin); refusalKind(err) != "not_found" || err.Error() != "no conversation hub:c9" {
		t.Fatalf("a conversation that does not exist: %v", err)
	}
}

// TestHubActorRecorded holds section 4 of comment 909: an admission, a
// removal and a release on the hub record the administrator's credential,
// never the local operator.
func TestHubActorRecorded(t *testing.T) {
	s, h := hubOwners(t)
	keyedHub(t, s, "c")
	if _, err := s.HubAdmit("hub:c1", "c", false, hubAdmin); err != nil {
		t.Fatal(err)
	}
	if _, err := s.HubRemove("hub:c1", "c", hubAdmin); err != nil {
		t.Fatal(err)
	}
	hd, err := s.HubReleaseHold("hub:c1", holdC1(t, s, h), hubAdmin)
	if err != nil {
		t.Fatal(err)
	}
	c, err := s.ShowConversation("hub:c1")
	if err != nil {
		t.Fatal(err)
	}
	var actors []string
	for _, a := range c.Admissions {
		if a.Name == "c" {
			actors = append(actors, a.Action+" by "+a.Actor)
		}
	}
	if strings.Join(actors, ", ") != "added by admin env, removed by admin env" {
		t.Fatalf("admissions: %v", actors)
	}
	var by string
	if err := s.db.QueryRow(`SELECT released_by FROM holds WHERE conv = 1`).Scan(&by); err != nil || by != "admin env" {
		t.Fatalf("release recorded by %q, %v", by, err)
	}
	if hd.ReleasedAt == "" {
		t.Fatalf("release: %+v", hd)
	}
}

// holdC1 holds hub:c1 at the pair's bound (4 a minute): seven sends of a
// to b in one minute of the store's clock, the fifth held. It answers the
// hold's number.
func holdC1(t *testing.T, s *Store, h map[string]string) int64 {
	t.Helper()
	s.unbounded = false
	defer func() { s.unbounded = true }()
	var last error
	for i := 0; i < 7; i++ {
		_, last = s.HubSend("a", "hs-a", h["a"], hubOwner, SendRequest{Conversation: "hub:c1", To: []string{"b"}, Subject: fmt.Sprintf("burst %d", i), Text: "t", IdempotencyKey: fmt.Sprintf("burst-%d", i)})
	}
	if refusalKind(last) != "on_hold" {
		t.Fatalf("the seventh send: %v", last)
	}
	held, err := s.Held()
	if err != nil || len(held) != 1 || held[0].Conversation != "hub:c1" || held[0].By != "hub:a" || held[0].Number == 0 {
		t.Fatalf("held: %+v, %v", held, err)
	}
	return held[0].Number
}

// TestHubHoldAndRelease holds section 5 of comment 909 with the row added
// in comment 910: the hold's refusal and notice in the hub's texts, the
// release once, its notice to the names the hold refused, and a send after
// it counted from the release.
func TestHubHoldAndRelease(t *testing.T) {
	s, h, now := hubOwnersAt(t)
	n := holdC1(t, s, h)
	_, err := s.HubSend("a", "hs-a", h["a"], hubOwner, SendRequest{Conversation: "hub:c1", To: []string{"b"}, Subject: "while held", Text: "t", IdempotencyKey: "held-1"})
	if refusalKind(err) != "on_hold" || !strings.Contains(err.Error(), "the hub's administrator releases it with `aimem conversations hub release hub:c1 --hold N`, N from `aimem conversations hub held`") || strings.Contains(err.Error(), "local") || strings.Contains(err.Error(), fmt.Sprintf("--hold %d", n)) {
		t.Fatalf("while held: %v", err)
	}
	d, err := s.HubDeliver("b", "hs-b", h["b"], hubOwner, DeliverRequest{Point: PointPrompt}, "f-held")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Count(d.Text, "aimem conversations hub release hub:c1 --hold N") != 1 || strings.Contains(d.Text, fmt.Sprintf("--hold %d", n)) || strings.Contains(d.Text, "local:") || strings.Contains(d.Text, "this machine") {
		t.Fatalf("the hold's notice: %q", d.Text)
	}
	// A second on: a message stored in the release's own microsecond counts.
	*now = now.Add(time.Second)
	if _, err := s.HubReleaseHold("hub:c1", n, hubAdmin); err != nil {
		t.Fatal(err)
	}
	if _, err := s.HubReleaseHold("hub:c1", n, hubAdmin); refusalKind(err) != "not_found" || !strings.HasPrefix(err.Error(), fmt.Sprintf("the hold %d of hub:c1 is not held: it was released at ", n)) {
		t.Fatalf("a second release: %v", err)
	}
	var count int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM holds WHERE conv = 1 AND released_by = 'admin env'`).Scan(&count); err != nil || count != 1 {
		t.Fatalf("release records: %d, %v", count, err)
	}
	if _, err := s.HubReleaseHold("hub:c9", n, hubAdmin); refusalKind(err) != "not_found" || err.Error() != "no conversation hub:c9" {
		t.Fatalf("a conversation that does not exist: %v", err)
	}
	// a's sends were refused while held: the release's notice reaches it,
	// in the hub's texts.
	d, err = s.HubDeliver("a", "hs-a", h["a"], hubOwner, DeliverRequest{Point: PointPrompt}, "f-released")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(d.Text, "This conversation is released") || !strings.Contains(d.Text, "hub:c1") || strings.Contains(d.Text, "local:") || strings.Contains(d.Text, "this machine") {
		t.Fatalf("the release's notice: %q", d.Text)
	}
	// The pair's count starts from the release: a second later, in the same
	// minute as the four sends that reached it, a send passes.
	*now = now.Add(time.Second)
	s.unbounded = false
	if _, err := s.HubSend("a", "hs-a", h["a"], hubOwner, SendRequest{Conversation: "hub:c1", To: []string{"b"}, Subject: "after", Text: "t", IdempotencyKey: "after"}); err != nil {
		t.Fatalf("a send after the release: %v", err)
	}
	t.Run("a new conversation at the pair's bound is refused without a hold", func(t *testing.T) {
		*now = now.Add(2 * time.Hour)
		for i := 0; i < 4; i++ {
			if _, err := s.HubSend("a", "hs-a", h["a"], hubOwner, SendRequest{To: []string{"b"}, Subject: fmt.Sprintf("new %d", i), Text: "t", IdempotencyKey: fmt.Sprintf("new-%d", i)}); err != nil {
				t.Fatalf("new %d: %v", i, err)
			}
		}
		_, err := s.HubSend("a", "hs-a", h["a"], hubOwner, SendRequest{To: []string{"b"}, Subject: "new 4", Text: "t", IdempotencyKey: "new-4"})
		if refusalKind(err) != "bound" || !strings.HasPrefix(err.Error(), "hub:a reached the bound pair per minute (4)") {
			t.Fatalf("a new conversation at the bound: %v", err)
		}
		if held, _ := s.Held(); len(held) != 0 {
			t.Fatalf("a hold for a new conversation: %+v", held)
		}
	})
}

// TestHubReleaseBoundToItsHold is the external review's return 1 on #500:
// the same release again, after a lost answer, with a new hold at another
// bound in between. The new hold stays open, its count is not started
// again, and there is one notice of a release. A hold of another
// conversation, a number that does not exist and no number are refused,
// and no hold is touched.
func TestHubReleaseBoundToItsHold(t *testing.T) {
	s, h, now := hubOwnersAt(t)
	first := holdC1(t, s, h)
	*now = now.Add(time.Second)
	if _, err := s.HubReleaseHold("hub:c1", first, hubAdmin); err != nil {
		t.Fatal(err)
	}
	// In the same minute a sends on: the pair's count started again at the
	// release, the sender's did not, so a's sends reach the sender's bound.
	s.unbounded = false
	var last error
	for i := 0; i < 6 && refusalKind(last) != "on_hold"; i++ {
		_, last = s.HubSend("a", "hs-a", h["a"], hubOwner, SendRequest{Conversation: "hub:c1", To: []string{"b"}, Subject: fmt.Sprintf("more %d", i), Text: "t", IdempotencyKey: fmt.Sprintf("more-%d", i)})
	}
	s.unbounded = true
	held, err := s.Held()
	if err != nil || len(held) != 1 || held[0].Number == first || held[0].Bound != "sender per minute" {
		t.Fatalf("the new hold: %+v, %v (last send: %v)", held, err, last)
	}
	second := held[0].Number
	starts := func() int {
		var n int
		if err := s.db.QueryRow(`SELECT COUNT(*) FROM count_starts WHERE kind = (SELECT kind FROM holds WHERE id = ?)`, second).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	before := starts()
	// The first release again: refused, saying the first release stands.
	_, err = s.HubReleaseHold("hub:c1", first, hubAdmin)
	if refusalKind(err) != "not_found" || !strings.HasPrefix(err.Error(), fmt.Sprintf("the hold %d of hub:c1 is not held: it was released at ", first)) {
		t.Fatalf("the first release again: %v", err)
	}
	if _, err := s.HubSend("b", "hs-b", h["b"], hubOwner, SendRequest{Conversation: "hub:c1", To: []string{"a"}, Subject: "while held", Text: "t", IdempotencyKey: "b-held"}); refusalKind(err) != "on_hold" {
		t.Fatalf("a send while the new hold is open: %v", err)
	}
	if held, _ := s.Held(); len(held) != 1 || held[0].Number != second || held[0].ReleasedAt != "" {
		t.Fatalf("the new hold after the repeated release: %+v", held)
	}
	if after := starts(); after != before {
		t.Fatalf("the new hold's count started again: %d to %d", before, after)
	}
	var notices int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM messages WHERE conv = 1 AND sender = ? AND retry_key LIKE 'release-%'`, ServiceSender).Scan(&notices); err != nil || notices != 1 {
		t.Fatalf("notices of a release: %d, %v", notices, err)
	}
	// Another conversation, a number that does not exist, no number.
	if _, err := s.HubSend("a", "hs-a", h["a"], hubOwner, SendRequest{To: []string{"b"}, Subject: "c2", Text: "t", IdempotencyKey: "c2"}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.HubReleaseHold("hub:c2", second, hubAdmin); refusalKind(err) != "not_found" || err.Error() != fmt.Sprintf("hub:c2 has no open hold %d", second) {
		t.Fatalf("a hold of another conversation: %v", err)
	}
	if _, err := s.HubReleaseHold("hub:c1", 999, hubAdmin); refusalKind(err) != "not_found" || err.Error() != "hub:c1 has no open hold 999" {
		t.Fatalf("a number that does not exist: %v", err)
	}
	for _, n := range []int64{0, -1} {
		if _, err := s.HubReleaseHold("hub:c1", n, hubAdmin); refusalKind(err) != "invalid" || err.Error() != "give the number of the hold to release; `aimem conversations hub held` shows it" {
			t.Fatalf("number %d: %v", n, err)
		}
	}
	if held, _ := s.Held(); len(held) != 1 || held[0].Number != second {
		t.Fatalf("a refusal touched a hold: %+v", held)
	}
	// The new hold's own release ends it.
	if hd, err := s.HubReleaseHold("hub:c1", second, hubAdmin); err != nil || hd.Number != second || hd.ReleasedAt == "" {
		t.Fatalf("the new hold's release: %+v, %v", hd, err)
	}
}

// TestLocalHoldHasNoNumber: the number is the hub's. A local listing and a
// local release leave it out of their JSON, so the local answers stay byte
// for byte.
func TestLocalHoldHasNoNumber(t *testing.T) {
	s, now := bounded(t, "a", "b")
	send(t, s, "a", SendRequest{To: []string{"b"}, Subject: "open", Text: "t"})
	for i := range 3 {
		send(t, s, "a", SendRequest{Conversation: "local:c1", To: []string{"b"}, Subject: fmt.Sprint(i), Text: "t"})
	}
	_, err := trySend(s, "a", SendRequest{Conversation: "local:c1", To: []string{"b"}, Subject: "fifth", Text: "t"})
	mustRefuse(t, err, "on_hold")
	h := held(t, s)
	*now = now.Add(time.Second)
	r, err := s.Release("local:c1", "operator")
	if err != nil {
		t.Fatal(err)
	}
	for _, v := range []Hold{h[0], r} {
		raw, _ := json.Marshal(v)
		if v.Number != 0 || strings.Contains(string(raw), `"hold"`) {
			t.Fatalf("a local hold: %s", raw)
		}
	}
}
