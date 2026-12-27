package hubchan

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"aimem/internal/msgstore"
)

// askGone asks at a point of a hook that has ended before its turn came.
func (w *world) askGone(a msgstore.HubPointAsk) msgstore.HubPointAnswer {
	w.t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	a.Checkout, a.Deadline = w.checkout, time.Now().Add(time.Minute)
	return w.ch.Point(ctx, a)
}

// What each point does for a hook that is gone: a prompt and a turn's end
// change nothing and ask the hub nothing, with a held name, a claim that is
// still wanted and a pending fetch; a start claims and settles no message;
// an end releases.
func TestPointOfAHookThatIsGone(t *testing.T) {
	for _, point := range []string{PointPrompt, PointStop} {
		for label, f := range map[string]*claimFile{
			"held":            {Session: sessA, Handle: handleA, State: stateHeld},
			"wanted":          {Session: sessA, State: stateWanted},
			"a pending fetch": {Session: sessA, Handle: handleA, State: stateHeld, Fetch: pendingOf(sessA, handleA, PointPrompt)},
			"no file":         nil,
			"another's end":   {Session: sessB, State: stateEnding},
		} {
			t.Run(point+"/"+label, func(t *testing.T) {
				w := newWorld(t, "")
				if f != nil {
					w.setFile(f)
				}
				before, _ := os.ReadFile(w.claim)
				a := w.askGone(msgstore.HubPointAsk{Session: sessA, PID: 41, Point: point})
				after, _ := os.ReadFile(w.claim)
				if a != (msgstore.HubPointAnswer{}) || len(w.hub.all()) != 0 || string(before) != string(after) {
					t.Fatalf("%+v, %d requests, the file:\n%s\n%s", a, len(w.hub.all()), before, after)
				}
			})
		}
	}
	t.Run("start", func(t *testing.T) {
		w := newWorld(t, "")
		w.hub.set(routeClaim, claimed(handleA))
		w.hub.set(routeFetch, delivered(hubText, false), empty)
		a := w.askGone(msgstore.HubPointAsk{Session: sessA, PID: 41, Point: PointStart})
		if f := w.file(); a != (msgstore.HubPointAnswer{}) || f.State != stateHeld || len(w.hub.requests(routeFetch)) != 0 {
			t.Fatalf("%+v %+v", a, f)
		}
		if a := w.ask(msgstore.HubPointAsk{Session: sessA, PID: 41, Point: PointPrompt}); a.Text != hubText {
			t.Fatalf("the next prompt: %+v", a)
		}
	})
	t.Run("start with a pending fetch", func(t *testing.T) {
		w := newWorld(t, "")
		w.held(pendingOf(sessA, handleA, PointPrompt))
		w.hub.set(routeClaim, claimed(handleB))
		w.hub.set(routeFetch, delivered(hubText, false), delivered(hubText, false), empty)
		a := w.askGone(msgstore.HubPointAsk{Session: sessA, PID: 41, Point: PointStart})
		if f := w.file(); a != (msgstore.HubPointAnswer{}) || !f.Fetch.pending() || len(w.hub.requests(routeClaim)) != 0 {
			t.Fatalf("%+v %+v", a, f)
		}
		if a := w.ask(msgstore.HubPointAsk{Session: sessA, PID: 41, Point: PointPrompt}); a.Text != hubText || w.file().Handle != handleB {
			t.Fatalf("the next prompt: %+v %+v", a, w.file())
		}
	})
	t.Run("start whose claim is refused", func(t *testing.T) {
		w := newWorld(t, "")
		w.hub.set(routeClaim, refused(403, "disabled", "no"))
		w.askGone(msgstore.HubPointAsk{Session: sessA, PID: 41, Point: PointStart})
		if a := w.ask(msgstore.HubPointAsk{Session: sessA, PID: 41, Point: PointPrompt}); !strings.Contains(a.Line, "is disabled on the hub") {
			t.Fatalf("the line was used up by the dead hook: %+v", a)
		}
	})
	t.Run("end", func(t *testing.T) {
		w := newWorld(t, "")
		w.held(fetchState{})
		w.hub.set(routeRelease, reply{status: 200, body: `{}`})
		w.askGone(msgstore.HubPointAsk{Session: sessA, Point: PointEnd})
		if _, err := os.Stat(w.claim); !os.IsNotExist(err) || len(w.hub.requests(routeRelease)) != 1 {
			t.Fatalf("not released: %v", err)
		}
	})
}

// The hook ends while the hub works on the fetch: the hub's answer, whole
// and in time, settles nothing, and the next point gives its text once.
func TestHookGoneDuringTheFetch(t *testing.T) {
	for _, point := range []string{PointStart, PointPrompt, PointStop} {
		t.Run(point, func(t *testing.T) {
			w := newWorld(t, "")
			w.held(fetchState{})
			w.hub.set(routeClaim, claimed(handleA))
			w.hub.set(routeFetch, delivered(hubText, point == PointStop), delivered(hubText, point == PointStop), empty)
			ctx, cancel := context.WithCancel(context.Background())
			w.hub.arrived = func(route string) {
				if route == routeFetch {
					cancel()
				}
			}
			a := w.ch.Point(ctx, msgstore.HubPointAsk{Checkout: w.checkout, Session: sessA, PID: 41, Point: point, Deadline: time.Now().Add(time.Minute)})
			if a != (msgstore.HubPointAnswer{}) || !w.file().Fetch.pending() {
				t.Fatalf("%+v %+v", a, w.file())
			}
			b, c := w.ask(msgstore.HubPointAsk{Session: sessA, PID: 41, Point: PointPrompt}), w.ask(msgstore.HubPointAsk{Session: sessA, PID: 41, Point: PointPrompt})
			if b.Text != hubText || c.Text != "" || w.file().Fetch.pending() {
				t.Fatalf("the next points: %+v, %+v", b, c)
			}
		})
	}
}

// The hook ends during a fetch that the hub refuses. Nothing was marked, so
// nothing is lost, and the line with the cause waits for the next prompt.
func TestHookGoneDuringAFetchThatIsRefused(t *testing.T) {
	for code, c := range map[string]struct {
		answer reply
		line   string
	}{
		"not_holder":     {refused(403, "not_holder", "no"), "no longer holds hub:w1"},
		"disabled":       {refused(403, "disabled", "no"), "hub:w1 is disabled on the hub"},
		"key":            {refused(403, "key", "no"), "the key of hub:w1 is refused"},
		"forbidden":      {refused(403, "forbidden", "no"), "(forbidden)"},
		"no hub channel": {reply{status: 404, body: "404 page not found"}, "has no hub channel"},
	} {
		t.Run(code, func(t *testing.T) {
			w := newWorld(t, "")
			w.held(fetchState{})
			w.hub.set(routeFetch, c.answer)
			ctx, cancel := context.WithCancel(context.Background())
			w.hub.arrived = func(string) { cancel() }
			a := w.ch.Point(ctx, msgstore.HubPointAsk{Checkout: w.checkout, Session: sessA, PID: 41, Point: PointPrompt, Deadline: time.Now().Add(time.Minute)})
			if a != (msgstore.HubPointAnswer{}) || len(w.hub.requests(routeFetch)) != 1 || w.file().Fetch.pending() {
				t.Fatalf("%+v, %d fetches, %+v", a, len(w.hub.requests(routeFetch)), w.file())
			}
			b := w.ask(msgstore.HubPointAsk{Session: sessA, PID: 41, Point: PointPrompt})
			if b.Text != "" || !strings.Contains(b.Line, c.line) {
				t.Fatalf("the next prompt: %+v", b)
			}
		})
	}
}

// The line about a refused call waits for a hook that can print it.
func TestHubRefusedCallNotToldToAHookThatIsGone(t *testing.T) {
	for _, point := range []string{PointStart, PointPrompt, PointStop} {
		w := refusedWorld(t, "send")
		w.hub.set(routeClaim, claimed(handleA))
		w.askGone(msgstore.HubPointAsk{Session: sessA, PID: 7, Point: point})
		if a := w.ask(msgstore.HubPointAsk{Session: sessA, PID: 7, Point: PointPrompt}); !strings.Contains(a.Text+a.Line, hubLine("send")) {
			t.Fatalf("%s: the line was used up: %+v", point, a)
		}
	}
}
