package main

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"
	"time"

	"aimem/internal/msgstore"
)

// onceRun is one `aimem waiter --once` run against the world's service.
type onceRun struct {
	result <-chan [2]any // the word and the code
	asked  chan struct{} // closed when the request is about to be sent
	ended  chan bool     // when the request returned: was it cancelled before?
	close  func()        // ends stdin, after the input line was read
}

// once starts a run for a session, with stdin left open until close. The
// close waits until the input line was read (an io.Pipe write returns only
// then), so it never cuts the line.
func (w *namesWorld) once(session string, ask int) onceRun {
	r, pw := io.Pipe()
	ch := make(chan [2]any, 1)
	run := onceRun{result: ch, asked: make(chan struct{}), ended: make(chan bool, 1)}
	written := make(chan struct{})
	wait := func(ctx context.Context, body any) (int, []byte, error) {
		close(run.asked)
		status, data, err := socketWait(ctx, body)
		run.ended <- ctx.Err() != nil
		return status, data, err
	}
	env := onceEnv{wait: wait, root: w.root, getenv: func(k string) string { return w.env[k] }, in: r, ask: ask}
	go func() {
		word, code := runWaiterOnce(env)
		ch <- [2]any{word, code}
	}()
	go func() {
		pw.Write([]byte(`{"session_id":"` + session + `","cwd":` + jsonString(w.checkout) + "}\n"))
		close(written)
	}()
	run.close = func() { <-written; pw.Close() }
	return run
}

func jsonString(s string) string {
	return `"` + strings.ReplaceAll(strings.ReplaceAll(s, `\`, `\\`), `"`, `\"`) + `"`
}

// onceGuard bounds the wait for an answer: it only ends a test that
// failed, so a slow runner never fails a correct run.
const onceGuard = 2 * time.Minute

func onceResult(t *testing.T, run onceRun) (string, int) {
	t.Helper()
	select {
	case r := <-run.result:
		return r[0].(string), r[1].(int)
	case <-time.After(onceGuard):
		t.Fatal("no answer from waiter --once")
	}
	return "", 0
}

// Every status the wait route gives, and the ones it does not, map to the
// word the plugin acts on.
func TestWaiterOnceWords(t *testing.T) {
	for _, c := range []struct {
		status int
		body   string
		err    error
		want   string
	}{
		{200, `{"waits":true}`, nil, onceWaits},
		{200, `{"waits":false}`, nil, onceNone},
		{200, `{"other":1}`, nil, onceUnsupported},
		{200, `not json`, nil, onceUnsupported},
		{404, `404 page not found`, nil, onceUnsupported},
		{400, `{"error":"x","code":"invalid"}`, nil, onceRefused},
		{403, `{"error":"x","code":"not_holder"}`, nil, onceRefused},
		{429, `{"error":"x","code":"bound"}`, nil, onceUnavailable},
		{409, `{"error":"x","code":"held"}`, nil, onceUnavailable},
		{500, `{"error":"the messages store failed"}`, nil, onceUnavailable},
		{503, `{"error":"the service is stopping"}`, nil, onceUnavailable},
		{0, ``, errors.New("dial: connection refused"), onceUnavailable},
	} {
		if got := onceWord(c.status, []byte(c.body), c.err); got != c.want {
			t.Errorf("%d %s %v: %s, want %s", c.status, c.body, c.err, got, c.want)
		}
	}
}

// waits for an important message; the next request for the same message,
// not delivered meanwhile, answers none: a message with a wake record never
// wakes again (msgstore mayWake), so a woken turn that did not deliver it
// starts no second one. An ordinary message wakes nobody.
func TestWaiterOnceWaitsThenNotAgain(t *testing.T) {
	w := waiterWorld(t, true)
	w.mail(true, "wake me")
	run := w.once("S1", 2)
	if word, code := onceResult(t, run); word != onceWaits || code != 0 {
		t.Fatalf("first: %q %d", word, code)
	}
	run.close()
	run = w.once("S1", 1)
	defer run.close()
	if word, _ := onceResult(t, run); word != onceNone {
		t.Fatalf("again for the same message: %q", word)
	}
	if r := w.wakes(); len(r) != 1 {
		t.Fatalf("wakes: %+v", r)
	}
	w.mail(false, "ordinary")
	run2 := w.once("S1", 1)
	defer run2.close()
	if word, _ := onceResult(t, run2); word != onceNone {
		t.Fatalf("ordinary: %q", word)
	}
}

// A session that does not hold the name is refused; one taken over while
// its request is open gets none at once, and refused at the next request.
// The request asks for 600 s, so a none that is not the take-over's comes
// after the guard. The test cannot see the service open the wait: a
// take-over that came first gives refused, and the round is run again with
// a longer lead.
func TestWaiterOnceClaim(t *testing.T) {
	w := waiterWorld(t, true)
	run := w.once("S2", 1)
	if word, _ := onceResult(t, run); word != onceRefused {
		t.Fatalf("not the holder: %q", word)
	}
	run.close()
	// The last lead stays below the client's own request timeout of 90 s
	// (socketWait), so the request is still open at the take-over.
	for _, lead := range []time.Duration{300 * time.Millisecond, 3 * time.Second, 30 * time.Second, 55 * time.Second} {
		w.ok("claim", "b", "--session", "S1", "--take-over")
		run := w.once("S1", 600)
		<-run.asked
		time.Sleep(lead)
		w.ok("claim", "b", "--session", "S2", "--take-over")
		word, _ := onceResult(t, run)
		run.close()
		if word == onceRefused {
			continue // the take-over came before the request: nothing proved
		}
		if word != onceNone {
			t.Fatalf("taken over while open: %q", word)
		}
		next := w.once("S1", 1)
		defer next.close()
		if word, _ := onceResult(t, next); word != onceRefused {
			t.Fatalf("after the take-over: %q", word)
		}
		return
	}
	t.Fatal("every take-over came before the request: the open wait was never taken over")
}

// stdin's end cancels the open request and prints nothing. The proof is
// the order, not the time: the request returned with its context already
// cancelled. A request that was not cancelled would end on its own
// timeout, with nothing printed either, so the word alone proves nothing.
func TestWaiterOnceStdinEnds(t *testing.T) {
	w := waiterWorld(t, true)
	run := w.once("S1", 600)
	<-run.asked
	time.Sleep(300 * time.Millisecond) // most runs: the wait is open on the service
	run.close()
	if word, code := onceResult(t, run); word != "" || code != 0 {
		t.Fatalf("after stdin ended: %q %d", word, code)
	}
	if !<-run.ended {
		t.Fatal("the request ended without being cancelled: stdin's end did not reach it")
	}
}

// Bad input ends with code 2 and no word; a checkout without a name is
// unsupported, one whose name cannot be read is refused, and no request is
// made for any of them.
func TestWaiterOnceInput(t *testing.T) {
	asked := false
	env := onceEnv{
		wait: func(context.Context, any) (int, []byte, error) {
			asked = true
			return 200, []byte(`{"waits":true}`), nil
		},
		root: t.TempDir(), getenv: func(string) string { return "" }, ask: 1,
	}
	for _, in := range []string{"", "not json\n", `{"session_id":"","cwd":"/x"}` + "\n", `{"session_id":"S1"}` + "\n"} {
		env.in = strings.NewReader(in)
		if word, code := runWaiterOnce(env); word != "" || code != 2 {
			t.Errorf("%q: %q %d", in, word, code)
		}
	}
	r, pw := io.Pipe()
	defer pw.Close()
	go pw.Write([]byte(`{"session_id":"S1","cwd":` + jsonString(t.TempDir()) + "}\n"))
	env.in = r
	if word, code := runWaiterOnce(env); word != onceUnsupported || code != 0 {
		t.Errorf("no name: %q %d", word, code)
	}
	r2, pw2 := io.Pipe()
	defer pw2.Close()
	go pw2.Write([]byte(`{"session_id":"S1","cwd":` + jsonString(t.TempDir()) + "}\n"))
	env.in = r2
	env.getenv = func(k string) string {
		if k == msgstore.NameEnv {
			return "not a name!"
		}
		return ""
	}
	if word, code := runWaiterOnce(env); word != onceRefused || code != 0 {
		t.Errorf("a name that cannot be read: %q %d", word, code)
	}
	if asked {
		t.Error("a request was made")
	}
}

// A long checkout path is read whole: a line past bufio's default 4 KiB
// would end with code 2, which the plugin reads as an aimem without this
// mode, ending the waiter of every session in the instance.
func TestWaiterOnceLongPath(t *testing.T) {
	env := onceEnv{
		wait: func(context.Context, any) (int, []byte, error) { return 200, []byte(`{"waits":true}`), nil },
		root: t.TempDir(), getenv: func(string) string { return "" }, ask: 1,
	}
	r, pw := io.Pipe()
	defer pw.Close()
	go pw.Write([]byte(`{"session_id":"S1","cwd":"/` + strings.Repeat("d/", 4000) + `x"}` + "\n"))
	env.in = r
	if word, code := runWaiterOnce(env); word != onceUnsupported || code != 0 {
		t.Errorf("a long path: %q %d, want the no-name answer", word, code)
	}
}

// The plugin's reading of OpenCode's status reaches the service as running
// only when it says running; an absent field, or one of any other value or
// shape, is sent as idle, so a failed read never leaves a turn standing.
func TestWaiterOnceTurn(t *testing.T) {
	w := waiterWorld(t, true)
	for _, c := range []struct{ field, want string }{
		{``, "idle"},
		{`,"turn":"running"`, "running"},
		{`,"turn":"idle"`, "idle"},
		{`,"turn":"busy"`, "idle"},
		{`,"turn":1`, "idle"},
		{`,"turn":{"type":"running"}`, "idle"},
		{`,"turn":null`, "idle"},
	} {
		var sent map[string]any
		wait := func(ctx context.Context, body any) (int, []byte, error) {
			sent = body.(map[string]any)
			return 200, []byte(`{"waits":false}`), nil
		}
		line := `{"session_id":"S1","cwd":` + jsonString(w.checkout) + c.field + "}\n"
		// stdin stays open until the run returns, as the plugin keeps it:
		// an end of stdin is the plugin letting go, which gives no word.
		r, pw := io.Pipe()
		go pw.Write([]byte(line))
		env := onceEnv{wait: wait, root: w.root, getenv: func(k string) string { return w.env[k] }, in: r, ask: 1}
		word, code := runWaiterOnce(env)
		pw.Close()
		if word != onceNone || code != 0 {
			t.Fatalf("%s: %q %d", c.field, word, code)
		}
		if got, _ := sent["turn"].(string); got != c.want {
			t.Fatalf("%s: sent %v", c.field, sent)
		}
	}
}

// Row 2 for OpenCode with the plugin's read failed: a labelled context ask
// marks the session running, the turn fails and sends no stop, and the
// next asking comes with no turn, as the plugin sends it when it could not
// read OpenCode's status. A message then wakes the idle session at that
// asking, as in v0.18.0: the read that failed never leaves a turn standing.
func TestWaiterOnceUnreadTurnWakes(t *testing.T) {
	w := waiterWorld(t, true)
	w.hook("UserPromptSubmit", "S1", map[string]any{"aimem_point": msgstore.TurnContext})
	w.mail(true, "after a failed turn")
	run := w.once("S1", 2)
	defer run.close()
	if word, code := onceResult(t, run); word != onceWaits || code != 0 {
		t.Fatalf("the idle session after a turn without a stop: %q %d", word, code)
	}
	if r := w.wakes(); len(r) != 1 || r[0].Reason != msgstore.WakeWoke {
		t.Fatalf("wakes: %+v", r)
	}
}
