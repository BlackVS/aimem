package msgstore

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"
)

// What ends the debt of a critical message that a delivery put in whole and
// whose output the client dropped (the pull request's rows D1 to D18): its
// header comes once, at the next ordinary point that asks.

// owes is a store in which b, of client, got a critical message at point.
func owes(t *testing.T, client, point string) (*Store, Message) {
	t.Helper()
	s := worldOf(t, client, "a", "b")
	m := send(t, s, "a", crit("now", "b"))
	if d := deliver(t, s, "b", point); len(d.Read) != 1 || d.Read[0] != m.Address {
		t.Fatalf("%s: %+v", point, d)
	}
	return s, m
}

// at is a delivery to b's session at a point.
func at(t *testing.T, s *Store, session, point string) Delivery {
	t.Helper()
	d, err := s.Deliver("b", session, DeliverRequest{Point: point})
	if err != nil {
		t.Fatalf("%s at %s: %v", session, point, err)
	}
	return d
}

// header fails unless d brings back exactly m, without its text.
func header(t *testing.T, d Delivery, m Message) {
	t.Helper()
	if len(d.Repeated) != 1 || d.Repeated[0] != m.Address || strings.Contains(d.Text, "| text of") ||
		!strings.Contains(d.Text, "critical, reply required\nsubject: "+m.Subject+
			"\naimem put this critical message in whole earlier, and it has no reply from you yet; if its text is not above, find reads it by its address.") {
		t.Fatalf("not the header of %s: %+v", m.Address, d)
	}
}

// settled fails when any later point still gives something.
func settled(t *testing.T, s *Store, session string) {
	t.Helper()
	for _, p := range []string{PointStep, PointStop, PointPrompt, PointStart, PointPrompt, PointStop} {
		if d := at(t, s, session, p); d.Text != "" || d.Refuse {
			t.Fatalf("later, at %s: %+v", p, d)
		}
	}
}

func claim(t *testing.T, s *Store, session string, takeOver bool) {
	t.Helper()
	if _, err := s.Claim("b", "k-b", session, takeOver); err != nil {
		t.Fatal(err)
	}
}

func TestCriticalDebt(t *testing.T) {
	reply := func(t *testing.T, s *Store, m Message) {
		t.Helper()
		send(t, s, "b", SendRequest{Conversation: m.Conversation, ReplyTo: m.Seq, Subject: "re", Text: "t"})
	}
	rows := []struct {
		name string
		run  func(t *testing.T, client string)
	}{
		{"D1 a reply", func(t *testing.T, client string) {
			for _, p := range []string{PointStop, PointPrompt, PointStart} {
				s, m := owes(t, client, PointStep)
				reply(t, s, m)
				if d := at(t, s, "s-b", p); d.Text != "" {
					t.Fatalf("%s: %+v", p, d)
				}
				settled(t, s, "s-b")
			}
		}},
		{"D2 the end of the turn", func(t *testing.T, client string) {
			s, m := owes(t, client, PointStep)
			d := at(t, s, "s-b", PointStop)
			header(t, d, m)
			if !d.Refuse {
				t.Fatal("the end was not refused")
			}
			settled(t, s, "s-b")
		}},
		{"D3 a start", func(t *testing.T, client string) {
			s, m := owes(t, client, PointStep)
			d := at(t, s, "s-b", PointStart)
			header(t, d, m)
			if d.Refuse {
				t.Fatal("a start refused")
			}
			settled(t, s, "s-b")
		}},
		{"D4 a prompt", func(t *testing.T, client string) {
			s, m := owes(t, client, PointStep)
			header(t, at(t, s, "s-b", PointPrompt), m)
			settled(t, s, "s-b")
		}},
		{"D5 a second end that does not ask", func(t *testing.T, client string) {
			for _, p := range []string{PointPrompt, PointStart} {
				s, first := owes(t, client, PointStep)
				header(t, at(t, s, "s-b", PointStop), first)
				m := send(t, s, "a", crit("second", "b"))
				if d := at(t, s, "s-b", PointStep); len(d.Read) != 1 || len(d.Repeated) != 0 {
					t.Fatalf("%+v", d)
				}
				header(t, at(t, s, "s-b", p), m)
				settled(t, s, "s-b")
			}
		}},
		{"D6 and D7 another session takes the name", func(t *testing.T, client string) {
			for _, p := range []string{PointPrompt, PointStart} {
				s, m := owes(t, client, PointStep)
				claim(t, s, "s-b2", true)
				header(t, at(t, s, "s-b2", p), m)
				settled(t, s, "s-b2")

				s, m = owes(t, client, PointStep)
				claim(t, s, "s-b2", true)
				claim(t, s, "s-b", true)
				header(t, at(t, s, "s-b", p), m)
				settled(t, s, "s-b")
			}
		}},
		{"D8 the same session ends and comes back", func(t *testing.T, client string) {
			s, m := owes(t, client, PointStep)
			if _, err := s.EndClaim("b", "k-b", "s-b"); err != nil {
				t.Fatal(err)
			}
			claim(t, s, "s-b", false)
			header(t, at(t, s, "s-b", PointStart), m)
			settled(t, s, "s-b")
		}},
		{"D9 the operator disables the name or changes its key", func(t *testing.T, client string) {
			s, m := owes(t, client, PointStep)
			for _, st := range []string{"disabled", "active"} {
				if _, err := s.SetState("b", st); err != nil {
					t.Fatal(err)
				}
			}
			claim(t, s, "s-b2", false)
			header(t, at(t, s, "s-b2", PointPrompt), m)
			settled(t, s, "s-b2")

			s, m = owes(t, client, PointStep)
			if _, err := s.SetKey("b", Digest("other")); err != nil {
				t.Fatal(err)
			}
			if _, err := s.Claim("b", "other", "s-b", false); err != nil {
				t.Fatal(err)
			}
			header(t, at(t, s, "s-b", PointStart), m)
			settled(t, s, "s-b")
		}},
		{"D10 another session's first point is the end of a turn", func(t *testing.T, client string) {
			s, m := owes(t, client, PointStep)
			claim(t, s, "s-b2", true)
			header(t, at(t, s, "s-b2", PointStop), m)
			settled(t, s, "s-b2")
		}},
		{"D11 the sender is out", func(t *testing.T, client string) {
			for _, p := range []string{PointStop, PointPrompt, PointStart} {
				s, _ := owes(t, client, PointStep)
				if _, err := s.SetState("a", "disabled"); err != nil {
					t.Fatal(err)
				}
				if d := at(t, s, "s-b", p); d.Text != "" {
					t.Fatalf("%s, disabled: %+v", p, d)
				}
				s.SetState("a", "active")
				settled(t, s, "s-b")

				s, m := owes(t, client, PointStep)
				if _, err := s.Remove(m.Conversation, "a"); err != nil {
					t.Fatal(err)
				}
				if d := at(t, s, "s-b", p); d.Text != "" {
					t.Fatalf("%s, removed: %+v", p, d)
				}
				settled(t, s, "s-b")
			}
		}},
		{"D12 the receiver's admission does not cover it", func(t *testing.T, client string) {
			for _, p := range []string{PointStop, PointPrompt, PointStart} {
				for _, again := range []bool{false, true} {
					s, m := owes(t, client, PointStep)
					if _, err := s.Remove(m.Conversation, "b"); err != nil {
						t.Fatal(err)
					}
					if again {
						if _, err := s.Admit(m.Conversation, "b", false); err != nil {
							t.Fatal(err)
						}
					}
					if d := at(t, s, "s-b", p); d.Text != "" {
						t.Fatalf("%s, admitted again %v: %+v", p, again, d)
					}
					settled(t, s, "s-b")
				}
			}
		}},
		{"D14 the answer comes too late", func(t *testing.T, client string) {
			for _, p := range []string{PointStop, PointPrompt, PointStart} {
				s, m := owes(t, client, PointStep)
				d, err := s.Deliver("b", "s-b", DeliverRequest{Point: p, Deadline: s.clock().Add(-time.Second).Format(time.RFC3339Nano)})
				if err != nil || d.Text != "" || len(d.Repeated) != 0 {
					t.Fatalf("%v %+v", err, d)
				}
				header(t, at(t, s, "s-b", p), m)
				settled(t, s, "s-b")
			}
		}},
		{"D16 a step, and an ask before a model request", func(t *testing.T, client string) {
			s, m := owes(t, client, PointStep)
			nothingAtStep(t, s, "b")
			if d := deliverReq(t, s, "b", DeliverRequest{Point: PointPrompt, Turn: TurnContext}); d.Text != "" {
				t.Fatalf("%+v", d)
			}
			header(t, at(t, s, "s-b", PointPrompt), m)
			settled(t, s, "s-b")
		}},
		{"D17 find reads it", func(t *testing.T, client string) {
			s, m := owes(t, client, PointStep)
			if _, err := s.Find("b", "s-b", FindRequest{Message: m.Address}); err != nil {
				t.Fatal(err)
			}
			header(t, at(t, s, "s-b", PointPrompt), m)
			settled(t, s, "s-b")
		}},
		{"D18 put in at the end of a turn", func(t *testing.T, client string) {
			for _, p := range []string{PointPrompt, PointStart, PointStop} {
				s, m := owes(t, client, PointStop)
				nothingAtStep(t, s, "b") // the turn goes on, and its second end does not ask
				header(t, at(t, s, "s-b", p), m)
				settled(t, s, "s-b")
			}
			s, m := owes(t, client, PointStop)
			reply(t, s, m)
			settled(t, s, "s-b")
		}},
		{"put in at a prompt", func(t *testing.T, client string) {
			for _, p := range []string{PointPrompt, PointStart, PointStop} {
				s, m := owes(t, client, PointPrompt)
				header(t, at(t, s, "s-b", p), m)
				settled(t, s, "s-b")
			}
		}},
		{"put in at a start, a prompt carries it to the end", func(t *testing.T, client string) {
			s, m := owes(t, client, PointStart)
			if d := at(t, s, "s-b", PointPrompt); d.Text != "" {
				t.Fatalf("%+v", d)
			}
			header(t, at(t, s, "s-b", PointStop), m)
			settled(t, s, "s-b")

			s, m = owes(t, client, PointStart)
			claim(t, s, "s-b2", true)
			header(t, at(t, s, "s-b2", PointPrompt), m)
			settled(t, s, "s-b2")
		}},
	}
	for _, client := range []string{"claude-code", "codex"} {
		for _, r := range rows {
			t.Run(client+" "+r.name, func(t *testing.T) { r.run(t, client) })
		}
	}
}

// Row D13: more headers are owed than a point has room for. A start and a
// prompt can put in more critical messages than the end of the turn can
// repeat; those without room come at the next points, each once.
func TestCriticalDebtWithoutRoom(t *testing.T) {
	for _, client := range []string{"claude-code", "codex"} {
		s := worldOf(t, client, append([]string{"b"}, senders...)...)
		n := 0
		var first []string // put in whole by the start and the prompt
		for _, p := range []string{PointStart, PointPrompt} {
			for range 15 {
				critN(t, s, n, strings.Repeat("😀", SubjectLimit))
				n++
			}
			first = append(first, deliver(t, s, "b", p).Read...)
		}
		headers, points := map[string]int{}, 0
		for p := PointStop; dueRows(t, s, "b") > 0 && points < 20; p = PointPrompt {
			d := deliver(t, s, "b", p)
			for _, a := range d.Repeated {
				headers[a]++
			}
			points++
		}
		if len(first) == 0 || points < 2 {
			t.Fatalf("%s: %d put in, %d points", client, len(first), points)
		}
		for _, a := range first {
			if headers[a] != 1 {
				t.Fatalf("%s: %s, put in first, has %d headers", client, a, headers[a])
			}
		}
		for a, k := range headers {
			if k != 1 {
				t.Fatalf("%s: %s has %d headers", client, a, k)
			}
		}
	}
}

// OpenCode has no step, and its critical messages keep the rule of the
// others: a prompt ends the mark and gives nothing.
func TestCriticalDebtNotOfOpenCode(t *testing.T) {
	s := worldOf(t, "opencode", "a", "b")
	send(t, s, "a", crit("now", "b"))
	for i, want := range []int{1, 0} {
		if d := deliverReq(t, s, "b", DeliverRequest{Point: PointPrompt, Turn: TurnPrompt}); len(d.Read) != want || len(d.Repeated) != 0 {
			t.Fatalf("%d: %+v", i, d)
		}
	}
	nothingAtEnd(t, s, "b")
	send(t, s, "a", crit("at the end", "b"))
	deliver(t, s, "b", PointStop)
	if n := dueRows(t, s, "b"); n != 0 {
		t.Fatalf("%d marks", n)
	}
}

// A message without the mark ends with its turn, as before: neither a start
// nor a prompt brings it back, and no other session gets it.
func TestOnlyCriticalMessagesAreOwed(t *testing.T) {
	for _, p := range []string{PointStart, PointPrompt} {
		s := world(t, "a", "b")
		ask(t, s, "a", "b", "q")
		deliver(t, s, "b", PointPrompt)
		if d := deliver(t, s, "b", p); d.Text != "" {
			t.Fatalf("%s: %+v", p, d)
		}
		nothingAtEnd(t, s, "b")
	}
}

// debtSteps is how many events the walk below puts between the delivery and
// the points that settle the debt.
const debtSteps = 2

// Every order of these events after a critical message was put in at each
// point, the same event twice included: its header comes exactly once, at
// the first point that is to give it, unless it was answered before.
func TestCriticalDebtInEveryOrder(t *testing.T) {
	s := worldOf(t, "codex", "a", "b")
	now := s.clock()
	s.clock = func() time.Time { return now }
	holder := "s-b"
	events := []string{PointStop, PointStart, PointPrompt, PointStep, "context", "late", "find", "over", "back", "reply"}
	total := 1
	for range debtSteps {
		total *= len(events)
	}
	for _, first := range []string{PointStep, PointStart, PointPrompt, PointStop} {
		for i := range total {
			var seq []string
			for k, x := 0, i; k < debtSteps; k++ {
				seq, x = append(seq, events[x%len(events)]), x/len(events)
			}
			// The last three settle whatever is left.
			seq = append(seq, PointPrompt, PointPrompt, PointStop)
			now = now.Add(61 * time.Minute)
			r := crit("m", "b")
			r.IdempotencyKey = fmt.Sprint(first, i)
			m := send(t, s, "a", r)
			if d := at(t, s, holder, first); !slices.Equal(d.Read, []string{m.Address}) {
				t.Fatalf("%s %v: %+v", first, seq, d)
			}
			owed, carried := true, first == PointStart
			for k, e := range seq {
				want := false
				var d Delivery
				switch e {
				case "context":
					d = deliverTo(t, s, holder, DeliverRequest{Point: PointPrompt, Turn: TurnContext})
				case "late":
					d = deliverTo(t, s, holder, DeliverRequest{Point: PointStop, Deadline: now.Add(-time.Second).Format(time.RFC3339Nano)})
				case "find":
					if _, err := s.Find("b", holder, FindRequest{Message: m.Address}); err != nil {
						t.Fatal(err)
					}
				case "over":
					holder = map[string]string{"s-b": "s-b2", "s-b2": "s-b"}[holder]
					claim(t, s, holder, true)
					carried = false
				case "back":
					if _, err := s.EndClaim("b", "k-b", holder); err != nil {
						t.Fatal(err)
					}
					claim(t, s, holder, false)
				case "reply":
					if owed || k < 2 {
						if _, err := s.Send("b", holder, SendRequest{Conversation: m.Conversation, ReplyTo: m.Seq, Subject: "re", Text: "t", IdempotencyKey: fmt.Sprint("re", first, i, k)}); err != nil {
							t.Fatal(err)
						}
					}
					owed = false
				default:
					d = at(t, s, holder, e)
					want = owed && e != PointStep && !(e == PointPrompt && carried)
					if e == PointPrompt {
						carried = false
					}
				}
				if want {
					header(t, d, m)
					owed = false
				} else if d.Text != "" {
					t.Fatalf("%s %v: at %d %+v", first, seq, k, d)
				}
			}
			if owed || dueRows(t, s, "b") != 0 {
				t.Fatalf("%s %v: owed %v, %d marks", first, seq, owed, dueRows(t, s, "b"))
			}
		}
	}
}

func deliverTo(t *testing.T, s *Store, session string, req DeliverRequest) Delivery {
	t.Helper()
	d, err := s.Deliver("b", session, req)
	if err != nil {
		t.Fatal(err)
	}
	return d
}
