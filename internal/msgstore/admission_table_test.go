package msgstore

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

// admissionCalls are one store's calls for the shared admission table: the
// agents' send, find and fetch, and the admission and removal of a name.
type admissionCalls struct {
	textCalls
	admit  func(conv, name string, history bool) error
	remove func(conv, name string) error
}

// admissionStates are the states of a name's admission (comment 903,
// section 3), each as the operations that make it after a's first
// message, hub:c1#1 or local:c1#1, to b and, where the state starts
// admitted, to r. A message #2 from a to b comes between where the state
// needs one.
var admissionStates = []struct {
	label  string
	first  []string // the first message's recipients
	before func(c admissionCalls, send func(seq int)) error
}{
	{"admitted", []string{"b", "r"}, func(c admissionCalls, send func(int)) error { send(2); return nil }},
	{"never admitted", []string{"b"}, func(c admissionCalls, send func(int)) error { send(2); return nil }},
	{"removed", []string{"b", "r"}, func(c admissionCalls, send func(int)) error {
		send(2)
		return c.remove("c1", "r")
	}},
	{"admitted again", []string{"b", "r"}, func(c admissionCalls, send func(int)) error {
		if err := c.remove("c1", "r"); err != nil {
			return err
		}
		send(2)
		return c.admit("c1", "r", false)
	}},
	{"admitted late", []string{"b"}, func(c admissionCalls, send func(int)) error {
		send(2)
		return c.admit("c1", "r", false)
	}},
	{"admitted late with its history", []string{"b"}, func(c admissionCalls, send func(int)) error {
		send(2)
		return c.admit("c1", "r", true)
	}},
}

// admissionPlaces runs the state's operations, then a's reply #3 to #1 for
// every participant, and reads each place a message can show to r: a
// fetch's whole text, line and count, a second fetch (the cursor), the read
// of each message, a thread and its page after a reply, a search by
// conversation, by text and after a message, a send into the conversation,
// and b's fetch after all of it (r's reads never move b's cursor). Every
// answer and refusal is written down whole.
func admissionPlaces(t *testing.T, c admissionCalls, state int) string {
	t.Helper()
	var l textLog
	st := admissionStates[state]
	send := func(from string, req SendRequest) {
		m, err := c.send(from, req)
		l.err(err)
		if err == nil {
			l.msg(m)
		}
	}
	l.step("the first message")
	send("a", SendRequest{To: st.first, Subject: "one", Text: "body one", ReplyRequired: true, IdempotencyKey: "m1"})
	l.step("the state: " + st.label)
	err := st.before(c, func(seq int) {
		send("a", SendRequest{Conversation: "c1", To: []string{"b"}, Subject: fmt.Sprintf("m%d", seq), Text: fmt.Sprintf("body %d", seq), IdempotencyKey: fmt.Sprintf("m%d", seq)})
	})
	l.err(err)
	l.step("a's reply to #1, to every participant")
	send("a", SendRequest{Conversation: "c1", ReplyTo: 1, To: []string{"all"}, Subject: "three", Text: "body three", Important: true, IdempotencyKey: "m3"})
	l.step("r fetches at its prompt")
	l.delivery(c.deliver("r", DeliverRequest{Point: PointPrompt}))
	l.step("r fetches again: the cursor moved")
	l.delivery(c.deliver("r", DeliverRequest{Point: PointPrompt}))
	for seq := 1; seq <= 3; seq++ {
		l.step(fmt.Sprintf("r reads #%d", seq))
		l.thread(c.find("r", FindRequest{Conversation: "c1", Seq: int64(seq)}))
	}
	l.step("r reads #1's thread")
	l.thread(c.find("r", FindRequest{Conversation: "c1", Seq: 1, Thread: true}))
	l.step("r reads #1's replies after #3")
	l.thread(c.find("r", FindRequest{Conversation: "c1", Seq: 1, Thread: true, After: "c1#3"}))
	l.step("r searches the conversation")
	l.thread(c.find("r", FindRequest{Conversation: "c1"}))
	l.step("r searches by text")
	l.thread(c.find("r", FindRequest{Text: "body"}))
	l.step("r searches after #3")
	l.thread(c.find("r", FindRequest{Text: "body", After: "c1#3"}))
	l.step("r sends into the conversation")
	send("r", SendRequest{Conversation: "c1", To: []string{"a"}, Subject: "from r", Text: "body r", IdempotencyKey: "r1"})
	l.step("r answers #1")
	send("r", SendRequest{Conversation: "c1", ReplyTo: 1, Subject: "re one", Text: "body re", IdempotencyKey: "r2"})
	l.step("b fetches at its prompt")
	l.delivery(c.deliver("b", DeliverRequest{Point: PointPrompt}))
	return l.String()
}

// TestAdmissionTableSharedByBothStores holds the shared table of comment
// 903, section 3: for each state of a name's admission, every place a
// message shows answers the same on the hub's store as on the local one,
// in the hub's spelling. The hub adds nothing to the local rule.
func TestAdmissionTableSharedByBothStores(t *testing.T) {
	at := time.Date(2026, 12, 17, 9, 0, 0, 0, time.UTC)
	for i, st := range admissionStates {
		t.Run(st.label, func(t *testing.T) {
			local, _ := open(t)
			local.clock = func() time.Time { return at }
			for _, n := range []string{"a", "b", "r"} {
				register(t, local, n, "k-"+n)
				if _, err := local.Claim(n, "k-"+n, "s-"+n, false); err != nil {
					t.Fatal(err)
				}
			}
			lc := admissionCalls{
				textCalls: localCalls(local),
				admit: func(conv, name string, history bool) error {
					_, err := local.Admit(conv, name, history)
					return err
				},
				remove: func(conv, name string) error { _, err := local.Remove(conv, name); return err },
			}
			hub, _ := openHub(t)
			hub.unbounded = true
			hub.clock = func() time.Time { return at }
			handles := claimHub(t, hub, "a", "b", "r")
			hc := admissionCalls{
				textCalls: hubTextCalls(hub, handles),
				admit: func(conv, name string, history bool) error {
					_, err := hub.HubAdmit(conv, name, history, hubAdmin)
					return err
				},
				remove: func(conv, name string) error { _, err := hub.HubRemove(conv, name, hubAdmin); return err },
			}
			want := hubSpelling.Replace(admissionPlaces(t, lc, i))
			got := admissionPlaces(t, hc, i)
			if got != want {
				gl, wl := strings.Split(got, "\n"), strings.Split(want, "\n")
				for j := 0; j < len(gl) && j < len(wl); j++ {
					if gl[j] != wl[j] {
						t.Fatalf("line %d differs from the local answer in the hub's spelling:\n got %q\nwant %q\n\nthe hub's:\n%s", j+1, gl[j], wl[j], got)
					}
				}
				t.Fatalf("%d lines, want %d", len(gl), len(wl))
			}
			if !strings.Contains(got, "== r fetches at its prompt") || strings.Contains(got, "local:") {
				t.Fatalf("the hub's answers:\n%s", got)
			}
			t.Logf("%s:\n%s", st.label, got)
		})
	}
}
