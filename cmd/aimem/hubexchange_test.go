package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"aimem/internal/msgstore"
	"aimem/internal/procid"
	"aimem/internal/server"
	"aimem/internal/store"
)

// handlerCall reaches a service's socket routes in process, so two
// services of two state roots run in one test.
func handlerCall(h http.Handler) operatorCall {
	return func(method, path string, body any) (int, []byte, error) {
		var rd *bytes.Reader
		if body != nil {
			raw, _ := json.Marshal(body)
			rd = bytes.NewReader(raw)
		} else {
			rd = bytes.NewReader(nil)
		}
		req := httptest.NewRequest(method, path, rd)
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		return w.Code, w.Body.Bytes(), nil
	}
}

// machine is one state root with its own local service and hub channel,
// and a checkout bound to a hub name.
type machine struct {
	w    *namesWorld
	call operatorCall
	log  *syncBuffer
}

func newMachine(t *testing.T, g *hubNamesRig, name string, codex bool) *machine {
	t.Helper()
	reg, err := store.NewRegistry(g.root)
	if err != nil {
		t.Fatal(err)
	}
	logBuf := &syncBuffer{}
	log := slog.New(slog.NewJSONHandler(logBuf, &slog.HandlerOptions{Level: slog.LevelDebug}))
	srv := server.New(reg, log).WithHubChannel(newTestHubChannel(g.root, log))
	t.Cleanup(func() { srv.Close(); reg.Close() })
	m := &machine{call: handlerCall(srv.LocalHandler()), log: logBuf}
	m.w = &namesWorld{t: t, root: g.root, checkout: t.TempDir(), env: map[string]string{}, log: logBuf, srv: srv,
		client: func() (procid.Process, bool) {
			p, st := procid.Lookup(int64(os.Getpid()))
			return p, st == procid.Alive
		}}
	if codex {
		m.w.host = func() string { return "codex" }
	} else {
		m.w.env["CLAUDE_PROJECT_DIR"] = m.w.checkout
	}
	g.ownerOK(t, "key", name)
	var out bytes.Buffer
	if err := runNames([]string{"bind", "hub:" + name}, namesEnv{call: m.call, root: g.root, dir: m.w.checkout, getenv: func(string) string { return "" }, out: &out}); err != nil {
		t.Fatalf("bind %s: %v %s", name, err, out.String())
	}
	return m
}

// hook runs the delivery hook in the client's own form.
func (m *machine) hook(event, session string, extra map[string]any) string {
	m.w.t.Helper()
	in := map[string]any{"cwd": m.w.checkout}
	if m.w.host != nil && event != "SessionStart" && event != "SessionEnd" {
		in["turn_id"] = "turn-1"
	}
	for k, v := range extra {
		in[k] = v
	}
	return m.w.hookCall(m.call, event, session, in)
}

func (m *machine) send(t *testing.T, session string, body map[string]any) msgstore.Message {
	t.Helper()
	body["checkout"], body["session"] = m.w.checkout, session
	code, data, _ := m.call(http.MethodPost, "/v1/hub-channel/messages", body)
	var msg msgstore.Message
	if code != 200 || json.Unmarshal(data, &msg) != nil {
		t.Fatalf("send: %d %s", code, data)
	}
	return msg
}

// TestHubChannelExchange (criterion 6): on one hub and two separate state
// roots, a Claude Code session asks a question through the hub, a Codex
// session gets it at the end of its turn and answers, and the answer comes
// to the first session with its next prompt. No call asks for mail: each
// message arrives at a delivery point. No output and no service log
// carries the token, a key or a handle, or the prefix of any.
func TestHubChannelExchange(t *testing.T) {
	g := newHubNamesRig(t, nil)
	g.adminOK(t, "register", "w1", "--owner", "Alice", "--client", "claude-code", "--role", "a worker")
	g.adminOK(t, "register", "w2", "--owner", "Alice", "--client", "codex", "--role", "a reviewer")
	o := g.otherRoot(t)
	a := newMachine(t, g, "w1", false)
	b := newMachine(t, o, "w2", true)
	var outputs []string
	hook := func(m *machine, event, session string, extra map[string]any) string {
		out := m.hook(event, session, extra)
		outputs = append(outputs, out)
		return out
	}

	if out := hook(a, "SessionStart", "s-claude", map[string]any{"source": "startup"}); out != "" {
		t.Fatalf("the first start printed %q", out)
	}
	if out := hook(b, "SessionStart", "s-codex", map[string]any{"source": "startup"}); out != "" {
		t.Fatalf("the second start printed %q", out)
	}
	q := a.send(t, "s-claude", map[string]any{"to": []string{"hub:w2"}, "subject": "a question", "text": "Which port does the hub listen on?",
		"reply_required": true, "idempotency_key": "q1"})

	// The Codex session gets it at the end of its turn, which it refuses.
	out := hook(b, "Stop", "s-codex", map[string]any{"stop_hook_active": false, "last_assistant_message": "done"})
	var stop struct {
		Decision string `json:"decision"`
		Reason   string `json:"reason"`
	}
	if json.Unmarshal([]byte(out), &stop) != nil || stop.Decision != "block" ||
		!strings.HasPrefix(stop.Reason, msgstore.HubDeliveryOpening+"\n") || !strings.Contains(stop.Reason, "| Which port does the hub listen on?") {
		t.Fatalf("the question at the Codex session's stop: %s", out)
	}
	// The refused stop goes on once: nothing is asked again.
	if out := hook(b, "Stop", "s-codex", map[string]any{"stop_hook_active": true}); out != "" {
		t.Fatalf("a refused stop again printed %q", out)
	}
	b.send(t, "s-codex", map[string]any{"conversation": strings.Split(q.Address, "#")[0], "reply_to": q.Seq, "subject": "the port", "text": "It listens on 8443.", "idempotency_key": "r1"})

	// The Claude Code session gets the answer with its next prompt.
	out = hook(a, "UserPromptSubmit", "s-claude", map[string]any{"prompt": "go on"})
	ctx := hookContext(t, out, "UserPromptSubmit")
	if !strings.HasPrefix(ctx, msgstore.HubDeliveryOpening+"\n") || !strings.Contains(ctx, "| It listens on 8443.") {
		t.Fatalf("the answer at the next prompt: %q", ctx)
	}
	// Each message came once: the next points have nothing.
	if out := hook(a, "UserPromptSubmit", "s-claude", map[string]any{"prompt": "and?"}); out != "" {
		t.Fatalf("a second prompt printed %q", out)
	}
	if out := hook(b, "UserPromptSubmit", "s-codex", map[string]any{"prompt": "next"}); out != "" {
		t.Fatalf("the Codex session's next prompt printed %q", out)
	}

	// Claude Code's end releases; Codex runs no hook at a session's end.
	hook(a, "SessionEnd", "s-claude", nil)
	if out := g.ownerOK(t, "show", "w1"); !strings.Contains(out, "released") {
		t.Fatalf("w1 was not released: %s", out)
	}
	scan := append(outputs, a.log.String(), b.log.String())
	for _, text := range scan {
		for _, s := range []string{g.alice, msgstore.KeyPrefix, msgstore.HandlePrefix, "aimem_user_"} {
			if strings.Contains(strings.ToLower(text), strings.ToLower(s)) {
				t.Fatalf("an output or a service log carries a secret or its prefix %q:\n%s", s, text)
			}
		}
	}
}

// TestHubSettledFetchNamesFind is case 2 of the architect's F1 on H3b: a
// prompt's fetch whose answer was lost after the hub's commit is repeated
// at the next prompt, where the local text leaves no room for it, so it is
// settled with the line, and a new fetch follows. The new fetch begins a
// turn at the hub, which ends the reminder of the messages behind the
// line: the end of that turn brings back only the new fetch's message. The
// line therefore promises no reminder; it names find, whose status
// unanswered lists all of them.
func TestHubSettledFetchNamesFind(t *testing.T) {
	var drop atomic.Bool
	g := newHubNamesRig(t, func(h http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == fetchPathForTest && drop.CompareAndSwap(true, false) {
				h.ServeHTTP(httptest.NewRecorder(), r) // committed at the hub, the answer lost
				http.Error(w, "lost", http.StatusBadGateway)
				return
			}
			h.ServeHTTP(w, r)
		})
	})
	g.adminOK(t, "register", "w1", "--owner", "Alice", "--client", "claude-code", "--role", "a worker")
	g.adminOK(t, "register", "w2", "--owner", "Alice", "--client", "codex", "--role", "a reviewer")
	o := g.otherRoot(t)
	a := newMachine(t, g, "w1", false)
	b := newMachine(t, o, "w2", true)
	a.hook("SessionStart", "s-a", map[string]any{"source": "startup"})
	b.hook("SessionStart", "s-b", map[string]any{"source": "startup"})
	for i := range 3 {
		b.send(t, "s-b", map[string]any{"to": []string{"hub:w1"}, "subject": fmt.Sprintf("question %d", i+1),
			"text": fmt.Sprintf("Q%d %s", i+1, strings.Repeat("words ", 300)), "reply_required": true, "idempotency_key": fmt.Sprintf("q%d", i+1)})
	}

	// The first prompt's fetch: committed at the hub, its answer lost.
	drop.Store(true)
	if out := a.hook("UserPromptSubmit", "s-a", map[string]any{"prompt": "one"}); out != "" {
		t.Fatalf("a lost answer printed %q", out)
	}
	b.send(t, "s-b", map[string]any{"to": []string{"hub:w1"}, "subject": "question 4", "text": "Q4 short", "reply_required": true, "idempotency_key": "q4"})

	// The next prompt, with 4000 characters of local text before the hub's.
	local := "aimem: messages from other agents on this machine.\n" + strings.Repeat("l", 4000)
	call := a.call
	withLocal := func(method, path string, body any) (int, []byte, error) {
		if path == "/v1/messages/deliver" {
			out, _ := json.Marshal(map[string]any{"text": local})
			return 200, out, nil
		}
		return call(method, path, body)
	}
	// A local name too, so the hook asks the machine's delivery first.
	writeKey(t, msgstore.DefaultKeyFile(a.w.root, "loc"), "k")
	getenv := func(k string) string {
		if k == msgstore.NameEnv {
			return "loc"
		}
		return a.w.env[k]
	}
	raw, _ := json.Marshal(map[string]any{"hook_event_name": "UserPromptSubmit", "session_id": "s-a", "prompt": "two", "cwd": a.w.checkout})
	var out bytes.Buffer
	if err := runDeliver(deliverEnv{call: withLocal, root: a.w.root, dir: a.w.checkout, getenv: getenv,
		in: bytes.NewReader(raw), out: &out, deadline: time.Now().Add(time.Minute), releaseBy: time.Now().Add(time.Minute)}); err != nil {
		t.Fatal(err)
	}
	ctx := hookContext(t, out.String(), "UserPromptSubmit")
	if !strings.HasPrefix(ctx, local+"\n\n") {
		t.Fatalf("the local text is not first: %.200q", ctx)
	}
	if !strings.Contains(ctx, "were fetched and are not shown here; read them with `find`, whose status `unanswered` lists those that ask for a reply.") ||
		strings.Contains(ctx, "comes back") || strings.Contains(ctx, "Q1 ") || !strings.Contains(ctx, "Q4 short") {
		t.Fatalf("the second prompt: %q", ctx)
	}

	// The end of that turn brings back only the new fetch's message.
	stop := a.hook("Stop", "s-a", map[string]any{"stop_hook_active": false})
	for i := 1; i <= 3; i++ {
		if strings.Contains(stop, fmt.Sprintf("question %d", i)) {
			t.Fatalf("question %d came back at the stop, as the old line promised; the hub's rule changed: %s", i, stop)
		}
	}
	if !strings.Contains(stop, "question 4") {
		t.Fatalf("the new fetch's message did not come back: %s", stop)
	}

	// find's status unanswered lists every one behind the line.
	code, data, _ := a.call(http.MethodPost, "/v1/hub-channel/messages/find", map[string]any{"checkout": a.w.checkout, "session": "s-a", "status": "unanswered"})
	for i := 1; i <= 3; i++ {
		if code != 200 || !strings.Contains(string(data), fmt.Sprintf("question %d", i)) {
			t.Fatalf("find unanswered: %d %s", code, data)
		}
	}
}

// fetchPathForTest is the hub's fetch route.
const fetchPathForTest = "/v1/hub/messages/deliver"

// TestHubStartThatNeverArrived (return 3 of #504): a session's start whose
// hub ask never reaches the service is completed by its next prompt, which
// claims the name and brings its message. Once with a local delivery that
// takes the hook's whole time, so the hub ask is sent after the hook
// stopped waiting and is lost with the hook's process, and once with a
// local service that answers nothing at the start.
func TestHubStartThatNeverArrived(t *testing.T) {
	for _, c := range []string{"slow local delivery", "no local service"} {
		t.Run(c, func(t *testing.T) {
			g := newHubNamesRig(t, nil)
			g.adminOK(t, "register", "w1", "--owner", "Alice", "--client", "claude-code", "--role", "a worker")
			g.adminOK(t, "register", "w2", "--owner", "Alice", "--client", "codex", "--role", "a reviewer")
			o := g.otherRoot(t)
			a := newMachine(t, g, "w1", false)
			b := newMachine(t, o, "w2", true)
			b.hook("SessionStart", "s-b", map[string]any{"source": "startup"})

			// The hook's time has already passed when it runs, so the outcome
			// does not depend on how fast the run gets here.
			deadline := time.Now().Add(-time.Second)
			ended := make(chan struct{})
			t.Cleanup(func() { close(ended) })
			// reached is closed when the local delivery is asked: the hook
			// has claimed the local name, and its delivery is held.
			reached := make(chan struct{})
			var once sync.Once
			call := func(method, path string, body any) (int, []byte, error) {
				switch {
				case c == "no local service":
					return 0, nil, errSocketUnreachable
				case path == "/v1/messages/deliver":
					// The local delivery answers only after the hook's time.
					once.Do(func() { close(reached) })
					<-ended
					return 200, []byte(`{"text":""}`), nil
				case strings.HasPrefix(path, "/v1/hub-channel/points/"):
					// Sent past the hook's time, if at all: the hook's
					// process has ended, and the request with it.
					return 0, nil, errSocketUnreachable
				}
				return a.call(method, path, body)
			}
			if c == "slow local delivery" {
				var out bytes.Buffer
				if err := runNames([]string{"register", "loc", "--client", "claude-code", "--role", "a local name"},
					namesEnv{call: a.call, root: a.w.root, dir: a.w.checkout, getenv: func(string) string { return "" }, out: &out}); err != nil {
					t.Fatalf("register loc: %v %s", err, out.String())
				}
			}
			getenv := func(k string) string {
				if k == msgstore.NameEnv && c == "slow local delivery" {
					return "loc"
				}
				return a.w.env[k]
			}
			raw, _ := json.Marshal(map[string]any{"hook_event_name": "SessionStart", "session_id": "s-a", "source": "startup", "cwd": a.w.checkout})
			runDeliver(deliverEnv{call: call, root: a.w.root, dir: a.w.checkout, getenv: getenv, client: a.w.client,
				in: bytes.NewReader(raw), out: &bytes.Buffer{}, deadline: deadline, releaseBy: deadline})
			if c == "slow local delivery" {
				// The hook has returned while its local delivery is held.
				<-reached
			}
			sendBody := func(key string) map[string]any {
				return map[string]any{"checkout": a.w.checkout, "session": "s-a", "to": []string{"hub:w2"}, "subject": "s", "text": "t", "idempotency_key": key}
			}
			if code, data, _ := a.call(http.MethodPost, "/v1/hub-channel/messages", sendBody("before")); code == 200 || !strings.Contains(string(data), "its next prompt claims it") {
				t.Fatalf("a send before the prompt: %d %s", code, data)
			}

			b.send(t, "s-b", map[string]any{"to": []string{"hub:w1"}, "subject": "after the start", "text": "Are you there?", "idempotency_key": "late"})
			ctx := hookContext(t, a.hook("UserPromptSubmit", "s-a", map[string]any{"prompt": "go"}), "UserPromptSubmit")
			if !strings.Contains(ctx, "| Are you there?") {
				t.Fatalf("the prompt did not bring the message: %q", ctx)
			}
			if code, data, _ := a.call(http.MethodPost, "/v1/hub-channel/messages", sendBody("after")); code != 200 {
				t.Fatalf("a send after the prompt: %d %s", code, data)
			}

		})
	}
}
