package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"aimem/internal/msgstore"
)

// hook runs the delivery hook as Claude Code would, with the hook's input,
// and returns what it printed.
func (w *namesWorld) hook(event, session string, extra map[string]any) string {
	w.t.Helper()
	in := map[string]any{"hook_event_name": event, "session_id": session}
	for k, v := range extra {
		in[k] = v
	}
	raw, _ := json.Marshal(in)
	var out bytes.Buffer
	err := runDeliver(deliverEnv{call: namesSocket, root: w.root, dir: w.checkout, getenv: func(k string) string { return w.env[k] },
		in: bytes.NewReader(raw), out: &out, deadline: time.Now().Add(time.Minute)})
	if err != nil {
		w.t.Fatalf("deliver: %v", err)
	}
	return out.String()
}

// context is the text a start or prompt hook put in, or "".
func hookContext(t *testing.T, out, event string) string {
	t.Helper()
	if out == "" {
		return ""
	}
	var v struct {
		Specific struct {
			Event   string `json:"hookEventName"`
			Context string `json:"additionalContext"`
		} `json:"hookSpecificOutput"`
	}
	if err := json.Unmarshal([]byte(out), &v); err != nil || v.Specific.Event != event {
		t.Fatalf("hook output %q: %v", out, err)
	}
	return v.Specific.Context
}

// TestDeliverHookScenario runs the hook's table against a real local
// service: the claim at start and every answer a session can get.
func TestDeliverHookScenario(t *testing.T) {
	w := newNamesWorld(t)
	// A checkout that configures no name prints nothing at any point.
	for _, ev := range []string{"SessionStart", "UserPromptSubmit", "Stop"} {
		if out := w.hook(ev, "S1", nil); out != "" {
			t.Fatalf("no name, %s: %q", ev, out)
		}
	}
	w.agent("a")
	w.ok("register", "b", "--client", "claude-code", "--role", "test b")
	w.env[msgstore.NameEnv] = "b"

	// The name free: the start claims it for this session; nothing waits.
	if out := w.hook("SessionStart", "S1", map[string]any{"source": "startup"}); out != "" {
		t.Fatalf("start with nothing waiting: %q", out)
	}
	if !strings.Contains(w.ok("status", "b", "--session", "S1"), "holds local:b") {
		t.Fatal("the start did not claim the name")
	}
	if code, body := w.send("a", map[string]any{"to": []string{"b"}, "subject": "hello", "text": "first message", "idempotency_key": "k1"}); code != 200 {
		t.Fatalf("send: %d %s", code, body)
	}
	ctx := hookContext(t, w.hook("UserPromptSubmit", "S1", nil), "UserPromptSubmit")
	if !strings.HasPrefix(ctx, msgstore.DeliveryOpening) || !strings.Contains(ctx, "| first message") {
		t.Fatalf("prompt:\n%s", ctx)
	}
	// Held by this session (a resume): nothing changes, and it delivers.
	w.send("a", map[string]any{"conversation": "local:c1", "to": []string{"b"}, "subject": "second", "text": "second message", "idempotency_key": "k2"})
	ctx = hookContext(t, w.hook("SessionStart", "S1", map[string]any{"source": "resume"}), "SessionStart")
	if !strings.Contains(ctx, "| second message") || strings.Contains(ctx, "first message") {
		t.Fatalf("resume:\n%s", ctx)
	}
	// Held by another session: no take-over, one line with the command
	// that takes over, and no message.
	w.send("a", map[string]any{"conversation": "local:c1", "to": []string{"b"}, "subject": "third", "text": "third message", "idempotency_key": "k3"})
	ctx = hookContext(t, w.hook("SessionStart", "S2", map[string]any{"source": "startup"}), "SessionStart")
	if !strings.Contains(ctx, "held by another session") || !strings.Contains(ctx, "aimem names claim b --session S2 --take-over") || strings.Contains(ctx, "third message") {
		t.Fatalf("held by another:\n%s", ctx)
	}
	if !strings.Contains(w.ok("status", "b", "--session", "S1"), "holds local:b") {
		t.Fatal("a start took the name over")
	}
	ctx = hookContext(t, w.hook("UserPromptSubmit", "S2", nil), "UserPromptSubmit")
	if !strings.HasPrefix(ctx, "aimem: this session gets no messages from other agents: ") || strings.Count(ctx, "\n") != 0 || strings.Contains(ctx, "third message") {
		t.Fatalf("prompt of another session:\n%s", ctx)
	}
	if out := w.hook("Stop", "S2", nil); out != "" {
		t.Fatalf("stop of another session: %q", out)
	}
	// The end of a turn: a required reply refuses the stop once.
	w.send("a", map[string]any{"conversation": "local:c1", "to": []string{"b"}, "subject": "asks", "text": "please answer", "reply_required": true, "idempotency_key": "k4"})
	out := w.hook("Stop", "S1", map[string]any{"stop_hook_active": true})
	if out != "" {
		t.Fatalf("a stop already refused: %q", out)
	}
	var stop struct {
		Decision string `json:"decision"`
		Reason   string `json:"reason"`
	}
	if err := json.Unmarshal([]byte(w.hook("Stop", "S1", map[string]any{"stop_hook_active": false})), &stop); err != nil || stop.Decision != "block" ||
		!strings.HasPrefix(stop.Reason, msgstore.DeliveryOpening) || !strings.Contains(stop.Reason, "| please answer") || strings.Contains(stop.Reason, "third message") {
		t.Fatalf("stop: %+v %v", stop, err)
	}
	if out := w.hook("Stop", "S1", nil); out != "" {
		t.Fatalf("refused twice: %q", out)
	}
	// The name disabled: one line, no claim, no message.
	w.ok("disable", "b")
	ctx = hookContext(t, w.hook("SessionStart", "S1", map[string]any{"source": "startup"}), "SessionStart")
	if !strings.Contains(ctx, "disabled") || strings.Contains(ctx, "third message") {
		t.Fatalf("disabled:\n%s", ctx)
	}
	w.ok("enable", "b")
	// No key in the checkout's surroundings: one line.
	os.Remove(msgstore.DefaultKeyFile(w.root, "b"))
	ctx = hookContext(t, w.hook("SessionStart", "S1", map[string]any{"source": "startup"}), "SessionStart")
	if !strings.Contains(ctx, "cannot be claimed") {
		t.Fatalf("no key:\n%s", ctx)
	}
	// A wrong key: one line.
	writeKey(t, msgstore.DefaultKeyFile(w.root, "b"), w.key("a"))
	ctx = hookContext(t, w.hook("SessionStart", "S1", map[string]any{"source": "startup"}), "SessionStart")
	if !strings.Contains(ctx, "does not match") {
		t.Fatalf("wrong key:\n%s", ctx)
	}
	if strings.Contains(w.transcript.String()+ctx, w.key("a")) {
		t.Fatal("a key reached the output")
	}
}

// The hook never holds a session up: a service that is not running, an
// answer after the deadline and an unreadable input print nothing.
func TestDeliverHookFailsOpen(t *testing.T) {
	root, dir := t.TempDir(), t.TempDir()
	getenv := func(k string) string {
		if k == msgstore.NameEnv {
			return "b"
		}
		return ""
	}
	down := func(string, string, any) (int, []byte, error) {
		return 0, nil, fmt.Errorf("%w: dial unix: no such file", errSocketUnreachable)
	}
	slow := func(string, string, any) (int, []byte, error) {
		time.Sleep(2 * time.Second)
		return 200, []byte(`{"text":"late"}`), nil
	}
	writeKey(t, msgstore.DefaultKeyFile(root, "b"), "k")
	for _, c := range []struct {
		name     string
		call     operatorCall
		input    string
		deadline time.Duration
	}{
		{"service down at start", down, `{"hook_event_name":"SessionStart","session_id":"S"}`, time.Minute},
		{"service down at a prompt", down, `{"hook_event_name":"UserPromptSubmit","session_id":"S"}`, time.Minute},
		{"answer after the deadline", slow, `{"hook_event_name":"UserPromptSubmit","session_id":"S"}`, 100 * time.Millisecond},
		{"not JSON", down, `not json`, time.Minute},
		{"no session id", down, `{"hook_event_name":"SessionStart"}`, time.Minute},
		{"another event", down, `{"hook_event_name":"PreCompact","session_id":"S"}`, time.Minute},
	} {
		var out bytes.Buffer
		start := time.Now()
		err := runDeliver(deliverEnv{call: c.call, root: root, dir: dir, getenv: getenv, in: strings.NewReader(c.input), out: &out, deadline: start.Add(c.deadline)})
		if err != nil || out.Len() != 0 {
			t.Fatalf("%s: %v %q", c.name, err, out.String())
		}
		if time.Since(start) > time.Second {
			t.Fatalf("%s: the hook waited past its deadline", c.name)
		}
	}
}

// writeKey writes an owner-only key file, as the names commands do.
func writeKey(t *testing.T, path, key string) {
	t.Helper()
	tmp, err := msgstore.WriteKeyTemp(path, key)
	if err != nil {
		t.Fatal(err)
	}
	os.Remove(path)
	if err := os.Rename(tmp, path); err != nil {
		t.Fatal(err)
	}
}

// A checkout configured by a binding: the hook finds the name from the
// client's project directory, also when the session's shell has moved to a
// subdirectory and the input's cwd follows it.
func TestDeliverHookBindingFromTheProjectDir(t *testing.T) {
	w := newNamesWorld(t)
	w.agent("a")
	w.ok("register", "b", "--client", "claude-code", "--role", "test b")
	w.ok("bind", "b")
	sub := w.checkout + string(os.PathSeparator) + "sub"
	if err := os.Mkdir(sub, 0o700); err != nil {
		t.Fatal(err)
	}
	w.env["CLAUDE_PROJECT_DIR"] = w.checkout
	if out := w.hook("SessionStart", "S1", map[string]any{"source": "startup", "cwd": sub}); out != "" {
		t.Fatalf("start: %q", out)
	}
	w.send("a", map[string]any{"to": []string{"b"}, "subject": "hi", "text": "found from the project", "idempotency_key": "k1"})
	ctx := hookContext(t, w.hook("UserPromptSubmit", "S1", map[string]any{"cwd": sub}), "UserPromptSubmit")
	if !strings.Contains(ctx, "| found from the project") {
		t.Fatalf("prompt from a subdirectory:\n%s", ctx)
	}
	// Without the project directory the input's cwd is used, and a
	// subdirectory has no binding of its own: nothing, never another name.
	delete(w.env, "CLAUDE_PROJECT_DIR")
	w.send("a", map[string]any{"conversation": "local:c1", "to": []string{"b"}, "subject": "again", "text": "second", "idempotency_key": "k2"})
	if out := w.hook("UserPromptSubmit", "S1", map[string]any{"cwd": sub}); out != "" {
		t.Fatalf("no project dir, a subdirectory: %q", out)
	}
	if ctx := hookContext(t, w.hook("UserPromptSubmit", "S1", map[string]any{"cwd": w.checkout}), "UserPromptSubmit"); !strings.Contains(ctx, "| second") {
		t.Fatalf("cwd at the checkout:\n%s", ctx)
	}
}

// The hook's request carries the time by which the service must commit:
// the hook's deadline less the margin it keeps to read and print.
func TestDeliverHookSendsItsDeadline(t *testing.T) {
	root := t.TempDir()
	writeKey(t, msgstore.DefaultKeyFile(root, "b"), "k")
	deadline := time.Date(2026, 12, 4, 10, 0, 7, 0, time.UTC)
	var got map[string]any
	call := func(method, path string, body any) (int, []byte, error) {
		if path == "/v1/messages/deliver" {
			raw, _ := json.Marshal(body)
			json.Unmarshal(raw, &got)
		}
		return 200, []byte(`{"text":""}`), nil
	}
	getenv := func(k string) string {
		if k == msgstore.NameEnv {
			return "b"
		}
		return ""
	}
	env := deliverEnv{call: call, root: root, dir: t.TempDir(), getenv: getenv,
		in: strings.NewReader(`{"hook_event_name":"UserPromptSubmit","session_id":"S"}`), out: &bytes.Buffer{}, deadline: time.Now().Add(time.Minute)}
	env.deadline = deadline
	deliverAsk(env, "S", msgstore.PointPrompt)
	if got["deadline"] != deadline.Add(-deliverMargin).Format(time.RFC3339Nano) || got["point"] != "prompt" {
		t.Fatalf("request: %v", got)
	}
}

// The line for a key that is missing or not the name's names the command
// that fixes it, and that command, run as printed, lets the next session
// start claim the name: with the default key file and with a binding's own.
func TestDeliverHookClaimLineFixes(t *testing.T) {
	for _, own := range []bool{false, true} {
		for _, state := range []string{"missing", "wrong", "revoked"} {
			t.Run(fmt.Sprintf("own key file %v, %s", own, state), func(t *testing.T) {
				w := newNamesWorld(t)
				w.agent("a")
				keyFile := msgstore.DefaultKeyFile(w.root, "b")
				if own {
					keyFile = filepath.Join(w.checkout, "b-own.key")
					w.ok("register", "b", "--client", "claude-code", "--role", "test b", "--key-file", keyFile)
					w.ok("bind", "b", "--key-file", keyFile)
				} else {
					w.ok("register", "b", "--client", "claude-code", "--role", "test b")
					w.ok("bind", "b")
				}
				switch state {
				case "missing":
					os.Remove(keyFile)
				case "wrong":
					writeKey(t, keyFile, w.key("a"))
				case "revoked":
					w.ok("revoke-key", "b")
				}
				ctx := hookContext(t, w.hook("SessionStart", "S1", map[string]any{"source": "startup"}), "SessionStart")
				i, j := strings.Index(ctx, "`aimem names "), strings.LastIndex(ctx, "`")
				if i < 0 || j <= i || strings.Count(ctx, "reissue-key") != 1 {
					t.Fatalf("no command:\n%s", ctx)
				}
				args := shellWords(ctx[i+len("`aimem names ") : j])
				want := []string{"reissue-key", "b"}
				if own {
					want = append(want, "--key-file", keyFile)
				}
				if fmt.Sprint(args) != fmt.Sprint(want) {
					t.Fatalf("command %q, want %q\n%s", args, want, ctx)
				}
				w.ok(args...)
				if out := w.hook("SessionStart", "S2", map[string]any{"source": "startup"}); out != "" {
					t.Fatalf("start after the fix: %q", out)
				}
				w.send("a", map[string]any{"to": []string{"b"}, "subject": "hi", "text": "after the fix", "idempotency_key": "k1"})
				if ctx := hookContext(t, w.hook("UserPromptSubmit", "S2", nil), "UserPromptSubmit"); !strings.Contains(ctx, "| after the fix") {
					t.Fatalf("prompt after the fix:\n%s", ctx)
				}
			})
		}
	}
}

// A name that is configured but not registered: one line at a start and at
// a prompt, nothing at a stop.
func TestDeliverHookUnregisteredName(t *testing.T) {
	w := newNamesWorld(t)
	w.agent("a")
	w.env[msgstore.NameEnv] = "ghost"
	if ctx := hookContext(t, w.hook("SessionStart", "S1", map[string]any{"source": "startup"}), "SessionStart"); !strings.Contains(ctx, "local:ghost cannot be claimed") {
		t.Fatalf("start:\n%s", ctx)
	}
	if ctx := hookContext(t, w.hook("UserPromptSubmit", "S1", nil), "UserPromptSubmit"); !strings.Contains(ctx, "no name ghost is registered") {
		t.Fatalf("prompt:\n%s", ctx)
	}
	if out := w.hook("Stop", "S1", nil); out != "" {
		t.Fatalf("stop: %q", out)
	}
}

// shellWords splits a command line at spaces, keeping a double-quoted word.
func shellWords(s string) []string {
	var out []string
	for s = strings.TrimSpace(s); s != ""; s = strings.TrimSpace(s) {
		if s[0] == '"' {
			k := strings.IndexByte(s[1:], '"')
			out, s = append(out, s[1:1+k]), s[2+k:]
			continue
		}
		k := strings.IndexByte(s, ' ')
		if k < 0 {
			k = len(s)
		}
		out, s = append(out, s[:k]), s[k:]
	}
	return out
}
