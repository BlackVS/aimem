package hubchan

import (
	"context"
	"errors"
	"net/http"
	"testing"
	"time"

	"aimem/internal/adapter"
	"aimem/internal/msgstore"
)

const routeWait = "POST " + waitPath

func (w *world) wait(session string) msgstore.HubWaitAnswer {
	w.t.Helper()
	base, name, err := w.ch.BoundName(w.checkout)
	if err != nil {
		w.t.Fatal(err)
	}
	return w.ch.Wait(context.Background(), msgstore.HubWaitAsk{Checkout: w.checkout, Session: session, Base: base, Name: name, Known: "fedcba9876543210fedcba9876543210", Seconds: 5})
}

// TestWaitAnswers: what each answer of the hub reads as, for the session
// that holds the claim.
func TestWaitAnswers(t *testing.T) {
	held := func() *claimFile { return &claimFile{Session: sessA, Handle: handleA, State: stateHeld} }
	one := reply{status: 200, body: `{"messages":["hub:c1#2"],"mark":"0123456789abcdef0123456789abcdef"}`}
	for _, c := range []struct {
		label       string
		rep         reply
		state, code string
		messages    int
	}{
		{"a message", one, msgstore.HubWaitAnswered, "", 1},
		{"nothing new", reply{status: 200, body: `{"messages":[],"mark":""}`}, msgstore.HubWaitAnswered, "", 0},
		{"no answer", reply{drop: true}, msgstore.HubWaitNoAnswer, "", 0},
		{"a proxy's error", reply{status: 502, body: "bad"}, msgstore.HubWaitNoAnswer, "", 0},
		{"not the answer's form", reply{status: 200, body: `{"messages":["a text"],"mark":"x"}`}, msgstore.HubWaitNoAnswer, "", 0},
		{"null", reply{status: 200, body: `null`}, msgstore.HubWaitNoAnswer, "", 0},
		{"no fields", reply{status: 200, body: `{}`}, msgstore.HubWaitNoAnswer, "", 0},
		{"no mark", reply{status: 200, body: `{"messages":[]}`}, msgstore.HubWaitNoAnswer, "", 0},
		{"no messages", reply{status: 200, body: `{"mark":""}`}, msgstore.HubWaitNoAnswer, "", 0},
		{"null messages", reply{status: 200, body: `{"messages":null,"mark":""}`}, msgstore.HubWaitNoAnswer, "", 0},
		{"no route", reply{status: 404, body: "404 page not found\n"}, msgstore.HubWaitOldHub, "", 0},
		{"an older hub's refusal of the route", reply{status: 403, body: `{"error":"ordinary token is not authorized for this endpoint"}`}, msgstore.HubWaitOldHub, "", 0},
		{"a refused token", reply{status: 401, body: `{}`}, msgstore.HubWaitRefused, "credential_refused", 0},
		{"a disabled name", refused(403, "name_disabled", "off"), msgstore.HubWaitRefused, "name_disabled", 0},
		{"a code that holds a secret", refused(403, handleA, "x"), msgstore.HubWaitRefused, safeCode(handleA), 0},
	} {
		t.Run(c.label, func(t *testing.T) {
			w := newWorld(t, "")
			w.setFile(held())
			w.hub.set(routeWait, c.rep)
			a := w.wait(sessA)
			if a.State != c.state || a.Code != c.code || len(a.Wait.Messages) != c.messages {
				t.Fatalf("%+v", a)
			}
			noSecret(t, "a wait's code", a.Code)
			reqs := w.hub.requests(routeWait)
			if len(reqs) != 1 || reqs[0].body["handle"] != handleA || reqs[0].body["session"] != sessA || reqs[0].body["name"] != "w1" ||
				reqs[0].body["known"] != "fedcba9876543210fedcba9876543210" || reqs[0].body["wait_seconds"] != 5.0 {
				t.Fatalf("requests %+v", reqs)
			}
			if f := w.file(); f.State != stateHeld || f.Handle != handleA {
				t.Fatalf("the claim changed: %+v", f)
			}
		})
	}
}

// TestWaitNotAsked: without a claim that this session holds, or a hub that
// can be used, no request is made.
func TestWaitNotAsked(t *testing.T) {
	for _, c := range []struct {
		label string
		file  *claimFile
		state string
		code  string
		hub   *adapter.HubConfig
	}{
		{"no claim file", nil, msgstore.HubWaitUnclaimed, "", nil},
		{"another session's claim", &claimFile{Session: sessB, Handle: handleB, State: stateHeld}, msgstore.HubWaitUnclaimed, "", nil},
		{"a claim that is lost", &claimFile{Session: sessA, State: stateLost}, msgstore.HubWaitUnclaimed, "", nil},
		{"a claim still wanted", &claimFile{Session: sessA, State: stateWanted}, msgstore.HubWaitUnclaimed, "", nil},
		{"a claim that ends", &claimFile{Session: sessA, Handle: handleA, State: stateEnding}, msgstore.HubWaitUnclaimed, "", nil},
		{"no stored token", &claimFile{Session: sessA, Handle: handleA, State: stateHeld}, msgstore.HubWaitRefused, "token_missing", &adapter.HubConfig{}},
	} {
		t.Run(c.label, func(t *testing.T) {
			w := newWorld(t, "")
			if c.file != nil {
				w.setFile(c.file)
			}
			if c.hub != nil {
				hubs, _, _ := w.ch.hubs("")
				c.hub.URL = hubs["h"].URL
				w.ch.hubs = func(string) (map[string]*adapter.HubConfig, string, error) {
					return map[string]*adapter.HubConfig{"h": c.hub}, "h", nil
				}
			}
			if a := w.wait(sessA); a.State != c.state || a.Code != c.code {
				t.Fatalf("%+v", a)
			}
			if got := w.hub.all(); len(got) != 0 {
				t.Fatalf("the hub was asked: %+v", got)
			}
		})
	}
}

// TestWaitForAFormerBinding: a wait that began for another name, or for the
// name on another hub, than the checkout is bound to now asks the hub
// nothing, and so does one of a checkout that is bound to none.
func TestWaitForAFormerBinding(t *testing.T) {
	w := newWorld(t, "")
	w.setFile(&claimFile{Session: sessA, Handle: handleA, State: stateHeld})
	base, name, err := w.ch.BoundName(w.checkout)
	if err != nil {
		t.Fatal(err)
	}
	for _, ask := range []msgstore.HubWaitAsk{
		{Checkout: w.checkout, Session: sessA, Base: base, Name: name + "x", Seconds: 1},
		{Checkout: w.checkout, Session: sessA, Base: "https://other.test", Name: name, Seconds: 1},
		{Checkout: t.TempDir(), Session: sessA, Base: base, Name: name, Seconds: 1},
	} {
		if a := w.ch.Wait(context.Background(), ask); a.State != msgstore.HubWaitUnclaimed {
			t.Errorf("%+v: %+v", ask, a)
		}
	}
	if got := w.hub.all(); len(got) != 0 {
		t.Fatalf("the hub was asked: %+v", got)
	}
}

// TestWaitClaimMoves: a hub that says the handle holds nothing makes the
// claim lost, and a claim that changed while the request was open drops the
// answer's messages.
func TestWaitClaimMoves(t *testing.T) {
	w := newWorld(t, "")
	w.setFile(&claimFile{Session: sessA, Handle: handleA, State: stateHeld})
	w.hub.set(routeWait, refused(409, "not_holder", "no"))
	if a := w.wait(sessA); a.State != msgstore.HubWaitRefused || a.Code != "not_holder" {
		t.Fatalf("%+v", a)
	}
	if f := w.file(); f.State == stateHeld {
		t.Fatalf("the claim still reads held: %+v", f)
	}

	w = newWorld(t, "")
	w.setFile(&claimFile{Session: sessA, Handle: handleA, State: stateHeld})
	w.hub.set(routeWait, reply{status: 200, body: `{"messages":["hub:c1#2"],"mark":"0123456789abcdef0123456789abcdef"}`})
	w.hub.arrived = func(route string) {
		if route == routeWait {
			writeClaim(w.claim, &claimFile{Session: sessA, Handle: handleB, State: stateHeld})
		}
	}
	if a := w.wait(sessA); a.State != msgstore.HubWaitUnclaimed || len(a.Wait.Messages) != 0 {
		t.Fatalf("%+v", a)
	}
}

// TestWaitOutlastsTheClient: the request's time is the wait's own, not the
// shorter one of the client that the other calls use; the caller's end ends
// it at once.
func TestWaitOutlastsTheClient(t *testing.T) {
	w := newWorld(t, "")
	w.setFile(&claimFile{Session: sessA, Handle: handleA, State: stateHeld})
	inner := w.ch.client
	w.ch.client = func(h *adapter.HubConfig) (*http.Client, error) {
		c, err := inner(h)
		if err != nil {
			return nil, err
		}
		own := *c
		own.Timeout = 50 * time.Millisecond
		return &own, nil
	}
	w.hub.set(routeWait, reply{status: 200, body: `{"messages":[],"mark":""}`})
	w.hub.arrived = func(string) { time.Sleep(200 * time.Millisecond) }
	if a := w.wait(sessA); a.State != msgstore.HubWaitAnswered {
		t.Fatalf("%+v", a)
	}

	ctx, cancel := context.WithCancel(context.Background())
	w.hub.set(routeWait, reply{hang: true})
	w.hub.arrived = func(string) { cancel() }
	base, name, _ := w.ch.BoundName(w.checkout)
	if a := w.ch.Wait(ctx, msgstore.HubWaitAsk{Checkout: w.checkout, Session: sessA, Base: base, Name: name, Seconds: 60}); a.State != msgstore.HubWaitNoAnswer {
		t.Fatalf("%+v", a)
	}
}

// TestBoundName: the checkout's hub name, and a checkout without one.
func TestBoundName(t *testing.T) {
	w := newWorld(t, "")
	base, name, err := w.ch.BoundName(w.checkout)
	if err != nil || name != "w1" || base == "" {
		t.Fatalf("%s %s %v", base, name, err)
	}
	if _, _, err := w.ch.BoundName(t.TempDir()); !errors.Is(err, ErrUnbound) {
		t.Fatalf("unbound: %v", err)
	}
	// A binding to another hub or name than the one asked for: no request.
	w.setFile(&claimFile{Session: sessA, Handle: handleA, State: stateHeld})
	a := w.ch.Wait(context.Background(), msgstore.HubWaitAsk{Checkout: w.checkout, Session: sessA, Base: base, Name: "w9", Seconds: 5})
	if a.State != msgstore.HubWaitUnclaimed || len(w.hub.all()) != 0 {
		t.Fatalf("%+v", a)
	}
}
