package server

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"aimem/internal/msgstore"
)

// hubWakeWorld is a machine's service with a hub channel whose hub is hub:
// each request arrives on asks and is answered by the test on answer.
type hubWakeWorld struct {
	s    *Server
	db   *msgstore.Store
	hub  *fakeHubChannel
	asks chan *heldAsk
}

type heldAsk struct {
	msgstore.HubWaitAsk
	ctx    context.Context
	answer chan msgstore.HubWaitAnswer
}

func newHubWakeWorld(t *testing.T) *hubWakeWorld {
	t.Helper()
	noRecheck(t)
	w := &hubWakeWorld{hub: &fakeHubChannel{pointAnswer: &msgstore.HubPointAnswer{}}, asks: make(chan *heldAsk, 16)}
	w.s, w.db = wakeWorld(t)
	w.hub.wait = func(ctx context.Context, ask msgstore.HubWaitAsk) msgstore.HubWaitAnswer {
		h := &heldAsk{HubWaitAsk: ask, ctx: ctx, answer: make(chan msgstore.HubWaitAnswer, 1)}
		w.asks <- h
		select {
		case a := <-h.answer:
			return a
		case <-ctx.Done():
			return msgstore.HubWaitAnswer{State: msgstore.HubWaitNoAnswer}
		}
	}
	w.s.WithHubChannel(w.hub)
	if _, err := w.db.SetHubWake(fakeBase, "w1", true, "op"); err != nil {
		t.Fatal(err)
	}
	return w
}

// wait opens the waiter's request of session, with the local name name.
func (w *hubWakeWorld) wait(session, name, turn string, seconds int) <-chan string {
	done := make(chan string, 1)
	go func() {
		r := local(w.s, "POST", "/v1/hub-channel/wait", fmt.Sprintf(`{"checkout":"/c","session":"%s","name":"%s","turn":"%s","wait_seconds":%d}`, session, name, turn, seconds))
		done <- fmt.Sprintf("%d %s", r.Code, strings.TrimSpace(r.Body.String()))
	}()
	return done
}

func (w *hubWakeWorld) asked(t *testing.T) *heldAsk {
	t.Helper()
	select {
	case a := <-w.asks:
		return a
	case <-time.After(10 * time.Second):
		t.Fatal("the hub was not asked")
		return nil
	}
}

// givenUp waits until the service gives the request up. Its limit is a
// synctest bubble's time, which passes only while nothing can run.
func (a *heldAsk) givenUp(t *testing.T, why string) {
	t.Helper()
	select {
	case <-a.ctx.Done():
	case <-time.After(20 * time.Second):
		t.Fatalf("%s, and the open request goes on", why)
	}
}

func (w *hubWakeWorld) notAsked(t *testing.T) {
	t.Helper()
	select {
	case a := <-w.asks:
		t.Fatalf("the hub was asked: %+v", a.HubWaitAsk)
	default:
	}
}

func waiting(mark byte, msgs ...string) msgstore.HubWaitAnswer {
	return msgstore.HubWaitAnswer{State: msgstore.HubWaitAnswered, Wait: msgstore.HubWait{Messages: msgs, Mark: strings.Repeat(string(mark), 32)}}
}

const (
	hubWoke   = `200 {"waits":true,"local":false,"hub":true}`
	localWoke = `200 {"waits":true,"local":true,"hub":false}`
	noneWoke  = `200 {"waits":false,"local":false,"hub":false}`
)

func (w *hubWakeWorld) asking(t *testing.T) hubAskView {
	t.Helper()
	r := local(w.s, "GET", "/v1/hub-channel/wakes?hub_base="+fakeBase+"&name=w1", "")
	var out struct {
		Asking hubAskView `json:"asking"`
	}
	if r.Code != 200 || json.Unmarshal(r.Body.Bytes(), &out) != nil {
		t.Fatalf("wakes: %d %s", r.Code, r.Body)
	}
	return out.Asking
}

func want(t *testing.T, label string, got <-chan string, want string) {
	t.Helper()
	select {
	case g := <-got:
		if g != want {
			t.Fatalf("%s: %s, want %s", label, g, want)
		}
	case <-time.After(20 * time.Second):
		t.Fatalf("%s: no answer", label)
	}
}

func TestHubWakeWakes(t *testing.T) {
	w := newHubWakeWorld(t)
	if v := w.asking(t); v.State != hubAskNone {
		t.Fatalf("before any wait: %+v", v)
	}
	open := w.wait("s", "", "idle", 60)
	a := w.asked(t)
	if a.Checkout != "/c" || a.Session != "s" || a.Base != fakeBase || a.Name != "w1" || a.Known != "" || a.Seconds < 55 || a.Seconds > 60 {
		t.Fatalf("the ask: %+v", a.HubWaitAsk)
	}
	if v := w.asking(t); v.State != hubAskWaiting {
		t.Fatalf("while it waits: %+v", v)
	}
	a.answer <- waiting('a', "hub:c1#1")
	want(t, "a message", open, hubWoke)
	if rs, _ := w.db.HubWakes(fakeBase, "w1"); len(rs) != 1 || rs[0].Message != "hub:c1#1" || rs[0].Reason != msgstore.WakeWoke {
		t.Fatalf("recorded: %+v", rs)
	}
	// The same message wakes no more; its mark is known from then on, and
	// one that comes beside it wakes.
	open = w.wait("s", "", "idle", 60)
	w.asked(t).answer <- waiting('a', "hub:c1#1")
	b := w.asked(t)
	if b.Known != strings.Repeat("a", 32) {
		t.Fatalf("known: %q", b.Known)
	}
	b.answer <- waiting('b', "hub:c1#1", "hub:c1#2")
	want(t, "a second message", open, hubWoke)
}

// TestHubWakeBesideALocalName: each channel wakes by itself and a fault of
// one does not end the other.
func TestHubWakeBesideALocalName(t *testing.T) {
	t.Run("the local name's message", func(t *testing.T) {
		w := newHubWakeWorld(t)
		w.db.SetWake("b", true, "op")
		open := w.wait("s-b", "b", "idle", 60)
		a := w.asked(t)
		ask2b(t, w.s, "q")
		want(t, "local", open, localWoke)
		if a.ctx.Err() == nil {
			t.Fatal("the hub's request outlived the answer")
		}
	})
	t.Run("the hub fails", func(t *testing.T) {
		w := newHubWakeWorld(t)
		w.db.SetWake("b", true, "op")
		open := w.wait("s-b", "b", "idle", 60)
		w.asked(t).answer <- msgstore.HubWaitAnswer{State: msgstore.HubWaitNoAnswer}
		parked(t, w.s, 2)
		ask2b(t, w.s, "q")
		want(t, "local", open, localWoke)
	})
	t.Run("the local claim is another's", func(t *testing.T) {
		w := newHubWakeWorld(t)
		open := w.wait("s-other", "b", "idle", 60)
		w.asked(t).answer <- waiting('a', "hub:c1#1")
		want(t, "hub", open, hubWoke)
	})
	t.Run("both", func(t *testing.T) {
		w := newHubWakeWorld(t)
		w.db.SetWake("b", true, "op")
		open := w.wait("s-b", "b", "idle", 60)
		a := w.asked(t)
		// The hub's answer is given while the local one is, so either may
		// be first; what was recorded is what the answer says.
		go func() { a.answer <- waiting('a', "hub:c1#1") }()
		ask2b(t, w.s, "q")
		got := <-open
		local, _ := w.db.Wakes("b")
		hub, _ := w.db.HubWakes(fakeBase, "w1")
		if got != fmt.Sprintf(`200 {"waits":true,"local":%v,"hub":%v}`, len(local) == 1, len(hub) == 1) {
			t.Fatalf("%s; local %d, hub %d", got, len(local), len(hub))
		}
	})
}

// TestHubWakeAsksOnlyWhenIdleAndOn: the hub is asked only while waking is on
// and no turn runs, and a request open when that ends is given up.
func TestHubWakeAsksOnlyWhenIdleAndOn(t *testing.T) { synctest.Test(t, hubWakeAsksOnlyWhenIdleAndOn) }

func hubWakeAsksOnlyWhenIdleAndOn(t *testing.T) {
	w := newHubWakeWorld(t)
	t.Cleanup(w.s.waits.stop)
	w.db.SetHubWake(fakeBase, "w1", false, "op")
	open := w.wait("s", "", "idle", 60)
	parked(t, w.s, 1)
	w.notAsked(t)
	if v := w.asking(t); v.State != hubAskOff {
		t.Fatalf("off: %+v", v)
	}
	w.db.SetHubWake(fakeBase, "w1", true, "op")
	w.s.waits.signal()
	a := w.asked(t)
	// A prompt begins a turn: the open request ends.
	hubPoint(t, w.s, "prompt")
	a.givenUp(t, "a turn began")
	parked(t, w.s, 1)
	w.notAsked(t)
	if v := w.asking(t); v.State != hubAskInTurn {
		t.Fatalf("in a turn: %+v", v)
	}
	// The turn's end asks again.
	hubPoint(t, w.s, "stop")
	a = w.asked(t)
	// Turned off by any caller of the socket, the open request ends too.
	if r := local(w.s, "POST", "/v1/hub-channel/wake/off", `{"hub_base":"`+fakeBase+`","name":"w1"}`); r.Code != 200 {
		t.Fatalf("off: %d %s", r.Code, r.Body)
	}
	a.givenUp(t, "waking was turned off")
	w.s.waits.stop()
	want(t, "the service stops", open, noneWoke)
}

// TestHubAskSinceAfterABreak: "since" is a time from which a session has
// asked without a break. A waiter asks again at once, so within the linger
// the time stays; after a longer break it is the new asking's.
func TestHubAskSinceAfterABreak(t *testing.T) { synctest.Test(t, hubAskSinceAfterABreak) }

func hubAskSinceAfterABreak(t *testing.T) {
	w := newHubWakeWorld(t)
	t.Cleanup(w.s.waits.stop)
	for _, c := range []struct {
		state string
		on    bool
	}{
		{hubAskWaiting, true},
		{hubAskOff, false},
		{msgstore.HubWaitNoAnswer, true},
	} {
		w.hub.wait = func(ctx context.Context, ask msgstore.HubWaitAsk) msgstore.HubWaitAnswer {
			if c.state == msgstore.HubWaitNoAnswer {
				return msgstore.HubWaitAnswer{State: c.state}
			}
			select { // nothing waits, for as long as was asked
			case <-time.After(time.Duration(ask.Seconds) * time.Second):
			case <-ctx.Done():
			}
			return msgstore.HubWaitAnswer{State: msgstore.HubWaitAnswered}
		}
		time.Sleep(time.Hour)
		w.db.SetHubWake(fakeBase, "w1", c.on, "op")
		// ask opens a wait of two seconds, looks at it and lets it end.
		ask := func() string {
			t.Helper()
			open := w.wait("s", "", "idle", 2)
			synctest.Wait()
			v := w.asking(t)
			if v.State != c.state {
				t.Fatalf("%s: %+v", c.state, v)
			}
			want(t, c.state, open, noneWoke)
			return v.Since
		}
		now := func() string { return time.Now().UTC().Format(time.RFC3339) }
		first := now()
		if got := ask(); got != first {
			t.Errorf("%s, the first asking: since %s, want %s", c.state, got, first)
		}
		for _, b := range []struct {
			pause time.Duration
			fresh bool
		}{{0, false}, {hubAskLinger, false}, {hubAskLinger + time.Second, true}, {24 * time.Hour, true}} {
			time.Sleep(b.pause)
			wanted := first
			if b.fresh {
				wanted = now()
			}
			if got := ask(); got != wanted {
				t.Errorf("%s, asked again after %v: since %s, want %s", c.state, b.pause, got, wanted)
			}
			first = wanted
		}
	}
}

func hubPoint(t *testing.T, s *Server, point string) {
	t.Helper()
	if r := local(s, "POST", "/v1/hub-channel/points/"+point, `{"checkout":"/c","session":"s"}`); r.Code != 200 {
		t.Fatalf("%s: %d %s", point, r.Code, r.Body)
	}
}

// TestHubWakeAnswerBeforeAPoint: an answer from before a delivery point is
// not acted on and records nothing: the point may have given the message.
func TestHubWakeAnswerBeforeAPoint(t *testing.T) {
	w := newHubWakeWorld(t)
	open := w.wait("s", "", "idle", 60)
	a := w.asked(t)
	w.hub.during = func() { a.answer <- waiting('a', "hub:c1#1") }
	hubPoint(t, w.s, "start") // says nothing of the turn: the session stays idle
	w.hub.during = nil
	b := w.asked(t)
	if b.Known != "" {
		t.Fatalf("known after an answer that was not acted on: %q", b.Known)
	}
	if rs, _ := w.db.HubWakes(fakeBase, "w1"); len(rs) != 0 {
		t.Fatalf("recorded: %+v", rs)
	}
	b.answer <- waiting('a', "hub:c1#1")
	want(t, "still waiting after the point", open, hubWoke)
}

// TestHubPointTurns: what each point says of the hub name's turn.
func TestHubPointTurns(t *testing.T) {
	for _, c := range []struct {
		label, point, body string
		answer             msgstore.HubPointAnswer
		before, want       bool
	}{
		{"a prompt", "prompt", "", msgstore.HubPointAnswer{}, false, true},
		{"a stop", "stop", "", msgstore.HubPointAnswer{}, true, false},
		{"a stop the hub's text refuses", "stop", "", msgstore.HubPointAnswer{Text: "x", Refuse: true}, true, true},
		{"a stop after a local text", "stop", `,"before_runes":3,"before_bytes":3`, msgstore.HubPointAnswer{}, true, true},
		{"a start inside a turn", "start", "", msgstore.HubPointAnswer{}, true, true},
		{"a start", "start", "", msgstore.HubPointAnswer{}, false, false},
		{"the session's end", "end", "", msgstore.HubPointAnswer{}, true, false},
	} {
		t.Run(c.label, func(t *testing.T) {
			w := newHubWakeWorld(t)
			w.hub.pointAnswer = &c.answer
			key := hubKey(fakeBase, "w1")
			if c.before {
				w.s.turns.set(key, "s", msgstore.MarkRunning)
			}
			if r := local(w.s, "POST", "/v1/hub-channel/points/"+c.point, `{"checkout":"/c","session":"s"`+c.body+`}`); r.Code != 200 {
				t.Fatalf("%d %s", r.Code, r.Body)
			}
			if got := w.s.turns.running(key, "s"); got != c.want {
				t.Fatalf("running %v", got)
			}
			if w.s.turns.running("w1", "s") {
				t.Fatal("the local name of the same spelling got the mark")
			}
		})
	}
}

// TestHubWakeTwoSessions: a second session of the checkout, which does not
// hold the name, neither ends nor delays the holder's request.
func TestHubWakeTwoSessions(t *testing.T) {
	w := newHubWakeWorld(t)
	holder := w.wait("s", "", "idle", 60)
	a := w.asked(t)
	w.wait("other", "", "idle", 60)
	b := w.asked(t)
	b.answer <- msgstore.HubWaitAnswer{State: msgstore.HubWaitUnclaimed}
	parked(t, w.s, 1)
	if a.ctx.Err() != nil {
		t.Fatal("the other session ended the holder's request")
	}
	if v := w.asking(t); v.State != hubAskWaiting {
		t.Fatalf("the holder's asking: %+v", v)
	}
	a.answer <- waiting('a', "hub:c1#1")
	want(t, "the holder", holder, hubWoke)
	// The same session's later wait takes the place of its first.
	first := w.wait("s", "", "idle", 60)
	w.asked(t)
	w.wait("s", "", "idle", 60)
	want(t, "the replaced one", first, noneWoke)
	w.asked(t)
	w.s.waits.stop()
}

// TestHubAskBackoff: requests that give nothing come 2, 4, 8 seconds and at
// most a minute apart, a delivery point ends the pause, and the first
// request after one is short.
func TestHubAskBackoff(t *testing.T) {
	var a hubAsk
	now := time.Now()
	for i, want := range []time.Duration{2, 4, 8, 16, 32, 60, 60} {
		a.failed(msgstore.HubWaitNoAnswer, "", now.Add(time.Duration(i)*time.Second))
		if got := a.next.Sub(now.Add(time.Duration(i) * time.Second)); got != want*time.Second {
			t.Fatalf("pause %d: %v", i, got)
		}
	}
	if !a.since.Equal(now) {
		t.Fatal("the time since which the hub does not answer moved")
	}

	w := newHubWakeWorld(t)
	open := w.wait("s", "", "idle", 60)
	w.asked(t).answer <- msgstore.HubWaitAnswer{State: msgstore.HubWaitRefused, Code: "credential_refused"}
	parked(t, w.s, 1)
	if v := w.asking(t); v.State != msgstore.HubWaitRefused || v.Code != "credential_refused" || v.Since == "" {
		t.Fatalf("refused: %+v", v)
	}
	b := w.asked(t) // after 2 seconds
	if b.Seconds != 1 {
		t.Fatalf("the first request after a refusal: %d seconds", b.Seconds)
	}
	if v := w.asking(t); v.State != msgstore.HubWaitRefused {
		t.Fatalf("while it asks again: %+v", v)
	}
	b.answer <- msgstore.HubWaitAnswer{State: msgstore.HubWaitAnswered}
	if c := w.asked(t); c.Seconds < 10 {
		t.Fatalf("after the answer: %d seconds", c.Seconds)
	}
	if v := w.asking(t); v.State != hubAskWaiting {
		t.Fatalf("after the answer: %+v", v)
	}
	w.s.waits.stop()
	want(t, "stopped", open, noneWoke)
}

func TestHubChannelWaitRefusals(t *testing.T) {
	w := newHubWakeWorld(t)
	for label, body := range map[string]string{
		"a checkout without a hub name": `{"checkout":"/local","session":"s","wait_seconds":1}`,
		"no session":                    `{"checkout":"/c","wait_seconds":1}`,
		"no time":                       `{"checkout":"/c","session":"s"}`,
		"too long":                      `{"checkout":"/c","session":"s","wait_seconds":61}`,
		"a turn of another word":        `{"checkout":"/c","session":"s","wait_seconds":1,"turn":"busy"}`,
		"a hub name as the local one":   `{"checkout":"/c","session":"s","wait_seconds":1,"name":"hub:w1"}`,
		"an unknown field":              `{"checkout":"/c","session":"s","wait_seconds":1,"handle":"h"}`,
	} {
		if r := local(w.s, "POST", "/v1/hub-channel/wait", body); r.Code != 400 && r.Code != 409 {
			t.Errorf("%s: %d %s", label, r.Code, r.Body)
		}
	}
	w.notAsked(t)
	s, _ := testServer(t)
	if r := local(s, "POST", "/v1/hub-channel/wait", `{"checkout":"/c","session":"s","wait_seconds":1}`); r.Code != 404 {
		t.Fatalf("a service without a hub channel: %d %s", r.Code, r.Body)
	}
}

// TestHubWakeSettingRoutes: on and the bound are the operator's (W4), off
// and the reading are open, and a setting leaves the local name's alone.
func TestHubWakeSettingRoutes(t *testing.T) {
	w := newHubWakeWorld(t)
	name := `"hub_base":"` + fakeBase + `","name":"w1"`
	var mu sync.Mutex
	do := func(method, path, body string) *httptest.ResponseRecorder {
		mu.Lock()
		defer mu.Unlock()
		return local(w.s, method, path, body)
	}
	for _, c := range [][3]string{{"POST", "/v1/hub-channel/wake/on", `{` + name + `}`}, {"PUT", "/v1/hub-channel/wake/bound", `{` + name + `,"per_hour":3}`}} {
		if r := do(c[0], c[1], c[2]); r.Code != 403 || !strings.Contains(r.Body.String(), "operator's command") {
			t.Errorf("%s by a caller nobody can read: %d %s", c[1], r.Code, r.Body)
		}
	}
	setting := func() msgstore.WakeSetting {
		t.Helper()
		ws, err := w.db.HubWakeSetting(fakeBase, "w1")
		if err != nil {
			t.Fatal(err)
		}
		return ws
	}
	was := setting()
	if r := asPerson(w.s, "PUT", "/v1/hub-channel/wake/bound", `{`+name+`,"per_hour":3}`); r.Code != 200 || setting().PerHour != 3 || setting().On != was.On {
		t.Fatalf("a person's bound: %d %s, %+v", r.Code, r.Body, setting())
	}
	for _, n := range []string{"0", "361", "-1"} {
		if r := asPerson(w.s, "PUT", "/v1/hub-channel/wake/bound", `{`+name+`,"per_hour":`+n+`}`); r.Code != 400 || setting().PerHour != 3 {
			t.Errorf("a bound of %s: %d %s", n, r.Code, r.Body)
		}
	}
	if r := do("POST", "/v1/hub-channel/wake/off", `{`+name+`}`); r.Code != 200 || !strings.Contains(r.Body.String(), `"hub:w1"`) {
		t.Fatalf("off: %d %s", r.Code, r.Body)
	}
	if setting().On {
		t.Fatal("off left waking on")
	}
	if r := asPerson(w.s, "POST", "/v1/hub-channel/wake/on", `{`+name+`}`); r.Code != 200 || !setting().On || setting().PerHour != 3 {
		t.Fatalf("a person's on: %d %s, %+v", r.Code, r.Body, setting())
	}
	for _, body := range []string{`{}`, `{"hub_base":"http://hub.test","name":"w1"}`, `{"hub_base":"` + fakeBase + `","name":"W 1"}`, `{` + name + `,"key":"k"}`} {
		if r := do("POST", "/v1/hub-channel/wake/off", body); r.Code != 400 {
			t.Errorf("%s: %d %s", body, r.Code, r.Body)
		}
	}
	if r := do("GET", "/v1/hub-channel/wakes?name=w1", ""); r.Code != 400 {
		t.Errorf("wakes without the hub: %d %s", r.Code, r.Body)
	}
	if ws, err := w.db.WakeSettings(""); err != nil || ws[0].On || ws[1].On {
		t.Fatalf("the local settings: %+v, %v", ws, err)
	}
}

// TestHubWakeWaitsForARunningPoint: while a delivery point of the name
// runs, the hub is not asked, also when the session reads idle.
func TestHubWakeWaitsForARunningPoint(t *testing.T) { synctest.Test(t, hubWakeWaitsForARunningPoint) }

func hubWakeWaitsForARunningPoint(t *testing.T) {
	w := newHubWakeWorld(t)
	t.Cleanup(w.s.waits.stop)
	open := w.wait("s", "", "idle", 60)
	a := w.asked(t)
	// The least time between two requests is over, so only the point holds
	// the next one back.
	w.s.hubAsks.with(hubKey(fakeBase, "w1"), "s", func(a *hubAsk, _ hubPointCount) { a.started = time.Time{} })
	w.hub.during = func() {
		a.givenUp(t, "a point began")
		synctest.Wait() // the wait has decided whether to ask again
		w.notAsked(t)
	}
	hubPoint(t, w.s, "start")
	w.asked(t).answer <- waiting('a', "hub:c1#1")
	want(t, "after the point", open, hubWoke)
}

// TestHubWakeAnswerInATurn: a turn that began without a point (another
// waiter's word) keeps the answer from waking, records nothing and leaves
// the messages unknown, so the next request brings them again.
func TestHubWakeAnswerInATurn(t *testing.T) {
	w := newHubWakeWorld(t)
	key := hubKey(fakeBase, "w1")
	open := w.wait("s", "", "idle", 60)
	a := w.asked(t)
	w.s.turns.set(key, "s", msgstore.MarkRunning)
	a.answer <- waiting('a', "hub:c1#1")
	parked(t, w.s, 1)
	if rs, _ := w.db.HubWakes(fakeBase, "w1"); len(rs) != 0 {
		t.Fatalf("recorded in a turn: %+v", rs)
	}
	w.s.turns.set(key, "s", msgstore.MarkIdle)
	w.s.waits.signal()
	b := w.asked(t)
	if b.Known != "" {
		t.Fatalf("known: %q", b.Known)
	}
	b.answer <- waiting('a', "hub:c1#1")
	want(t, "after the turn", open, hubWoke)
	if v := w.asking(t); v.State != hubAskNone {
		t.Fatalf("right after a wake: %+v", v)
	}
}

// TestHubAskPace: a hub that answers at once is asked at most once a
// second, and a delivery point ends a pause after failures.
func TestHubAskPace(t *testing.T) {
	w := newHubWakeWorld(t)
	began := time.Now()
	w.wait("s", "", "idle", 60)
	for range 2 {
		w.asked(t).answer <- msgstore.HubWaitAnswer{State: msgstore.HubWaitAnswered}
	}
	a := w.asked(t)
	if d := time.Since(began); d < 2*time.Second {
		t.Fatalf("three requests in %v", d)
	}
	a.answer <- msgstore.HubWaitAnswer{State: msgstore.HubWaitNoAnswer}
	parked(t, w.s, 1)
	w.s.hubAsks.with(hubKey(fakeBase, "w1"), "s", func(a *hubAsk, _ hubPointCount) { a.fails, a.next = 9, time.Now().Add(time.Hour) })
	hubPoint(t, w.s, "start")
	if b := w.asked(t); b.Seconds < 10 {
		t.Fatalf("after a point: %d seconds", b.Seconds)
	}
	w.s.waits.stop()
}

// TestHubWakeAnswerMeetsAPoint: a point that began just as the answer came
// (no signal reached the open request) drops the answer whole: no record,
// no wake, and the next request does not call its messages known.
func TestHubWakeAnswerMeetsAPoint(t *testing.T) {
	w := newHubWakeWorld(t)
	key := hubKey(fakeBase, "w1")
	open := w.wait("s", "", "idle", 60)
	a := w.asked(t)
	// The request is waited for by now. If it is not, the point is seen
	// earlier and the request given up: the same outcome, by another way.
	time.Sleep(200 * time.Millisecond)
	w.s.hubAsks.point(key, 1)
	w.s.hubAsks.point(key, -1)
	a.answer <- waiting('a', "hub:c1#1")
	b := w.asked(t)
	if b.Known != "" {
		t.Fatalf("known: %q", b.Known)
	}
	if rs, _ := w.db.HubWakes(fakeBase, "w1"); len(rs) != 0 {
		t.Fatalf("recorded: %+v", rs)
	}
	b.answer <- waiting('a', "hub:c1#1")
	want(t, "the next request", open, hubWoke)
}

// hangingBinding is a hub channel whose every lookup of the binding, while
// hang is set, waits for a release of its own.
type hangingBinding struct {
	*fakeHubChannel
	hang            atomic.Bool
	inside, release chan struct{}
}

func (h *hangingBinding) BoundName(checkout string) (string, string, error) {
	if h.hang.Load() {
		h.inside <- struct{}{}
		<-h.release
	}
	return h.fakeHubChannel.BoundName(checkout)
}

// TestHubWakeLookupHangs: while a lookup of the binding for a record hangs,
// as on a network drive that went away, other writes to the messages go on;
// the wake is recorded once the lookup answers.
func TestHubWakeLookupHangs(t *testing.T) {
	w := newHubWakeWorld(t)
	h := &hangingBinding{fakeHubChannel: w.hub, inside: make(chan struct{}), release: make(chan struct{})}
	w.s.WithHubChannel(h)
	open := w.wait("s", "", "idle", 60)
	a := w.asked(t)
	h.hang.Store(true)
	a.answer <- waiting('a', "hub:c1#1")
	for lookups := 0; ; lookups++ {
		select {
		case <-h.inside:
		case r := <-open:
			rs, err := w.db.HubWakes(fakeBase, "w1")
			if r != hubWoke || lookups == 0 || err != nil || len(rs) != 1 {
				t.Fatalf("after %d lookups: %s, records %+v, %v", lookups, r, rs, err)
			}
			return
		}
		wrote := make(chan error, 1)
		go func() {
			_, err := w.db.SetHubWake(fakeBase, "w9", true, "op")
			wrote <- err
		}()
		select {
		case err := <-wrote:
			if err != nil {
				t.Error(err)
			}
		case <-time.After(30 * time.Second): // reached only by a write that is held
			t.Errorf("another write waits for lookup %d", lookups+1)
		}
		h.release <- struct{}{}
	}
}

// TestHubWakeBindingMoves: the checkout's binding changes between the hub's
// answer and the record. The answer wakes nobody and is not recorded, and
// the messages count as new once the checkout is bound to the name again.
func TestHubWakeBindingMoves(t *testing.T) {
	for _, c := range []struct {
		name string
		to   fakeBound
	}{
		{"removed", fakeBound{err: &msgstore.Refusal{Kind: "unbound", Reason: "bound to no hub name"}}},
		{"unreadable", fakeBound{err: &msgstore.Refusal{Kind: "invalid", Reason: "cannot be read"}}},
		{"another name", fakeBound{base: fakeBase, name: "w3"}},
		{"another hub", fakeBound{base: "https://hub2.test", name: "w1"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			w := newHubWakeWorld(t)
			open := w.wait("s", "", "idle", 60)
			a := w.asked(t)
			w.hub.bound.Store(&c.to)
			a.answer <- waiting('a', "hub:c1#1")
			b := w.asked(t)
			if b.Known != "" {
				t.Fatalf("known: %q", b.Known)
			}
			if rs, _ := w.db.HubWakes(fakeBase, "w1"); len(rs) != 0 {
				t.Fatalf("recorded: %+v", rs)
			}
			w.hub.bound.Store(nil)
			b.answer <- waiting('a', "hub:c1#1")
			want(t, "bound again", open, hubWoke)
		})
	}
}

// TestHubWakeStoreFails: a store that cannot be read, or that cannot take
// the record, answers an error and never "nothing waits": the waiter asks
// again at once after that answer, and pauses after an error.
func TestHubWakeStoreFails(t *testing.T) {
	for _, table := range []string{"hub_wake_settings", "hub_wakes"} {
		t.Run(table, func(t *testing.T) {
			w := newHubWakeWorld(t)
			db, err := sql.Open("sqlite", filepath.Join(w.s.reg.Root(), "messages", "messages.db"))
			if err != nil {
				t.Fatal(err)
			}
			_, err = db.Exec("DROP TABLE " + table)
			db.Close()
			if err != nil {
				t.Fatal(err)
			}
			open := w.wait("s", "", "idle", 60)
			if table == "hub_wakes" {
				w.asked(t).answer <- waiting('a', "hub:c1#1")
			}
			select {
			case got := <-open:
				if !strings.HasPrefix(got, "500 ") {
					t.Fatal(got)
				}
			case <-time.After(20 * time.Second):
				t.Fatal("no answer")
			}
		})
	}
}

// TestHubWaitOfOneSecond: the least wait asks the hub, so a message that
// waits already wakes. With less than a second left, a request ends with its
// wait, and a wait the hub has answered does not ask again. The time stands
// still while the service runs (synctest), so the time left is the one set
// here on any machine.
func TestHubWaitOfOneSecond(t *testing.T) { synctest.Test(t, hubWaitOfOneSecond) }

func hubWaitOfOneSecond(t *testing.T) {
	w := newHubWakeWorld(t)
	t.Cleanup(w.s.waits.stop)
	open := w.wait("s", "", "idle", 1)
	a := w.asked(t)
	if a.Seconds != 1 {
		t.Fatalf("asked for %d seconds", a.Seconds)
	}
	a.answer <- waiting('a', "hub:c1#1")
	want(t, "a waiting message", open, hubWoke)

	// waitFor is a wait with left to go, begun when a request may start.
	waitFor := func(left time.Duration) <-chan string {
		time.Sleep(hubAskGap)
		w.s.turns.set(hubKey(fakeBase, "w1"), "s", msgstore.MarkIdle)
		done, end := make(chan string, 1), time.Now().Add(left)
		go func() {
			woke, err := w.s.waitHub(t.Context(), w.db, msgstore.HubWaitAsk{Checkout: "/c", Session: "s", Base: fakeBase, Name: "w1"}, end)
			done <- fmt.Sprintf("woke %v, error %v, %v after its end", woke, err, time.Since(end))
		}()
		return done
	}
	const ended = "woke false, error <nil>, 0s after its end"

	open = waitFor(500 * time.Millisecond)
	b := w.asked(t)
	if b.Seconds != 1 {
		t.Fatalf("asked for %d seconds with less than one left", b.Seconds)
	}
	want(t, "nothing waits", open, ended)
	if b.ctx.Err() == nil {
		t.Fatal("the request outlived its wait")
	}
	if v := w.asking(t); v.State != hubAskWaiting {
		t.Fatalf("a request that its wait ended reads as %+v", v)
	}

	open = waitFor(hubAskGap + 500*time.Millisecond)
	w.asked(t).answer <- msgstore.HubWaitAnswer{State: msgstore.HubWaitAnswered}
	want(t, "answered", open, ended)
	w.notAsked(t)
}

// TestHubAskGap: two requests start at least a second apart also when a
// point of another session, a change of the setting or a failure and a
// point came between them.
func TestHubAskGap(t *testing.T) {
	for label, between := range map[string]func(t *testing.T, w *hubWakeWorld, a *heldAsk){
		"a point of another session": func(t *testing.T, w *hubWakeWorld, _ *heldAsk) {
			if r := local(w.s, "POST", "/v1/hub-channel/points/start", `{"checkout":"/c","session":"other","pid":1}`); r.Code != 200 {
				t.Errorf("point: %d %s", r.Code, r.Body)
			}
		},
		"a later wait of the session": func(t *testing.T, w *hubWakeWorld, a *heldAsk) {
			w.wait("s", "", "idle", 60)
			<-a.ctx.Done()
		},
		"off and on": func(t *testing.T, w *hubWakeWorld, a *heldAsk) {
			w.db.SetHubWake(fakeBase, "w1", false, "op")
			w.s.waits.signal()
			<-a.ctx.Done()
			w.db.SetHubWake(fakeBase, "w1", true, "op")
			w.s.waits.signal()
		},
		"a failure and a point": func(t *testing.T, w *hubWakeWorld, a *heldAsk) {
			a.answer <- msgstore.HubWaitAnswer{State: msgstore.HubWaitNoAnswer}
			parked(t, w.s, 1)
			hubPoint(t, w.s, "start")
		},
	} {
		t.Run(label, func(t *testing.T) {
			w := newHubWakeWorld(t)
			// The service's own time of the last start: this test's clock
			// would add how long each goroutine waited to run.
			started := func() (at time.Time) {
				w.s.hubAsks.with(hubKey(fakeBase, "w1"), "s", func(a *hubAsk, _ hubPointCount) { at = a.started })
				return at
			}
			w.wait("s", "", "idle", 60)
			a := w.asked(t)
			first := started()
			between(t, w, a)
			w.asked(t)
			if d := started().Sub(first); d < time.Second {
				t.Fatalf("two requests %v apart", d)
			}
			w.s.waits.stop()
		})
	}
}

// TestHubAskOffKeepsTheFailure: turning waking off and on during the pause
// after a failure shows the failure again, not "off".
func TestHubAskOffKeepsTheFailure(t *testing.T) {
	w := newHubWakeWorld(t)
	w.wait("s", "", "idle", 60)
	w.asked(t).answer <- msgstore.HubWaitAnswer{State: msgstore.HubWaitNoAnswer}
	parked(t, w.s, 1)
	w.s.hubAsks.with(hubKey(fakeBase, "w1"), "s", func(a *hubAsk, _ hubPointCount) { a.next = time.Now().Add(time.Hour) })
	since := w.asking(t).Since
	reads := func(on bool, state string) {
		t.Helper()
		w.db.SetHubWake(fakeBase, "w1", on, "op")
		w.s.waits.signal()
		for end := time.Now().Add(20 * time.Second); w.asking(t).State != state; time.Sleep(5 * time.Millisecond) {
			if time.Now().After(end) {
				t.Fatalf("on %v: %+v, want %s", on, w.asking(t), state)
			}
		}
	}
	reads(false, hubAskOff)
	reads(true, msgstore.HubWaitNoAnswer)
	if v := w.asking(t); v.Since != since {
		t.Fatalf("since %s, then %s", since, v.Since)
	}
	w.s.waits.stop()
}

// TestAskHubGivenUpHere: a request that this side ended is never read as a
// hub that does not answer, whichever of the two is heard first.
func TestAskHubGivenUpHere(t *testing.T) {
	w := newHubWakeWorld(t)
	w.hub.wait = func(context.Context, msgstore.HubWaitAsk) msgstore.HubWaitAnswer {
		return msgstore.HubWaitAnswer{State: msgstore.HubWaitNoAnswer}
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	for range 100 {
		if a, open := w.s.askHub(ctx, w.db, msgstore.HubWaitAsk{Checkout: "/c", Session: "s", Base: fakeBase, Name: "w1"}, 0, nil); a != nil || open {
			t.Fatalf("%+v, open %v", a, open)
		}
	}
}

// TestHubWakeForNobody: an answer that comes as its waiter is replaced or
// gone records no wake. The answer and that end are ready together, so
// either may be read first: many rounds, each right in both orders.
func TestHubWakeForNobody(t *testing.T) {
	w := newHubWakeWorld(t)
	key := hubKey(fakeBase, "w1")
	for i := range 80 {
		session, ctx := fmt.Sprintf("s%d", i), t.Context()
		ctx, cancel := context.WithCancel(ctx)
		end := cancel
		if i%2 == 0 {
			end = func() { w.s.hubHeld.open(key + "\n" + session) }
		}
		w.hub.wait = func(context.Context, msgstore.HubWaitAsk) msgstore.HubWaitAnswer {
			end()
			return waiting('a', fmt.Sprintf("hub:c1#%d", i+1))
		}
		yes, err := w.s.waitHub(ctx, w.db, msgstore.HubWaitAsk{Checkout: "/c", Session: session, Base: fakeBase, Name: "w1"}, time.Now().Add(time.Minute))
		cancel()
		if err != nil || yes {
			t.Fatalf("round %d: woke %v, %v", i, yes, err)
		}
	}
	if rs, _ := w.db.HubWakes(fakeBase, "w1"); len(rs) != 0 {
		t.Fatalf("%d wakes recorded for nobody", len(rs))
	}
}
