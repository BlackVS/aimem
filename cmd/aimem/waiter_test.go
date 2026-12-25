package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"aimem/internal/msgstore"
	"aimem/internal/waitstate"
)

// The waiter's tests run `aimem waiter` (runWaiter) against a real local
// service, with the delivery hook (runDeliver) writing the turn as Claude
// Code's hooks would, and with short times: a request of 1 s, a settle of
// 300 ms, the state read every 20 ms.
//
// No test here fails because the machine paused one of its goroutines: a
// test waits for an event of the code (an answer, a token, a request, the
// settle's gate below), and hangGuard only ends a test whose waiter hangs.
// Nothing a test compares is as long as hangGuard.

const testSettle = 300 * time.Millisecond

// hangGuard ends a test whose waiter hangs.
const hangGuard = 2 * time.Minute

// refusedSettle is the settle of the tests in which a delivery's Stop
// runs while the waiter waits it out: in the product the settle is the
// delivery hook's timeout, which the delivery always ends within.
const refusedSettle = 3 * time.Second

// waiterWorld is a service with a, and b registered for Claude Code and
// claimed by session S1 through the delivery's start, which also marks
// S1 idle. Waking is on for b when on is true.
func waiterWorld(t *testing.T, on bool) *namesWorld {
	t.Helper()
	lockWaits(t, hangGuard)
	w := newNamesWorld(t)
	w.agent("a")
	w.ok("register", "b", "--client", "claude-code", "--role", "test b")
	w.env[msgstore.NameEnv] = "b"
	w.env["CLAUDE_PROJECT_DIR"] = w.checkout
	w.env["CLAUDE_CODE_ENTRYPOINT"] = interactiveEntrypoint
	w.hook("SessionStart", "S1", map[string]any{"source": "startup"})
	if !strings.Contains(w.ok("status", "b", "--session", "S1"), "holds local:b") {
		t.Fatal("the start did not claim b for S1")
	}
	w.setWake(on)
	return w
}

// lockWaits lets every side of a test wait for the state's lock until its
// holder lets go: the waiter, the delivery and a read. No test of a
// waiterWorld is about a lock not had in time, and a holder the machine
// paused then makes no side give up.
func lockWaits(t *testing.T, d time.Duration) {
	t.Helper()
	w, tw, rw := waiterLockWait, turnLockWait, waitstate.ReadWait
	waiterLockWait, turnLockWait, waitstate.ReadWait = d, d, d
	t.Cleanup(func() { waiterLockWait, turnLockWait, waitstate.ReadWait = w, tw, rw })
}

// setWake sets b's waking in the store: `aimem names wake on` is the
// operator's command, refused from a test run inside an agent's session.
// It is set before a waiter is armed, so no open request misses it.
func (w *namesWorld) setWake(on bool) {
	w.t.Helper()
	db, err := msgstore.Open(w.root)
	if err != nil {
		w.t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.SetWake("b", on, "test"); err != nil {
		w.t.Fatal(err)
	}
}

func (w *namesWorld) wakes() []msgstore.WakeRecord {
	w.t.Helper()
	db, err := msgstore.Open(w.root)
	if err != nil {
		w.t.Fatal(err)
	}
	defer db.Close()
	r, err := db.Wakes("b")
	if err != nil {
		w.t.Fatal(err)
	}
	return r
}

// waiter is the waiter's environment for one hook event of session. Its
// life is an hour: a waiter that should end ends by an event, and a test
// that wants it to end by its life sets a short one.
func (w *namesWorld) waiter(event, session string, extra map[string]any) waiterEnv {
	in := map[string]any{"hook_event_name": event, "session_id": session}
	for k, v := range extra {
		in[k] = v
	}
	raw, _ := json.Marshal(in)
	return waiterEnv{
		wait: socketWait, root: w.root, dir: w.checkout, getenv: func(k string) string { return w.env[k] },
		in: bytes.NewReader(raw), ask: 1, life: time.Hour, tick: 20 * time.Millisecond,
		settle: testSettle, retry: 20 * time.Millisecond, retryFor: 300 * time.Millisecond,
	}
}

// armed runs a waiter in the background; its answer arrives on the channel.
func armed(env waiterEnv) <-chan bool {
	ch := make(chan bool, 1)
	go func() { ch <- runWaiter(env) }()
	return ch
}

// armedAt waits until the session's state holds a token other than before.
func (w *namesWorld) armedAt(session, before string) string {
	w.t.Helper()
	// The guard is read before each look, so the look after it has passed
	// still counts.
	deadline := time.Now().Add(hangGuard)
	for {
		past := !time.Now().Before(deadline)
		if s, ok, _ := waitstate.Read(w.root, session); ok && s.Token != "" && s.Token != before {
			return s.Token
		}
		if past {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	w.t.Fatal("the waiter was not armed")
	return ""
}

func answer(t *testing.T, ch <-chan bool) bool {
	t.Helper()
	select {
	case v := <-ch:
		return v
	case <-time.After(hangGuard):
		t.Fatalf("the waiter gave no answer within %s", hangGuard)
		return false
	}
}

// settleGate holds a waiter's settle until the test opens it: until then
// the settle's clock stands at a time before the arming, so the settle has
// not passed however long the test takes; once open, it has. It also
// tells when the waiter has entered its settle: the service answered it
// and it now waits for the turn's verdict.
type settleGate struct {
	t0      time.Time
	open    chan struct{}
	once    sync.Once
	entered chan struct{}
	inOnce  sync.Once
}

func gateSettle(t *testing.T, env *waiterEnv) *settleGate {
	g := &settleGate{t0: time.Now(), open: make(chan struct{}), entered: make(chan struct{})}
	env.now = func() time.Time {
		g.inOnce.Do(func() { close(g.entered) })
		select {
		case <-g.open:
			return time.Now().Add(time.Hour)
		default:
			return g.t0
		}
	}
	env.sleepUntil = func(time.Time) bool { <-g.open; return true }
	t.Cleanup(g.release)
	return g
}

func (g *settleGate) release() { g.once.Do(func() { close(g.open) }) }

// waitEntered waits until the waiter has entered its settle; a waiter
// that ends first decided without it.
func (g *settleGate) waitEntered(t *testing.T, ch <-chan bool) {
	t.Helper()
	select {
	case <-g.entered:
	case v := <-ch:
		t.Fatalf("the waiter ended (%v) without waiting out its settle", v)
	case <-time.After(hangGuard):
		t.Fatalf("the waiter did not enter its settle within %s", hangGuard)
	}
}

// neverAsks is a request that fails the test: the waiter must not ask.
func neverAsks(t *testing.T) func(context.Context, any) (int, []byte, error) {
	return func(context.Context, any) (int, []byte, error) {
		t.Error("the waiter asked the service")
		return 404, []byte("404 page not found"), nil
	}
}

func silent(t *testing.T, ch <-chan bool, for_ time.Duration) {
	t.Helper()
	select {
	case v := <-ch:
		t.Fatalf("the waiter ended (%v) within %s", v, for_)
	case <-time.After(for_):
	}
}

var nextKey atomic.Int64

func (w *namesWorld) mail(important bool, text string) {
	w.t.Helper()
	req := map[string]any{"to": []string{"b"}, "subject": "subject " + text, "text": text, "idempotency_key": fmt.Sprintf("k%d", nextKey.Add(1))}
	if important {
		req["important"] = true
	}
	if code, body := w.send("a", req); code != 200 {
		w.t.Fatalf("send: %d %s", code, body)
	}
}

func (w *namesWorld) turn(session string) string {
	w.t.Helper()
	s, ok, err := waitstate.Read(w.root, session)
	if err != nil || !ok {
		w.t.Fatalf("state of %s: %v %v", session, ok, err)
	}
	return s.Turn
}

// TestWaiterLine: the line that wakes is fixed text that says only that
// mail waits; it names no message and asks the model for nothing.
func TestWaiterLine(t *testing.T) {
	if waiterLine != "aimem: a message from another agent waits for this session." {
		t.Fatalf("the waking line changed: %q", waiterLine)
	}
	low := strings.ToLower(waiterLine)
	for _, word := range []string{"please", "reply", "answer", "read", "run", "call", "use", "check", "respond", "must", "should", "?", "`", "\n"} {
		if strings.Contains(low, word) {
			t.Fatalf("the waking line holds %q: %q", word, waiterLine)
		}
	}
}

// Row: waking off. An important message waits and the waiter never fires:
// its requests stay open to their time and answer false; nothing is
// recorded.
func TestWaiterOff(t *testing.T) {
	w := waiterWorld(t, false)
	w.mail(true, "off text")
	env := w.waiter("Stop", "S1", nil)
	env.life = 2500 * time.Millisecond
	// Each request is held open by the service until its wait_seconds (1 s)
	// and answered false, so a life of 2.5 s has room for at most three. A
	// waiter that spun, or a service that answered at once, asks many more.
	// A pause of the machine can only make fewer, down to none when it
	// outlasts the life, and may end a request in an error; no request is
	// ever answered true.
	var calls, woke atomic.Int32
	env.wait = func(ctx context.Context, body any) (int, []byte, error) {
		calls.Add(1)
		code, data, err := socketWait(ctx, body)
		var a struct{ Waits bool }
		if err == nil && code == http.StatusOK && json.Unmarshal(data, &a) == nil && a.Waits {
			woke.Add(1)
		}
		return code, data, err
	}
	if answer(t, armed(env)) {
		t.Fatal("woke with waking off")
	}
	if n := calls.Load(); n > 3 {
		t.Fatalf("%d requests in a life of %s: a waiter with waking off spun", n, env.life)
	}
	if n := woke.Load(); n != 0 {
		t.Fatalf("%d requests were answered true with waking off", n)
	}
	// The message is recorded as met by waking off, and counts toward
	// nothing.
	if r := w.wakes(); len(r) != 1 || r[0].Reason != msgstore.WakeOffReason || r[0].Wake != 0 {
		t.Fatalf("recorded with waking off: %+v", r)
	}
}

// Row: waking on, an important message to an idle session: one wake,
// recorded once, and the session marked running.
func TestWaiterWakesAnIdleSession(t *testing.T) {
	w := waiterWorld(t, true)
	ch := armed(w.waiter("Stop", "S1", nil))
	w.armedAt("S1", "")
	time.Sleep(testSettle) // the settle after arming has passed: the session is idle
	w.mail(true, "wake text")
	if !answer(t, ch) {
		t.Fatal("the waiter did not wake the session")
	}
	if r := w.wakes(); len(r) != 1 || r[0].Over {
		t.Fatalf("wakes: %+v", r)
	}
	if w.turn("S1") != waitstate.Running {
		t.Fatal("a woken session is not marked running")
	}
	// The woken turn's end delivers the message, and the next waiter is
	// not woken again for it.
	out := w.hook("Stop", "S1", nil)
	if !strings.Contains(out, `"decision":"block"`) || !strings.Contains(out, "wake text") {
		t.Fatalf("the woken turn's end: %q", out)
	}
	env := w.waiter("Stop", "S1", map[string]any{"stop_hook_active": true})
	env.life = 1500 * time.Millisecond
	if answer(t, armed(env)) {
		t.Fatal("woken twice for one message")
	}
	if r := w.wakes(); len(r) != 1 {
		t.Fatalf("wakes after the turn: %+v", r)
	}
}

// Row: waking on, an ordinary message: no wake.
func TestWaiterOrdinaryMessage(t *testing.T) {
	w := waiterWorld(t, true)
	env := w.waiter("Stop", "S1", nil)
	env.life = 2 * time.Second
	ch := armed(env)
	w.armedAt("S1", "")
	w.mail(false, "ordinary text")
	if answer(t, ch) {
		t.Fatal("an ordinary message woke the session")
	}
	if r := w.wakes(); len(r) != 0 {
		t.Fatalf("wakes: %+v", r)
	}
}

// Row: a message arrives while a turn runs. The waiter armed at the last
// turn's end leaves without a line; the running turn's end delivers it.
// The waiter ends with the session, not by a time of the test's.
func TestWaiterLeavesARunningTurn(t *testing.T) {
	w := waiterWorld(t, true)
	ch := armed(w.waiter("Stop", "S1", nil))
	w.armedAt("S1", "")
	time.Sleep(testSettle)
	w.prompt("S1") // a turn starts: the delivery marks it running, here and in the service
	if w.turn("S1") != waitstate.Running {
		t.Fatal("the prompt did not mark the turn running")
	}
	w.mail(true, "mid-turn text")
	// The service reads the session in a turn: it answers nothing, and
	// records the message as met by a turn, counted toward nothing.
	deadline := time.Now().Add(hangGuard)
	for r := w.wakes(); len(r) != 1 || r[0].Reason != msgstore.WakeInTurn || r[0].Wake != 0; r = w.wakes() {
		if time.Now().After(deadline) {
			t.Fatalf("records: %+v", r)
		}
		time.Sleep(20 * time.Millisecond)
	}
	out := w.hook("Stop", "S1", nil)
	if !strings.Contains(out, `"decision":"block"`) || !strings.Contains(out, "mid-turn text") {
		t.Fatalf("the turn's end did not deliver the message: %q", out)
	}
	if out := w.hook("Stop", "S1", map[string]any{"stop_hook_active": true}); out != "" {
		t.Fatalf("the end of the continued turn: %q", out)
	}
	runWaiter(w.waiter("SessionEnd", "S1", nil))
	if answer(t, ch) {
		t.Fatal("the waiter put a line into a running turn")
	}
	if r := w.wakes(); len(r) != 1 || r[0].Reason != msgstore.WakeInTurn {
		t.Fatalf("records after the turn: %+v", r)
	}
}

// Row (the architect's correction): true 3 s after arming, scaled here to
// a third of the settle, with the session idle: the waiter waits out the
// settle and wakes it once.
func TestWaiterTrueWithinTheSettle(t *testing.T) {
	w := waiterWorld(t, true)
	w.hook("Stop", "S1", nil) // the turn's end: idle
	ch := armed(w.waiter("Stop", "S1", nil))
	w.armedAt("S1", "")
	s, _, _ := waitstate.Read(w.root, "S1")
	time.Sleep(testSettle / 3)
	w.mail(true, "early text")
	if !answer(t, ch) {
		t.Fatal("a message within the settle was never woken for")
	}
	if since := time.Since(s.ArmedAt); since < testSettle {
		t.Fatalf("woke %s after arming, before the settle", since)
	}
	if r := w.wakes(); len(r) != 1 {
		t.Fatalf("wakes: %+v", r)
	}
}

// Row: the end of a turn that the delivery refuses. The waiter armed by
// the same Stop gets true before the delivery's verdict is in; the
// delivery refuses the end, so the turn goes on and the waiter leaves.
func TestWaiterAndARefusedEnd(t *testing.T) {
	w := waiterWorld(t, true)
	w.prompt("S1")
	w.mail(true, "refused-end text")
	// The delivery of the same Stop writes idle first, and running only
	// when it refuses the end. Here it is caught between the two: the
	// waiter must not take that idle as the verdict.
	if err := waitstate.Update(w.root, "S1", hangGuard, func(s *waitstate.State, _ bool) bool {
		s.Turn = waitstate.Idle
		return true
	}); err != nil {
		t.Fatal(err)
	}
	// The settle stands for the delivery hook's timeout, which the
	// delivery's Stop always ends within: the gate holds it until that
	// Stop has ended, however long the machine takes.
	env := w.waiter("Stop", "S1", nil)
	env.settle = refusedSettle
	gate := gateSettle(t, &env)
	ch := armed(env) // the message waits already: true at once
	// The Stop runs only once the waiter has its true and waits in the
	// settle: a waiter the machine paused before it asked would otherwise
	// find the message delivered.
	gate.waitEntered(t, ch)
	silent(t, ch, refusedSettle/3)
	out := w.hook("Stop", "S1", nil) // the delivery refuses the end
	if !strings.Contains(out, `"decision":"block"`) {
		t.Fatalf("the end was not refused: %q", out)
	}
	gate.release()
	if answer(t, ch) {
		t.Fatal("the waiter fired into the turn the refused end continued")
	}
	if w.turn("S1") != waitstate.Running {
		t.Fatal("a refused end did not mark the turn running")
	}
}

// Only an interactive session arms a waiter (B4): a headless client
// (`claude -p`, one-shot or long-lived) or an unknown entry point ends it
// at once, before it writes anything, even with a message waiting.
func TestWaiterOnlyInteractive(t *testing.T) {
	w := waiterWorld(t, true)
	w.mail(true, "waits for a headless session")
	before, _, _ := waitstate.Read(w.root, "S1")
	for _, ep := range []string{"", "sdk-cli", "claude-vscode", "CLI", " cli"} {
		w.env["CLAUDE_CODE_ENTRYPOINT"] = ep
		env := w.waiter("Stop", "S1", nil)
		env.wait = neverAsks(t)
		if runWaiter(env) {
			t.Fatalf("woke a session with entry point %q", ep)
		}
		if s, _, _ := waitstate.Read(w.root, "S1"); s != before {
			t.Fatalf("entry point %q wrote the state: %+v", ep, s)
		}
	}
}

// trueOn is a service that answers true once release is closed, and false
// every 50 ms until then; a nil release never answers true.
func trueOn(release <-chan struct{}) func(context.Context, any) (int, []byte, error) {
	return func(ctx context.Context, _ any) (int, []byte, error) {
		select {
		case <-release:
			return 200, []byte(`{"waits":true}`), nil
		case <-ctx.Done():
			return 0, nil, ctx.Err()
		case <-time.After(50 * time.Millisecond):
			return 200, []byte(`{"waits":false}`), nil
		}
	}
}

// A message that arrives while a refused end's turn goes on is woken for
// after that turn (EB2). The waiter armed at the refused end gets true and
// leaves the running turn; the continuation's end, refused once already,
// does not ask; so the wake is owed, and the waiter armed there gives it.
func TestWaiterOwedAfterARefusedEnd(t *testing.T) {
	w := waiterWorld(t, true)
	w.prompt("S1")
	w.mail(true, "message A")
	if out := w.hook("Stop", "S1", nil); !strings.Contains(out, `"decision":"block"`) {
		t.Fatalf("the end was not refused: %q", out)
	}
	env := w.waiter("Stop", "S1", nil)
	release := make(chan struct{})
	env.wait = trueOn(release)
	ch := armed(env)
	w.armedAt("S1", "")
	w.mail(true, "message B")
	close(release) // the service's true for B, recorded there, while the turn goes on
	if answer(t, ch) {
		t.Fatal("woke the turn a refused end continued")
	}
	if s, _, _ := waitstate.Read(w.root, "S1"); s.OwedAt.IsZero() {
		t.Fatal("the wake was not recorded as owed")
	}
	w.hook("Stop", "S1", map[string]any{"stop_hook_active": true})
	next := w.waiter("Stop", "S1", nil)
	next.wait, next.life = trueOn(nil), 2*time.Second // B's wake is recorded: never true again
	if !answer(t, armed(next)) {
		t.Fatal("the owed wake was not given")
	}
	if out := w.hook("UserPromptSubmit", "S1", nil); !strings.Contains(out, "message B") {
		t.Fatalf("the woken turn did not get B: %q", out)
	}
	if s, _, _ := waitstate.Read(w.root, "S1"); !s.OwedAt.IsZero() {
		t.Fatal("the wake is still owed after it was given")
	}
}

// stampClock is the one clock of the answer's and the asking's times
// (stampNow): it stands still until the test steps it, so the order the
// test is for is the order of its steps, not of two reads of the wall
// clock, which on Windows often fall in the same tick.
type stampClock struct{ at atomic.Int64 }

func useStampClock(t *testing.T) *stampClock {
	c := &stampClock{}
	c.at.Store(time.Now().UnixNano())
	now := c.now
	stampClockOverride.Store(&now)
	t.Cleanup(func() { stampClockOverride.Store(nil) })
	return c
}

func (c *stampClock) now() time.Time { return time.Unix(0, c.at.Load()) }

// step moves the clock on by the least the times can tell apart.
func (c *stampClock) step() { c.at.Add(1) }

// The opposite (EB2): a message that the refused end delivered is not
// owed, though the waiter that got true for it reads the turn only after
// that end: its answer came before the end's asking began. The next
// waiter gives no wake.
func TestWaiterNotOwedWhenDelivered(t *testing.T) {
	w := waiterWorld(t, true)
	clock := useStampClock(t)
	w.prompt("S1")
	answered := clock.now() // the waiter's true answer for B
	clock.step()
	w.mail(true, "message B")
	if out := w.hook("Stop", "S1", nil); !strings.Contains(out, "message B") {
		t.Fatalf("the end did not deliver B: %q", out)
	}
	env := w.waiter("Stop", "S1", nil)
	if fire(env, "S1", answered, channels{local: true}).any() { // the waiter's late read, after its settle
		t.Fatal("woke the turn a refused end continued")
	}
	if s, _, _ := waitstate.Read(w.root, "S1"); !s.OwedAt.IsZero() {
		t.Fatal("a delivered message's wake was recorded as owed")
	}
	w.hook("Stop", "S1", map[string]any{"stop_hook_active": true})
	next := w.waiter("Stop", "S1", nil)
	next.wait, next.life = trueOn(nil), 2*time.Second
	if answer(t, armed(next)) {
		t.Fatal("woke for a message already delivered")
	}
}

// setOwed records a wake as owed at at, as a waiter that left a running
// turn does.
func (w *namesWorld) setOwed(session string, at time.Time) {
	w.t.Helper()
	if err := waitstate.Update(w.root, session, hangGuard, func(s *waitstate.State, _ bool) bool {
		s.OwedAt = at
		return true
	}); err != nil {
		w.t.Fatal(err)
	}
}

// The review's row of return 3 (EB6): the waiter's true answer for B
// comes before the Stop's delivery begins, which gives B and is refused;
// the continuation's Stop marks the session idle before the waiter
// decides. The waiter leaves without a wake, and nothing is owed.
func TestWaiterNotWokenAfterDelivered(t *testing.T) {
	w := waiterWorld(t, true)
	w.prompt("S1")
	w.mail(true, "message B")
	clock := useStampClock(t)
	answered := clock.now() // the waiter's true answer for B
	clock.step()
	if out := w.hook("Stop", "S1", nil); !strings.Contains(out, "message B") {
		t.Fatalf("the end did not deliver B: %q", out)
	}
	w.hook("Stop", "S1", map[string]any{"stop_hook_active": true})
	if s, _, _ := waitstate.Read(w.root, "S1"); s.Turn != waitstate.Idle {
		t.Fatalf("the continuation's end did not mark the session idle: %+v", s)
	}
	if fire(w.waiter("Stop", "S1", nil), "S1", answered, channels{local: true}).any() {
		t.Fatal("woke an idle session for a message a later delivery gave")
	}
	if s, _, _ := waitstate.Read(w.root, "S1"); !s.OwedAt.IsZero() {
		t.Fatal("a delivered message's wake was recorded as owed")
	}
}

// The answer's time is taken when the service answers, not after the
// request's watch ends (EB7). The watch is held at the start of a read, as
// a lock another hook holds would hold it; meanwhile the Stop's delivery
// begins, gives B and is refused, and the continuation ends. The waiter,
// which got true before that asking began, wakes no session and owes
// nothing. The watch is let go only when the delivery's request is made,
// after its asking began, and the settle's gate holds the waiter's
// decision until the continuation has ended: the order the test is for.
func TestWaiterStampsTheAnswer(t *testing.T) {
	w := waiterWorld(t, true)
	clock := useStampClock(t)
	w.prompt("S1")
	env := w.waiter("Stop", "S1", nil)
	release := make(chan struct{})
	// One request held open until the answer, so the lock below meets the
	// request's watch and not the waiter's own read between requests. The
	// request is entered only after the waiter's first read, so a lock
	// taken after the entered signal meets the watch and not that read.
	entered := make(chan struct{}, 1)
	// stamped closes when the waiter cancels the answered request, which it
	// does right after it takes the answer's time.
	stamped := make(chan struct{})
	env.wait = func(ctx context.Context, _ any) (int, []byte, error) {
		select {
		case entered <- struct{}{}:
		default:
		}
		select {
		case <-release:
			go func() { <-ctx.Done(); close(stamped) }()
			return 200, []byte(`{"waits":true}`), nil
		case <-ctx.Done():
			return 0, nil, ctx.Err()
		}
	}
	env.settle = refusedSettle
	gate := gateSettle(t, &env)
	// hold: 0 lets reads run, 1 holds the next read that begins, 2 that
	// read is held or done.
	var hold atomic.Int32
	var readEnded atomic.Int64 // the end of the held read
	reading := make(chan struct{}, 1)
	resume := make(chan struct{})
	letGo := sync.OnceFunc(func() { close(resume) })
	t.Cleanup(letGo)
	env.watchRead = func(begins bool) {
		switch {
		case begins && hold.CompareAndSwap(1, 2):
			reading <- struct{}{}
			<-resume
		case !begins && hold.Load() == 2:
			readEnded.CompareAndSwap(0, clock.now().UnixNano())
		}
	}
	ch := armed(env)
	w.armedAt("S1", "")
	select {
	case <-entered:
	case <-time.After(hangGuard):
		t.Fatal("the waiter entered no request")
	}
	w.mail(true, "message B")
	hold.Store(1)
	select {
	case <-reading: // the watch is held at the start of a read
	case <-time.After(hangGuard):
		t.Fatal("the watch began no read")
	}
	close(release) // the service's true for B; the waiter waits for its watch
	select {
	case <-stamped: // the answer's time is taken, before the asking below begins
	case <-time.After(hangGuard):
		t.Fatal("the waiter took no answer")
	}
	clock.step()
	// The Stop's delivery: its asking begins before its request, and the
	// request lets the watch go.
	call := func(method, path string, body any) (int, []byte, error) {
		if path == "/v1/messages/deliver" {
			letGo()
		}
		return namesSocket(method, path, body)
	}
	if o := w.hookCall(call, "Stop", "S1", nil); !strings.Contains(o, "message B") {
		t.Fatalf("the end did not deliver B: %q", o)
	}
	w.hook("Stop", "S1", map[string]any{"stop_hook_active": true})
	gate.release()
	if answer(t, ch) {
		t.Fatal("woke the session for a message a later delivery gave")
	}
	s, _, _ := waitstate.Read(w.root, "S1")
	if !s.OwedAt.IsZero() {
		t.Fatal("a delivered message's wake was recorded as owed")
	}
	if ended := readEnded.Load(); ended == 0 || time.Unix(0, ended).Before(s.AskedAt) {
		t.Fatalf("the watch's read ended at %v, before the asking began at %v", time.Unix(0, ended), s.AskedAt)
	}
}

// An answer at the very time an asking began counts as after it: an idle
// session is woken.
func TestWaiterEqualTimesWake(t *testing.T) {
	w := waiterWorld(t, true)
	at := time.Now().Add(-time.Second).UTC()
	if err := waitstate.Update(w.root, "S1", hangGuard, func(s *waitstate.State, _ bool) bool {
		s.Turn, s.TurnAt, s.AskedAt = waitstate.Idle, at, at
		return true
	}); err != nil {
		t.Fatal(err)
	}
	if !fire(w.waiter("Stop", "S1", nil), "S1", at, channels{local: true}).any() {
		t.Fatal("an answer at the asking's own time did not wake an idle session")
	}
}

// The delivery's asking that carried a message clears a wake owed from
// before it began, and only such a one. An empty answer, which may be a
// delivery the service rolled back at its deadline (EB5), changes
// nothing.
func TestDeliverClearsOwed(t *testing.T) {
	w := waiterWorld(t, true)
	past := time.Now().Add(-time.Second).UTC()
	w.setOwed("S1", past)
	w.prompt("S1") // nothing waits: an empty answer
	if s, _, _ := waitstate.Read(w.root, "S1"); !s.OwedAt.Equal(past) || !s.AskedAt.IsZero() {
		t.Fatalf("an empty answer changed the owed wake or the asking: %+v", s)
	}
	w.mail(true, "message A")
	if out := w.prompt("S1"); !strings.Contains(out, "message A") {
		t.Fatalf("the prompt did not get A: %q", out)
	}
	if s, _, _ := waitstate.Read(w.root, "S1"); !s.OwedAt.IsZero() || s.AskedAt.IsZero() {
		t.Fatalf("an asking that gave a message did not clear an older owed wake: %+v", s)
	}
	later := time.Now().Add(time.Minute).UTC()
	w.setOwed("S1", later)
	w.mail(true, "message C")
	w.prompt("S1")
	if s, _, _ := waitstate.Read(w.root, "S1"); !s.OwedAt.Equal(later) {
		t.Fatalf("an asking cleared a wake owed after it began: %+v", s)
	}
}

// An owed wake that a delivery gave after the waiter read it at arming
// is not given again (EB4). B's wake is owed; a Stop arms X, which reads
// it, and the Stop's delivery gives B and refuses the end; the
// continuation ends at once and the session is idle when X decides. X
// and the waiter armed at the continuation's end stay quiet.
func TestWaiterOwedClearedAfterArming(t *testing.T) {
	w := waiterWorld(t, true)
	clock := useStampClock(t)
	w.prompt("S1")
	w.setOwed("S1", clock.now().UTC()) // an earlier waiter's true for B
	w.mail(true, "message B")
	x := w.waiter("Stop", "S1", nil)
	x.wait, x.settle = trueOn(nil), refusedSettle
	gate := gateSettle(t, &x) // X decides after the continuation's end
	chX := armed(x)
	token := w.armedAt("S1", "")
	clock.step() // the Stop's asking begins after the owed answer
	if out := w.hook("Stop", "S1", nil); !strings.Contains(out, "message B") {
		t.Fatalf("the end did not deliver B: %q", out)
	}
	w.hook("Stop", "S1", map[string]any{"stop_hook_active": true})
	gate.release()
	y := w.waiter("Stop", "S1", nil)
	y.wait, y.life = trueOn(nil), 2*time.Second
	chY := armed(y)
	w.armedAt("S1", token)
	if answer(t, chX) {
		t.Fatal("the waiter armed before the delivery gave B's wake again")
	}
	if answer(t, chY) {
		t.Fatal("the waiter armed after the delivery woke for B")
	}
}

// Two waiters that read the same owed wake give it once: the first to
// give it clears it, and the other finds it gone.
func TestWaiterOwedGivenOnce(t *testing.T) {
	w := waiterWorld(t, true)
	w.prompt("S1")
	w.hook("Stop", "S1", nil) // nothing waits: the session is idle
	w.setOwed("S1", time.Now().UTC())
	var chs []<-chan bool
	before := ""
	for range 2 {
		env := w.waiter("Stop", "S1", nil)
		env.wait, env.life = trueOn(nil), time.Second
		chs = append(chs, armed(env))
		before = w.armedAt("S1", before)
	}
	wakes := 0
	for _, ch := range chs {
		if answer(t, ch) {
			wakes++
		}
	}
	if wakes != 1 {
		t.Fatalf("%d wakes for one owed wake", wakes)
	}
	if s, _, _ := waitstate.Read(w.root, "S1"); !s.OwedAt.IsZero() {
		t.Fatal("the wake is still owed after it was given")
	}
}

// The waiter's exit code is 2 only for a wake (EB1's class): a panic in
// the waiter, which the Go runtime would end with code 2 and its trace,
// ends it with 0 and nothing on stderr.
func TestWaiterExitCodes(t *testing.T) {
	w := waiterWorld(t, true)
	var out bytes.Buffer
	env := w.waiter("Stop", "S1", nil)
	// The request's watch reads no file in this case (a tick it never
	// reaches), and its request is cancelled when the panic leaves the
	// waiter: the wait below ends on that, and a watch left running would
	// hold the test until the package's limit names it.
	env.tick = time.Hour
	var asked context.Context
	env.wait = func(ctx context.Context, _ any) (int, []byte, error) { asked = ctx; panic("a bug") }
	if code := waiterExit(env, &out); code != 0 || out.Len() != 0 {
		t.Fatalf("a panic: exit %d, stderr %q", code, out.String())
	}
	<-asked.Done()
	env = w.waiter("Stop", "S1", nil)
	release := make(chan struct{})
	close(release)
	env.wait = trueOn(release)
	if code := waiterExit(env, &out); code != 2 || out.String() != waiterLine+"\n" {
		t.Fatalf("a wake: exit %d, stderr %q", code, out.String())
	}
	if waiterCmd([]string{waiterSupported}) != nil {
		t.Fatal("--supported was refused")
	}
	for _, args := range [][]string{{"x"}, {waiterSupported, "x"}} {
		if waiterCmd(args) == nil { // main ends an error with code 1
			t.Fatalf("%q was accepted", args)
		}
	}
}

// A panic in a goroutine the waiter starts ends the process quietly too:
// the test runs a waiter whose request watch panics in a process of its
// own, and reads that process's exit code and stderr.
func TestWaiterGoroutinePanicIsQuiet(t *testing.T) {
	if os.Getenv("AIMEM_TEST_WAITER_PANIC") == "1" {
		w := waiterWorld(t, true)
		env := w.waiter("Stop", "S1", nil)
		env.life = 20 * time.Second
		env.tick = 0 // time.NewTicker panics in the request's watch
		os.Exit(waiterExit(env, os.Stderr))
	}
	// The child's temporary files, which its exit leaves. A short path:
	// the child's test service puts its socket in it, and t.TempDir() on
	// macOS is too long for a Unix socket's 103 bytes.
	tmp, err := os.MkdirTemp("", "wp")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(tmp) })
	cmd := exec.Command(os.Args[0], "-test.run=^TestWaiterGoroutinePanicIsQuiet$", "-test.count=1")
	cmd.Env = append(os.Environ(), "AIMEM_TEST_WAITER_PANIC=1", "TMPDIR="+tmp, "TMP="+tmp, "TEMP="+tmp)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil || stderr.Len() != 0 {
		t.Fatalf("the waiter whose watch panicked: %v, stderr %q; the child's own output:\n%s", err, stderr.String(), stdout.String())
	}
}

// The settle also counts from the turn's idle mark (B2): an old waiter,
// armed long before, that gets true between the delivery's idle and
// running writes of a refused end, before the new waiter is armed, does not
// fire into the turn the refusal continues.
func TestWaiterOldWaiterAtARefusedEnd(t *testing.T) {
	w := waiterWorld(t, true)
	env := w.waiter("Stop", "S1", nil)
	env.settle = refusedSettle
	gate := gateSettle(t, &env)
	release := make(chan struct{})
	env.wait = func(ctx context.Context, _ any) (int, []byte, error) {
		select {
		case <-release:
			return 200, []byte(`{"waits":true}`), nil
		case <-ctx.Done():
			return 0, nil, ctx.Err()
		}
	}
	ch := armed(env) // the previous turn's waiter
	w.armedAt("S1", "")
	w.prompt("S1")
	if err := waitstate.Update(w.root, "S1", hangGuard, func(s *waitstate.State, _ bool) bool {
		// Armed at an earlier turn's end: its settle had passed long
		// before the gate's time, so only the idle mark holds it.
		s.ArmedAt = gate.t0.Add(-time.Hour).UTC()
		s.Turn, s.TurnAt = waitstate.Idle, time.Now().UTC() // the delivery's idle write of this Stop
		return true
	}); err != nil {
		t.Fatal(err)
	}
	close(release) // true now, before the delivery's running write
	gate.waitEntered(t, ch)
	silent(t, ch, refusedSettle/3)
	w.mail(true, "old waiter text")
	if out := w.hook("Stop", "S1", nil); !strings.Contains(out, `"decision":"block"`) {
		t.Fatalf("the end was not refused: %q", out)
	}
	gate.release()
	if answer(t, ch) {
		t.Fatal("the old waiter fired into the turn the refused end continued")
	}
}

// A state that cannot be read while a request is open does not end the
// request (Q1): only a missing file does. The wake it then gets is given.
func TestWaiterReadErrorKeepsTheRequest(t *testing.T) {
	w := waiterWorld(t, true)
	env := w.waiter("Stop", "S1", nil)
	// One request stays open from before the damage to after the repair,
	// however long the test takes between them: the request's own client
	// ends it only after 90 s.
	env.ask = 600 // the service's longest wait
	entered := make(chan struct{}, 1)
	env.wait = func(ctx context.Context, body any) (int, []byte, error) {
		select {
		case entered <- struct{}{}:
		default:
		}
		return socketWait(ctx, body)
	}
	ch := armed(env)
	token := w.armedAt("S1", "")
	select {
	case <-entered: // the request and its watch run
	case <-time.After(hangGuard):
		t.Fatal("the waiter entered no request")
	}
	path := waitstate.Path(w.root, "S1")
	deadline := time.Now().Add(hangGuard)
	for { // a waiter's read may hold the file a moment
		past := !time.Now().Before(deadline)
		if os.WriteFile(path, []byte("{"), 0o600) == nil {
			break
		}
		if past {
			t.Fatal("cannot damage the state file")
		}
		time.Sleep(time.Millisecond)
	}
	silent(t, ch, 5*env.tick)
	old := time.Now().Add(-time.Minute).UTC()
	if err := waitstate.Update(w.root, "S1", hangGuard, func(s *waitstate.State, _ bool) bool {
		*s = waitstate.State{Turn: waitstate.Idle, TurnAt: old, Token: token, ArmedAt: old}
		return true
	}); err != nil {
		t.Fatal(err)
	}
	w.mail(true, "after the damage")
	if !answer(t, ch) {
		t.Fatal("the request was ended by a read error")
	}
}

// One waiter per session: arming a new one makes the old one finish its
// open request and ask no more. Of the two, only one wakes the session.
func TestWaiterReplaced(t *testing.T) {
	w := waiterWorld(t, true)
	first := armed(w.waiter("Stop", "S1", nil))
	t1 := w.armedAt("S1", "")
	second := armed(w.waiter("Stop", "S1", nil))
	w.armedAt("S1", t1)
	if answer(t, first) {
		t.Fatal("the replaced waiter woke the session")
	}
	silent(t, second, 1500*time.Millisecond)
	w.mail(true, "after the hand-over")
	if !answer(t, second) {
		t.Fatal("the current waiter did not wake the session")
	}
}

// Two waiters open at once (a replaced one still in its request): one
// message wakes the session once, whichever of them gets the answer.
func TestWaiterTwoOpenWakeOnce(t *testing.T) {
	w := waiterWorld(t, true)
	env := w.waiter("Stop", "S1", nil)
	// The replaced waiter stays in its one request while the message
	// arrives, however long the test takes: its client ends it after 90 s.
	env.ask = 600 // the service's longest wait
	gone1 := make(chan struct{})
	env.clientGone = gone1
	first := armed(env)
	t1 := w.armedAt("S1", "")
	// The current waiter asks for 1 s at a time. falseAfter reports one of
	// its requests that began after the first answer came and ended false:
	// it looked at the store after the wake was recorded.
	var mark atomic.Bool
	falseAfter := make(chan struct{}, 1)
	env2 := w.waiter("Stop", "S1", nil)
	gone2 := make(chan struct{})
	env2.clientGone = gone2
	env2.wait = func(ctx context.Context, body any) (int, []byte, error) {
		late := mark.Load()
		code, data, err := socketWait(ctx, body)
		var v struct{ Waits *bool }
		if late && err == nil && code == 200 && json.Unmarshal(data, &v) == nil && v.Waits != nil && !*v.Waits {
			select {
			case falseAfter <- struct{}{}:
			default:
			}
		}
		return code, data, err
	}
	second := armed(env2)
	w.armedAt("S1", t1)
	time.Sleep(testSettle)
	w.mail(true, "two waiters")
	var a, b bool
	select {
	case a = <-first:
		// The first woke, or its request ended. The second is still
		// asking: it gets no true for this message, which a request of it
		// begun after the wake shows. Then its client goes.
		mark.Store(true)
		select {
		case b = <-second:
		case <-falseAfter:
			close(gone2)
			b = answer(t, second)
		case <-time.After(hangGuard):
			t.Fatalf("the second waiter asked no more within %s", hangGuard)
		}
	case b = <-second:
		// The second woke. The first, replaced, asks no more after its open
		// request, which looked at the store at the message's signal, as
		// the second's did: its client goes.
		close(gone1)
		a = answer(t, first)
	case <-time.After(hangGuard):
		t.Fatalf("neither waiter answered within %s", hangGuard)
	}
	if a == b {
		t.Fatalf("first %v, second %v: want exactly one wake", a, b)
	}
	if r := w.wakes(); len(r) != 1 {
		t.Fatalf("wakes: %+v", r)
	}
}

// Row: the claim is lost. The service refuses the waiter's request and
// the waiter ends quietly.
func TestWaiterClaimLost(t *testing.T) {
	w := waiterWorld(t, true)
	ch := armed(w.waiter("Stop", "S1", nil))
	w.armedAt("S1", "")
	w.ok("claim", "b", "--session", "S2", "--take-over")
	if answer(t, ch) {
		t.Fatal("woke after the claim moved")
	}
	w.mail(true, "after the claim moved")
	if r := w.wakes(); len(r) != 0 {
		t.Fatalf("wakes: %+v", r)
	}
}

// Row: the service restarts. Failed requests are asked again; a service
// back within the retry time is asked on, one that stays away ends the
// waiter quietly.
func TestWaiterServiceRestarts(t *testing.T) {
	w := waiterWorld(t, true)
	var calls atomic.Int32
	env := w.waiter("Stop", "S1", nil)
	env.wait = func(ctx context.Context, body any) (int, []byte, error) {
		switch n := calls.Add(1); {
		case n <= 3:
			return 0, nil, errors.New("dial: connection refused")
		case n == 4:
			return 503, []byte(`{"error":"starting"}`), nil
		case n == 5:
			return 200, []byte(`{"waits":false}`), nil
		}
		return 200, []byte(`{"waits":true}`), nil
	}
	env.retryFor = hangGuard // the four failures are asked again, however long they take
	if !answer(t, armed(env)) || calls.Load() != 6 {
		t.Fatalf("after a restart: %d calls", calls.Load())
	}
	// A service that stays away: the waiter ends, and not before its retry
	// time has passed since the first failed request was made. A pause can
	// only lengthen that time; it may leave a single request.
	env = w.waiter("Stop", "S1", nil)
	calls.Store(0)
	var firstFailed atomic.Int64
	env.wait = func(context.Context, any) (int, []byte, error) {
		calls.Add(1)
		firstFailed.CompareAndSwap(0, time.Now().UnixNano())
		return 0, nil, errors.New("dial: connection refused")
	}
	if answer(t, armed(env)) {
		t.Fatal("woke with no service")
	}
	ended := time.Now()
	if f := firstFailed.Load(); f == 0 || ended.Sub(time.Unix(0, f)) < env.retryFor {
		t.Fatalf("gave up %s after the first failed request (%d calls), before its retry time %s", ended.Sub(time.Unix(0, f)), calls.Load(), env.retryFor)
	}
}

// A refusal or an older service without the route ends the waiter at once.
func TestWaiterRefusalsEndIt(t *testing.T) {
	w := waiterWorld(t, true)
	for _, c := range []struct {
		code int
		body string
	}{{409, `{"error":"x","code":"not_holder"}`}, {404, `404 page not found`}, {200, `{"other":1}`}, {200, `not json`}} {
		calls := 0
		env := w.waiter("Stop", "S1", nil)
		env.wait = func(context.Context, any) (int, []byte, error) { calls++; return c.code, []byte(c.body), nil }
		if answer(t, armed(env)) || calls != 1 {
			t.Fatalf("%d %s: %d calls", c.code, c.body, calls)
		}
	}
}

// Row: the session ends. SessionEnd removes the state file, and an armed
// waiter's open request is cancelled; a client that is gone (killed, no
// SessionEnd) ends it the same way.
func TestWaiterSessionEnds(t *testing.T) {
	w := waiterWorld(t, true)
	env := w.waiter("Stop", "S1", nil)
	env.wait = untilCancelled // only the watch ends the request
	ch := armed(env)
	w.armedAt("S1", "")
	if runWaiter(w.waiter("SessionEnd", "S1", map[string]any{"reason": "prompt_input_exit"})) {
		t.Fatal("SessionEnd woke")
	}
	if _, ok, _ := waitstate.Read(w.root, "S1"); ok {
		t.Fatal("SessionEnd left the state file")
	}
	if answer(t, ch) {
		t.Fatal("the waiter outlived its session")
	}

	w.hook("SessionStart", "S1", map[string]any{"source": "resume"})
	gone := make(chan struct{})
	env = w.waiter("Stop", "S1", nil)
	env.wait, env.clientGone = untilCancelled, gone
	ch = armed(env)
	w.armedAt("S1", "")
	close(gone)
	if answer(t, ch) {
		t.Fatal("the waiter outlived its client")
	}
}

// untilCancelled is a request that answers only when it is cancelled.
func untilCancelled(ctx context.Context, _ any) (int, []byte, error) {
	<-ctx.Done()
	return 0, nil, ctx.Err()
}

// A state file a killed session left (no SessionEnd) is removed at the
// next arming once it is older than staleState; a fresh one stays.
func TestWaiterPrunesKilledSessions(t *testing.T) {
	w := waiterWorld(t, true)
	w.hook("SessionStart", "S-old", map[string]any{"source": "startup"})
	w.hook("SessionStart", "S-new", map[string]any{"source": "startup"})
	stale := time.Now().Add(-staleState - time.Hour)
	if err := os.Chtimes(waitstate.Path(w.root, "S-old"), stale, stale); err != nil {
		t.Fatal(err)
	}
	env := w.waiter("Stop", "S1", nil)
	env.life = time.Second
	answer(t, armed(env))
	if _, ok, _ := waitstate.Read(w.root, "S-old"); ok {
		t.Fatal("the killed session's file was kept")
	}
	if _, ok, _ := waitstate.Read(w.root, "S-new"); !ok {
		t.Fatal("a live session's file was removed")
	}
}

// A start arms nothing, from any source: the waiter leaves at once, so an
// entry at SessionStart (an earlier wiring, a hand edit) never holds a
// session's start (B1). A compaction's start also leaves the turn.
func TestWaiterStartArmsNothing(t *testing.T) {
	w := waiterWorld(t, true)
	w.mail(true, "waits at the start")
	for _, src := range []string{"startup", "resume", "clear", "compact"} {
		env := w.waiter("SessionStart", "S1", map[string]any{"source": src})
		env.wait = neverAsks(t)
		if runWaiter(env) {
			t.Fatalf("woke at a start (%s)", src)
		}
	}
	if s, _, _ := waitstate.Read(w.root, "S1"); s.Token != "" {
		t.Fatal("a start armed a waiter")
	}
}

// A start after a compaction arms nothing and leaves the turn: an
// automatic compaction may come inside a turn.
func TestWaiterCompactArmsNothing(t *testing.T) {
	w := waiterWorld(t, true)
	w.prompt("S1")
	w.hook("SessionStart", "S1", map[string]any{"source": "compact"})
	if w.turn("S1") != waitstate.Running {
		t.Fatal("a compaction's start marked the turn idle")
	}
	if runWaiter(w.waiter("SessionStart", "S1", map[string]any{"source": "compact"})) {
		t.Fatal("woke at a compaction")
	}
	if s, _, _ := waitstate.Read(w.root, "S1"); s.Token != "" {
		t.Fatal("a compaction's start armed a waiter")
	}
}

// Nothing is armed or written where there is nothing to wait for: a
// checkout without a name, an event that is not an arming one, a session
// id the store refuses.
func TestWaiterArmsNothingWithoutAName(t *testing.T) {
	w := newNamesWorld(t)
	w.env["CLAUDE_PROJECT_DIR"] = w.checkout
	w.env["CLAUDE_CODE_ENTRYPOINT"] = interactiveEntrypoint // so a Stop reaches the name
	for _, c := range []struct{ event, session string }{
		{"Stop", "S1"}, {"SessionStart", "S1"}, {"UserPromptSubmit", "S1"}, {"SessionEnd", "S1"}, {"Stop", "bad id/.."},
	} {
		if runWaiter(w.waiter(c.event, c.session, nil)) {
			t.Fatalf("%s %q woke", c.event, c.session)
		}
	}
	w.hook("SessionStart", "S1", map[string]any{"source": "startup"})
	w.hook("UserPromptSubmit", "S1", nil)
	if _, err := os.Stat(waitstate.Dir(w.root)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("state written in a checkout with no name: %v", err)
	}
}

// The delivery writes the turn at each point for Claude Code and Codex, and
// prints byte for byte the same whether or not the state can be written.
func TestDeliverTurnMarks(t *testing.T) {
	w := waiterWorld(t, true)
	if w.turn("S1") != waitstate.Idle {
		t.Fatal("the start did not mark idle")
	}
	w.prompt("S1")
	if w.turn("S1") != waitstate.Running {
		t.Fatal("the prompt did not mark running")
	}
	w.hook("Stop", "S1", nil)
	if w.turn("S1") != waitstate.Idle {
		t.Fatal("the end did not mark idle")
	}
	// Without CLAUDE_PROJECT_DIR, only a hook whose host is Codex's app
	// server writes the turn: OpenCode's plugin keeps no turn state.
	delete(w.env, "CLAUDE_PROJECT_DIR")
	for _, host := range []string{"opencode", "node", ""} {
		w.host = func() string { return host }
		w.hook("SessionStart", "O1", map[string]any{"source": "startup", "cwd": w.checkout})
		if _, ok, _ := waitstate.Read(w.root, "O1"); ok {
			t.Fatalf("host %q got a state file", host)
		}
	}
	w.host = func() string { return "codex" }
	w.hook("SessionStart", "C1", map[string]any{"source": "startup", "cwd": w.checkout})
	if w.turn("C1") != waitstate.Idle {
		t.Fatal("Codex's start did not mark idle")
	}
	w.hook("UserPromptSubmit", "C1", map[string]any{"cwd": w.checkout})
	if w.turn("C1") != waitstate.Running {
		t.Fatal("Codex's prompt did not mark running")
	}
	w.hook("Stop", "C1", map[string]any{"cwd": w.checkout})
	if w.turn("C1") != waitstate.Idle {
		t.Fatal("Codex's end did not mark idle")
	}
}

var timesRE = regexp.MustCompile(`\d{4}-\d\d-\d\dT[0-9:.]+Z|\d\d:\d\d(:\d\d)?`)

func TestDeliverOutputWithoutState(t *testing.T) {
	run := func(blocked bool) []string {
		w := newNamesWorld(t)
		w.agent("a")
		w.ok("register", "b", "--client", "claude-code", "--role", "test b")
		w.env[msgstore.NameEnv] = "b"
		w.env["CLAUDE_PROJECT_DIR"] = w.checkout
		if blocked {
			// A file where the state's directory goes: every write fails.
			if err := os.WriteFile(waitstate.Dir(w.root), []byte("x"), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		var out []string
		out = append(out, w.hook("SessionStart", "S1", map[string]any{"source": "startup"}))
		w.mail(true, "first")
		out = append(out, w.hook("UserPromptSubmit", "S1", nil))
		w.mail(true, "second")
		out = append(out, w.hook("Stop", "S1", nil), w.hook("Stop", "S1", map[string]any{"stop_hook_active": true}))
		w.mail(false, "third")
		out = append(out, w.hook("SessionStart", "S1", map[string]any{"source": "compact"}))
		for i := range out {
			out[i] = timesRE.ReplaceAllString(out[i], "T")
		}
		if _, ok, err := waitstate.Read(w.root, "S1"); blocked == (ok && err == nil) {
			t.Fatalf("blocked %v: state ok %v err %v", blocked, ok, err)
		}
		return out
	}
	with, without := run(false), run(true)
	for i := range with {
		if with[i] != without[i] {
			t.Fatalf("output %d differs:\nwith state:    %q\nwithout state: %q", i, with[i], without[i])
		}
	}
	if !strings.Contains(with[2], "second") || !strings.Contains(with[1], "first") {
		t.Fatalf("the scenario delivered nothing: %q", with)
	}
}
