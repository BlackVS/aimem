package main

// A checkout's hub name binding that changes while a waiter's request is
// open at the hub, for each client's waiter.

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"aimem/internal/codexapp/codexapptest"
	"aimem/internal/msgstore"
)

// bindingWaiter is a session s that holds hub:w2 on machine b with waking
// on, and the ways its client asks and waits. No step of its tests depends
// on how fast the machine is: the hub says when it has a wait request and
// what it answered, and a wait that wakes nobody is ended by the test.
type bindingWaiter struct {
	a, b     *machine
	g        *hubNamesRig
	arm      func(hub func(context.Context, any) (int, []byte, error)) func() bool
	ask      func() string // the first ask of a turn
	stop     func() string
	asked    chan struct{} // the hub has received a wait request
	answered chan string   // the body of the hub's answer to one
}

// hubWaitTold is the hub's handler that tells of each wait request.
func (w *bindingWaiter) hubWaitTold(next http.Handler) http.Handler {
	return http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/messages/wait") {
			next.ServeHTTP(rw, r)
			return
		}
		w.asked <- struct{}{}
		rec := httptest.NewRecorder()
		next.ServeHTTP(rec, r)
		w.answered <- rec.Body.String()
		for k, v := range rec.Header() {
			rw.Header()[k] = v
		}
		rw.WriteHeader(rec.Code)
		rw.Write(rec.Body.Bytes())
	})
}

// wait arms the client's waiter and returns when the hub has its request.
// woken waits for its end and says whether the session is woken; end ends
// it with a refusal.
func (w *bindingWaiter) wait(t *testing.T) (woken func() bool, end func()) {
	t.Helper()
	ended, end := context.WithCancel(context.Background())
	t.Cleanup(end)
	route := w.b.hubWaits("/v1/hub-channel/wait")
	woken = w.arm(func(ctx context.Context, body any) (int, []byte, error) {
		ctx, cancel := context.WithCancel(ctx)
		defer cancel()
		defer context.AfterFunc(ended, cancel)()
		code, data, err := route(ctx, body)
		if ended.Err() != nil {
			return http.StatusForbidden, nil, nil
		}
		return code, data, err
	})
	told(t, w.asked, "the hub's receipt of a wait request")
	return woken, end
}

func told[T any](t *testing.T, ch <-chan T, what string) T {
	t.Helper()
	select {
	case v := <-ch:
		return v
	case <-time.After(hangGuard):
		t.Fatalf("no %s", what)
	}
	panic("not reached")
}

// staleAnswer waits until the hub answered the open request with a message
// and the service dropped that answer: it then finds no claim for the
// checkout, and says so.
func (w *bindingWaiter) staleAnswer(t *testing.T) {
	t.Helper()
	if a := told(t, w.answered, "answer of the hub"); !strings.Contains(a, "hub:c") {
		t.Fatalf("the hub's answer holds no message: %s", a)
	}
	const dropped = "holds no claim of hub:w2"
	for end := time.Now().Add(hangGuard); ; time.Sleep(20 * time.Millisecond) {
		out := w.b.names(t, "wakes", "hub:w2", "--hub", "h1")
		if strings.Contains(out, dropped) {
			return
		}
		if strings.Contains(out, "woke (wake") || time.Now().After(end) {
			t.Fatalf("the answer was not dropped:\n%s", out)
		}
	}
}

func newBindingWaiter(t *testing.T, client string) *bindingWaiter {
	t.Helper()
	lockWaits(t, hangGuard)
	w := &bindingWaiter{asked: make(chan struct{}, 64), answered: make(chan string, 64)}
	g := newHubNamesRig(t, w.hubWaitTold)
	g.adminOK(t, "register", "w1", "--owner", "Alice", "--client", "claude-code", "--role", "r")
	for _, n := range []string{"w2", "w3"} {
		g.adminOK(t, "register", n, "--owner", "Alice", "--client", client, "--role", "r")
	}
	w.a, w.g = newMachine(t, g, "w1", false), g.otherRoot(t)
	w.b = newMachine(t, w.g, "w2", client == "codex")
	w.b.wakeHub(t, "w2", true)
	w.a.hook("SessionStart", "s-a", map[string]any{"source": "startup"})
	w.ask = func() string { return w.b.hook("UserPromptSubmit", "s", nil) }
	w.stop = func() string { return w.b.hook("Stop", "s", nil) }
	switch client {
	case "opencode":
		w.b.ocAsk("s", "prompt", true)
		w.ask = func() string { return w.b.ocAsk("s", "context", false) }
		w.stop = func() string { return w.b.ocAsk("s", "stop", false) }
		w.arm = func(hub func(context.Context, any) (int, []byte, error)) func() bool {
			ch := onceWith(t, onceEnv{waitHub: hub, root: w.b.w.root, getenv: func(k string) string { return w.b.w.env[k] }, ask: 60, askHub: 60}, w.b.w.checkout, "s", "idle")
			return func() bool { return wordOf(t, ch) == onceWaits }
		}
	case "claude-code":
		w.b.w.env["CLAUDE_CODE_ENTRYPOINT"] = interactiveEntrypoint
		w.b.hook("SessionStart", "s", map[string]any{"source": "startup"})
		w.arm = func(hub func(context.Context, any) (int, []byte, error)) func() bool {
			env := w.b.waiter("s", nil)
			env.waitHub = hub
			ch := armed(env)
			return func() bool { return answer(t, ch) }
		}
	case "codex":
		dialWithin(t, time.Minute)
		home, err := os.MkdirTemp("", "cxh") // short: it holds a socket
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { os.RemoveAll(home) })
		if err := os.MkdirAll(filepath.Dir(codexSocket(home)), 0o700); err != nil {
			t.Fatal(err)
		}
		codexapptest.NewAt(t, codexSocket(home))
		w.b.hook("SessionStart", "s", map[string]any{"source": "startup"})
		w.arm = func(hub func(context.Context, any) (int, []byte, error)) func() bool {
			env := w.b.waiter("s", map[string]any{"cwd": w.b.w.checkout, "transcript_path": filepath.Join(home, "sessions", "rollout.jsonl")})
			env.hostName, env.checkSocket = func() string { return "codex" }, func(string) error { return nil }
			env.waitHub = hub
			ch := armedCodex(env)
			return func() bool { return waitFor(t, ch).wake }
		}
	}
	if out := w.stop(); out != "" {
		t.Fatalf("the first turn's end: %q", out)
	}
	return w
}

func (w *bindingWaiter) mail(t *testing.T, to, text string) {
	t.Helper()
	w.a.send(t, "s-a", map[string]any{"to": []string{to}, "subject": "s", "text": text, "important": true, "idempotency_key": text})
}

func (w *bindingWaiter) records(t *testing.T, base string) int {
	t.Helper()
	db, err := msgstore.Open(w.b.w.root)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	rs, err := db.HubWakes(base, "w2")
	if err != nil {
		t.Fatal(err)
	}
	return len(rs)
}

func (w *bindingWaiter) base(t *testing.T) string {
	t.Helper()
	b, err := msgstore.FindHubBinding(w.b.w.root, w.b.w.checkout)
	if err != nil || b == nil {
		t.Fatalf("no binding: %v", err)
	}
	return b.Base
}

// addSecondHub configures a second hub h2 on machine b, where w2 is a name of
// the same user with its key on this machine, and gives a machine whose
// session s-a holds w1 there.
func (w *bindingWaiter) addSecondHub(t *testing.T, client string) (writer *machine) {
	t.Helper()
	g2 := newHubNamesRig(t, nil)
	g2.adminOK(t, "register", "w2", "--owner", "Alice", "--client", client, "--role", "r")
	entry := func(g *hubNamesRig) map[string]any {
		return map[string]any{"url": g.ts.URL, "token": "writer-not-used", "task_token": g.alice, "ca_file": g.caFile}
	}
	raw, _ := json.Marshal(map[string]any{"hubs": map[string]any{"h1": entry(w.g), "h2": entry(g2)}, "default": "h1"})
	if err := os.WriteFile(filepath.Join(w.b.w.root, "hub.json"), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	w.g.ownerOK(t, "key", "w2", "--hub", "h2")

	// w1 of the second hub writes there, from a machine of its own.
	g2.adminOK(t, "register", "w1", "--owner", "Alice", "--client", "claude-code", "--role", "r")
	m := newMachine(t, g2, "w1", false)
	m.hook("SessionStart", "s-a", map[string]any{"source": "startup"})
	return m
}

// TestWakeAfterTheBindingChanged: the four changes of the binding while the
// request is open at the hub, and then a message to the former name.
func TestWakeAfterTheBindingChanged(t *testing.T) {
	for _, client := range []string{"opencode", "claude-code", "codex"} {
		t.Run(client, func(t *testing.T) {
			t.Run("removed", func(t *testing.T) {
				w := newBindingWaiter(t, client)
				base := w.base(t)
				woken, end := w.wait(t)
				w.b.names(t, "unbind", "hub:w2")
				w.mail(t, "hub:w2", "former text")
				w.staleAnswer(t)
				end()
				if woken() || w.records(t, base) != 0 {
					t.Fatalf("woken or recorded: %d records", w.records(t, base))
				}
				if out := w.ask(); out != "" {
					t.Fatalf("the next ask without a binding: %q", out)
				}
				w.stop()
				w.b.names(t, "bind", "hub:w2")
				if woken, _ := w.wait(t); !woken() || w.records(t, base) != 1 {
					t.Fatalf("bound again: not woken once, %d records", w.records(t, base))
				}
				if out := w.ask(); !strings.Contains(out, "former text") {
					t.Fatalf("bound again: %q", out)
				}
			})
			t.Run("another name", func(t *testing.T) {
				w := newBindingWaiter(t, client)
				w.g.ownerOK(t, "key", "w3")
				base := w.base(t)
				woken, end := w.wait(t)
				w.b.names(t, "unbind", "hub:w2")
				w.b.names(t, "bind", "hub:w3")
				w.mail(t, "hub:w2", "former text")
				w.staleAnswer(t)
				end()
				if woken() || w.records(t, base) != 0 {
					t.Fatalf("woken or recorded: %d records", w.records(t, base))
				}
				w.mail(t, "hub:w3", "new text")
				out := w.b.hook("SessionStart", "s", map[string]any{"source": "resume"}) + w.ask()
				if !strings.Contains(out, "new text") || strings.Contains(out, "former text") {
					t.Fatalf("the new name's delivery: %q", out)
				}
			})
			t.Run("another hub", func(t *testing.T) {
				w := newBindingWaiter(t, client)
				second := w.addSecondHub(t, client)
				base := w.base(t)
				woken, end := w.wait(t)
				w.b.names(t, "unbind", "hub:w2")
				w.b.names(t, "bind", "hub:w2", "--hub", "h2")
				if w.base(t) == base {
					t.Fatal("the binding still names the first hub")
				}
				w.mail(t, "hub:w2", "former text")
				w.staleAnswer(t)
				end()
				if woken() || w.records(t, base) != 0 || w.records(t, w.base(t)) != 0 {
					t.Fatalf("woken or recorded: %d records", w.records(t, base))
				}
				second.send(t, "s-a", map[string]any{"to": []string{"hub:w2"}, "subject": "s", "text": "second hub's text", "important": true, "idempotency_key": "k"})
				out := w.b.hook("SessionStart", "s", map[string]any{"source": "resume"}) + w.ask()
				if !strings.Contains(out, "second hub's text") || strings.Contains(out, "former text") {
					t.Fatalf("the second hub's delivery: %q", out)
				}
			})
			t.Run("removed and bound again", func(t *testing.T) {
				w := newBindingWaiter(t, client)
				base := w.base(t)
				woken, _ := w.wait(t)
				w.b.names(t, "unbind", "hub:w2")
				w.b.names(t, "bind", "hub:w2")
				w.mail(t, "hub:w2", "the text")
				if !woken() || w.records(t, base) != 1 {
					t.Fatalf("not woken once: %d records", w.records(t, base))
				}
				if out := w.ask(); !strings.Contains(out, "the text") {
					t.Fatalf("the woken turn: %q", out)
				}
			})
		})
	}
}

// TestUnboundAfterTheWake: a binding removed after the wake is recorded is
// past the check. The woken turn gets nothing, and the message comes at a
// delivery point after the checkout is bound again.
func TestUnboundAfterTheWake(t *testing.T) {
	w := newBindingWaiter(t, "opencode")
	woken, _ := w.wait(t)
	w.mail(t, "hub:w2", "the text")
	if !woken() {
		t.Fatal("not woken")
	}
	w.b.names(t, "unbind", "hub:w2")
	if out := w.ask(); out != "" {
		t.Fatalf("the woken turn: %q", out)
	}
	w.stop()
	w.b.names(t, "bind", "hub:w2")
	if out := w.ask(); !strings.Contains(out, "the text") {
		t.Fatalf("bound again: %q", out)
	}
}
