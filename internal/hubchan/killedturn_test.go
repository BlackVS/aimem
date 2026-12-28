package hubchan

import (
	"testing"

	"aimem/internal/msgstore"
	"aimem/internal/procid"
)

// A member's turn killed without its end (docs/DESIGN-agent-messaging.md
// section 10.2, answer 6; task R2, the architect's addition 1): the next
// turn is a new session. When the killed turn's claim recorded its client's
// process, the next start takes the claim over, and that turn's points and
// tools work as on the plain path. When it recorded none, the next start
// leaves the name to the hub's holder: nothing is delivered and nothing is
// sent as the name.
func TestATurnKilledWithoutItsEnd(t *testing.T) {
	send := msgstore.SendRequest{To: []string{"hub:w2"}, Subject: "s", Text: "t", IdempotencyKey: "k"}
	t.Run("the killed turn recorded its process: the next turn takes over", func(t *testing.T) {
		w := newWorld(t, "")
		w.hub.set(routeClaim, claimed(handleA))
		w.point(sessA, 41, PointStart)
		if f := w.file(); f.Session != sessA || f.State != stateHeld || f.Process.PID != 41 {
			t.Fatalf("the first turn's claim: %+v", f)
		}
		w.procs[41] = procid.Gone // killed: no SessionEnd, no release
		if len(w.hub.requests(routeRelease)) != 0 {
			t.Fatal("a release went out")
		}
		w.hub.set(routeGet, holder(sessA)) // the hub still names the killed turn's session
		w.hub.set(routeClaim, claimed(handleB))
		w.hub.set(routeFetch, delivered(hubText, false))
		if a := w.ask(msgstore.HubPointAsk{Session: sessB, PID: 42, Point: PointStart}); a.Text != hubText {
			t.Fatalf("the next turn's start: %+v", a)
		}
		claims := w.hub.requests(routeClaim)
		if len(claims) != 2 || claims[1].body["session"] != sessB || claims[1].body["take_over"] != true {
			t.Fatalf("the next start's claim: %+v", claims)
		}
		if f := w.file(); f.Session != sessB || f.State != stateHeld || f.Handle != handleB {
			t.Fatalf("the claim after the take-over: %+v", f)
		}
		w.hub.set(routeFetch, delivered(hubText, false))
		if a := w.ask(msgstore.HubPointAsk{Session: sessB, PID: 42, Point: PointPrompt, Turn: "context"}); a.Text != hubText {
			t.Fatalf("the next turn's prompt: %+v", a)
		}
		w.hub.set(routeFetch, delivered(stopText, true))
		if a := w.ask(msgstore.HubPointAsk{Session: sessB, PID: 42, Point: PointStop}); a.Text != stopText || !a.Refuse {
			t.Fatalf("the next turn's stop: %+v", a)
		}
		w.hub.set(routeSend, reply{status: 200, body: `{"address":"hub:c1#1","conversation":"hub:c1","seq":1,"from":"w1","subject":"s","at":"t"}`})
		if _, err := w.ch.Send(w.checkout, sessB, send); err != nil {
			t.Fatalf("the next turn's send: %v", err)
		}
		if r := w.hub.requests(routeSend); len(r) != 1 || r[0].body["session"] != sessB || r[0].body["handle"] != handleB {
			t.Fatalf("the send went out as %+v", r)
		}
	})
	t.Run("the killed turn recorded no process: the name stays with the hub's holder", func(t *testing.T) {
		w := newWorld(t, "")
		w.hub.set(routeClaim, claimed(handleA))
		w.point(sessA, 0, PointStart) // the client's process was not identified
		if f := w.file(); f.Session != sessA || f.State != stateHeld || f.Process.PID != 0 {
			t.Fatalf("the first turn's claim: %+v", f)
		}
		w.hub.set(routeGet, holder(sessA))
		fetches := len(w.hub.requests(routeFetch))
		line := w.point(sessB, 42, PointStart)
		if line == "" || len(w.hub.requests(routeClaim)) != 1 {
			t.Fatalf("the next start claimed, or said nothing: %q %+v", line, w.hub.requests(routeClaim))
		}
		if f := w.file(); f.Session != sessA || f.Handle != handleA {
			t.Fatalf("the killed turn's claim file changed: %+v", f)
		}
		if a := w.ask(msgstore.HubPointAsk{Session: sessB, PID: 42, Point: PointPrompt, Turn: "context"}); a.Text != "" {
			t.Fatalf("the next turn's prompt delivered: %+v", a)
		}
		if a := w.ask(msgstore.HubPointAsk{Session: sessB, PID: 42, Point: PointStop}); a.Text != "" || a.Refuse {
			t.Fatalf("the next turn's stop delivered: %+v", a)
		}
		if n := len(w.hub.requests(routeFetch)); n != fetches {
			t.Fatalf("the next turn fetched the name's messages: %d fetches", n-fetches)
		}
		if _, err := w.ch.Send(w.checkout, sessB, send); err == nil || len(w.hub.requests(routeSend)) != 0 {
			t.Fatalf("the next turn sent as the name: %v", err)
		}
	})
}
