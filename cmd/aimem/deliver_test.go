package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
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
	if !strings.Contains(ctx, "held by another session") || !strings.Contains(ctx, "aimem names claim b --session S2 --key-file ") || !strings.Contains(ctx, " --take-over`") || strings.Contains(ctx, "third message") {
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

// Every line the hook prints that names a command, in the state that
// prints it: the command is taken from the line, parsed by the rules the
// line was quoted for (and by a real POSIX shell where one is present),
// run, and the next start or prompt shows the result.

// commandIn is the aimem command a printed line names, between the
// backquotes that open with "`aimem ".
func commandIn(t *testing.T, ctx string) string {
	t.Helper()
	i := strings.Index(ctx, "`aimem ")
	if i < 0 {
		t.Fatalf("no command in:\n%s", ctx)
	}
	j := strings.Index(ctx[i+1:], "`")
	if j < 0 || strings.Count(ctx, "`aimem ") != 1 {
		t.Fatalf("not one command in:\n%s", ctx)
	}
	return ctx[i+1 : i+1+j]
}

// splitCommand undoes shellArg: bare words, and single-quoted words with
// POSIX's '\” or PowerShell's ” for an embedded quote.
func splitCommand(t *testing.T, line string, powershell bool) []string {
	t.Helper()
	var out []string
	for line = strings.TrimLeft(line, " "); line != ""; line = strings.TrimLeft(line, " ") {
		if line[0] != '\'' {
			k := strings.IndexByte(line, ' ')
			if k < 0 {
				k = len(line)
			}
			out, line = append(out, line[:k]), line[k:]
			continue
		}
		var b strings.Builder
		line = line[1:]
		for {
			k := strings.IndexByte(line, '\'')
			if k < 0 {
				t.Fatalf("unclosed quote in %q", line)
			}
			b.WriteString(line[:k])
			line = line[k+1:]
			switch {
			case powershell && strings.HasPrefix(line, "'"):
				b.WriteByte('\'')
				line = line[1:]
				continue
			case !powershell && strings.HasPrefix(line, `\''`):
				b.WriteByte('\'')
				line = line[3:]
				continue
			}
			break
		}
		out = append(out, b.String())
	}
	return out
}

// follow runs the command a line names, as the operator would, and gives
// its arguments. With a POSIX shell present, the shell's own parse of the
// line must give the same arguments.
func (w *namesWorld) follow(ctx string) []string {
	t := w.t
	t.Helper()
	line := commandIn(t, ctx)
	args := splitCommand(t, line, false)
	if sh, err := exec.LookPath("sh"); err == nil {
		out, err := exec.Command(sh, "-c", `printf '%s\n'`+strings.TrimPrefix(line, "aimem")).Output()
		if err != nil {
			t.Fatalf("sh: %v", err)
		}
		if got := strings.Split(strings.TrimSuffix(strings.ReplaceAll(string(out), "\r\n", "\n"), "\n"), "\n"); fmt.Sprint(got) != fmt.Sprint(args[1:]) {
			t.Fatalf("sh parsed %q, the formatter's rules %q", got, args[1:])
		}
	}
	if args[0] != "aimem" || args[1] != "names" {
		t.Fatalf("not a names command: %q", args)
	}
	w.ok(args[2:]...)
	return args
}

func (w *namesWorld) start(session string) string {
	w.t.Helper()
	return hookContext(w.t, w.hook("SessionStart", session, map[string]any{"source": "startup"}), "SessionStart")
}

func (w *namesWorld) prompt(session string) string {
	w.t.Helper()
	return hookContext(w.t, w.hook("UserPromptSubmit", session, nil), "UserPromptSubmit")
}

// delivers checks that a message sent now reaches the session at a prompt.
func (w *namesWorld) delivers(session, key string) {
	w.t.Helper()
	w.send("a", map[string]any{"to": []string{"b"}, "subject": "hi", "text": "reached " + key, "idempotency_key": key})
	if ctx := w.prompt(session); !strings.Contains(ctx, "| reached "+key) {
		w.t.Fatalf("not delivered after the fix:\n%s", ctx)
	}
}

// keyWorld registers a and b, with b's key in its default file or in its
// own file (a name with a literal $ in it), and binds the checkout to b.
func keyWorld(t *testing.T, own bool) (*namesWorld, string) {
	w := newNamesWorld(t)
	w.agent("a")
	keyFile := msgstore.DefaultKeyFile(w.root, "b")
	if own {
		keyFile = filepath.Join(w.checkout, "b-$HOME_X.key")
		w.ok("register", "b", "--client", "claude-code", "--role", "test b", "--key-file", keyFile)
		w.ok("bind", "b", "--key-file", keyFile)
	} else {
		w.ok("register", "b", "--client", "claude-code", "--role", "test b")
		w.ok("bind", "b")
	}
	return w, keyFile
}

func TestDeliverHookKeyLines(t *testing.T) {
	for _, own := range []bool{false, true} {
		for _, state := range []string{"missing", "wrong", "revoked", "unusable"} {
			t.Run(fmt.Sprintf("own key file %v, %s", own, state), func(t *testing.T) {
				w, keyFile := keyWorld(t, own)
				switch state {
				case "missing":
					os.Remove(keyFile)
				case "wrong":
					writeKey(t, keyFile, w.key("a"))
				case "revoked":
					w.ok("revoke-key", "b")
				case "unusable":
					writeKey(t, keyFile, "two words")
				}
				ctx := w.start("S1")
				args := w.follow(ctx)
				switch {
				case !own:
					if fmt.Sprint(args) != fmt.Sprint([]string{"aimem", "names", "reissue-key", "b"}) {
						t.Fatalf("default file: %q", args)
					}
				case state == "missing":
					if fmt.Sprint(args) != fmt.Sprint([]string{"aimem", "names", "reissue-key", "b", "--key-file", keyFile}) {
						t.Fatalf("own missing file: %q", args)
					}
				default:
					// an existing own file is never written: the checkout is
					// bound to the default file, and the next start says what
					// that file needs
					if fmt.Sprint(args) != fmt.Sprint([]string{"aimem", "names", "bind", "b", "--dir", w.checkout}) {
						t.Fatalf("own existing file: %q", args)
					}
					ctx = w.start("S1")
					if args := w.follow(ctx); fmt.Sprint(args) != fmt.Sprint([]string{"aimem", "names", "reissue-key", "b"}) {
						t.Fatalf("after the bind: %q\n%s", args, ctx)
					}
				}
				if out := w.start("S1"); out != "" {
					t.Fatalf("start after the fix: %q", out)
				}
				w.delivers("S1", "k1")
			})
		}
	}
}

// The review's case: b's checkout bound by mistake to a's working key file.
// Following the lines gives b a claim and leaves a's key as it was.
func TestDeliverHookBindingToAnotherNamesKeyFile(t *testing.T) {
	w := newNamesWorld(t)
	w.agent("a")
	w.ok("register", "b", "--client", "claude-code", "--role", "test b")
	aKey := w.key("a")
	w.ok("bind", "b", "--key-file", msgstore.DefaultKeyFile(w.root, "a"))
	for range 3 {
		ctx := w.start("S1")
		if ctx == "" {
			break
		}
		w.follow(ctx)
	}
	if out := w.start("S1"); out != "" {
		t.Fatalf("b still cannot claim: %q", out)
	}
	if w.key("a") != aKey {
		t.Fatal("a's key file was written")
	}
	// the claim checks the key before the holder, so this proves a's key works
	w.ok("claim", "a", "--session", "s-a")
	w.delivers("S1", "k1")
}

// The other lines that name a command: take-over, disabled, not claimed,
// not registered and an unreadable binding.
func TestDeliverHookOtherCommandLines(t *testing.T) {
	t.Run("held by another session", func(t *testing.T) {
		w, _ := keyWorld(t, true)
		if out := w.start("S1"); out != "" {
			t.Fatalf("first start: %q", out)
		}
		args := w.follow(w.start("S2"))
		if args[3] != "b" || args[len(args)-1] != "--take-over" {
			t.Fatalf("take-over: %q", args)
		}
		if out := w.start("S2"); out != "" {
			t.Fatalf("start after the take-over: %q", out)
		}
		w.delivers("S2", "k1")
		if ctx := w.prompt("S1"); !strings.Contains(ctx, "held by another session") || strings.Contains(ctx, "`") {
			t.Fatalf("the old holder:\n%s", ctx)
		}
	})
	t.Run("disabled", func(t *testing.T) {
		w, _ := keyWorld(t, false)
		w.ok("disable", "b")
		if args := w.follow(w.start("S1")); fmt.Sprint(args) != fmt.Sprint([]string{"aimem", "names", "enable", "b"}) {
			t.Fatalf("disabled: %q", args)
		}
		if out := w.start("S1"); out != "" {
			t.Fatalf("start after enable: %q", out)
		}
		w.delivers("S1", "k1")
	})
	t.Run("disabled at a prompt", func(t *testing.T) {
		w, _ := keyWorld(t, false)
		w.start("S1")
		w.ok("disable", "b")
		w.follow(w.prompt("S1"))
		if out := w.start("S1"); out != "" {
			t.Fatalf("start after enable: %q", out)
		}
		w.delivers("S1", "k1")
	})
	t.Run("revoked at a prompt", func(t *testing.T) {
		w, _ := keyWorld(t, false)
		w.start("S1")
		w.ok("revoke-key", "b")
		if args := w.follow(w.prompt("S1")); args[2] != "reissue-key" {
			t.Fatalf("revoked at a prompt: %q", args)
		}
		if out := w.start("S1"); out != "" {
			t.Fatalf("start after reissue: %q", out)
		}
		w.delivers("S1", "k1")
	})
	t.Run("not claimed at a prompt", func(t *testing.T) {
		// the service did not answer at the start, so nothing claimed
		w, keyFile := keyWorld(t, true)
		args := w.follow(w.prompt("S1"))
		if fmt.Sprint(args) != fmt.Sprint([]string{"aimem", "names", "claim", "b", "--session", "S1", "--key-file", keyFile}) {
			t.Fatalf("not claimed: %q", args)
		}
		w.delivers("S1", "k1")
	})
	t.Run("not registered", func(t *testing.T) {
		w := newNamesWorld(t)
		w.agent("a")
		w.env[msgstore.NameEnv] = "ghost"
		for _, ctx := range []string{w.start("S1"), w.prompt("S1")} {
			if !strings.Contains(ctx, "no name local:ghost is registered") {
				t.Fatalf("not registered:\n%s", ctx)
			}
			if args := w.follow(ctx); fmt.Sprint(args) != fmt.Sprint([]string{"aimem", "names", "help"}) {
				t.Fatalf("not registered: %q", args)
			}
		}
		if out := w.hook("Stop", "S1", nil); out != "" {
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
		ctx := w.start("S1")
		if strings.Contains(ctx, w.checkout) || strings.Contains(ctx, c) {
			t.Fatalf("a path in the line:\n%s", ctx)
		}
		if args := w.follow(ctx); fmt.Sprint(args) != fmt.Sprint([]string{"aimem", "names", "help"}) {
			t.Fatalf("unreadable binding: %q", args)
		}
	})
}

// The PowerShell form of a command parses to the same arguments.
func TestDeliverCommandQuoting(t *testing.T) {
	path := `C:\Users\o'neil\$HOME_X dir\b.key`
	for _, ps := range []bool{false, true} {
		line := deliverEnv{powershell: ps}.command("names", "reissue-key", "b", "--key-file", path)
		if got := splitCommand(t, line, ps); fmt.Sprint(got) != fmt.Sprint([]string{"aimem", "names", "reissue-key", "b", "--key-file", path}) {
			t.Fatalf("powershell %v: %s -> %q", ps, line, got)
		}
	}
}
