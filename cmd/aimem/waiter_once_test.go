package main

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"
	"time"
)

// once runs `aimem waiter --once` for session S1 against the world's
// service, with stdin left open until the returned close is called.
func (w *namesWorld) once(session string, ask int) (result <-chan [2]any, closeIn func()) {
	r, pw := io.Pipe()
	ch := make(chan [2]any, 1)
	env := onceEnv{wait: socketWait, root: w.root, getenv: func(k string) string { return w.env[k] }, in: r, ask: ask}
	go func() {
		word, code := runWaiterOnce(env)
		ch <- [2]any{word, code}
	}()
	go pw.Write([]byte(`{"session_id":"` + session + `","cwd":` + jsonString(w.checkout) + "}\n"))
	return ch, func() { pw.Close() }
}

func jsonString(s string) string {
	return `"` + strings.ReplaceAll(strings.ReplaceAll(s, `\`, `\\`), `"`, `\"`) + `"`
}

func onceResult(t *testing.T, ch <-chan [2]any, within time.Duration) (string, int) {
	t.Helper()
	select {
	case r := <-ch:
		return r[0].(string), r[1].(int)
	case <-time.After(within):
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
	ch, closeIn := w.once("S1", 2)
	if word, code := onceResult(t, ch, 10*time.Second); word != onceWaits || code != 0 {
		t.Fatalf("first: %q %d", word, code)
	}
	closeIn()
	ch, closeIn = w.once("S1", 1)
	defer closeIn()
	if word, _ := onceResult(t, ch, 10*time.Second); word != onceNone {
		t.Fatalf("again for the same message: %q", word)
	}
	if r := w.wakes(); len(r) != 1 {
		t.Fatalf("wakes: %+v", r)
	}
	w.mail(false, "ordinary")
	ch2, close2 := w.once("S1", 1)
	defer close2()
	if word, _ := onceResult(t, ch2, 10*time.Second); word != onceNone {
		t.Fatalf("ordinary: %q", word)
	}
}

// A session that does not hold the name is refused; one taken over while
// its request is open gets none at once, and refused at the next request.
func TestWaiterOnceClaim(t *testing.T) {
	w := waiterWorld(t, true)
	ch, closeIn := w.once("S2", 1)
	if word, _ := onceResult(t, ch, 10*time.Second); word != onceRefused {
		t.Fatalf("not the holder: %q", word)
	}
	closeIn()
	ch, closeIn = w.once("S1", 30)
	defer closeIn()
	time.Sleep(300 * time.Millisecond)
	w.ok("claim", "b", "--session", "S2", "--take-over")
	if word, _ := onceResult(t, ch, 15*time.Second); word != onceNone {
		t.Fatalf("taken over while open: %q", word)
	}
	ch, closeIn2 := w.once("S1", 1)
	defer closeIn2()
	if word, _ := onceResult(t, ch, 10*time.Second); word != onceRefused {
		t.Fatalf("after the take-over: %q", word)
	}
}

// stdin's end cancels the open request at once and prints nothing.
func TestWaiterOnceStdinEnds(t *testing.T) {
	w := waiterWorld(t, true)
	ch, closeIn := w.once("S1", 30)
	time.Sleep(300 * time.Millisecond)
	start := time.Now()
	closeIn()
	if word, code := onceResult(t, ch, 5*time.Second); word != "" || code != 0 {
		t.Fatalf("after stdin ended: %q %d", word, code)
	}
	if took := time.Since(start); took > 3*time.Second {
		t.Fatalf("took %s", took)
	}
}

// Bad input ends with code 2 and no word; a checkout without a name is
// unsupported, and no request is made for either.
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
	if asked {
		t.Error("a request was made")
	}
}
