package hubchan

import (
	"fmt"
	"net/http"
	"strings"
	"testing"

	"aimem/internal/adapter"
	"aimem/internal/msgstore"
)

const holdsPhrase = ", the name this session holds"

// openingText is a delivery as the hub writes it, with fill more characters.
func openingText(fill int) string {
	return msgstore.HubDeliveryOpening + "\naimem delivered them to hub:w1" + holdsPhrase + ", now.\n\n| the name this session holds" + strings.Repeat("x", fill)
}

// refusedWorld is a world whose name sessA holds, after a refused call of
// tool from sessB.
func refusedWorld(t *testing.T, tool string) *world {
	t.Helper()
	w := newWorld(t, "")
	w.setFile(&claimFile{Session: sessA, Handle: handleA, State: stateHeld})
	w.refusedCall(tool, sessB)
	return w
}

func (w *world) refusedCall(tool, session string) {
	w.t.Helper()
	var err error
	switch tool {
	case "send":
		_, err = w.ch.Send(w.checkout, session, msgstore.SendRequest{To: []string{"hub:w2"}, Subject: "s", Text: "t", IdempotencyKey: "k"})
	case "find":
		_, err = w.ch.Find(w.checkout, session, msgstore.FindRequest{})
	default:
		_, err = w.ch.Directory(w.checkout, session)
	}
	if err == nil {
		w.t.Fatalf("%s as %s was not refused", tool, session)
	}
}

func hubLine(tool string) string { return "aimem: a call of `" + tool + "` as hub:w1 was refused at " }

// Rows B1 to B6 for a hub name.
func TestHubRefusedCallToldAtTheNextPoint(t *testing.T) {
	for _, tool := range []string{"send", "find"} {
		for _, point := range []string{PointStart, PointPrompt, PointStop} {
			for _, waiting := range []bool{true, false} {
				t.Run(fmt.Sprint(tool, "/", point, "/", waiting), func(t *testing.T) {
					w := refusedWorld(t, tool)
					if point == PointStart {
						w.hub.set(routeClaim, claimed(handleA))
					}
					if waiting {
						w.hub.set(routeFetch, delivered(openingText(0), point == PointStop), empty)
					}
					a := w.ask(msgstore.HubPointAsk{Session: sessA, PID: 7, Point: point})
					if strings.Contains(a.Text, holdsPhrase) || waiting != strings.Contains(a.Text, "| the name this session holds") {
						t.Fatalf("%q", a.Text)
					}
					if a.Refuse != (waiting && point == PointStop) {
						t.Fatalf("refuse %v", a.Refuse)
					}
					all := a.Text + "\n\n" + a.Line
					want := 1
					if point == PointStop && !waiting {
						want = 0
					}
					if strings.Count(all, hubLine(tool)) != want || point == PointStop && a.Line != "" {
						t.Fatalf("text %q, line %q", a.Text, a.Line)
					}
					// Said once; an end that refused nothing leaves it to the prompt.
					if l := w.point(sessA, 7, PointPrompt); strings.HasPrefix(l, hubLine(tool)) != (want == 0) {
						t.Fatalf("the next prompt: %q", l)
					}
				})
			}
		}
	}
}

// Rows A5, A7, A9 and A10, and a restart of the service: nothing to say.
func TestHubRefusedCallNoEntry(t *testing.T) {
	quiet := func(t *testing.T, w *world) {
		t.Helper()
		if a := w.ask(msgstore.HubPointAsk{Session: sessA, PID: 7, Point: PointPrompt}); strings.Contains(a.Line+a.Text, "was refused at") {
			t.Fatalf("%+v", a)
		}
	}
	held := &claimFile{Session: sessA, Handle: handleA, State: stateHeld}
	t.Run("no id aimem accepts", func(t *testing.T) {
		w := newWorld(t, "")
		w.setFile(held)
		w.refusedCall("send", "")
		w.refusedCall("find", "a b")
		quiet(t, w)
	})
	t.Run("the list of names", func(t *testing.T) {
		w := newWorld(t, "")
		w.setFile(held)
		w.refusedCall("names", sessB)
		quiet(t, w)
	})
	t.Run("a claim that is lost", func(t *testing.T) {
		w := newWorld(t, "")
		w.setFile(&claimFile{Session: sessA, State: stateLost, Lost: "held", Said: []string{"held"}})
		w.refusedCall("send", sessB)
		quiet(t, w)
	})
	t.Run("another client's name", func(t *testing.T) {
		w := newWorld(t, "")
		w.setFile(held)
		b, err := msgstore.FindHubBinding(w.root, w.checkout)
		if err != nil {
			t.Fatal(err)
		}
		b.Client = "opencode"
		if _, _, err := msgstore.SaveHubBinding(w.root, w.checkout, *b); err != nil {
			t.Fatal(err)
		}
		w.refusedCall("send", sessB)
		quiet(t, w)
	})
	t.Run("a restart", func(t *testing.T) {
		w := refusedWorld(t, "send")
		w.ch.refused = msgstore.RefusedCalls{}
		quiet(t, w)
		w.refusedCall("send", sessB)
		if l := w.point(sessA, 7, PointPrompt); !strings.HasPrefix(l, hubLine("send")) {
			t.Fatalf("the next refusal: %q", l)
		}
	})
}

// What ends a hub name's entry, and what only delays it.
func TestHubRefusedCallEnds(t *testing.T) {
	for _, c := range []struct {
		label string
		do    func(*world)
		stays bool
	}{
		{"the holder's find", func(w *world) {
			w.hub.set(routeFind, reply{status: 200, body: `{"messages":[]}`})
			if _, err := w.ch.Find(w.checkout, sessA, msgstore.FindRequest{}); err != nil {
				w.t.Fatal(err)
			}
		}, false},
		{"another session's point after its claim", func(w *world) {
			w.setFile(&claimFile{Session: sessB, Handle: handleB, State: stateHeld})
			if l := w.point(sessB, 7, PointPrompt); l != "" {
				w.t.Fatalf("told to another session: %q", l)
			}
		}, false},
		{"the session's end, released", func(w *world) {
			w.hub.set(routeRelease, reply{status: 200, body: `{}`})
			w.point(sessA, 7, PointEnd)
		}, false},
		{"the session's end, not answered", func(w *world) {
			w.hub.set(routeRelease, reply{status: 500})
			w.point(sessA, 7, PointEnd)
			if f := w.file(); f == nil || f.State != stateEnding {
				w.t.Fatalf("the claim file: %+v", f)
			}
		}, false},
		{"a lost claim", func(w *world) {
			w.setFile(&claimFile{Session: sessA, State: stateLost, Lost: "key", Said: []string{"key"}})
			w.point(sessA, 7, PointPrompt)
		}, false},
		{"another session's point beside the holder", func(w *world) {
			if l := w.point(sessB, 7, PointPrompt); l != "" {
				w.t.Fatalf("told to another session: %q", l)
			}
		}, true},
		{"a point past its deadline", func(w *world) {
			if l := w.pointPast(sessA, PointPrompt); l != "" {
				w.t.Fatalf("said too late: %q", l)
			}
		}, true},
		{"an ask during a turn, which shows no line", func(w *world) {
			if a := w.ask(msgstore.HubPointAsk{Session: sessA, PID: 7, Point: PointPrompt, Turn: msgstore.TurnContext}); a.Line+a.Text != "" {
				w.t.Fatalf("%+v", a)
			}
		}, true},
		{"a claim still wanted", func(w *world) {
			w.setFile(&claimFile{Session: sessA, State: stateWanted})
			w.hub.set(routeClaim, reply{status: 500})
			if l := w.point(sessA, 7, PointPrompt); l != "" {
				w.t.Fatalf("said without a claim: %q", l)
			}
		}, true},
		{"a claim file that cannot be read", func(w *world) {
			writePrivate(w.t, w.claim, "{")
			if l := w.point(sessA, 7, PointPrompt); l != "" {
				w.t.Fatalf("said without a claim: %q", l)
			}
		}, true},
	} {
		t.Run(c.label, func(t *testing.T) {
			w := refusedWorld(t, "send")
			c.do(w)
			w.setFile(&claimFile{Session: sessA, Handle: handleA, State: stateHeld})
			if l := w.point(sessA, 7, PointPrompt); strings.HasPrefix(l, hubLine("send")) != c.stays {
				t.Fatalf("stays %v, but: %q", c.stays, l)
			}
		})
	}
}

// The session's end says nothing.
func TestHubRefusedCallAtTheEnd(t *testing.T) {
	w := refusedWorld(t, "send")
	w.hub.set(routeRelease, reply{status: 200, body: `{}`})
	if a := w.ask(msgstore.HubPointAsk{Session: sessA, PID: 7, Point: PointEnd}); a.Line+a.Text != "" {
		t.Fatalf("%+v", a)
	}
}

// The stated narrowing: a hub delivery that leaves no room for the line
// loses the phrase, no limit is asked of the hub, and the line waits for
// the next point. With one character less both fit.
func TestHubRefusedCallWithoutRoom(t *testing.T) {
	probe := refusedWorld(t, "send")
	line := len([]rune(probe.point(sessA, 7, PointPrompt)))
	fit := msgstore.DeliveryLimit - 2 - line - len([]rune(openingText(0))) + len(holdsPhrase)
	for _, point := range []string{PointPrompt, PointStop} {
		for over := range 2 {
			w := refusedWorld(t, "send")
			w.hub.set(routeFetch, delivered(openingText(fit+over), point == PointStop), empty)
			a := w.ask(msgstore.HubPointAsk{Session: sessA, PID: 7, Point: point})
			if strings.Contains(a.Text, holdsPhrase) || !strings.Contains(a.Text, "| the name this session holds") {
				t.Fatal("the opening is unchanged, or the message is not there")
			}
			if got := strings.Contains(a.Text+a.Line, "was refused at"); got != (over == 0) {
				t.Fatalf("%s, %d over: said %v", point, over, got)
			}
			if raw := fmt.Sprint(w.hub.requests(routeFetch)); strings.Contains(raw, "limit") {
				t.Fatalf("a limit was sent: %s", raw)
			}
			if l := w.point(sessA, 7, PointPrompt); (l != "") != (over == 1) {
				t.Fatalf("%s, %d over, the next prompt: %q", point, over, l)
			}
		}
	}
}

// lateAnswer runs do after the hub answered a find and before the channel
// has the answer.
type lateAnswer struct {
	http.RoundTripper
	do func()
}

func (a lateAnswer) RoundTrip(r *http.Request) (*http.Response, error) {
	resp, err := a.RoundTripper.RoundTrip(r)
	if strings.HasSuffix(r.URL.Path, "/find") {
		a.do()
	}
	return resp, err
}

// A find of the former holder that succeeds late leaves the entry made for
// the new holder meanwhile.
func TestHubRefusedCallLateSuccess(t *testing.T) {
	w := newWorld(t, "")
	w.setFile(&claimFile{Session: sessA, Handle: handleA, State: stateHeld})
	w.hub.set(routeFind, reply{status: 200, body: `{"messages":[]}`})
	client := w.ch.client
	w.ch.client = func(h *adapter.HubConfig) (*http.Client, error) {
		c, err := client(h)
		own := *c
		own.Transport = lateAnswer{c.Transport, func() {
			w.setFile(&claimFile{Session: sessB, Handle: handleB, State: stateHeld})
			w.refusedCall("send", "older")
		}}
		return &own, err
	}
	if _, err := w.ch.Find(w.checkout, sessA, msgstore.FindRequest{}); err != nil {
		t.Fatal(err)
	}
	w.ch.client = client
	if l := w.point(sessB, 7, PointPrompt); !strings.HasPrefix(l, hubLine("send")) {
		t.Fatalf("the new holder was not told: %q", l)
	}
}

// A claim lost at a tool call ends its entry, also when the same session's
// next point is a start that claims the name again.
func TestHubRefusedCallLostThenStart(t *testing.T) {
	w := refusedWorld(t, "send")
	w.hub.set(routeFind, refused(403, "not_holder", "x"))
	if _, err := w.ch.Find(w.checkout, sessA, msgstore.FindRequest{}); err == nil || w.file().State != stateLost {
		t.Fatalf("%v, the claim file %+v", err, w.file())
	}
	w.hub.set(routeGet, holder(""))
	w.hub.set(routeClaim, claimed(handleB))
	l := w.point(sessA, 7, PointStart)
	if w.file().State != stateHeld || strings.Contains(l, "was refused at") {
		t.Fatalf("state %s, line %q", w.file().State, l)
	}
}
