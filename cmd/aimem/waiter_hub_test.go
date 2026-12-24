package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"aimem/internal/adapter"
	"aimem/internal/codexapp/codexapptest"
	"aimem/internal/msgstore"
	"aimem/internal/waitstate"
	"aimem/internal/wiring"
)

// wakeHub turns waking on for the machine's hub name in its own store:
// the command is the operator's, refused from a test inside an agent's
// session.
func (m *machine) wakeHub(t *testing.T, name string, on bool) {
	t.Helper()
	b, err := msgstore.FindHubBinding(m.w.root, m.w.checkout)
	if err != nil || b == nil {
		t.Fatalf("no binding: %v", err)
	}
	db, err := msgstore.Open(m.w.root)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.SetHubWake(b.Base, name, on, "test"); err != nil {
		t.Fatal(err)
	}
}

// hubWaits reaches the machine's service in process, with the waiter's
// context.
func (m *machine) hubWaits(path string) func(context.Context, any) (int, []byte, error) {
	return func(ctx context.Context, body any) (int, []byte, error) {
		raw, _ := json.Marshal(body)
		w := httptest.NewRecorder()
		m.w.srv.LocalHandler().ServeHTTP(w, httptest.NewRequest(http.MethodPost, path, bytes.NewReader(raw)).WithContext(ctx))
		return w.Code, w.Body.Bytes(), ctx.Err()
	}
}

// waiter is the waiter's environment at the end of a turn of session.
func (m *machine) waiter(session string, extra map[string]any) waiterEnv {
	env := m.w.waiter("Stop", session, extra)
	env.wait, env.waitHub, env.ask = m.hubWaits("/v1/messages/wait"), m.hubWaits("/v1/hub-channel/wait"), 60
	return env
}

func (m *machine) names(t *testing.T, args ...string) string {
	t.Helper()
	var out bytes.Buffer
	if err := runNames(args, namesEnv{call: m.call, root: m.w.root, dir: m.w.checkout, getenv: func(string) string { return "" }, out: &out}); err != nil {
		t.Fatalf("aimem names %v: %v %s", args, err, out.String())
	}
	return out.String()
}

// asking waits until `names wakes` says that the service asks the hub.
func (m *machine) asking(t *testing.T, name, want string) string {
	t.Helper()
	for end := time.Now().Add(hangGuard); ; time.Sleep(20 * time.Millisecond) {
		out := m.names(t, "wakes", "hub:"+name)
		if strings.Contains(out, want) {
			return out
		}
		if time.Now().After(end) {
			t.Fatalf("names wakes never said %q:\n%s", want, out)
		}
	}
}

// TestImportantReplyRefusesTheEndOnce: an asker still in its turn gets the
// marked reply at the turn's end, which is refused once: the end that
// follows goes on, also when another important message came meanwhile.
func TestImportantReplyRefusesTheEndOnce(t *testing.T) {
	g := newHubNamesRig(t, nil)
	g.adminOK(t, "register", "w1", "--owner", "Alice", "--client", "claude-code", "--role", "a lead")
	g.adminOK(t, "register", "w2", "--owner", "Alice", "--client", "claude-code", "--role", "a worker")
	a, b := newMachine(t, g, "w1", false), newMachine(t, g.otherRoot(t), "w2", false)
	a.hook("SessionStart", "sa", map[string]any{"source": "startup"})
	b.hook("SessionStart", "sb", map[string]any{"source": "startup"})
	a.hook("UserPromptSubmit", "sa", nil)
	q := a.send(t, "sa", map[string]any{"to": []string{"hub:w2"}, "subject": "q", "text": "Which port?", "reply_required": true, "idempotency_key": "q"})
	conv := strings.Split(q.Address, "#")[0]
	b.send(t, "sb", map[string]any{"conversation": conv, "reply_to": q.Seq, "subject": "r", "text": "It is 8443.", "important": true, "idempotency_key": "r"})
	if out := a.hook("Stop", "sa", nil); !strings.Contains(out, `"decision":"block"`) || !strings.Contains(out, "It is 8443.") {
		t.Fatalf("the turn's end: %q", out)
	}
	b.send(t, "sb", map[string]any{"conversation": conv, "to": []string{"hub:w1"}, "subject": "more", "text": "And 8444.", "important": true, "idempotency_key": "m"})
	if out := a.hook("Stop", "sa", map[string]any{"stop_hook_active": true}); out != "" {
		t.Fatalf("the end was refused twice: %q", out)
	}
	if out := a.hook("UserPromptSubmit", "sa", nil); !strings.Contains(out, "And 8444.") || strings.Contains(out, "It is 8443.") {
		t.Fatalf("the next prompt: %q", out)
	}
}

const openAtHub = "an idle session's request is open at the hub"

// TestHubWakeAcrossMachines: on one hub and two state roots, a Claude Code
// session's question through the hub wakes an idle Codex session, whose
// reply through the hub wakes the Claude Code session, with no prompt of a
// person. The messages arrive at the woken turns' delivery points. No
// answer, output or log carries a token, a key or a handle.
func TestHubWakeAcrossMachines(t *testing.T) {
	lockWaits(t, hangGuard)
	dialWithin(t, time.Minute)
	g := newHubNamesRig(t, nil)
	g.adminOK(t, "register", "w1", "--owner", "Alice", "--client", "claude-code", "--role", "a lead")
	g.adminOK(t, "register", "w2", "--owner", "Alice", "--client", "codex", "--role", "a worker")
	a := newMachine(t, g, "w1", false)
	b := newMachine(t, g.otherRoot(t), "w2", true)
	a.w.env["CLAUDE_CODE_ENTRYPOINT"] = interactiveEntrypoint
	home, err := os.MkdirTemp("", "cxh")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(home) })
	os.MkdirAll(filepath.Dir(codexSocket(home)), 0o700)
	fake := codexapptest.NewAt(t, codexSocket(home))
	a.wakeHub(t, "w1", true)
	b.wakeHub(t, "w2", true)
	var seen []string
	hook := func(m *machine, event, session string) string {
		out := m.hook(event, session, map[string]any{"source": "startup"})
		seen = append(seen, out)
		return out
	}
	hook(a, "SessionStart", "s-claude")
	hook(b, "SessionStart", "s-codex")

	// Both turns end; each session's waiter is armed.
	hook(a, "Stop", "s-claude")
	hook(b, "Stop", "s-codex")
	claude := armed(a.waiter("s-claude", nil))
	env := b.waiter("s-codex", map[string]any{"cwd": b.w.checkout, "transcript_path": filepath.Join(home, "sessions", "rollout.jsonl")})
	env.hostName, env.checkSocket = func() string { return "codex" }, func(string) error { return nil }
	codex := armedCodex(env)
	seen = append(seen, a.asking(t, "w1", openAtHub), b.asking(t, "w2", openAtHub))

	q := a.send(t, "s-claude", map[string]any{"to": []string{"hub:w2"}, "subject": "a question", "text": "Which port?", "reply_required": true, "idempotency_key": "q1"})
	got := waitFor(t, codex)
	if !got.wake || got.target == nil || got.target.gave != (channels{hub: true}) {
		t.Fatalf("the Codex session: %+v", got)
	}
	codexWake(env, got.target)
	if m := fake.Methods(); m[len(m)-1] != "turn/start" {
		t.Fatalf("no turn was started: %v", m)
	}
	given := hook(b, "UserPromptSubmit", "s-codex")
	if !strings.Contains(given, "Which port?") {
		t.Fatalf("the woken turn's prompt: %q", given)
	}
	// The receiver has the delivered text alone: its reply is marked because
	// that text says so.
	important := strings.Contains(given, "The reply asks for no reply unless you need an answer, and is marked important")
	b.send(t, "s-codex", map[string]any{"conversation": strings.Split(q.Address, "#")[0], "reply_to": q.Seq, "subject": "the port", "text": "It is 8443.", "important": important, "idempotency_key": "r1"})
	if !answer(t, claude) {
		t.Fatal("the reply did not wake the Claude Code session")
	}
	if out := hook(a, "Stop", "s-claude"); !strings.Contains(out, `"decision":"block"`) || !strings.Contains(out, "It is 8443.") {
		t.Fatalf("the woken turn's end: %q", out)
	}
	if out := a.hook("Stop", "s-claude", map[string]any{"stop_hook_active": true}); out != "" {
		t.Fatalf("the refused end was refused again: %q", out)
	}
	for _, m := range []struct {
		m    *machine
		name string
	}{{a, "w1"}, {b, "w2"}} {
		out := m.m.names(t, "wakes", "hub:"+m.name)
		seen = append(seen, out, m.m.log.String())
		if strings.Count(out, "woke (wake 1)") != 1 || strings.Contains(out, "wake 2") || strings.Contains(out, "port") {
			t.Fatalf("the record of %s:\n%s", m.name, out)
		}
	}
	for _, text := range seen {
		for _, s := range []string{g.alice, msgstore.KeyPrefix, msgstore.HandlePrefix, "aimem_user_", "Which port? "} {
			if strings.Contains(strings.ToLower(text), strings.ToLower(s)) {
				t.Fatalf("an output or a log carries %q:\n%s", s, text)
			}
		}
	}
}

// TestHubWakeOneLongRequest: on a real socket and a real TLS hub, the wait
// is one request held past every shorter bound on its way (a tool call's 5
// seconds, the socket's write timeout of 30), and still wakes. It takes
// about 32 seconds.
func TestHubWakeOneLongRequest(t *testing.T) {
	var waits atomic.Int32
	h := newHubChannelWorldWrapped(t, func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if strings.HasSuffix(r.URL.Path, "/messages/wait") {
				waits.Add(1)
			}
			next.ServeHTTP(w, r)
		})
	})
	lockWaits(t, hangGuard)
	for _, n := range []string{"w1", "w2"} {
		h.adminOK(t, "register", n, "--owner", "Alice", "--client", "claude-code", "--role", "r")
		h.ownerOK(t, "key", n)
	}
	c1, c2 := t.TempDir(), t.TempDir()
	h.bind(t, c1, "hub:w1")
	h.bind(t, c2, "hub:w2")
	h.hook(t, c1, "SessionStart", "s1")
	h.hook(t, c2, "SessionStart", "s2")
	m := &machine{w: h.w, call: namesSocket, log: h.w.log}
	m.wakeHub(t, "w2", true)
	h.w.env["CLAUDE_CODE_ENTRYPOINT"], h.w.env["CLAUDE_PROJECT_DIR"] = interactiveEntrypoint, c2
	h.hook(t, c2, "Stop", "s2")
	env := h.w.waiter("Stop", "s2", nil)
	env.waitHub, env.ask = socketHubWait, 60
	ch := armed(env)
	m.asking(t, "w2", openAtHub)
	time.Sleep(31 * time.Second)
	if code, body := h.tool(t, "/v1/hub-channel/messages", map[string]any{"checkout": c1, "session": "s1", "to": []string{"hub:w2"}, "subject": "s", "text": "t", "important": true, "idempotency_key": "k"}, nil); code != 200 {
		t.Fatalf("send: %d %s", code, body)
	}
	if !answer(t, ch) {
		t.Fatal("no wake")
	}
	if n := waits.Load(); n != 1 {
		t.Fatalf("%d requests at the hub", n)
	}
}

// TestHubWakeWithAnOldHub: a hub without the wait wakes nobody, the command
// says so, and the hub is not asked at each turn of a loop.
func TestHubWakeWithAnOldHub(t *testing.T) {
	var waits atomic.Int32
	g := newHubNamesRig(t, func(h http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if strings.HasSuffix(r.URL.Path, "/messages/wait") {
				waits.Add(1)
				// A hub of an earlier release refuses an ordinary token's
				// request for a route it does not know before any handler.
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusForbidden)
				fmt.Fprint(w, `{"error":"ordinary token is not authorized for this endpoint"}`)
				return
			}
			h.ServeHTTP(w, r)
		})
	})
	lockWaits(t, hangGuard)
	g.adminOK(t, "register", "w1", "--owner", "Alice", "--client", "claude-code", "--role", "r")
	m := newMachine(t, g, "w1", false)
	m.w.env["CLAUDE_CODE_ENTRYPOINT"] = interactiveEntrypoint
	m.wakeHub(t, "w1", true)
	m.hook("SessionStart", "s", map[string]any{"source": "startup"})
	m.hook("Stop", "s", nil)
	env := m.waiter("s", nil)
	env.ask, env.life = 3, 6*time.Second
	ch := armed(env)
	m.asking(t, "w1", "this hub's release cannot wake")
	if answer(t, ch) {
		t.Fatal("woken")
	}
	if n := waits.Load(); n < 1 || n > 4 {
		t.Fatalf("%d requests in 6 seconds", n)
	}
}

// TestWaiterWithAnOldService: a service without the hub names' route is
// asked for the local name as before; a checkout with a hub name only ends
// its waiter.
func TestWaiterWithAnOldService(t *testing.T) {
	old := func(context.Context, any) (int, []byte, error) { return 404, []byte("404 page not found\n"), nil }
	t.Run("a local name beside it", func(t *testing.T) {
		w := waiterWorld(t, true)
		bindTestHub(t, w.root, w.checkout)
		env := w.waiter("Stop", "S1", nil)
		env.waitHub = old
		ch := armed(env)
		w.armedAt("S1", "")
		w.mail(true, "wake text")
		if !answer(t, ch) {
			t.Fatal("the local name's message did not wake")
		}
	})
	t.Run("only a hub name", func(t *testing.T) {
		lockWaits(t, hangGuard)
		root, dir := t.TempDir(), t.TempDir()
		bindTestHub(t, root, dir)
		w := &namesWorld{t: t, root: root, checkout: dir, env: map[string]string{"CLAUDE_CODE_ENTRYPOINT": interactiveEntrypoint}}
		env := w.waiter("Stop", "S1", nil)
		env.waitHub = old
		if answer(t, armed(env)) {
			t.Fatal("woken")
		}
	})
}

// TestFireByChannel: each channel's wake is judged by that channel's own
// deliveries, and is owed for itself.
func TestFireByChannel(t *testing.T) {
	at := time.Now().UTC().Add(-time.Minute).Truncate(time.Microsecond)
	later, earlier := at.Add(time.Second), at.Add(-time.Second)
	both, local, hub := channels{true, true}, channels{local: true}, channels{hub: true}
	for _, c := range []struct {
		label            string
		turn             string
		asked, hubAsked  time.Time
		from, want, owes channels
	}{
		{"a local delivery does not give the hub's", waitstate.Idle, later, time.Time{}, hub, hub, channels{}},
		{"a hub delivery gives it", waitstate.Idle, time.Time{}, later, hub, channels{}, channels{}},
		{"a hub delivery does not give the local one", waitstate.Idle, time.Time{}, later, local, local, channels{}},
		{"of both, the one not given", waitstate.Idle, later, earlier, both, hub, channels{}},
		{"both given", waitstate.Idle, later, later, both, channels{}, channels{}},
		{"in a turn, the hub's is owed", waitstate.Running, time.Time{}, time.Time{}, hub, channels{}, hub},
		{"in a turn, only the one not given", waitstate.Running, time.Time{}, later, both, channels{}, local},
	} {
		t.Run(c.label, func(t *testing.T) {
			lockWaits(t, hangGuard)
			w := &namesWorld{t: t, root: t.TempDir(), checkout: t.TempDir()}
			waitstate.Update(w.root, "S", time.Second, func(s *waitstate.State, _ bool) bool {
				s.Turn, s.TurnAt, s.ArmedAt, s.AskedAt, s.HubAskedAt = c.turn, earlier, earlier, c.asked, c.hubAsked
				return true
			})
			if got := fire(w.waiter("Stop", "S", nil), "S", at, c.from); got != c.want {
				t.Fatalf("woke %+v, want %+v", got, c.want)
			}
			s, _, _ := waitstate.Read(w.root, "S")
			if got := (channels{!s.OwedAt.IsZero(), !s.HubOwedAt.IsZero()}); got != c.owes {
				t.Fatalf("owes %+v, want %+v", got, c.owes)
			}
			if !c.owes.any() {
				return
			}
			// A delivery of the other channel leaves it owed; the turn's end
			// gives it once.
			waitstate.Update(w.root, "S", time.Second, func(s *waitstate.State, _ bool) bool {
				if c.owes.local {
					gaveAll(later, &s.HubAskedAt, &s.HubOwedAt)
				} else {
					gaveAll(later, &s.AskedAt, &s.OwedAt)
				}
				s.Turn = waitstate.Idle
				return true
			})
			owed, _, _ := waitstate.Read(w.root, "S")
			if got := giveOwed(w.waiter("Stop", "S", nil), "S", owed.OwedAt, owed.HubOwedAt); got != c.owes {
				t.Fatalf("gave %+v, want %+v", got, c.owes)
			}
			if s, _, _ := waitstate.Read(w.root, "S"); !s.OwedAt.IsZero() || !s.HubOwedAt.IsZero() {
				t.Fatalf("still owed after it was given: %+v", s)
			}
			if got := giveOwed(w.waiter("Stop", "S", nil), "S", owed.OwedAt, owed.HubOwedAt); got.any() {
				t.Fatalf("gave it twice: %+v", got)
			}
		})
	}
}

// TestHubDeliveryMarksTheTurn: in a checkout with a hub name only, the
// delivery hook keeps the turn for the waiter, and a hub delivery clears
// what was owed for the hub name alone.
func TestHubDeliveryMarksTheTurn(t *testing.T) {
	lockWaits(t, hangGuard)
	root, dir := t.TempDir(), t.TempDir()
	bindTestHub(t, root, dir)
	text := ""
	call := func(_, path string, _ any) (int, []byte, error) {
		out, _ := json.Marshal(msgstore.HubPointAnswer{Text: text})
		return 200, out, nil
	}
	w := &namesWorld{t: t, root: root, checkout: dir, env: map[string]string{"CLAUDE_PROJECT_DIR": dir}}
	w.hookCall(call, "UserPromptSubmit", "S", nil)
	if s, ok, _ := waitstate.Read(root, "S"); !ok || s.Turn != waitstate.Running || !s.HubAskedAt.IsZero() {
		t.Fatalf("after an empty prompt: %+v", s)
	}
	w.hookCall(call, "Stop", "S", nil)
	owed := time.Now().UTC().Add(-time.Minute)
	waitstate.Update(root, "S", time.Second, func(s *waitstate.State, _ bool) bool {
		if s.Turn != waitstate.Idle {
			t.Errorf("after the stop: %+v", s)
		}
		s.OwedAt, s.HubOwedAt = owed, owed
		return true
	})
	text = "HUB"
	w.hookCall(call, "UserPromptSubmit", "S", nil)
	if s, _, _ := waitstate.Read(root, "S"); s.HubAskedAt.IsZero() || !s.HubOwedAt.IsZero() || !s.AskedAt.IsZero() || s.OwedAt.IsZero() {
		t.Fatalf("after a hub delivery: %+v", s)
	}
}

// TestNamesWakeHub: which hub the commands mean, what they ask the service
// and what they say.
func TestNamesWakeHub(t *testing.T) {
	setCodexNote(t, "THE NOTE")
	root, dir := t.TempDir(), t.TempDir()
	configure := func(token string) {
		raw, _ := json.Marshal(map[string]any{"hubs": map[string]any{
			"h":  map[string]any{"url": "https://hub.test", "token": "x", "task_token": token},
			"h2": map[string]any{"url": "https://hub2.test", "token": "x", "task_token": token},
		}, "default": "h2"})
		if err := os.WriteFile(filepath.Join(root, "hub.json"), raw, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	configure("t")
	if _, _, err := adapter.LoadHubsStrict(root); err != nil {
		t.Fatal(err)
	}
	var got []string
	answer := `{"address":"hub:w1","enabled":true,"on":true,"per_hour":20}`
	run := func(args ...string) (string, error) {
		var out bytes.Buffer
		err := runNames(args, namesEnv{root: root, dir: dir, getenv: func(string) string { return "" }, out: &out,
			call: func(method, path string, body any) (int, []byte, error) {
				raw, _ := json.Marshal(body)
				got = append(got, method+" "+path+" "+string(raw))
				return 200, []byte(answer), nil
			}})
		return out.String(), err
	}
	last := func() string { return got[len(got)-1] }

	// Bound nowhere: the default hub, and the command says that no session
	// here is woken yet.
	out, err := run("wake", "on", "hub:w1")
	if err != nil || last() != `POST /v1/hub-channel/wake/on {"hub_base":"https://hub2.test","name":"w1"}` || !strings.Contains(out, "No checkout of this machine is bound to hub:w1 on this hub") {
		t.Fatalf("%v %s\n%s", err, last(), out)
	}
	// Bound on h: that hub, and what the checkout lacks.
	bindTestHub(t, root, dir)
	out, err = run("wake", "on", "hub:w1")
	if err != nil || last() != `POST /v1/hub-channel/wake/on {"hub_base":"https://hub.test","name":"w1"}` || !strings.Contains(out, "on the hub h: waking its session on this machine is on") ||
		strings.Contains(out, "No checkout") || !strings.Contains(out, "delivery hook missing") || !strings.Contains(out, "waiter hook missing") || !strings.Contains(out, "MCP registration missing") || !strings.Contains(out, "Run `aimem wire` in that directory") {
		t.Fatalf("%v %s\n%s", err, last(), out)
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 0 {
		t.Fatalf("the command wrote into the checkout: %v", entries)
	}
	if _, err := wiring.Wire(dir, wiring.ProjectOptions{StateRoot: root, Home: t.TempDir()}); err != nil {
		t.Fatal(err)
	}
	if out, err = run("wake", "on", "hub:w1"); err != nil || strings.Contains(out, "not fully wired") {
		t.Fatalf("a wired checkout: %v\n%s", err, out)
	}
	if strings.Contains(out, "THE NOTE") {
		t.Fatalf("the note for Codex at another client's name:\n%s", out)
	}
	codexDir := t.TempDir()
	if _, _, err := msgstore.SaveHubBinding(root, codexDir, msgstore.HubBinding{Hub: "h", Base: "https://hub.test", Name: "w1", KeyFile: filepath.Join(t.TempDir(), "w1.key"), Client: "codex"}); err != nil {
		t.Fatal(err)
	}
	if out, err = run("wake", "on", "hub:w1"); err != nil || strings.Count(out, "THE NOTE\n") != 1 {
		t.Fatalf("a checkout of Codex: %v\n%s", err, out)
	}
	if out, err = run("wake", "off", "hub:w1"); err != nil || strings.Contains(out, "THE NOTE") {
		t.Fatalf("wake off: %v\n%s", err, out)
	}
	if _, err = run("wake", "bound", "hub:w1", "5", "--hub", "h2"); err != nil || last() != `PUT /v1/hub-channel/wake/bound {"hub_base":"https://hub2.test","name":"w1","per_hour":5}` {
		t.Fatalf("%v %s", err, last())
	}
	n := len(got)
	for _, args := range [][]string{{"wake", "on", "b", "--hub", "h"}, {"wakes", "b", "--hub", "h"}, {"wake", "on", "hub:w1", "--hub", "h9"}, {"wake", "bound", "hub:w1", "many"}, {"wake", "on", "hub:W 1"}, {"wake", "on", "hub:w1", "hub:w2"}} {
		if out, err := run(args...); err == nil {
			t.Errorf("%v: %s", args, out)
		}
	}
	if len(got) != n {
		t.Fatalf("a refused command asked the service: %v", got[n:])
	}

	say := func(state, code string) string {
		t.Helper()
		answer = fmt.Sprintf(`{"setting":{"address":"hub:w1","per_hour":20},"wakes":[],"asking":{"state":%q,"code":%q,"since":"2026-12-23T10:00:00Z"}}`, state, code)
		out, err := run("wakes", "hub:w1")
		if err != nil || !strings.HasPrefix(last(), "GET /v1/hub-channel/wakes?hub_base=https%3A%2F%2Fhub.test&name=w1") {
			t.Fatalf("%v %s", err, last())
		}
		return out
	}
	for _, c := range [][3]string{
		{"waiting", "", openAtHub}, {"in_turn", "", "the session is in a turn"}, {"off", "", "waking is off"}, {"none", "", "no idle session of this machine waits for hub:w1"},
		{"no_answer", "", "the hub does not answer since"}, {"old_hub", "", "this hub's release cannot wake"}, {"unclaimed", "", "holds no claim of hub:w1"},
		{"refused", "credential_refused", "the hub user token stored for this hub is refused"}, {"refused", "hub_moved", "names another address"},
	} {
		if out := say(c[0], c[1]); !strings.Contains(out, c[2]) || !strings.Contains(out, "no wakes are recorded") {
			t.Errorf("%s %s:\n%s", c[0], c[1], out)
		}
	}
	configure("")
	if out := say("none", ""); !strings.Contains(out, "not asking: no hub user token is stored for the bound hub: store one with `aimem hub task-token`") {
		t.Errorf("without a token:\n%s", out)
	}
	// A service of an earlier release.
	var b bytes.Buffer
	err = runNames([]string{"wakes", "hub:w1"}, namesEnv{root: root, dir: dir, out: &b, getenv: func(string) string { return "" },
		call: func(string, string, any) (int, []byte, error) { return 404, []byte("404 page not found\n"), nil }})
	if err == nil || !strings.Contains(err.Error(), "cannot wake for a hub name yet") {
		t.Errorf("an old service: %v", err)
	}
}

// TestCodexOwesByChannel: a wake that Codex does not take is owed for the
// name it was for, in an active thread and after a refused turn.
func TestCodexOwesByChannel(t *testing.T) {
	c := newCodexWorld(t)
	env := c.stop()
	owes := func(label string, want channels) {
		t.Helper()
		s, _, _ := waitstate.Read(c.root, "S1")
		if got := (channels{!s.OwedAt.IsZero(), !s.HubOwedAt.IsZero()}); got != want {
			t.Fatalf("%s: owes %+v, want %+v", label, got, want)
		}
	}
	clear := func() {
		waitstate.Update(c.root, "S1", time.Minute, func(s *waitstate.State, _ bool) bool {
			s.OwedAt, s.HubOwedAt = time.Time{}, time.Time{}
			return true
		})
	}
	target := func(gave channels) *codexTarget {
		return &codexTarget{home: c.home, socket: codexSocket(c.home), thread: "S1", gave: gave}
	}
	for _, gave := range []channels{{hub: true}, {local: true}, {true, true}} {
		clear()
		c.fake.SetStatus("active")
		codexWake(env, target(gave))
		owes("active", gave)
		clear()
		c.fake.SetStatus("idle")
		c.fake.Refuse("turn/start")
		codexWake(env, target(gave))
		owes("refused", gave)
	}
}
