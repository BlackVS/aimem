package main

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"aimem/internal/hubchan"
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
	srv := server.New(reg, log).WithHubChannel(hubchan.New(g.root, log))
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
