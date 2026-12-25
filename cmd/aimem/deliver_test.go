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
	return w.hookCall(namesSocket, event, session, extra)
}

// hookCall is hook with the service reached through call. The release at
// a session's end may take the hook's whole time: a test's release is
// never dropped because the machine paused.
func (w *namesWorld) hookCall(call operatorCall, event, session string, extra map[string]any) string {
	w.t.Helper()
	in := map[string]any{"hook_event_name": event, "session_id": session}
	for k, v := range extra {
		in[k] = v
	}
	raw, _ := json.Marshal(in)
	var out bytes.Buffer
	deadline := time.Now().Add(time.Minute)
	err := runDeliver(deliverEnv{call: call, root: w.root, dir: w.checkout, getenv: func(k string) string { return w.env[k] },
		in: bytes.NewReader(raw), out: &out, deadline: deadline, releaseBy: deadline,
		client: w.client, host: w.host})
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
	// Held by another session: no take-over, one line, and no message.
	w.send("a", map[string]any{"conversation": "local:c1", "to": []string{"b"}, "subject": "third", "text": "third message", "idempotency_key": "k3"})
	ctx = hookContext(t, w.hook("SessionStart", "S2", map[string]any{"source": "startup"}), "SessionStart")
	if !strings.Contains(ctx, "held by another session") || !strings.Contains(ctx, "`aimem names help`") || strings.Contains(ctx, "take-over") || strings.Contains(ctx, "third message") {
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
	if !strings.Contains(ctx, "is not the name's") {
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
	// The late answer comes only when the test ends: the hook must give up
	// at its deadline, and nothing else ends the call.
	ended := make(chan struct{})
	t.Cleanup(func() { close(ended) })
	slow := func(string, string, any) (int, []byte, error) {
		<-ended
		return 200, []byte(`{"text":"late"}`), nil
	}
	writeKey(t, msgstore.DefaultKeyFile(root, "b"), "k")
	for _, c := range []struct {
		name     string
		call     operatorCall
		input    string
		deadline time.Duration
	}{
		{"service down at start", down, `{"hook_event_name":"SessionStart","session_id":"S"}`, time.Hour},
		{"service down at a prompt", down, `{"hook_event_name":"UserPromptSubmit","session_id":"S"}`, time.Hour},
		{"answer after the deadline", slow, `{"hook_event_name":"UserPromptSubmit","session_id":"S"}`, 100 * time.Millisecond},
		{"not JSON", down, `not json`, time.Hour},
		{"no session id", down, `{"hook_event_name":"SessionStart"}`, time.Hour},
		{"another event", down, `{"hook_event_name":"PreCompact","session_id":"S"}`, time.Hour},
	} {
		var out bytes.Buffer
		err := hookWithin(t, deliverEnv{call: c.call, root: root, dir: dir, getenv: getenv, in: strings.NewReader(c.input), out: &out, deadline: time.Now().Add(c.deadline)})
		if err != nil || out.Len() != 0 {
			t.Fatalf("%s: %v %q", c.name, err, out.String())
		}
	}
}

// hookWithin runs the delivery hook and fails the test when it hangs: a
// hook that waited past its deadline for an answer that never comes.
func hookWithin(t *testing.T, env deliverEnv) error {
	t.Helper()
	done := make(chan error, 1)
	go func() { done <- runDeliver(env) }()
	select {
	case err := <-done:
		return err
	case <-time.After(hangGuard):
		t.Fatalf("the hook waited past its deadline")
		return nil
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
	deliverAsk(env, "S", msgstore.PointPrompt, "", "", startWait{})
	if got["deadline"] != deadline.Add(-deliverMargin).Format(time.RFC3339Nano) || got["point"] != "prompt" {
		t.Fatalf("request: %v", got)
	}
}

// The OpenCode plugin labels its asks with aimem_point "prompt" or
// "context", and the hook passes the label on as turn, never at a stop and
// never another value; without the field (an older plugin, Claude Code,
// Codex) it sends none. An older binary does not read the field, which is
// the same request as an older plugin's.
func TestDeliverHookPassesThePluginsLabel(t *testing.T) {
	root := t.TempDir()
	writeKey(t, msgstore.DefaultKeyFile(root, "b"), "k")
	getenv := func(k string) string {
		if k == msgstore.NameEnv {
			return "b"
		}
		return ""
	}
	for input, want := range map[string]any{
		`{"hook_event_name":"UserPromptSubmit","session_id":"S","aimem_point":"context"}`: "context",
		`{"hook_event_name":"UserPromptSubmit","session_id":"S","aimem_point":"prompt"}`:  "prompt",
		`{"hook_event_name":"UserPromptSubmit","session_id":"S"}`:                         nil,
		`{"hook_event_name":"UserPromptSubmit","session_id":"S","aimem_point":"other"}`:   nil,
		`{"hook_event_name":"Stop","session_id":"S","aimem_point":"context"}`:             nil,
		`{"hook_event_name":"Stop","session_id":"S","aimem_point":"prompt"}`:              nil,
	} {
		var got map[string]any
		call := func(method, path string, body any) (int, []byte, error) {
			if path == "/v1/messages/deliver" {
				raw, _ := json.Marshal(body)
				json.Unmarshal(raw, &got)
			}
			return 200, []byte(`{"text":""}`), nil
		}
		env := deliverEnv{call: call, root: root, dir: t.TempDir(), getenv: getenv,
			in: strings.NewReader(input), out: &bytes.Buffer{}, deadline: time.Now().Add(time.Minute)}
		if err := runDeliver(env); err != nil {
			t.Fatal(err)
		}
		if got == nil || got["turn"] != want {
			t.Fatalf("%s: request %v", input, got)
		}
	}
}

// Every line the hook prints for a session that cannot use its name:
// its reason, built from the name's record, and the one command the hook
// names, `aimem names help`, which runs as printed and writes nothing. No
// line carries a path, the session's id, or another command.

func (w *namesWorld) start(session string) string {
	w.t.Helper()
	return hookContext(w.t, w.hook("SessionStart", session, map[string]any{"source": "startup"}), "SessionStart")
}

func (w *namesWorld) prompt(session string) string {
	w.t.Helper()
	return hookContext(w.t, w.hook("UserPromptSubmit", session, nil), "UserPromptSubmit")
}

// keyWorld registers a and b, with b's key in its default file or in its
// own file, and binds the checkout to b.
func keyWorld(t *testing.T, own bool) (*namesWorld, string) {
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
	return w, keyFile
}

// helpOnly checks one printed line: its reason, the help command as its
// only command, and nothing from outside the service.
func (w *namesWorld) helpOnly(ctx, why string, values ...string) {
	w.t.Helper()
	if !strings.HasPrefix(ctx, "aimem: this session gets no messages from other agents: ") || strings.Contains(ctx, "\n") || !strings.Contains(ctx, why) {
		w.t.Fatalf("want one line with %q:\n%s", why, ctx)
	}
	if strings.Count(ctx, "`") != 2 || !strings.HasSuffix(ctx, helpLine) {
		w.t.Fatalf("a command other than the help one:\n%s", ctx)
	}
	for _, v := range append(values, w.root, w.checkout) {
		if v != "" && strings.Contains(ctx, v) {
			w.t.Fatalf("%q in the line:\n%s", v, ctx)
		}
	}
}

const sid1, sid2 = "sess-7f3a91", "sess-2c8d40"

func TestDeliverHookLines(t *testing.T) {
	for _, own := range []bool{false, true} {
		for _, c := range []struct{ state, why string }{
			{"missing", "this checkout's key file does not exist"},
			{"unusable", "this checkout's key file holds no key that aimem can use"},
			{"wrong", "the key in this checkout's key file is not the name's"},
			{"revoked", "the name's key was revoked"},
		} {
			t.Run(fmt.Sprintf("start, own key file %v, %s", own, c.state), func(t *testing.T) {
				w, keyFile := keyWorld(t, own)
				switch c.state {
				case "missing":
					os.Remove(keyFile)
				case "wrong":
					writeKey(t, keyFile, w.key("a"))
				case "revoked":
					w.ok("revoke-key", "b")
				case "unusable":
					writeKey(t, keyFile, "two words")
				}
				w.helpOnly(w.start(sid1), "the name local:b cannot be claimed: "+c.why, keyFile, sid1)
				// a prompt never claims: the name stays unclaimed
				if c.state != "revoked" {
					w.helpOnly(w.prompt(sid1), "the name local:b is not claimed by this session; a session start claims it or says why", keyFile, sid1)
				} else {
					w.helpOnly(w.prompt(sid1), "the name's key was revoked", keyFile, sid1)
				}
				if out, err := w.run("status", "b", "--session", sid1); err == nil {
					t.Fatalf("claimed: %s", out)
				}
			})
		}
	}
	t.Run("held by another session", func(t *testing.T) {
		w, keyFile := keyWorld(t, true)
		w.start(sid1)
		w.helpOnly(w.start(sid2), "the name local:b is held by another session", keyFile, sid1, sid2)
		w.helpOnly(w.prompt(sid2), "the name local:b is held by another session", keyFile, sid1, sid2)
	})
	t.Run("disabled", func(t *testing.T) {
		w, keyFile := keyWorld(t, false)
		w.ok("disable", "b")
		w.helpOnly(w.start(sid1), "the name local:b is disabled", keyFile, sid1)
		w.helpOnly(w.prompt(sid1), "the name local:b is disabled", keyFile, sid1)
		os.Remove(keyFile)
		w.helpOnly(w.start(sid1), "the name local:b is disabled", keyFile, sid1)
	})
	t.Run("revoked at a prompt", func(t *testing.T) {
		w, keyFile := keyWorld(t, false)
		w.start(sid1)
		w.ok("revoke-key", "b")
		w.helpOnly(w.prompt(sid1), "the name local:b cannot be claimed: the name's key was revoked", keyFile, sid1)
	})
	t.Run("not claimed at a prompt", func(t *testing.T) {
		w, keyFile := keyWorld(t, true)
		w.helpOnly(w.prompt(sid1), "the name local:b is not claimed by this session; a session start claims it or says why", keyFile, sid1)
		if out, err := w.run("status", "b", "--session", sid1); err == nil {
			t.Fatalf("a prompt claimed: %s", out)
		}
	})
	t.Run("not registered", func(t *testing.T) {
		w := newNamesWorld(t)
		w.agent("a")
		w.env[msgstore.NameEnv] = "ghost"
		w.helpOnly(w.start(sid1), "no name local:ghost is registered on this machine", sid1)
		w.helpOnly(w.prompt(sid1), "no name local:ghost is registered on this machine", sid1)
		// with a key file in place, the claim's own refusal
		writeKey(t, msgstore.DefaultKeyFile(w.root, "ghost"), "k")
		w.helpOnly(w.start(sid1), "no name local:ghost is registered on this machine", sid1)
		if out := w.hook("Stop", sid1, nil); out != "" {
			t.Fatalf("stop: %q", out)
		}
	})
	t.Run("an unreadable binding", func(t *testing.T) {
		w, _ := keyWorld(t, false)
		c, err := msgstore.Canonical(w.checkout)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(msgstore.BindingPath(w.root, c), []byte("{"), 0o600); err != nil {
			t.Fatal(err)
		}
		w.helpOnly(w.start(sid1), "this checkout's name (AIMEM_NAME or its name binding) cannot be read", c, sid1)
	})
	t.Run("a session id aimem does not accept", func(t *testing.T) {
		w, _ := keyWorld(t, false)
		bad := "bad id`$(x)"
		ctx := hookContext(t, w.hook("SessionStart", bad, map[string]any{"source": "startup"}), "SessionStart")
		if ctx != "aimem: this session gets no messages from other agents: the client gave this session an id that aimem does not accept, so it cannot hold a name. "+helpLine {
			t.Fatalf("bad session id:\n%s", ctx)
		}
	})
}

// A refusal the hook has no advice for prints its code only when the code
// is one of the service's identifiers.
func TestDeliverRefusedLine(t *testing.T) {
	if got := refusedLine("on_hold"); got != "the local service refused this session's request (on_hold). "+helpLine {
		t.Fatalf("%q", got)
	}
	for _, code := range []string{"", "Bad", "a`b", strings.Repeat("a", 33)} {
		if got := refusedLine(code); got != "the local service refused this session's request. "+helpLine {
			t.Fatalf("%q: %q", code, got)
		}
	}
}

// turnMark is what each client's delivery point says of its turn: for
// Claude Code and Codex what markTurn writes, for OpenCode's labelled asks
// running, and every stop idle.
func TestDeliverTurnMark(t *testing.T) {
	for _, c := range []struct {
		event, source, label string
		marks                bool
		want                 string
	}{
		{"SessionStart", "startup", "", true, msgstore.MarkIdle},
		{"SessionStart", "resume", "", true, msgstore.MarkIdle},
		{"SessionStart", "compact", "", true, ""},
		{"UserPromptSubmit", "", "", true, msgstore.MarkRunning},
		{"Stop", "", "", true, msgstore.MarkIdle},
		{"SessionStart", "", "prompt", false, msgstore.MarkRunning}, // OpenCode's first ask
		{"UserPromptSubmit", "", "prompt", false, msgstore.MarkRunning},
		{"UserPromptSubmit", "", "context", false, msgstore.MarkRunning},
		{"Stop", "", "", false, msgstore.MarkIdle},
		{"UserPromptSubmit", "", "", false, ""}, // OpenCode without its prompt hook: unlabelled
		{"SessionStart", "", "", false, ""},
	} {
		in := hookInput{Event: c.event, Source: c.source, AimemPoint: c.label}
		if got := turnMark(in, hookPoints[c.event], c.marks); got != c.want {
			t.Errorf("%+v: %q", c, got)
		}
	}
}

// The hook at each point after a refused send, against a real service: the
// start and the prompt carry the line with and without messages, a stop
// carries it only with a message that refuses it, and it is said once.
func TestDeliverHookAfterARefusedSend(t *testing.T) {
	w := newNamesWorld(t)
	w.agent("a")
	w.ok("register", "b", "--client", "claude-code", "--role", "test b")
	w.env[msgstore.NameEnv] = "b"
	if out := w.hook("SessionStart", "S1", nil); out != "" {
		t.Fatalf("start: %q", out)
	}
	const line, phrase = "aimem: a call of `send` as local:b was refused at ", "the name this session holds"
	n := 0
	refused := func() {
		t.Helper()
		// "s-b" is the id of the MCP process, S1 the session's own
		if code, body := w.send("b", map[string]any{"to": []string{"a"}, "subject": "s", "text": "t", "idempotency_key": "r"}); code != 403 || !strings.Contains(body, "/mcp, aimem, Reconnect") {
			t.Fatalf("the older process: %d %s", code, body)
		}
	}
	ask := func() {
		t.Helper()
		n++
		if code, body := w.send("a", map[string]any{"to": []string{"b"}, "subject": "q", "text": "please answer", "reply_required": true, "idempotency_key": fmt.Sprint("q", n)}); code != 200 {
			t.Fatalf("send: %d %s", code, body)
		}
	}
	for _, ev := range []string{"SessionStart", "UserPromptSubmit"} {
		refused()
		if ctx := hookContext(t, w.hook(ev, "S1", nil), ev); !strings.HasPrefix(ctx, line) {
			t.Fatalf("%s, nothing waits: %q", ev, ctx)
		}
		refused()
		ask()
		if ctx := hookContext(t, w.hook(ev, "S1", nil), ev); !strings.HasPrefix(ctx, msgstore.DeliveryOpening) || !strings.Contains(ctx, "| please answer\n\n"+line) || strings.Contains(ctx, phrase) {
			t.Fatalf("%s, a message waits: %q", ev, ctx)
		}
		if out := w.hook(ev, "S1", nil); out != "" {
			t.Fatalf("%s, said twice: %q", ev, out)
		}
	}
	// The message answered, so that no reminder refuses the stop.
	for _, c := range []string{"local:c1", "local:c2"} {
		if code, data, err := namesSocket("POST", "/v1/messages", map[string]any{"name": "b", "session": "S1", "conversation": c, "reply_to": 1, "subject": "s", "text": "t", "idempotency_key": c}); err != nil || code != 200 {
			t.Fatalf("reply in %s: %d %s %v", c, code, data, err)
		}
	}
	refused()
	if out := w.hook("Stop", "S1", nil); out != "" {
		t.Fatalf("the line refused a stop: %q", out)
	}
	ask()
	var stop struct {
		Decision string `json:"decision"`
		Reason   string `json:"reason"`
	}
	if err := json.Unmarshal([]byte(w.hook("Stop", "S1", nil)), &stop); err != nil || stop.Decision != "block" ||
		!strings.Contains(stop.Reason, "| please answer\n\n"+line) || strings.Contains(stop.Reason, phrase) {
		t.Fatalf("a refused stop: %+v %v", stop, err)
	}
	ask()
	if ctx := hookContext(t, w.hook("UserPromptSubmit", "S1", nil), "UserPromptSubmit"); strings.Contains(ctx, line) || !strings.Contains(ctx, phrase) {
		t.Fatalf("after it was said: %q", ctx)
	}
}
