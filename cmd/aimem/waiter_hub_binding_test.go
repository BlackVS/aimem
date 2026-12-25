package main

// A checkout's hub name binding that changes while a waiter's request is
// open at the hub, for each client's waiter.

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"aimem/internal/codexapp/codexapptest"
	"aimem/internal/msgstore"
)

// bindingWaiter is a session s that holds hub:w2 on machine b with waking
// on, and the ways its client asks and waits. wait gives whether the session
// is woken; it ends by itself after the seconds.
type bindingWaiter struct {
	a, b *machine
	g    *hubNamesRig
	wait func(seconds int) func() bool
	ask  func() string // the first ask of a turn
	stop func() string
}

func newBindingWaiter(t *testing.T, client string) *bindingWaiter {
	t.Helper()
	lockWaits(t, hangGuard)
	g := newHubNamesRig(t, nil)
	g.adminOK(t, "register", "w1", "--owner", "Alice", "--client", "claude-code", "--role", "r")
	for _, n := range []string{"w2", "w3"} {
		g.adminOK(t, "register", n, "--owner", "Alice", "--client", client, "--role", "r")
	}
	w := &bindingWaiter{a: newMachine(t, g, "w1", false), g: g.otherRoot(t)}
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
		w.wait = func(seconds int) func() bool {
			ch := w.b.ocOnce(t, "s", "idle", seconds)
			return func() bool { return wordOf(t, ch) == onceWaits }
		}
	case "claude-code":
		w.b.w.env["CLAUDE_CODE_ENTRYPOINT"] = interactiveEntrypoint
		w.b.hook("SessionStart", "s", map[string]any{"source": "startup"})
		w.wait = func(seconds int) func() bool {
			env := w.b.waiter("s", nil)
			env.ask, env.life = seconds, 2*time.Second // one request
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
		w.wait = func(seconds int) func() bool {
			env := w.b.waiter("s", map[string]any{"cwd": w.b.w.checkout, "transcript_path": filepath.Join(home, "sessions", "rollout.jsonl")})
			env.hostName, env.checkSocket = func() string { return "codex" }, func(string) error { return nil }
			env.ask, env.life = seconds, 2*time.Second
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
// the same user with its key on this machine.
func (w *bindingWaiter) addSecondHub(t *testing.T, client string) {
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
}

// TestWakeAfterTheBindingChanged: the four changes of the binding while the
// request is open at the hub, and then a message to the former name.
func TestWakeAfterTheBindingChanged(t *testing.T) {
	for _, client := range []string{"opencode", "claude-code", "codex"} {
		t.Run(client, func(t *testing.T) {
			t.Run("removed", func(t *testing.T) {
				w := newBindingWaiter(t, client)
				base, woken := w.base(t), w.wait(5)
				w.b.asking(t, "w2", openAtHub)
				w.b.names(t, "unbind", "hub:w2")
				w.mail(t, "hub:w2", "former text")
				if woken() || w.records(t, base) != 0 {
					t.Fatalf("woken or recorded: %d records", w.records(t, base))
				}
				if out := w.ask(); out != "" {
					t.Fatalf("the next ask without a binding: %q", out)
				}
				w.stop()
				w.b.names(t, "bind", "hub:w2")
				// The service may look for the claim again only 10 seconds after
				// it found none (waitRecheck).
				if !w.wait(25)() || w.records(t, base) != 1 {
					t.Fatalf("bound again: not woken once, %d records", w.records(t, base))
				}
				if out := w.ask(); !strings.Contains(out, "former text") {
					t.Fatalf("bound again: %q", out)
				}
			})
			t.Run("another name", func(t *testing.T) {
				w := newBindingWaiter(t, client)
				w.g.ownerOK(t, "key", "w3")
				base, woken := w.base(t), w.wait(5)
				w.b.asking(t, "w2", openAtHub)
				w.b.names(t, "unbind", "hub:w2")
				w.b.names(t, "bind", "hub:w3")
				w.mail(t, "hub:w2", "former text")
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
				w.addSecondHub(t, client)
				base, woken := w.base(t), w.wait(5)
				w.b.asking(t, "w2", openAtHub)
				w.b.names(t, "unbind", "hub:w2")
				w.b.names(t, "bind", "hub:w2", "--hub", "h2")
				if w.base(t) == base {
					t.Fatal("the binding still names the first hub")
				}
				w.mail(t, "hub:w2", "former text")
				if woken() || w.records(t, base) != 0 || w.records(t, w.base(t)) != 0 {
					t.Fatalf("woken or recorded: %d records", w.records(t, base))
				}
				if out := w.b.hook("SessionStart", "s", map[string]any{"source": "resume"}) + w.ask(); strings.Contains(out, "former text") {
					t.Fatalf("the second hub's delivery: %q", out)
				}
			})
			t.Run("removed and bound again", func(t *testing.T) {
				w := newBindingWaiter(t, client)
				base, woken := w.base(t), w.wait(5)
				w.b.asking(t, "w2", openAtHub)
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
	woken := w.wait(5)
	w.b.asking(t, "w2", openAtHub)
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
