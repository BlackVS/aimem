package main

// `aimem waiter --once` with a hub name, and an OpenCode session woken
// through the hub: the plugin's side is scripts/test-opencode-delivery.mjs.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"aimem/internal/msgstore"
	"aimem/internal/waitstate"
)

// ocAsk is one ask of the OpenCode plugin at a point: "prompt", "context" or
// "stop"; first asks it as a start.
func (m *machine) ocAsk(session, point string, first bool) string {
	delete(m.w.env, "CLAUDE_PROJECT_DIR") // the plugin does not pass it on
	switch {
	case point == "stop":
		return m.hook("Stop", session, nil)
	case first:
		return m.hook("SessionStart", session, map[string]any{"aimem_point": point})
	}
	return m.hook("UserPromptSubmit", session, map[string]any{"aimem_point": point})
}

// ocOnce runs `aimem waiter --once` for the session as the plugin does, with
// its stdin held open, against the machine's service. The channel gives the
// word.
func (m *machine) ocOnce(t *testing.T, session, turn string, ask int) <-chan string {
	t.Helper()
	env := onceEnv{wait: m.hubWaits("/v1/messages/wait"), waitHub: m.hubWaits("/v1/hub-channel/wait"),
		root: m.w.root, getenv: func(k string) string { return m.w.env[k] }, ask: ask, askHub: ask}
	return onceWith(t, env, m.w.checkout, session, turn)
}

func onceWith(t *testing.T, env onceEnv, dir, session, turn string) <-chan string {
	t.Helper()
	r, pw := io.Pipe()
	t.Cleanup(func() { pw.Close() })
	go func() {
		line, _ := json.Marshal(map[string]any{"session_id": session, "cwd": dir, "turn": turn})
		pw.Write(append(line, '\n'))
	}()
	env.in = r
	ch := make(chan string, 1)
	go func() {
		word, code := runWaiterOnce(env)
		ch <- fmt.Sprintf("%s %d", word, code)
	}()
	return ch
}

func wordOf(t *testing.T, ch <-chan string) string {
	t.Helper()
	select {
	case w := <-ch:
		return strings.TrimSuffix(w, " 0")
	case <-time.After(onceGuard):
		t.Fatal("no word from waiter --once")
	}
	return ""
}

// TestWaiterOnceHubNames: which route is asked for which names, and the word
// of each answer.
func TestWaiterOnceHubNames(t *testing.T) {
	g := newHubNamesRig(t, nil)
	g.adminOK(t, "register", "w1", "--owner", "Alice", "--client", "opencode", "--role", "r")
	m := newMachine(t, g, "w1", false)
	if out := m.ocAsk("S1", "prompt", true); out != "" {
		t.Fatalf("the first ask: %q", out)
	}
	writeKey(t, msgstore.DefaultKeyFile(m.w.root, "loc"), "k")
	type reply struct {
		status int
		body   string
		err    error
	}
	yes, no := reply{200, `{"waits":true,"hub":true}`, nil}, reply{200, `{"waits":false}`, nil}
	down := reply{0, "", errors.New("dial: connection refused")}
	for _, c := range []struct {
		name       string
		local      string // AIMEM_NAME
		session    string
		hub, loc   reply
		want       string
		asked      string
		dir        string
		breakBound bool
	}{
		{name: "hub only, waits", session: "S1", hub: yes, want: onceWaits, asked: "hub"},
		{name: "hub only, none", session: "S1", hub: no, want: onceNone, asked: "hub"},
		{name: "hub only, invalid", session: "S1", hub: reply{400, `{"code":"invalid"}`, nil}, want: onceRefused, asked: "hub"},
		{name: "hub only, forbidden", session: "S1", hub: reply{403, `{"code":"not_holder"}`, nil}, want: onceRefused, asked: "hub"},
		{name: "hub only, a service without the route", session: "S1", hub: reply{404, "404 page not found", nil}, want: onceRefused, asked: "hub"},
		{name: "hub only, unbound meanwhile", session: "S1", hub: reply{409, `{"code":"unbound"}`, nil}, want: onceUnavailable, asked: "hub"},
		{name: "hub only, too many", session: "S1", hub: reply{429, `{}`, nil}, want: onceUnavailable, asked: "hub"},
		{name: "hub only, stopping", session: "S1", hub: reply{503, `{}`, nil}, want: onceUnavailable, asked: "hub"},
		{name: "hub only, no service", session: "S1", hub: down, want: onceUnavailable, asked: "hub"},
		{name: "hub only, another body", session: "S1", hub: reply{200, `{"other":1}`, nil}, want: onceUnsupported, asked: "hub"},
		{name: "hub only, held by another session", session: "S2", hub: yes, want: onceRefused},
		{name: "both, waits", local: "loc", session: "S1", hub: yes, want: onceWaits, asked: "hub+loc"},
		{name: "both, none", local: "loc", session: "S1", hub: no, want: onceNone, asked: "hub+loc"},
		{name: "both, invalid", local: "loc", session: "S1", hub: reply{400, `{}`, nil}, loc: yes, want: onceWaits, asked: "hub+loc loc"},
		{name: "both, forbidden", local: "loc", session: "S1", hub: reply{403, `{}`, nil}, loc: no, want: onceNone, asked: "hub+loc loc"},
		{name: "both, a service without the route", local: "loc", session: "S1", hub: reply{404, ``, nil}, loc: yes, want: onceWaits, asked: "hub+loc loc"},
		{name: "both, unbound meanwhile, the local one refused", local: "loc", session: "S1", hub: reply{409, `{}`, nil}, loc: reply{403, `{}`, nil}, want: onceRefused, asked: "hub+loc loc"},
		{name: "both, too many", local: "loc", session: "S1", hub: reply{429, `{}`, nil}, want: onceUnavailable, asked: "hub+loc"},
		{name: "both, stopping", local: "loc", session: "S1", hub: reply{503, `{}`, nil}, want: onceUnavailable, asked: "hub+loc"},
		{name: "both, no service", local: "loc", session: "S1", hub: down, want: onceUnavailable, asked: "hub+loc"},
		{name: "both, the hub name held by another session", local: "loc", session: "S2", loc: yes, want: onceWaits, asked: "loc"},
		{name: "the local name unreadable", local: "not a name!", session: "S1", hub: yes, want: onceWaits, asked: "hub"},
		{name: "local only", local: "loc", session: "S1", loc: reply{404, ``, nil}, want: onceUnsupported, asked: "loc", dir: t.TempDir()},
		{name: "none", session: "S1", want: onceUnsupported, dir: t.TempDir()},
		{name: "the binding unreadable", session: "S1", want: onceRefused, breakBound: true},
		{name: "the binding unreadable, a local name", local: "loc", session: "S1", loc: yes, want: onceWaits, asked: "loc", breakBound: true},
	} {
		t.Run(c.name, func(t *testing.T) {
			if c.breakBound {
				files, _ := filepath.Glob(filepath.Join(msgstore.KeysDir(m.w.root), "bindings", "*"))
				for _, f := range files {
					old, err := os.ReadFile(f)
					if err != nil {
						t.Fatal(err)
					}
					if err := os.WriteFile(f, []byte("{"), 0o600); err != nil {
						t.Fatal(err)
					}
					defer os.WriteFile(f, old, 0o600)
				}
			}
			var asked []string
			route := func(hub bool, r reply) func(context.Context, any) (int, []byte, error) {
				return func(_ context.Context, body any) (int, []byte, error) {
					b := body.(map[string]any)
					var parts []string
					seconds := 60
					if hub {
						parts, seconds = append(parts, "hub"), 50
						if b["checkout"] == nil {
							t.Error("the hub names' route is asked without the checkout")
						}
					} else if b["checkout"] != nil {
						t.Error("the local route is asked with a checkout, which it refuses")
					}
					if b["name"] != nil {
						parts = append(parts, b["name"].(string))
					}
					if b["wait_seconds"] != seconds || b["session"] != c.session || b["turn"] != msgstore.MarkIdle {
						t.Errorf("asked %v", b)
					}
					asked = append(asked, strings.Join(parts, "+"))
					return r.status, []byte(r.body), r.err
				}
			}
			dir := m.w.checkout
			if c.dir != "" {
				dir = c.dir
			}
			env := onceEnv{wait: route(false, c.loc), waitHub: route(true, c.hub), root: m.w.root, ask: waitAsk, askHub: onceHubAsk,
				getenv: func(k string) string {
					if k == msgstore.NameEnv {
						return c.local
					}
					return ""
				}}
			if got := wordOf(t, onceWith(t, env, dir, c.session, "")); got != c.want {
				t.Errorf("%q, want %q", got, c.want)
			}
			if got := strings.Join(asked, " "); got != c.asked {
				t.Errorf("asked %q, want %q", got, c.asked)
			}
		})
	}
}

// TestOnceEndsBeforeThePluginKillsIt: with a hub name a run may last the
// time it asks for and the 10 seconds a silent hub is waited for beyond it;
// the plugin kills it later than that.
func TestOnceEndsBeforeThePluginKillsIt(t *testing.T) {
	b, err := os.ReadFile(filepath.Join("..", "..", ".opencode", "plugin", "aimem.ts"))
	if err != nil {
		t.Fatal(err)
	}
	f := regexp.MustCompile(`const WAIT_RUN_MS = ([0-9_]+)`).FindSubmatch(b)
	if f == nil {
		t.Fatal("the plugin has no WAIT_RUN_MS")
	}
	kill, err := strconv.Atoi(strings.ReplaceAll(string(f[1]), "_", ""))
	if err != nil {
		t.Fatal(err)
	}
	if left := kill/1000 - (onceHubAsk + 10); left < 15 {
		t.Fatalf("%d seconds are left for the process", left)
	}
}

// TestHubWakeOpenCode is the scenario of TestHubWakeAcrossMachines with an
// OpenCode session: `aimem waiter --once` runs as the plugin runs it, and
// the woken turn gets the message by the plugin's ask before a request.
func TestHubWakeOpenCode(t *testing.T) {
	lockWaits(t, hangGuard)
	dialWithin(t, time.Minute)
	g := newHubNamesRig(t, nil)
	g.adminOK(t, "register", "w1", "--owner", "Alice", "--client", "claude-code", "--role", "a lead")
	g.adminOK(t, "register", "w2", "--owner", "Alice", "--client", "opencode", "--role", "a worker")
	a, b := newMachine(t, g, "w1", false), newMachine(t, g.otherRoot(t), "w2", false)
	b.wakeHub(t, "w2", true)
	a.hook("SessionStart", "s-a", map[string]any{"source": "startup"})
	n := 0
	send := func(extra map[string]any) string {
		n++
		text := fmt.Sprintf("Question number %d?", n)
		req := map[string]any{"to": []string{"hub:w2"}, "subject": "s", "text": text, "idempotency_key": fmt.Sprintf("q%d", n)}
		for k, v := range extra {
			req[k] = v
		}
		a.send(t, "s-a", req)
		return text
	}
	reply, important := map[string]any{"reply_required": true}, map[string]any{"important": true}
	seen := []string{b.ocAsk("oc", "prompt", true), b.ocAsk("oc", "stop", false)}

	// Idle: a message that asks for a reply wakes, once, and the woken
	// turn's ask before its request gives it.
	run := b.ocOnce(t, "oc", "idle", 60)
	seen = append(seen, b.asking(t, "w2", openAtHub))
	first := send(reply)
	if w := wordOf(t, run); w != onceWaits {
		t.Fatalf("a question: %q", w)
	}
	if w := wordOf(t, b.ocOnce(t, "oc", "idle", 1)); w != onceNone {
		t.Fatalf("the same message again: %q", w)
	}
	given := b.ocAsk("oc", "context", false)
	if !strings.Contains(given, first) {
		t.Fatalf("the woken turn's ask: %q", given)
	}

	// In that turn nothing wakes; its end gives the message.
	run = b.ocOnce(t, "oc", "running", 2)
	seen = append(seen, b.asking(t, "w2", "the session is in a turn"))
	inTurn := send(important)
	if w := wordOf(t, run); w != onceNone {
		t.Fatalf("in a turn: %q", w)
	}
	if out := b.ocAsk("oc", "stop", false); !strings.Contains(out, inTurn) {
		t.Fatalf("the turn's end: %q", out)
	}

	// A plain message wakes nobody. The next asking says idle, as after a
	// turn that failed: an important one wakes.
	plain := send(nil)
	if w := wordOf(t, b.ocOnce(t, "oc", "idle", 2)); w != onceNone {
		t.Fatalf("a plain message: %q", w)
	}
	last := send(important)
	if w := wordOf(t, b.ocOnce(t, "oc", "idle", 60)); w != onceWaits {
		t.Fatalf("an important message: %q", w)
	}
	if out := b.ocAsk("oc", "context", false); strings.Count(out, plain) != 1 || strings.Count(out, last) != 1 {
		t.Fatalf("the second woken turn: %q", out)
	}
	b.ocAsk("oc", "stop", false)

	out := b.names(t, "wakes", "hub:w2")
	if strings.Count(out, "woke (wake ") != 2 || strings.Contains(out, "over the bound") {
		t.Fatalf("the record:\n%s", out)
	}

	// The rule of a session without a turn mark reads the waiter's state
	// file, which an OpenCode session does not have.
	if _, ok, err := waitstate.Read(b.w.root, "oc"); ok || err != nil {
		t.Fatalf("a state file of an OpenCode session: %v %v", ok, err)
	}
	for _, text := range append(seen, out, b.log.String()) {
		for _, s := range []string{g.alice, msgstore.KeyPrefix, msgstore.HandlePrefix, "aimem_user_", "Question number"} {
			if strings.Contains(strings.ToLower(text), strings.ToLower(s)) {
				t.Fatalf("an output or a log carries %q:\n%s", s, text)
			}
		}
	}
}

// TestHubWakeOpenCodeOff: with waking off nothing wakes and nothing is
// recorded.
func TestHubWakeOpenCodeOff(t *testing.T) {
	_, a, b := openCodePair(t)
	b.wakeHub(t, "w2", false)
	run := b.ocOnce(t, "oc", "idle", 2)
	b.asking(t, "w2", "waking is off")
	a.send(t, "s-a", map[string]any{"to": []string{"hub:w2"}, "subject": "s", "text": "t", "important": true, "idempotency_key": "k"})
	if w := wordOf(t, run); w != onceNone {
		t.Fatalf("waking off: %q", w)
	}
	if out := b.names(t, "wakes", "hub:w2"); !strings.Contains(out, "no wakes are recorded") {
		t.Fatalf("the record:\n%s", out)
	}
}

// TestHubWakeOpenCodeBound: over the bound no session is woken, and the
// record says so.
func TestHubWakeOpenCodeBound(t *testing.T) {
	_, a, b := openCodePair(t)
	b.setHubBound(t, "w2", 1)
	for i, want := range []string{onceWaits, onceNone} {
		a.send(t, "s-a", map[string]any{"to": []string{"hub:w2"}, "subject": "s", "text": "t", "important": true, "idempotency_key": fmt.Sprint(i)})
		if w := wordOf(t, b.ocOnce(t, "oc", "idle", 3)); w != want {
			t.Fatalf("message %d: %q, want %q", i+1, w, want)
		}
		b.ocAsk("oc", "context", false)
		b.ocAsk("oc", "stop", false)
	}
	if out := b.names(t, "wakes", "hub:w2"); strings.Count(out, "woke (wake 1)") != 1 || strings.Count(out, "over the bound") != 1 {
		t.Fatalf("the record:\n%s", out)
	}
}

// openCodePair is a Claude Code session s-a that holds hub:w1 and an idle
// OpenCode session oc that holds hub:w2 with waking on, on two machines.
func openCodePair(t *testing.T) (*hubNamesRig, *machine, *machine) {
	t.Helper()
	lockWaits(t, hangGuard)
	dialWithin(t, time.Minute)
	g := newHubNamesRig(t, nil)
	g.adminOK(t, "register", "w1", "--owner", "Alice", "--client", "claude-code", "--role", "r")
	g.adminOK(t, "register", "w2", "--owner", "Alice", "--client", "opencode", "--role", "r")
	a, b := newMachine(t, g, "w1", false), newMachine(t, g.otherRoot(t), "w2", false)
	b.wakeHub(t, "w2", true)
	a.hook("SessionStart", "s-a", map[string]any{"source": "startup"})
	b.ocAsk("oc", "prompt", true)
	b.ocAsk("oc", "stop", false)
	return g, a, b
}

func (m *machine) setHubBound(t *testing.T, name string, perHour int) {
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
	if _, err := db.SetHubWakeBound(b.Base, name, perHour, "test"); err != nil {
		t.Fatal(err)
	}
}

// TestHubWakeOpenCodeWithBothNames: with a local and a hub name one run waits
// for both, one wake is for both messages, and the woken turn gives both. A
// local name that another session holds does not keep the hub name from it.
func TestHubWakeOpenCodeWithBothNames(t *testing.T) {
	_, a, b := openCodePair(t)
	delete(b.w.env, "CLAUDE_PROJECT_DIR")
	for _, n := range []string{"loc", "other"} {
		b.names(t, "register", n, "--client", "opencode", "--role", "r")
	}
	b.names(t, "claim", "other", "--session", "s-other")
	b.w.env[msgstore.NameEnv] = "loc"
	db, err := msgstore.Open(b.w.root)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.SetWake("loc", true, "test"); err != nil {
		t.Fatal(err)
	}
	db.Close()
	mail := func(i int) {
		t.Helper()
		a.send(t, "s-a", map[string]any{"to": []string{"hub:w2"}, "subject": "s", "text": fmt.Sprintf("hub text %d", i), "important": true, "idempotency_key": fmt.Sprint(i)})
		code, body, err := b.call("POST", "/v1/messages", map[string]any{"name": "other", "session": "s-other", "to": []string{"loc"}, "subject": "s", "text": fmt.Sprintf("local text %d", i), "important": true, "idempotency_key": fmt.Sprint(i)})
		if err != nil || code != 200 {
			t.Fatalf("send: %d %s %v", code, body, err)
		}
	}
	b.ocAsk("oc", "prompt", true)
	b.ocAsk("oc", "stop", false)
	mail(1)
	if w := wordOf(t, b.ocOnce(t, "oc", "idle", 60)); w != onceWaits {
		t.Fatalf("both messages: %q", w)
	}
	// The plugin asks again before the woken turn's first ask, and says that
	// the session runs: no second wake for the other name.
	if w := wordOf(t, b.ocOnce(t, "oc", "running", 1)); w != onceNone {
		t.Fatalf("before the woken turn's first ask: %q", w)
	}
	if out := b.ocAsk("oc", "context", false); !strings.Contains(out, "hub text 1") || !strings.Contains(out, "local text 1") {
		t.Fatalf("the woken turn: %q", out)
	}
	b.ocAsk("oc", "stop", false)
	if w := wordOf(t, b.ocOnce(t, "oc", "idle", 1)); w != onceNone {
		t.Fatalf("after the woken turn: %q", w)
	}

	b.names(t, "claim", "loc", "--session", "s-new", "--take-over")
	if out := b.ocAsk("oc", "prompt", false); !strings.Contains(out, "gets no messages") {
		t.Fatalf("the prompt after the local name was taken over: %q", out)
	}
	b.ocAsk("oc", "stop", false)
	mail(2)
	if w := wordOf(t, b.ocOnce(t, "oc", "idle", 60)); w != onceWaits {
		t.Fatalf("the hub name beside a lost local one: %q", w)
	}
	if out := b.ocAsk("oc", "context", false); !strings.Contains(out, "hub text 2") || strings.Contains(out, "local text 2") {
		t.Fatalf("the woken turn of the hub name alone: %q", out)
	}
}

// TestOnceWithoutTheHubClaim: a session that does not hold the hub name is
// refused with no request open, and `aimem names wakes` says that nothing
// waits for it.
func TestOnceWithoutTheHubClaim(t *testing.T) {
	_, _, b := openCodePair(t)
	if w := wordOf(t, b.ocOnce(t, "another", "idle", 60)); w != onceRefused {
		t.Fatalf("%q", w)
	}
	b.asking(t, "w2", "no idle session of this machine waits")
}

// TestHubWakeOpenCodeWithoutTheHub: a hub that has no wait, and one that
// takes the request and never answers it, wake nobody; the command says so,
// and the run ends with an answer.
func TestHubWakeOpenCodeWithoutTheHub(t *testing.T) {
	for _, c := range []struct {
		name, says string
		handler    http.HandlerFunc
	}{
		{"an old hub", "this hub's release cannot wake", func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusForbidden)
			fmt.Fprint(w, `{"error":"ordinary token is not authorized for this endpoint"}`)
		}},
		{"a silent hub", openAtHub, func(w http.ResponseWriter, r *http.Request) {
			io.Copy(io.Discard, r.Body)
			<-r.Context().Done()
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			lockWaits(t, hangGuard)
			g := newHubNamesRig(t, func(h http.Handler) http.Handler {
				return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if strings.HasSuffix(r.URL.Path, "/messages/wait") {
						c.handler(w, r)
						return
					}
					h.ServeHTTP(w, r)
				})
			})
			g.adminOK(t, "register", "w1", "--owner", "Alice", "--client", "opencode", "--role", "r")
			m := newMachine(t, g, "w1", false)
			m.wakeHub(t, "w1", true)
			m.ocAsk("oc", "prompt", true)
			m.ocAsk("oc", "stop", false)
			run := m.ocOnce(t, "oc", "idle", 3)
			m.asking(t, "w1", c.says)
			if w := wordOf(t, run); w != onceNone {
				t.Fatalf("%q", w)
			}
		})
	}
}

// TestLabelledStartMarksTheHubTurn: a prompt that OpenCode's plugin asks as
// a start marks the hub name's session in a turn while a request of its
// waiter is open, and an unlabelled start does not.
func TestLabelledStartMarksTheHubTurn(t *testing.T) {
	_, _, b := openCodePair(t)
	run := b.ocOnce(t, "oc", "idle", 60)
	b.asking(t, "w2", openAtHub)
	b.hook("SessionStart", "oc", map[string]any{"source": "compact"})
	b.asking(t, "w2", openAtHub)
	b.ocAsk("oc", "prompt", true)
	b.asking(t, "w2", "the session is in a turn")
	b.ocAsk("oc", "stop", false)
	b.asking(t, "w2", openAtHub)
	select {
	case w := <-run:
		t.Fatalf("the request ended: %q", w)
	default:
	}
}

// TestWakesWithAnOldServiceSaysSo: where the local name is waited for alone
// because the service has no route for hub names, `aimem names wakes hub:w2`
// says that the hub name is not served.
func TestWakesWithAnOldServiceSaysSo(t *testing.T) {
	_, _, b := openCodePair(t)
	old := func(string, string, any) (int, []byte, error) { return 404, []byte("404 page not found\n"), nil }
	err := runNames([]string{"wakes", "hub:w2"}, namesEnv{call: old, root: b.w.root, dir: b.w.checkout, getenv: func(string) string { return "" }, out: io.Discard})
	if err == nil || !strings.Contains(err.Error(), "cannot wake for a hub name yet: upgrade it") {
		t.Fatalf("%v", err)
	}
}
