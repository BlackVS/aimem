package msgstore

import (
	"errors"
	"strings"
	"testing"
)

// sendToX is a's send to x alone in a new conversation.
func sendToX(s *Store, h map[string]string, key string) (Message, error) {
	return s.HubSend("a", "hs-a", h["a"], hubOwner, SendRequest{To: []string{"x"}, Subject: "s", Text: "t", IdempotencyKey: key})
}

// TestRightSendTable holds A1 of comment 925: without a right every state
// of another owner's name answers as a name never registered, byte for
// byte; with the right the message is accepted, and a disabled name is
// said to be disabled.
func TestRightSendTable(t *testing.T) {
	states := map[string]func(t *testing.T, s *Store, h map[string]string){
		"active, held": func(*testing.T, *Store, map[string]string) {},
		"active, free": func(t *testing.T, s *Store, h map[string]string) {
			if _, err := s.HubRelease("x", hubKey, "hs-x", hubOther); err != nil {
				t.Fatal(err)
			}
		},
		"active, key revoked": func(t *testing.T, s *Store, h map[string]string) {
			if _, err := s.HubRevokeKey("x", hubOther); err != nil {
				t.Fatal(err)
			}
		},
		"disabled": func(t *testing.T, s *Store, h map[string]string) {
			if _, err := s.HubSetState("x", "disabled", hubAdmin); err != nil {
				t.Fatal(err)
			}
		},
	}
	for label, set := range states {
		t.Run(label+", no right", func(t *testing.T) {
			s, h := hubOwners(t)
			set(t, s, h)
			before := countConversations(t, s)
			_, got := sendToX(s, h, "k")
			_, never := s.HubSend("a", "hs-a", h["a"], hubOwner, SendRequest{To: []string{"nobody"}, Subject: "s", Text: "t", IdempotencyKey: "k2"})
			if got == nil || got.Error() != strings.ReplaceAll(never.Error(), "nobody", "x") {
				t.Fatalf("%v\n%v", got, never)
			}
			if countConversations(t, s) != before {
				t.Fatal("a refused send stored a conversation")
			}
		})
		t.Run(label+", with the right", func(t *testing.T) {
			s, h := hubOwners(t)
			if _, err := s.HubAllow("x", "a", hubOther); err != nil {
				t.Fatal(err)
			}
			set(t, s, h)
			m, err := sendToX(s, h, "k")
			if label == "disabled" {
				// As for a disabled name of the sender's owner: reached,
				// and marked undeliverable with H2's reason.
				if err != nil || m.Recipients[0].Status != "undeliverable" || m.Recipients[0].Reason != "the name x is disabled" {
					t.Fatalf("%+v %v", m, err)
				}
				return
			}
			if err != nil || m.Recipients[0].Status != "pending" && m.Recipients[0].Status != "accepted" {
				t.Fatalf("%+v %v", m, err)
			}
		})
	}
}

// TestReplyPath holds comment 926: a name replies without a right of its
// own inside a conversation the other side opened, reads it, and keeps
// doing so after the right it was reached by is withdrawn; the opener
// needs the right for each send.
func TestReplyPath(t *testing.T) {
	s, h := hubOwners(t)
	if _, err := s.HubAllow("x", "a", hubOther); err != nil {
		t.Fatal(err)
	}
	m, err := sendToX(s, h, "open")
	if err != nil {
		t.Fatal(err)
	}
	conv := m.Conversation
	if _, err := s.HubSend("x", "hs-x", h["x"], hubOther, SendRequest{Conversation: conv, ReplyTo: m.Seq, Subject: "re", Text: "yes", IdempotencyKey: "r1"}); err != nil {
		t.Fatalf("the reply: %v", err)
	}
	for label, req := range map[string]FindRequest{
		"read":   {Message: m.Address},
		"thread": {Conversation: conv, Seq: m.Seq, Thread: true},
		"search": {Conversation: conv},
	} {
		if _, err := s.HubFind("x", "hs-x", h["x"], hubOther, req); err != nil {
			t.Fatalf("x's %s: %v", label, err)
		}
	}
	// x has no right to a: outside this conversation a is not there.
	if _, err := s.HubSend("x", "hs-x", h["x"], hubOther, SendRequest{To: []string{"a"}, Subject: "s", Text: "t", IdempotencyKey: "new"}); refusalKind(err) != "undeliverable" {
		t.Fatalf("x's new conversation with a: %v", err)
	}
	if err := s.HubDisallow("x", "a", hubOther); err != nil {
		t.Fatal(err)
	}
	_, err = s.HubSend("a", "hs-a", h["a"], hubOwner, SendRequest{Conversation: conv, To: []string{"x"}, Subject: "s", Text: "t", IdempotencyKey: "after"})
	if refusalKind(err) != "undeliverable" || !strings.Contains(err.Error(), "no name x is registered") {
		t.Fatalf("a's send after the withdrawal: %v", err)
	}
	if _, err := s.HubSend("x", "hs-x", h["x"], hubOther, SendRequest{Conversation: conv, To: []string{"a"}, Subject: "s", Text: "t", IdempotencyKey: "r2"}); err != nil {
		t.Fatalf("x's reply after the withdrawal: %v", err)
	}
}

// TestReplyGate: another owner's name that is not admitted now answers
// "no conversation" in every call, byte for byte as a conversation that
// does not exist: removed by the administrator (the newest row of its
// admissions says removed), and never admitted (its send was refused, so
// no row was written).
func TestReplyGate(t *testing.T) {
	calls := func(s *Store, h map[string]string) map[string]func(conv string) error {
		return map[string]func(conv string) error{
			"send": func(conv string) error {
				_, err := s.HubSend("x", "hs-x", h["x"], hubOther, SendRequest{Conversation: conv, To: []string{"a"}, Subject: "s", Text: "t", IdempotencyKey: "k-" + conv})
				return err
			},
			"read": func(conv string) error {
				_, err := s.HubFind("x", "hs-x", h["x"], hubOther, FindRequest{Message: conv + "#1"})
				return err
			},
			"thread": func(conv string) error {
				_, err := s.HubFind("x", "hs-x", h["x"], hubOther, FindRequest{Conversation: conv, Seq: 1, Thread: true})
				return err
			},
			"search": func(conv string) error {
				_, err := s.HubFind("x", "hs-x", h["x"], hubOther, FindRequest{Conversation: conv})
				return err
			},
		}
	}
	check := func(t *testing.T, s *Store, h map[string]string, conv string) {
		t.Helper()
		for label, call := range calls(s, h) {
			got, want := call(conv), call("hub:c99")
			if refusalKind(got) != "not_found" || want == nil || got.Error() != strings.ReplaceAll(want.Error(), "hub:c99", conv) {
				t.Errorf("%s: %v; a conversation that does not exist: %v", label, got, want)
			}
		}
	}
	t.Run("removed by the administrator", func(t *testing.T) {
		s, h := hubOwners(t)
		if _, err := s.HubAllow("x", "a", hubOther); err != nil {
			t.Fatal(err)
		}
		m, err := sendToX(s, h, "open")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.HubRemove(m.Conversation, "x", hubAdmin); err != nil {
			t.Fatal(err)
		}
		check(t, s, h, m.Conversation)
		th, err := s.HubFind("x", "hs-x", h["x"], hubOther, FindRequest{Text: "t"})
		if err != nil || len(th.Messages) != 0 {
			t.Fatalf("a search without a conversation: %+v %v", th, err)
		}
	})
	// The external review's blocker of return 1: a retry of a reply
	// accepted before the removal, with the same key and content, answers
	// as a conversation that does not exist, byte for byte.
	t.Run("a retry of a reply accepted before the removal", func(t *testing.T) {
		s, h := hubOwners(t)
		if _, err := s.HubAllow("x", "a", hubOther); err != nil {
			t.Fatal(err)
		}
		m, err := sendToX(s, h, "open")
		if err != nil {
			t.Fatal(err)
		}
		send := func(conv, key string) error {
			_, err := s.HubSend("x", "hs-x", h["x"], hubOther, SendRequest{Conversation: conv, ReplyTo: 1, Subject: "re", Text: "the reply", IdempotencyKey: key})
			return err
		}
		reply := func(conv string) error { return send(conv, "r1") }
		if err := reply(m.Conversation); err != nil {
			t.Fatal(err)
		}
		if _, err := s.HubRemove(m.Conversation, "x", hubAdmin); err != nil {
			t.Fatal(err)
		}
		got, want := reply(m.Conversation), send("hub:c99", "fresh")
		if refusalKind(got) != "not_found" || want == nil || got.Error() != strings.ReplaceAll(want.Error(), "hub:c99", m.Conversation) {
			t.Fatalf("the retry: %v; a conversation that does not exist: %v", got, want)
		}
		// Admitted again, the retry reads its message from the new
		// admission only, as before H4.
		if _, err := s.HubAdmit(m.Conversation, "x", false, hubAdmin); err != nil {
			t.Fatal(err)
		}
		if err := reply(m.Conversation); refusalKind(err) != "not_found" || !strings.Contains(err.Error(), "no message") {
			t.Fatalf("the retry after the admit: %v", err)
		}
	})
	t.Run("never admitted", func(t *testing.T) {
		s, h := hubOwners(t)
		m, err := s.HubSend("a", "hs-a", h["a"], hubOwner, SendRequest{To: []string{"b", "x"}, Subject: "s", Text: "t", IdempotencyKey: "open"})
		if err != nil {
			t.Fatal(err)
		}
		check(t, s, h, m.Conversation)
	})
}

// A new conversation's names of more than two hub users are refused
// whole, nothing stored; two are accepted (the owner's decision on P2,
// comment 927).
func TestThirdOwnerRefused(t *testing.T) {
	s, h := hubOwners(t)
	if _, err := s.HubRegister("z", "codex", "a third owner's agent", hubThird.UserID, hubAdmin); err != nil {
		t.Fatal(err)
	}
	if _, err := s.HubAllow("x", "a", hubOther); err != nil {
		t.Fatal(err)
	}
	if _, err := s.HubAllow("z", "a", hubThird); err != nil {
		t.Fatal(err)
	}
	before := countConversations(t, s)
	_, err := s.HubSend("a", "hs-a", h["a"], hubOwner, SendRequest{To: []string{"x", "z", "b"}, Subject: "s", Text: "t", IdempotencyKey: "three"})
	if refusalKind(err) != "invalid" || err.Error() != "a new hub conversation's names belong to at most two hub users; send to these recipients in separate conversations" {
		t.Fatalf("%v", err)
	}
	if countConversations(t, s) != before {
		t.Fatal("the refused send stored a conversation")
	}
	if _, err := s.HubSend("a", "hs-a", h["a"], hubOwner, SendRequest{To: []string{"x", "b"}, Subject: "s", Text: "t", IdempotencyKey: "two"}); err != nil {
		t.Fatalf("two owners: %v", err)
	}
}

// A4: a send whose read of the rights fails ends with an error, never an
// accept, and stores nothing.
func TestSendRightsReadFails(t *testing.T) {
	s, h := hubOwners(t)
	if _, err := s.db.Exec(`DROP TABLE rights`); err != nil {
		t.Fatal(err)
	}
	before := countConversations(t, s)
	_, err := sendToX(s, h, "k")
	var r *Refusal
	if err == nil || errors.As(err, &r) {
		t.Fatalf("%v", err)
	}
	if countConversations(t, s) != before {
		t.Fatal("stored")
	}
	// The administrator's admit reads the same table: an error, nothing
	// admitted.
	if _, err := s.HubAdmit("hub:c1", "x", false, hubAdmin); err == nil || errors.As(err, &r) {
		t.Fatalf("the admit: %v", err)
	}
}

// A5: give and withdraw against a send, in each order. The store's write
// transactions are IMMEDIATE, so the calls are serialized and each order
// is these calls one after another.
func TestRightOrders(t *testing.T) {
	s, h := hubOwners(t)
	if _, err := sendToX(s, h, "1"); refusalKind(err) != "undeliverable" {
		t.Fatalf("the send, then the give: %v", err)
	}
	if _, err := s.HubAllow("x", "a", hubOther); err != nil {
		t.Fatal(err)
	}
	m, err := sendToX(s, h, "2")
	if err != nil {
		t.Fatalf("the give, then the send: %v", err)
	}
	if err := s.HubDisallow("x", "a", hubOther); err != nil {
		t.Fatal(err)
	}
	if th, err := s.HubFind("x", "hs-x", h["x"], hubOther, FindRequest{Message: m.Address}); err != nil || len(th.Messages) == 0 {
		t.Fatalf("the send, then the withdrawal: the message stays: %+v %v", th, err)
	}
	if _, err := sendToX(s, h, "3"); refusalKind(err) != "undeliverable" {
		t.Fatalf("the withdrawal, then the send: %v", err)
	}
}

// The administrator's admit (H4, A4 and comment 927): another owner's name
// under that owner's right to the creator is admitted; without it, or as a
// third hub user's name, it is refused with the reason, nothing admitted.
func TestAdmitRule(t *testing.T) {
	s, _ := hubOwners(t) // hub:c1 is a's, with a and b
	if _, err := s.HubRegister("z", "codex", "a third owner's agent", hubThird.UserID, hubAdmin); err != nil {
		t.Fatal(err)
	}
	participantsOf := func() int {
		c, err := s.HubAdmit("hub:c1", "a", false, hubAdmin)
		if refusalKind(err) != "exists" {
			t.Fatalf("%+v %v", c, err)
		}
		cs, _ := s.Conversations()
		for _, c := range cs {
			if c.Address == "hub:c1" {
				return len(c.Participants)
			}
		}
		return -1
	}
	n := participantsOf()
	if _, err := s.HubAdmit("hub:c1", "x", false, hubAdmin); err == nil || err.Error() != "the name hub:x belongs to another hub user than hub:c1's, and its owner gave hub:a no right to write to it" {
		t.Fatalf("no right: %v", err)
	}
	// A right to another name of a's owner is not a right to the creator.
	if _, err := s.HubAllow("x", "b", hubOther); err != nil {
		t.Fatal(err)
	}
	if _, err := s.HubAdmit("hub:c1", "x", false, hubAdmin); refusalKind(err) != "invalid" {
		t.Fatalf("a right to b, not a: %v", err)
	}
	if participantsOf() != n {
		t.Fatal("a refused admit admitted")
	}
	if _, err := s.HubAllow("x", "a", hubOther); err != nil {
		t.Fatal(err)
	}
	if _, err := s.HubAdmit("hub:c1", "x", false, hubAdmin); err != nil {
		t.Fatalf("under the right: %v", err)
	}
	if _, err := s.HubAllow("z", "a", hubThird); err != nil {
		t.Fatal(err)
	}
	if _, err := s.HubAdmit("hub:c1", "z", false, hubAdmin); err == nil || err.Error() != "a hub conversation's names belong to at most two hub users, and hub:z would add a third to hub:c1" {
		t.Fatalf("a third hub user: %v", err)
	}
	// Over the conversation's life (found by the architect's break-it, F2):
	// with x removed, what x wrote stays, so z of a third hub user is
	// refused still, with history and without; x comes back under its right.
	if _, err := s.HubRemove("hub:c1", "x", hubAdmin); err != nil {
		t.Fatal(err)
	}
	for _, history := range []bool{true, false} {
		if _, err := s.HubAdmit("hub:c1", "z", history, hubAdmin); err == nil || !strings.Contains(err.Error(), "would add a third") {
			t.Fatalf("z after x's removal (history %v): %v", history, err)
		}
	}
	if _, err := s.HubAdmit("hub:c1", "x", false, hubAdmin); err != nil {
		t.Fatalf("x back under its right: %v", err)
	}
}

// F2 of the architect's break-it: a third hub user never reads another
// owner's text through a remove and an admit with history.
func TestThirdOwnerNeverReadsTheSecond(t *testing.T) {
	s, h := hubOwners(t)
	if _, err := s.HubRegister("z", "codex", "a third owner's agent", hubThird.UserID, hubAdmin); err != nil {
		t.Fatal(err)
	}
	if _, err := s.HubAllow("x", "a", hubOther); err != nil {
		t.Fatal(err)
	}
	if _, err := s.HubAllow("z", "a", hubThird); err != nil {
		t.Fatal(err)
	}
	m, err := sendToX(s, h, "open")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.HubSend("x", "hs-x", h["x"], hubOther, SendRequest{Conversation: m.Conversation, ReplyTo: m.Seq, Subject: "re", Text: "SECRET-OF-X", IdempotencyKey: "r"}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.HubRemove(m.Conversation, "x", hubAdmin); err != nil {
		t.Fatal(err)
	}
	if _, err := s.HubAdmit(m.Conversation, "z", true, hubAdmin); err == nil || !strings.Contains(err.Error(), "would add a third") {
		t.Fatalf("z with history: %v", err)
	}
	var n int
	if err := s.db.QueryRow(`SELECT count(*) FROM admissions WHERE name = 'z'`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("z has %d admission rows (%v)", n, err)
	}
}

// F1 of the architect's break-it: a replier learns of no name of the
// opener's owner outside the conversation. To b (registered, not a
// participant) the replier gets the bytes of a name never registered,
// alone and beside a reachable recipient.
func TestReplierLearnsNoOtherName(t *testing.T) {
	s, h := hubOwners(t)
	if _, err := s.HubAllow("x", "a", hubOther); err != nil {
		t.Fatal(err)
	}
	m, err := sendToX(s, h, "open")
	if err != nil {
		t.Fatal(err)
	}
	send := func(key string, to ...string) (Message, error) {
		return s.HubSend("x", "hs-x", h["x"], hubOther, SendRequest{Conversation: m.Conversation, To: to, Subject: "s", Text: "t", IdempotencyKey: key})
	}
	_, alone := send("b", "b")
	_, never := send("nobody", "nobody")
	if alone == nil || never == nil || alone.Error() != strings.ReplaceAll(never.Error(), "nobody", "b") {
		t.Fatalf("alone:\n%v\n%v", alone, never)
	}
	mb, err := send("ab", "a", "b")
	if err != nil {
		t.Fatal(err)
	}
	mn, err := send("an", "a", "nobody")
	if err != nil {
		t.Fatal(err)
	}
	if mb.Recipients[1].Reason != strings.ReplaceAll(mn.Recipients[1].Reason, "nobody", "b") || mb.Recipients[1].Status != mn.Recipients[1].Status {
		t.Fatalf("beside a: %+v / %+v", mb.Recipients, mn.Recipients)
	}
}

// AC2: under the right a message from another owner is delivered at the
// recipient's delivery point as a same-owner one is, and the reply comes
// back to the opener's.
func TestRightDeliveredAtThePoint(t *testing.T) {
	s, h := hubOwners(t)
	if _, err := s.HubAllow("x", "a", hubOther); err != nil {
		t.Fatal(err)
	}
	m, err := s.HubSend("a", "hs-a", h["a"], hubOwner, SendRequest{To: []string{"x"}, Subject: "across", Text: "from another owner", IdempotencyKey: "k"})
	if err != nil {
		t.Fatal(err)
	}
	d, err := s.HubDeliver("x", "hs-x", h["x"], hubOther, DeliverRequest{Point: PointPrompt}, "fx")
	if err != nil || !strings.Contains(d.Text, "from another owner") {
		t.Fatalf("x's fetch: %+v %v", d, err)
	}
	if _, err := s.HubSend("x", "hs-x", h["x"], hubOther, SendRequest{Conversation: m.Conversation, ReplyTo: m.Seq, Subject: "re", Text: "the reply", IdempotencyKey: "r"}); err != nil {
		t.Fatal(err)
	}
	d, err = s.HubDeliver("a", "hs-a", h["a"], hubOwner, DeliverRequest{Point: PointPrompt}, "fa")
	if err != nil || !strings.Contains(d.Text, "the reply") {
		t.Fatalf("a's fetch: %+v %v", d, err)
	}
}
