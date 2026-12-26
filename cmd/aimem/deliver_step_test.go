package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"aimem/internal/adapter"
	"aimem/internal/msgstore"
	"aimem/internal/waitstate"
)

// stepEvents is the event of a step in each client.
var stepEvents = map[string]string{"claude-code": "PostToolBatch", "codex": "PostToolUse"}

// critical sends b a critical message from a.
func (w *namesWorld) critical(text string) {
	w.t.Helper()
	if code, body := w.send("a", map[string]any{"to": []string{"b"}, "subject": "about " + text, "text": text, "critical": true, "reply_required": true, "idempotency_key": text}); code != 200 {
		w.t.Fatalf("send: %d %s", code, body)
	}
}

// stepWorld is a service with a, and b held by session S1 of client.
func stepWorld(t *testing.T, client string) *namesWorld {
	t.Helper()
	w := newNamesWorld(t)
	w.agent("a")
	w.ok("register", "b", "--client", client, "--role", "test b")
	w.env[msgstore.NameEnv] = "b"
	if client == "claude-code" {
		w.env["CLAUDE_PROJECT_DIR"] = w.checkout
	}
	if out := w.hook("SessionStart", "S1", map[string]any{"source": "startup"}); out != "" {
		t.Fatalf("start: %q", out)
	}
	return w
}

// A long turn in each client: nothing at a step, a critical message after
// the next tool call and not again, its header once at the turn's end, and
// nothing more after the answer.
func TestCriticalInALongTurn(t *testing.T) {
	for client, ev := range stepEvents {
		t.Run(client, func(t *testing.T) {
			w := stepWorld(t, client)
			step := func() string { return w.hook(ev, "S1", nil) }
			if out := w.hook("UserPromptSubmit", "S1", nil) + step(); out != "" {
				t.Fatalf("nothing waits: %q", out)
			}
			w.send("a", map[string]any{"to": []string{"b"}, "subject": "later", "text": "an important one", "important": true, "idempotency_key": "i"})
			if out := step(); out != "" {
				t.Fatalf("an important message at a step: %q", out)
			}
			w.critical("stop the migration")
			ctx := wantContext(t, step(), ev)
			if !strings.HasPrefix(ctx, msgstore.DeliveryOpening) || !strings.Contains(ctx, "after a tool call") || !strings.HasSuffix(ctx, "| stop the migration") || strings.Contains(ctx, "important one") {
				t.Fatalf("the step:\n%s", ctx)
			}
			if out := step(); out != "" {
				t.Fatalf("given twice: %q", out)
			}
			reason := wantBlock(t, w.hook("Stop", "S1", nil))
			if !strings.Contains(reason, "subject: about stop the migration\naimem put this critical message in whole earlier, and it has no reply from you yet") || !strings.Contains(reason, "| an important one") || strings.Contains(reason, "| stop the migration") {
				t.Fatalf("the end of the turn:\n%s", reason)
			}
			if code, data, err := namesSocket("POST", "/v1/messages", map[string]any{"name": "b", "session": "S1", "conversation": "local:c2", "reply_to": 1, "subject": "re", "text": "stopped", "idempotency_key": "r"}); err != nil || code != 200 {
				t.Fatalf("the reply: %d %s %v", code, data, err)
			}
			if out := step() + w.hook("Stop", "S1", nil); out != "" {
				t.Fatalf("after the answer: %q", out)
			}
		})
	}
}

// Without the name there is nothing at a step: no line, no claim, and the
// message stays for the session that holds it.
func TestStepHookWithoutTheName(t *testing.T) {
	for client, ev := range stepEvents {
		w := newNamesWorld(t)
		if out := w.hook(ev, "S1", nil); out != "" {
			t.Fatalf("%s, no name configured: %q", client, out)
		}
		w.agent("a")
		w.ok("register", "b", "--client", client, "--role", "test b")
		w.env[msgstore.NameEnv] = "b"
		w.critical("now")
		if out := w.hook(ev, "S1", nil); out != "" {
			t.Fatalf("%s, nobody holds it: %q", client, out)
		}
		if _, err := w.run("status", "b", "--session", "S1"); err == nil || !strings.Contains(err.Error(), "the name b is not claimed") {
			t.Fatalf("%s: a step claimed the name: %v", client, err)
		}
		w.ok("claim", "b", "--session", "S2")
		if out := w.hook(ev, "S1", nil); out != "" {
			t.Fatalf("%s, another session holds it: %q", client, out)
		}
		w.ok("disable", "b")
		if out := w.hook(ev, "S2", nil); out != "" {
			t.Fatalf("%s, disabled: %q", client, out)
		}
		w.ok("enable", "b")
		w.ok("claim", "b", "--session", "S2")
		w.env[msgstore.NameEnv] = "Not A Name"
		if out := w.hook(ev, "S2", nil); out != "" {
			t.Fatalf("%s, a name that cannot be read: %q", client, out)
		}
		w.env[msgstore.NameEnv] = "b"
		if ctx := hookContext(t, w.hook(ev, "S2", nil), ev); !strings.HasSuffix(ctx, "| now") {
			t.Fatalf("%s, the holder: %q", client, ctx)
		}
	}
}

// A subagent's call carries its parent's session id: it gets nothing and
// takes nothing from the parent.
func TestStepHookOfASubagent(t *testing.T) {
	for client, ev := range stepEvents {
		w := stepWorld(t, client)
		w.critical("now")
		for _, id := range []any{"agent-1", 7, map[string]any{}, false} {
			if out := w.hook(ev, "S1", map[string]any{"agent_id": id}); out != "" {
				t.Fatalf("%s, agent %v: %q", client, id, out)
			}
		}
		if ctx := hookContext(t, w.hook(ev, "S1", map[string]any{"agent_id": nil}), ev); !strings.HasSuffix(ctx, "| now") {
			t.Fatalf("%s, null: %q", client, ctx)
		}
		w.critical("again")
		if ctx := hookContext(t, w.hook(ev, "S1", map[string]any{"agent_id": ""}), ev); !strings.HasSuffix(ctx, "| again") {
			t.Fatalf("%s, empty: %q", client, ctx)
		}
	}
}

// stepEnv is a step of session S under the name b, answered by call.
func stepEnv(t *testing.T, call operatorCall, event string, out *bytes.Buffer) deliverEnv {
	t.Helper()
	root := t.TempDir()
	writeKey(t, msgstore.DefaultKeyFile(root, "b"), "k")
	return deliverEnv{call: call, root: root, dir: t.TempDir(), out: out, in: strings.NewReader(`{"hook_event_name":"` + event + `","session_id":"S"}`),
		getenv: func(k string) string {
			if k == msgstore.NameEnv {
				return "b"
			}
			return ""
		}, deadline: time.Now().Add(time.Minute)}
}

// Whatever the service answers but a delivery is silence.
func TestStepHookFailsOpen(t *testing.T) {
	for _, ev := range stepEvents {
		for label, a := range map[string]struct {
			code int
			body string
			err  error
		}{
			"stopped":               {0, "", fmt.Errorf("%w: dial", errSocketUnreachable)},
			"an older service":      {400, `{"error":"a delivery's point is start, prompt or stop","code":"invalid"}`, nil},
			"without delivery":      {404, "404 page not found\n", nil},
			"another holder":        {403, `{"error":"x","code":"not_holder"}`, nil},
			"an error":              {500, `{"error":"x"}`, nil},
			"not JSON":              {200, `x`, nil},
			"nothing waits":         {200, `{"text":""}`, nil},
			"a refusal at the stop": {409, `{"error":"x","code":"disabled"}`, nil},
		} {
			var out bytes.Buffer
			var paths []string
			call := func(_, path string, _ any) (int, []byte, error) {
				paths = append(paths, path)
				return a.code, []byte(a.body), a.err
			}
			if err := hookWithin(t, stepEnv(t, call, ev, &out)); err != nil || out.Len() != 0 {
				t.Fatalf("%s, %s: %v %q", ev, label, err, out.String())
			}
			// One request, whatever the answer: a step runs after every
			// tool call and looks no further for a reason.
			if len(paths) != 1 || paths[0] != "/v1/messages/deliver" {
				t.Fatalf("%s, %s: asked %v", ev, label, paths)
			}
		}
	}
}

// A step has a second from the hook's start and gives the service the first
// half of it; past that it prints nothing.
func TestStepHookSlowService(t *testing.T) {
	if stepBudget != time.Second || deliverMargin != 500*time.Millisecond {
		t.Fatalf("the budget %s, the margin %s", stepBudget, deliverMargin)
	}
	ended := make(chan struct{})
	t.Cleanup(func() { close(ended) })
	var asked atomic.Value
	slow := func(_, _ string, body any) (int, []byte, error) {
		raw, _ := json.Marshal(body)
		var got map[string]any
		json.Unmarshal(raw, &got)
		asked.Store(got["deadline"])
		<-ended
		return 200, []byte(`{"text":"late"}`), nil
	}
	var out bytes.Buffer
	env := stepEnv(t, slow, "PostToolBatch", &out)
	started := time.Now()
	env.deadline = started.Add(adapter.HookBudget)
	if err := hookWithin(t, env); err != nil || out.Len() != 0 {
		t.Fatalf("%v %q", err, out.String())
	}
	if want := started.Add(stepBudget - deliverMargin).UTC().Format(time.RFC3339Nano); asked.Load() != want {
		t.Fatalf("the service's deadline %v, want %s", asked.Load(), want)
	}
}

// A team conversation has no local names, and the hub takes no critical
// message: neither is asked at a step.
func TestStepHookInATeam(t *testing.T) {
	for _, ev := range stepEvents {
		var out bytes.Buffer
		env := stepEnv(t, func(_, path string, _ any) (int, []byte, error) {
			t.Fatalf("asked %s", path)
			return 0, nil, nil
		}, ev, &out)
		env.team = true
		if err := runDeliver(env); err != nil || out.Len() != 0 {
			t.Fatalf("%v %q", err, out.String())
		}
	}
}

func TestStepHookAsksNoHub(t *testing.T) {
	for _, ev := range stepEvents {
		var out bytes.Buffer
		var paths []string
		env := stepEnv(t, func(_, path string, _ any) (int, []byte, error) {
			paths = append(paths, path)
			return 200, []byte(`{"text":"LOCAL"}`), nil
		}, ev, &out)
		if _, _, err := msgstore.SaveHubBinding(env.root, env.dir, msgstore.HubBinding{Hub: "h", Base: "https://hub.test", Name: "w1", KeyFile: "/k", Client: "claude-code"}); err != nil {
			t.Fatal(err)
		}
		if err := runDeliver(env); err != nil || hookContext(t, out.String(), ev) != "LOCAL" {
			t.Fatalf("%v %q", err, out.String())
		}
		if len(paths) != 1 || paths[0] != "/v1/messages/deliver" {
			t.Fatalf("asked %v", paths)
		}
	}
}

// A step leaves the waiter's record of the turn as it is: it neither sets
// the mark a prompt sets nor asks for one.
func TestStepHookChangesNoMark(t *testing.T) {
	w := stepWorld(t, "claude-code")
	w.hook("UserPromptSubmit", "S1", nil)
	before, ok, err := waitstate.Read(w.root, "S1")
	if err != nil || !ok || before.Turn != msgstore.MarkRunning {
		t.Fatalf("after the prompt: %+v %v %v", before, ok, err)
	}
	w.critical("now")
	var bodies []string
	w.hookCall(func(method, path string, body any) (int, []byte, error) {
		raw, _ := json.Marshal(body)
		bodies = append(bodies, path+" "+string(raw))
		return namesSocket(method, path, body)
	}, "PostToolBatch", "S1", nil)
	if after, ok, err := waitstate.Read(w.root, "S1"); err != nil || !ok || after != before {
		t.Fatalf("a step changed the turn's record: %+v, was %+v (%v %v)", after, before, ok, err)
	}
	if len(bodies) != 1 || !strings.Contains(bodies[0], `"point":"step"`) || strings.Contains(bodies[0], `"turn"`) || strings.Contains(bodies[0], `"mark"`) {
		t.Fatalf("asked %q", bodies)
	}
	// Nor does it make a record where the session has none.
	os.RemoveAll(w.root + "/names/waiters")
	w.hook("PostToolBatch", "S9", nil)
	if _, ok, _ := waitstate.Read(w.root, "S9"); ok {
		t.Fatal("a step made a record")
	}
}

// The line about a refused send waits for a critical message at a step, as
// it waits for a message at the end of a turn.
func TestStepAfterARefusedSend(t *testing.T) {
	const line = "aimem: a call of `send` as local:b was refused at "
	w := stepWorld(t, "claude-code")
	if code, body := w.send("b", map[string]any{"to": []string{"a"}, "subject": "s", "text": "t", "idempotency_key": "r"}); code != 403 {
		t.Fatalf("%d %s", code, body)
	}
	if out := w.hook("PostToolBatch", "S1", nil); out != "" {
		t.Fatalf("the line alone: %q", out)
	}
	w.critical("now")
	if ctx := hookContext(t, w.hook("PostToolBatch", "S1", nil), "PostToolBatch"); !strings.Contains(ctx, "| now\n\n"+line) {
		t.Fatalf("beside a critical message: %q", ctx)
	}
	if ctx := hookContext(t, w.hook("UserPromptSubmit", "S1", nil), "UserPromptSubmit"); strings.Contains(ctx, line) {
		t.Fatalf("said twice: %q", ctx)
	}
}

// The record of a refusal at 0 names no time, and the setting says what 0
// does.
func TestRecordOfARefusalAtZero(t *testing.T) {
	entry, _ := json.Marshal(map[string]any{"entries": []msgstore.BoundEntry{{ID: 3, Kind: "refused", Bound: "critical pair per hour", By: "local:a", Conversation: "local:c1", To: []string{"local:b"}, Count: 2}}})
	var out bytes.Buffer
	if err := runConversations([]string{"refused"}, namesEnv{out: &out, call: func(string, string, any) (int, []byte, error) { return 200, entry, nil }}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "refused 2 at the limit 0, in local:c1 to local:b\n") || strings.Contains(out.String(), "free at") {
		t.Fatalf("%s", out.String())
	}
	out.Reset()
	err := runConversations([]string{"bound", "critical", "hour", "0"}, namesEnv{out: &out, call: func(method, path string, body any) (int, []byte, error) {
		if raw, _ := json.Marshal(body); method != "PUT" || path != "/v1/bounds/critical/hour" || string(raw) != `{"limit":0}` {
			t.Fatalf("%s %s %s", method, path, raw)
		}
		return 200, []byte(`{"name":"critical pair per hour","kind":"critical","limit":0,"per":"hour","start":3,"set_at":"t","set_by":"op","was":3}`), nil
	}})
	if err != nil || out.String() != "critical pair per hour: 0 messages per hour (the start value is 3), was 3. In force from the next send.\nEvery message marked critical is refused; any other is sent as before.\n" {
		t.Fatalf("%v %q", err, out.String())
	}
}

// The debt of a critical message through the hook (rows D3 to D6, D15, D18):
// a step put it in, the client dropped that output, and another event comes
// before the turn's end. The next point that asks names it once; nothing
// puts its text in again.
func TestCriticalDebtThroughTheHook(t *testing.T) {
	const sentence = "aimem put this critical message in whole earlier, and it has no reply from you yet"
	for client, ev := range stepEvents {
		// once checks the outputs from the event on: the header in the one
		// numbered give, and nothing in the others.
		once := func(t *testing.T, outs []string, give int) {
			t.Helper()
			for i, o := range outs {
				if strings.Contains(o, "| the text") || strings.Contains(o, sentence) != (i == give) || i != give && o != "" {
					t.Fatalf("output %d of %q", i, outs)
				}
			}
		}
		put := func(t *testing.T) *namesWorld {
			t.Helper()
			w := stepWorld(t, client)
			w.hook("UserPromptSubmit", "S1", nil)
			w.critical("the text")
			if out := w.hook(ev, "S1", nil); !strings.Contains(out, "| the text") {
				t.Fatalf("the step: %q", out)
			}
			return w
		}
		for _, source := range []string{"compact", "resume", "clear", "startup"} {
			t.Run(client+" a start by "+source, func(t *testing.T) {
				w := put(t)
				once(t, []string{w.hook("SessionStart", "S1", map[string]any{"source": source}), w.hook(ev, "S1", nil), w.hook("Stop", "S1", nil), w.hook("UserPromptSubmit", "S1", nil)}, 0)
			})
		}
		t.Run(client+" two compactions", func(t *testing.T) {
			w := put(t)
			c := map[string]any{"source": "compact"}
			once(t, []string{w.hook("SessionStart", "S1", c), w.hook("SessionStart", "S1", c), w.hook("Stop", "S1", nil)}, 0)
		})
		t.Run(client+" a prompt", func(t *testing.T) {
			w := put(t)
			once(t, []string{w.hook("UserPromptSubmit", "S1", nil), w.hook("Stop", "S1", nil), w.hook("SessionStart", "S1", map[string]any{"source": "compact"})}, 0)
		})
		t.Run(client+" a second end", func(t *testing.T) {
			w := put(t)
			w.hook("Stop", "S1", nil)
			w.critical("the text of the second")
			if out := w.hook(ev, "S1", nil); !strings.Contains(out, "| the text of the second") {
				t.Fatalf("the step: %q", out)
			}
			once(t, []string{w.hook("Stop", "S1", map[string]any{"stop_hook_active": true}), w.hook("UserPromptSubmit", "S1", nil), w.hook("Stop", "S1", nil)}, 1)
		})
		t.Run(client+" a cleared session", func(t *testing.T) {
			w := put(t)
			w.hook("SessionEnd", "S1", map[string]any{"reason": "clear"})
			once(t, []string{w.hook("SessionStart", "S2", map[string]any{"source": "clear"}), w.hook("Stop", "S2", nil), w.hook("UserPromptSubmit", "S2", nil)}, 0)
		})
		t.Run(client+" put in at the end", func(t *testing.T) {
			w := stepWorld(t, client)
			w.critical("the text")
			if out := w.hook("Stop", "S1", nil); !strings.Contains(out, "| the text") {
				t.Fatalf("the end: %q", out)
			}
			once(t, []string{w.hook(ev, "S1", nil), w.hook("Stop", "S1", map[string]any{"stop_hook_active": true}), w.hook("UserPromptSubmit", "S1", nil), w.hook("Stop", "S1", nil)}, 2)
		})
	}
}

// Row D15: a start that leaves the messages to its waiter does not ask, so
// the header comes with the next prompt.
func TestCriticalDebtAtAStartThatLeaves(t *testing.T) {
	w := startWorld(t)
	_, ch := w.begin("S1", "startup")
	w.prompt("S1")
	w.critical("the text")
	if out := w.hook("PostToolBatch", "S1", nil); !strings.Contains(out, "| the text") {
		t.Fatalf("the step: %q", out)
	}
	w.ends("S1", ch)
	text, ch := w.begin("S1", "resume")
	if text != "" {
		t.Fatalf("the start gave %q", text)
	}
	if got := w.prompt("S1"); strings.Contains(got, "| the text") || strings.Count(got, "aimem put this critical message in whole earlier") != 1 {
		t.Fatalf("the prompt: %q", got)
	}
	if out := w.hook("Stop", "S1", nil); out != "" {
		t.Fatalf("the end: %q", out)
	}
	w.ends("S1", ch)
}
