package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"aimem/internal/msgstore"
)

// codexHook runs the delivery hook with the input Codex gives its hooks
// (codex-cli 0.172.0): the session's cwd in the input, a turn id and the
// rollout's path, and no CLAUDE_PROJECT_DIR.
func (w *namesWorld) codexHook(event, session string, extra map[string]any) string {
	w.t.Helper()
	in := map[string]any{"cwd": w.checkout, "transcript_path": "/root/.codex/sessions/rollout.jsonl", "model": "gpt-5.4-mini", "permission_mode": "bypassPermissions"}
	if event != "SessionStart" {
		in["turn_id"] = "turn-1"
	}
	for k, v := range extra {
		in[k] = v
	}
	return w.hook(event, session, in)
}

// wantContext checks that out is exactly the JSON form Codex reads at a
// start or a prompt, with nothing else, and returns its text.
func wantContext(t *testing.T, out, event string) string {
	t.Helper()
	ctx := hookContext(t, out, event)
	want, _ := json.Marshal(map[string]any{"hookSpecificOutput": map[string]any{"hookEventName": event, "additionalContext": ctx}})
	if !bytes.Equal([]byte(out), append(want, '\n')) {
		t.Fatalf("%s output is not exactly the context form:\n%s", event, out)
	}
	if len(ctx) > msgstore.DeliveryLimit {
		t.Fatalf("%s: %d bytes, over %d", event, len(ctx), msgstore.DeliveryLimit)
	}
	return ctx
}

// wantBlock checks that out is exactly a refused stop and returns its reason.
func wantBlock(t *testing.T, out string) string {
	t.Helper()
	var v map[string]string
	if err := json.Unmarshal([]byte(out), &v); err != nil || len(v) != 2 || v["decision"] != "block" {
		t.Fatalf("stop output %q: %v", out, err)
	}
	if len(v["reason"]) > msgstore.DeliveryLimit {
		t.Fatalf("stop: %d bytes, over %d", len(v["reason"]), msgstore.DeliveryLimit)
	}
	return v["reason"]
}

// TestDeliverHookCodex runs the rows of the Codex table (docs/MESSAGES.md,
// "Codex: messages at three points") against a real local service.
func TestDeliverHookCodex(t *testing.T) {
	// The service's clock moves a minute on before each send, so no rate
	// bound holds a conversation until row 5 makes it. It starts two hours
	// before the machine's clock and stays behind it through every step,
	// so the hook's deadline (the machine's clock plus a minute) always
	// lies after the service's time, whatever the machine's date.
	var mu sync.Mutex
	now := time.Now().UTC().Add(-2 * time.Hour)
	t.Cleanup(msgstore.ClockForTests(func() time.Time { mu.Lock(); defer mu.Unlock(); return now }))
	w := newNamesWorld(t)
	send := func(req map[string]any) {
		t.Helper()
		mu.Lock()
		now = now.Add(61 * time.Second)
		mu.Unlock()
		if code, body := w.send("a", req); code != 200 {
			t.Fatalf("send %v: %d %s", req["subject"], code, body)
		}
	}
	points := []struct {
		event string
		extra map[string]any
	}{
		{"SessionStart", map[string]any{"source": "startup"}},
		{"SessionStart", map[string]any{"source": "resume"}},
		{"UserPromptSubmit", map[string]any{"prompt": "go on"}},
		{"Stop", map[string]any{"stop_hook_active": false, "last_assistant_message": "done"}},
		{"Stop", map[string]any{"stop_hook_active": true, "last_assistant_message": "done"}},
	}
	// Row 8: no name bound, nothing at any point.
	for _, p := range points {
		if out := w.codexHook(p.event, "T1", p.extra); out != "" {
			t.Fatalf("no name, %s %v: %q", p.event, p.extra, out)
		}
	}
	w.agent("a")
	w.ok("register", "b", "--client", "codex", "--role", "test b")
	w.ok("bind", "b")

	// Row 1: nothing waits; the start claims the name and prints nothing.
	if out := w.codexHook("SessionStart", "T1", map[string]any{"source": "startup"}); out != "" {
		t.Fatalf("start: %q", out)
	}
	if !strings.Contains(w.ok("status", "b", "--session", "T1"), "holds local:b") {
		t.Fatal("the start did not claim the name")
	}
	for _, p := range points {
		if out := w.codexHook(p.event, "T1", p.extra); out != "" {
			t.Fatalf("nothing waiting, %s %v: %q", p.event, p.extra, out)
		}
	}

	// Row 2: one message at a prompt; at a resume of the holder.
	send(map[string]any{"to": []string{"b"}, "subject": "hello", "text": "first message", "idempotency_key": "k1"})
	ctx := wantContext(t, w.codexHook("UserPromptSubmit", "T1", nil), "UserPromptSubmit")
	if !strings.HasPrefix(ctx, msgstore.DeliveryOpening+"\n") || !strings.Contains(ctx, "| first message") {
		t.Fatalf("prompt:\n%s", ctx)
	}
	send(map[string]any{"conversation": "local:c1", "to": []string{"b"}, "subject": "second", "text": "second message", "idempotency_key": "k2"})
	ctx = wantContext(t, w.codexHook("SessionStart", "T1", map[string]any{"source": "resume"}), "SessionStart")
	if !strings.Contains(ctx, "| second message") || strings.Contains(ctx, "first message") {
		t.Fatalf("resume of the holder:\n%s", ctx)
	}

	// Row 2 at the end of a turn: an ordinary message does not refuse it
	// and waits; one asking for a reply refuses it once.
	send(map[string]any{"conversation": "local:c1", "to": []string{"b"}, "subject": "fyi", "text": "no answer needed", "idempotency_key": "k3"})
	if out := w.codexHook("Stop", "T1", map[string]any{"stop_hook_active": false}); out != "" {
		t.Fatalf("stop with an ordinary message: %q", out)
	}
	send(map[string]any{"conversation": "local:c1", "to": []string{"b"}, "subject": "asks", "text": "please answer", "reply_required": true, "idempotency_key": "k4"})
	reason := wantBlock(t, w.codexHook("Stop", "T1", map[string]any{"stop_hook_active": false}))
	if !strings.HasPrefix(reason, msgstore.DeliveryOpening+"\n") || !strings.Contains(reason, "| please answer") || strings.Contains(reason, "no answer needed") {
		t.Fatalf("stop:\n%s", reason)
	}
	// Row 14: a message asking for a reply that arrives during the
	// continuation is not asked for at the stop that follows; it waits for
	// the next prompt, with the ordinary one.
	send(map[string]any{"conversation": "local:c1", "to": []string{"b"}, "subject": "more", "text": "during the continuation", "reply_required": true, "idempotency_key": "k5"})
	if out := w.codexHook("Stop", "T1", map[string]any{"stop_hook_active": true}); out != "" {
		t.Fatalf("stop after a refused one: %q", out)
	}
	ctx = wantContext(t, w.codexHook("UserPromptSubmit", "T1", nil), "UserPromptSubmit")
	if !strings.Contains(ctx, "| no answer needed") || !strings.Contains(ctx, "| during the continuation") {
		t.Fatalf("next prompt:\n%s", ctx)
	}

	// Rows 3 and 4: Cyrillic near the bound. 4,200 characters fit whole in
	// 9,500 bytes at a prompt and at a stop beside the delivery's head,
	// which carries the reply rule; 4,700 (9,400 bytes) do not,
	// and go out as their line, within the bound.
	for i, ev := range []string{"UserPromptSubmit", "Stop"} {
		near := strings.Repeat("ж", 4200)
		send(map[string]any{"conversation": "local:c1", "to": []string{"b"}, "subject": "near", "text": near, "reply_required": true, "idempotency_key": fmt.Sprintf("n%d", i)})
		var got string
		if ev == "Stop" {
			got = wantBlock(t, w.codexHook(ev, "T1", map[string]any{"stop_hook_active": false}))
		} else {
			got = wantContext(t, w.codexHook(ev, "T1", nil), ev)
		}
		if !strings.Contains(got, near) {
			t.Fatalf("%s: 4,200 Cyrillic characters not whole (%d bytes)", ev, len(got))
		}
		over := strings.Repeat("ж", 4700)
		send(map[string]any{"conversation": "local:c1", "to": []string{"b"}, "subject": "over", "text": over, "reply_required": true, "idempotency_key": fmt.Sprintf("o%d", i)})
		if ev == "Stop" {
			got = wantBlock(t, w.codexHook(ev, "T1", map[string]any{"stop_hook_active": false}))
		} else {
			got = wantContext(t, w.codexHook(ev, "T1", nil), ev)
		}
		if strings.Contains(got, over) || !strings.Contains(got, "(too long to show here, reply required), subject: over") {
			t.Fatalf("%s: 4,700 Cyrillic characters:\n%s", ev, got[:min(len(got), 400)])
		}
	}

	// Row 5: a held conversation. Five sends in a minute hold it; the
	// service's notice is put in whole at a prompt and never refuses a stop.
	for i := range 5 {
		conv := "local:c2"
		if i == 0 {
			conv = ""
		}
		w.send("a", map[string]any{"conversation": conv, "to": []string{"b"}, "subject": fmt.Sprintf("burst %d", i), "text": "t", "idempotency_key": fmt.Sprintf("b%d", i)})
	}
	if out := w.codexHook("Stop", "T1", map[string]any{"stop_hook_active": false}); out != "" {
		t.Fatalf("stop with only the hold notice and ordinary messages: %q", out)
	}
	ctx = wantContext(t, w.codexHook("UserPromptSubmit", "T1", nil), "UserPromptSubmit")
	if !strings.Contains(ctx, "from local:_service") || !strings.Contains(ctx, "| This conversation is held") || strings.Count(ctx, "| t\n") > 4 {
		t.Fatalf("hold notice at a prompt:\n%s", ctx)
	}

	// Row 9: another session's start and resume: one line, no take-over,
	// no message; its prompt the same line; its stop nothing.
	send(map[string]any{"conversation": "local:c1", "to": []string{"b"}, "subject": "third", "text": "third message", "reply_required": true, "idempotency_key": "k6"})
	for _, src := range []string{"startup", "resume"} {
		ctx = wantContext(t, w.codexHook("SessionStart", "T2", map[string]any{"source": src}), "SessionStart")
		w.helpOnly(ctx, "the name local:b is held by another session")
	}
	w.helpOnly(wantContext(t, w.codexHook("UserPromptSubmit", "T2", nil), "UserPromptSubmit"), "the name local:b is held by another session")
	if out := w.codexHook("Stop", "T2", map[string]any{"stop_hook_active": false}); out != "" {
		t.Fatalf("stop of another session: %q", out)
	}
	if !strings.Contains(w.ok("status", "b", "--session", "T1"), "holds local:b") {
		t.Fatal("a start took the name over")
	}

	// Row 10: the name disabled.
	w.ok("disable", "b")
	w.helpOnly(wantContext(t, w.codexHook("SessionStart", "T1", map[string]any{"source": "startup"}), "SessionStart"), "the name local:b is disabled")
	if out := w.codexHook("Stop", "T1", map[string]any{"stop_hook_active": false}); out != "" {
		t.Fatalf("stop of a disabled name: %q", out)
	}
	if strings.Contains(w.transcript.String(), w.key("a")) {
		t.Fatal("a key reached the output")
	}
}

// Rows 6 and 7 with Codex's input: a service that is not running, and an
// answer after the hook's deadline, print nothing at every point.
func TestDeliverHookCodexFailsOpen(t *testing.T) {
	root, dir := t.TempDir(), t.TempDir()
	writeKey(t, msgstore.DefaultKeyFile(root, "b"), "k")
	getenv := func(k string) string {
		if k == msgstore.NameEnv {
			return "b"
		}
		return ""
	}
	down := func(string, string, any) (int, []byte, error) {
		return 0, nil, fmt.Errorf("%w: dial unix: no such file", errSocketUnreachable)
	}
	// The late answer comes only when the test ends: a hook that waited for
	// it would never return, and the guard below fails it.
	late := make(chan struct{})
	t.Cleanup(func() { close(late) })
	slow := func(string, string, any) (int, []byte, error) {
		<-late
		return 200, []byte(`{"text":"late","refuse":true}`), nil
	}
	for _, ev := range []string{
		`"hook_event_name":"SessionStart","source":"startup"`,
		`"hook_event_name":"SessionStart","source":"resume"`,
		`"hook_event_name":"UserPromptSubmit","turn_id":"t"`,
		`"hook_event_name":"Stop","turn_id":"t","stop_hook_active":false`,
	} {
		input := `{"session_id":"T","cwd":` + fmt.Sprintf("%q", dir) + `,` + ev + `}`
		for _, c := range []struct {
			name     string
			call     operatorCall
			deadline time.Duration
		}{{"down", down, time.Minute}, {"late", slow, 100 * time.Millisecond}} {
			var out bytes.Buffer
			done := make(chan error, 1)
			go func() {
				done <- runDeliver(deliverEnv{call: c.call, root: root, dir: dir, getenv: getenv, in: strings.NewReader(input), out: &out, deadline: time.Now().Add(c.deadline)})
			}()
			select {
			case err := <-done:
				if err != nil || out.Len() != 0 {
					t.Fatalf("%s %s: %v %q", c.name, ev, err, out.String())
				}
			case <-time.After(time.Minute):
				t.Fatalf("%s %s: the hook waited past its deadline", c.name, ev)
			}
		}
	}
}

// Row 6 at a start, after the claim: the claim succeeds and the delivery's
// call then fails. The hook prints nothing and sets no status; the claim
// stands, as at any start (the session acts as its name), and the message
// waits for the next point.
func TestDeliverHookCodexClaimStandsWhenDeliveryFails(t *testing.T) {
	w := newNamesWorld(t)
	w.agent("a")
	w.ok("register", "b", "--client", "codex", "--role", "test b")
	w.ok("bind", "b")
	if code, body := w.send("a", map[string]any{"to": []string{"b"}, "subject": "waits", "text": "still unread", "idempotency_key": "k1"}); code != 200 {
		t.Fatalf("send: %d %s", code, body)
	}
	failDeliver := func(method, path string, body any) (int, []byte, error) {
		if path == "/v1/messages/deliver" {
			return 0, nil, fmt.Errorf("%w: the service went away", errSocketUnreachable)
		}
		return namesSocket(method, path, body)
	}
	for _, src := range []string{"startup", "resume"} {
		raw, _ := json.Marshal(map[string]any{"hook_event_name": "SessionStart", "session_id": "T1", "source": src, "cwd": w.checkout})
		var out bytes.Buffer
		if err := runDeliver(deliverEnv{call: failDeliver, root: w.root, dir: w.checkout, getenv: func(k string) string { return w.env[k] },
			in: bytes.NewReader(raw), out: &out, deadline: time.Now().Add(time.Minute)}); err != nil || out.Len() != 0 {
			t.Fatalf("%s: %v %q", src, err, out.String())
		}
		if !strings.Contains(w.ok("status", "b", "--session", "T1"), "holds local:b") {
			t.Fatalf("%s: the claim made before the failed delivery does not stand", src)
		}
	}
	ctx := wantContext(t, w.codexHook("UserPromptSubmit", "T1", nil), "UserPromptSubmit")
	if !strings.Contains(ctx, "| still unread") {
		t.Fatalf("the message did not wait for the next point:\n%s", ctx)
	}
}
