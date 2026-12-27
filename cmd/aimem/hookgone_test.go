package main

// A delivery point whose hook is gone settles nothing. The hook is the real
// `aimem deliver` in a process of its own, killed as a client kills it, over
// a real socket; the service, the store and the hub are the real code. What
// a process cannot be timed to is in TestDeliverForAHookThatIsGone
// (internal/msgstore) and TestPointOfAHookThatIsGone (internal/hubchan).

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"aimem/internal/msgstore"
	"aimem/internal/procid/procidtest"
)

// gate stops one request of a server: before its work or after it, with the
// answer not sent yet.
type gate struct {
	after   bool
	reached chan struct{}
	wait    chan struct{}
	once    sync.Once
}

func newGate(t *testing.T, after bool) *gate {
	g := &gate{after: after, reached: make(chan struct{}), wait: make(chan struct{})}
	t.Cleanup(g.open) // a failed test leaves no request behind
	return g
}

func (g *gate) open() { g.once.Do(func() { close(g.wait) }) }

// through serves r by h, held at g, and gives the answer to w.
func (g *gate) through(h http.Handler, w http.ResponseWriter, r *http.Request) {
	hold := func() { close(g.reached); <-g.wait }
	if !g.after {
		hold()
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, r)
	if g.after {
		hold()
	}
	w.WriteHeader(rec.Code)
	w.Write(rec.Body.Bytes())
}

func seen(t *testing.T, ch <-chan struct{}, what string) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(hangGuard):
		t.Fatalf("not seen: %s", what)
	}
}

// goneWorld is a formerWorld whose service a hook process reaches through a
// socket of this test, and whose hub can hold one fetch.
type goneWorld struct {
	*formerWorld
	hubGate atomic.Pointer[gate] // the next fetch at the hub
	svcGate atomic.Pointer[gate] // the next delivery request at the service
	arrived chan struct{}        // a delivery request reached the service
	gone    chan struct{}        // the service saw that request's connection end
	served  chan struct{}        // the service finished that request
	sock    string
}

func newGoneWorld(t *testing.T, hub bool) *goneWorld {
	t.Helper()
	g := &goneWorld{arrived: make(chan struct{}, 9), gone: make(chan struct{}, 9), served: make(chan struct{}, 9)}
	f := &formerWorld{t: t, hub: hub, client: procidtest.Start(t, "claude")}
	if hub {
		f.g, f.m, f.other = startHubBehind(t, func(h http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == fetchPathForTest {
					if hold := g.hubGate.Swap(nil); hold != nil {
						hold.through(h, w, r)
						return
					}
				}
				h.ServeHTTP(w, r)
			})
		})
		f.w = f.m.w
	} else {
		f.w = startWorld(t)
	}
	armWait(t, time.Millisecond)
	f.runs(f.client.Process)
	g.formerWorld = f
	g.listen()
	return g
}

// listen serves the world's service on a socket of its own.
func (g *goneWorld) listen() {
	t := g.t
	h := g.w.srv.LocalHandler()
	g.sock = filepath.Join(os.TempDir(), fmt.Sprintf("aimem-gone-%d.sock", os.Getpid()))
	os.Remove(g.sock)
	ln, err := net.Listen("unix", g.sock)
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		point := strings.HasPrefix(r.URL.Path, "/v1/hub-channel/points/")
		if !point && r.URL.Path != "/v1/messages/deliver" {
			h.ServeHTTP(w, r)
			return
		}
		// The body is read to its end, as the service reads it, so that the
		// request's context ends with the hook from here on.
		raw, _ := io.ReadAll(r.Body)
		if point {
			// The hook's client process is the test's stand-in.
			var body map[string]any
			json.Unmarshal(raw, &body)
			body["pid"] = g.client.Process.PID
			raw, _ = json.Marshal(body)
		}
		r.Body, r.ContentLength = io.NopCloser(bytes.NewReader(raw)), int64(len(raw))
		done := make(chan struct{})
		var once sync.Once
		gone := func() { once.Do(func() { g.gone <- struct{}{} }) }
		go func() {
			select {
			case <-r.Context().Done():
				gone()
			case <-done:
			}
		}()
		g.arrived <- struct{}{}
		if hold := g.svcGate.Swap(nil); hold != nil {
			hold.through(h, w, r)
		} else {
			h.ServeHTTP(w, r)
		}
		if r.Context().Err() != nil {
			gone() // the goroutine may find both channels ready
		} else {
			close(done)
		}
		g.served <- struct{}{}
	})}
	go srv.Serve(ln)
	t.Cleanup(func() { srv.Close(); os.Remove(g.sock) })
}

// hookProc is a hook as a process.
type hookProc struct {
	cmd *exec.Cmd
	out bytes.Buffer
	in  io.WriteCloser
}

func (g *goneWorld) spawn(event, session, name string, whole bool) *hookProc {
	g.t.Helper()
	p := &hookProc{cmd: hookProcess("")}
	p.cmd.Stdin = nil
	in, err := p.cmd.StdinPipe()
	if err != nil {
		g.t.Fatal(err)
	}
	p.in = in
	p.cmd.Dir, p.cmd.Stdout = g.w.checkout, &p.out
	p.cmd.Env = append(g.w.hookProcessEnv("deliver", name), "AIMEM_TEST_SOCKET="+g.sock)
	if err := p.cmd.Start(); err != nil {
		g.t.Fatal(err)
	}
	g.t.Cleanup(func() { p.cmd.Process.Kill() })
	raw, _ := json.Marshal(map[string]any{"hook_event_name": event, "source": "resume", "session_id": session, "cwd": g.w.checkout})
	if !whole {
		raw = raw[:len(raw)-1]
	}
	in.Write(raw)
	return p
}

func (g *goneWorld) localName() string {
	if g.hub {
		return ""
	}
	return "b"
}

// kill ends the hook as a client does. The service has seen it when asked is
// set: the hook's request had reached it.
func (g *goneWorld) kill(p *hookProc, asked bool) {
	g.t.Helper()
	if err := p.cmd.Process.Kill(); err != nil {
		g.t.Fatal(err)
	}
	p.cmd.Wait()
	if p.out.Len() > 0 {
		g.t.Fatalf("the killed hook had printed %q", p.out.String())
	}
	if asked {
		seen(g.t, g.gone, "the end of the request's context")
	}
}

// status is the message's status for the name, as its store has it.
func (g *goneWorld) status(text string) string {
	g.t.Helper()
	root, file, name := g.w.root, "messages.db", "b"
	if g.hub && !strings.HasPrefix(text, "local ") {
		root, file, name = g.g.reg.Root(), "hub.db", "w1"
	}
	db := openMessages(g.t, root, file)
	defer db.Close()
	var s string
	if err := db.QueryRow(`SELECT r.status FROM recipients r JOIN messages m ON m.conv = r.conv AND m.seq = r.seq WHERE m.body = ? AND r.name = ?`, text, name).Scan(&s); err != nil {
		g.t.Fatal(err)
	}
	return s
}

func openMessages(t *testing.T, root, file string) *sql.DB {
	t.Helper()
	found := ""
	filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
		if err == nil && d.Name() == file {
			found = p
		}
		return nil
	})
	if found == "" {
		t.Fatalf("no %s under the root", file)
	}
	db, err := sql.Open("sqlite", "file:"+filepath.ToSlash(found)+"?_txlock=immediate&_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatal(err)
	}
	db.SetMaxOpenConns(1)
	return db
}

// question sends the name a message that asks for a reply.
func (g *goneWorld) question() string {
	g.t.Helper()
	g.sent++
	text := fmt.Sprintf("question %d.", g.sent)
	body := map[string]any{"subject": "q", "text": text, "reply_required": true, "idempotency_key": text}
	if g.hub {
		body["to"] = []string{"hub:w1"}
		g.other.send(g.t, "so", body)
		return text
	}
	body["to"] = []string{"b"}
	if code, out := g.w.send("a", body); code != 200 {
		g.t.Fatalf("send: %d %s", code, out)
	}
	return text
}

// lateOnce checks that the points after the kill give each of texts exactly
// once, at session's next prompt.
func (g *goneWorld) lateOnce(session string, texts ...string) {
	g.t.Helper()
	g.given(session, 1, texts)
}

// given checks that session's next prompt gives each of texts n times, and
// that no later point gives it.
func (g *goneWorld) given(session string, n int, texts []string) {
	g.t.Helper()
	prompt := g.prompt(session)
	later := g.stop(session) + g.prompt(session) + g.start("S9") + g.prompt("S9")
	for _, text := range texts {
		if got := strings.Count(prompt, "| "+text); got != n {
			g.t.Fatalf("the next prompt gave %q %d times, want %d: %q", text, got, n, prompt)
		}
		if strings.Contains(later, "| "+text) {
			g.t.Fatalf("a later point gave %q again: %q", text, later)
		}
	}
}

// holdLock keeps what a point of the name waits for: the hub name's lock,
// by an earlier point whose fetch the hub has not answered yet, or the local
// store's write lock. It gives the release.
func (g *goneWorld) holdLock(session string) (release func()) {
	g.t.Helper()
	if !g.hub {
		db := openMessages(g.t, g.w.root, "messages.db")
		tx, err := db.Begin()
		if err != nil {
			g.t.Fatal(err)
		}
		return func() { tx.Rollback(); db.Close() }
	}
	hold := newGate(g.t, true)
	g.hubGate.Store(hold)
	done := make(chan struct{})
	go func() { g.stop(session); close(done) }()
	seen(g.t, hold.reached, "the earlier point's fetch at the hub")
	return func() { hold.open(); <-done }
}

// eachPoint runs for a local and a hub name at each point that gives
// messages: event is the client's.
func eachPoint(t *testing.T, run func(t *testing.T, hub bool, event string)) {
	for _, event := range []string{"SessionStart", "UserPromptSubmit", "Stop"} {
		t.Run(event, func(t *testing.T) {
			eachName(t, func(t *testing.T, hub bool) { run(t, hub, event) })
		})
	}
}

// The hook is killed before it has asked: its input is not complete.
func TestHookGoneBeforeTheRequest(t *testing.T) {
	eachPoint(t, func(t *testing.T, hub bool, event string) {
		g := newGoneWorld(t, hub)
		g.start("S1")
		texts := []string{g.mail(), g.question()}
		g.kill(g.spawn(event, "S1", g.localName(), false), false)
		if len(g.arrived) != 0 {
			t.Fatal("the hook asked")
		}
		g.lateOnce("S1", texts...)
	})
}

// The hook is killed while its request waits for the lock: the hub name's
// own, or the local store's write lock.
func TestHookGoneInTheLock(t *testing.T) {
	eachPoint(t, func(t *testing.T, hub bool, event string) {
		g := newGoneWorld(t, hub)
		g.start("S1")
		var texts []string
		if !hub { // the store's lock would hold the send too
			texts = []string{g.mail(), g.question()}
		}
		hold := newGate(t, false)
		if !hub { // the start's claim is made before the lock is taken
			g.svcGate.Store(hold)
		}
		var release func()
		if hub {
			release = g.holdLock("S1")
			texts = []string{g.mail(), g.question()}
		}
		p := g.spawn(event, "S1", g.localName(), true)
		seen(t, g.arrived, "the hook's request")
		if !hub {
			release = g.holdLock("S1")
			hold.open()
		}
		time.Sleep(200 * time.Millisecond) // into the wait; the outcome is the same without it
		g.kill(p, true)
		release()
		seen(t, g.served, "the end of the dead hook's request")
		for _, text := range texts {
			if s := g.status(text); s != "accepted" {
				t.Fatalf("%q is %s", text, s)
			}
		}
		g.holds("S1")
		g.lateOnce("S1", texts...)
	})
}

// The hook is killed after its fetch was sent, while the service works on
// it: for a hub name before and after the hub has marked the messages.
func TestHookGoneAfterTheFetch(t *testing.T) {
	for _, marked := range []bool{false, true} {
		t.Run(map[bool]string{false: "nothing marked yet", true: "marked at the hub"}[marked], func(t *testing.T) {
			eachPoint(t, func(t *testing.T, hub bool, event string) {
				if marked && !hub {
					t.Skip("a local delivery is marked in the service's own transaction (TestDeliverForAHookThatIsGone)")
				}
				g := newGoneWorld(t, hub)
				g.start("S1")
				texts := []string{g.mail(), g.question()}
				hold := newGate(t, marked)
				if hub {
					g.hubGate.Store(hold)
				} else {
					g.svcGate.Store(hold)
				}
				p := g.spawn(event, "S1", g.localName(), true)
				seen(t, hold.reached, "the fetch")
				g.kill(p, true)
				hold.open()
				seen(t, g.served, "the end of the dead hook's request")
				if !hub {
					for _, text := range texts {
						if s := g.status(text); s != "accepted" {
							t.Fatalf("%q is %s", text, s)
						}
					}
				}
				g.lateOnce("S1", texts...)
			})
		})
	}
}

// Two prompts in a row are killed while the hub works on their fetch, with a
// newer message between them. The third prompt gives the first message, and
// that turn's end the newer one, each once.
func TestTwoPromptsGoneInARow(t *testing.T) {
	g := newGoneWorld(t, true)
	g.start("S1")
	first := g.mail()
	kill := func() {
		hold := newGate(t, true)
		g.hubGate.Store(hold)
		p := g.spawn("UserPromptSubmit", "S1", "", true)
		seen(t, hold.reached, "the fetch, marked at the hub")
		g.kill(p, true)
		hold.open()
		seen(t, g.served, "the end of the dead hook's request")
	}
	kill()
	second := g.mail()
	kill()
	prompt, stop, later := g.prompt("S1"), g.stop("S1"), g.prompt("S1")+g.stop("S1")
	if strings.Count(prompt, "| "+first) != 1 || strings.Contains(prompt, second) {
		t.Fatalf("the prompt: %q", prompt)
	}
	if strings.Count(stop, "| "+second) != 1 || strings.Contains(stop, "| "+first) {
		t.Fatalf("the turn's end: %q", stop)
	}
	if strings.Contains(later, first) || strings.Contains(later, second) {
		t.Fatalf("given again: %q", later)
	}
}

// What the hub says of a repeat's text, which goes alone: that turn's end
// brings back the question it gave, whose text is above in this turn, with
// the newer one in whole. After it nothing comes back.
func TestTheTurnAfterARepeat(t *testing.T) {
	f := newFormerWorld(t, true)
	ask := func(text string) string {
		f.other.send(t, "so", map[string]any{"to": []string{"hub:w1"}, "subject": text, "text": text, "reply_required": true, "idempotency_key": text})
		return text
	}
	const above = "earlier in this turn, and it has no reply from you yet; its text is above."
	f.start("S1")
	first := ask("question one")
	f.drop.Store(true)
	f.prompt("S1") // marked at the hub, its answer lost
	second := ask("question two")
	if out := f.prompt("S1"); strings.Count(out, "| "+first) != 1 || strings.Contains(out, second) || strings.Contains(out, above) {
		t.Fatalf("the prompt: %q", out)
	}
	out := f.stop("S1")
	if strings.Contains(out, "| "+first) || strings.Count(out, "subject: "+first) != 1 || strings.Count(out, above) != 1 || strings.Count(out, "| "+second) != 1 {
		t.Fatalf("the turn's end: %q", out)
	}
	if out := f.stop("S1") + f.prompt("S1") + f.stop("S1"); strings.Contains(out, first) || strings.Contains(out, second) {
		t.Fatalf("later: %q", out)
	}
}

// The window that stays open: the service has settled the delivery, and the
// hook is killed before the client has its output. The text is lost, as
// before, and find reads it.
func TestHookGoneAfterTheAnswer(t *testing.T) {
	eachName(t, func(t *testing.T, hub bool) {
		g := newGoneWorld(t, hub)
		g.start("S1")
		text := g.mail()
		hold := newGate(t, true)
		g.svcGate.Store(hold)
		p := g.spawn("UserPromptSubmit", "S1", g.localName(), true)
		seen(t, hold.reached, "the settled delivery")
		g.kill(p, true)
		hold.open()
		seen(t, g.served, "the end of the dead hook's request")
		if s := g.status(text); s != "read" {
			t.Fatalf("the message is %s", s)
		}
		g.given("S1", 0, []string{text})
	})
}

// An open state, documented as it is today and not wanted: in a checkout
// with a local and a hub name the hook holds the local answer while the hub
// is asked. Killed in that wait it loses the local message, whose own
// request had ended; the hub's comes at the next point.
func TestHookGoneWithTheLocalAnswerInHand(t *testing.T) {
	g := newGoneWorld(t, true)
	for _, args := range [][]string{{"register", "a", "--client", "claude-code", "--role", "test a"},
		{"register", "b", "--client", "claude-code", "--role", "test b"}, {"claim", "a", "--session", "s-a"}} {
		g.m.names(t, args...)
	}
	g.w.env[msgstore.NameEnv] = "b"
	g.start("S1")
	const local = "local text."
	code, out, _ := g.m.call(http.MethodPost, "/v1/messages", map[string]any{"name": "a", "session": "s-a", "to": []string{"b"}, "subject": "s", "text": local, "important": true, "idempotency_key": "l"})
	if code != 200 {
		t.Fatalf("send: %d %s", code, out)
	}
	hubText := g.mail()
	hold := newGate(t, false)
	g.hubGate.Store(hold)
	p := g.spawn("UserPromptSubmit", "S1", "b", true)
	seen(t, hold.reached, "the fetch at the hub")
	seen(t, g.served, "the end of the local delivery's request")
	g.kill(p, true)
	hold.open()
	seen(t, g.served, "the end of the hub point's request")
	if s := g.status(local); s != "read" {
		t.Fatalf("the local message is %s", s)
	}
	out2 := g.prompt("S1")
	if strings.Contains(out2, "| "+local) || strings.Count(out2, "| "+hubText) != 1 {
		t.Fatalf("the next prompt: %q", out2)
	}
}

// The next session of the same client starts at each moment around the dead
// prompt's request. It keeps the name, and gets the message exactly once.
func TestHookGoneAndTheNextStart(t *testing.T) {
	for _, ended := range []bool{false, true} { // the former session's end arrives, or is lost
		for _, when := range []string{"before the request is handled", "while it waits for the lock", "while its fetch is out", "after it"} {
			t.Run(fmt.Sprintf("%s, end arrives %v", when, ended), func(t *testing.T) {
				eachName(t, func(t *testing.T, hub bool) {
					g := newGoneWorld(t, hub)
					g.start("S1")
					next := func() string {
						if ended {
							g.end("S1")
						}
						return g.start("S2")
					}
					hold, text, out := newGate(t, false), "", ""
					switch when {
					case "while it waits for the lock":
						if !hub {
							t.Skip("a local request that waits is handled before S2's start or after it: the first and the last case")
						}
						release := g.holdLock("S1")
						text = g.mail()
						p := g.spawn("UserPromptSubmit", "S1", "", true)
						seen(t, g.arrived, "the prompt's request")
						g.kill(p, true)
						started := make(chan string, 1)
						go func() { started <- next() }()
						release()
						seen(t, g.served, "the end of the dead hook's request")
						out = <-started
					case "while its fetch is out":
						if !hub {
							t.Skip("a local delivery has no fetch")
						}
						text = g.mail()
						g.hubGate.Store(hold)
						p := g.spawn("UserPromptSubmit", "S1", "", true)
						seen(t, hold.reached, "the fetch at the hub")
						g.kill(p, true)
						started := make(chan string, 1)
						go func() { started <- next() }()
						time.Sleep(100 * time.Millisecond) // into the lock; the outcome is the same without it
						hold.open()
						seen(t, g.served, "the end of the dead hook's request")
						out = <-started
					default:
						text = g.mail()
						g.svcGate.Store(hold)
						p := g.spawn("UserPromptSubmit", "S1", g.localName(), true)
						seen(t, hold.reached, "the prompt's request")
						g.kill(p, true)
						if when == "after it" {
							hold.open()
							seen(t, g.served, "the end of the dead hook's request")
							out = next()
						} else {
							out = next()
							hold.open()
							seen(t, g.served, "the end of the dead hook's request")
						}
					}
					if when != "while its fetch is out" { // there its fetch keeps the name until S2's prompt
						g.holds("S2")
					}
					out += g.prompt("S2")
					g.holds("S2")
					out += g.stop("S2") + g.prompt("S2")
					if n := strings.Count(out, "| "+text); n != 1 {
						t.Fatalf("the message was given %d times: %q", n, out)
					}
				})
			})
		}
	}
}

// A start whose hook is gone still claims a hub name whose last session's
// client is gone, as before: only a start does, so the session's next prompt
// would otherwise stay without the name and the message.
func TestHookGoneAtAStartStillClaims(t *testing.T) {
	g := newGoneWorld(t, true)
	old := procidtest.Start(t, "claude")
	g.runs(old.Process)
	g.start("S1")
	old.Stop()
	g.runs(g.client.Process)
	text := g.mail()
	hold := newGate(t, false)
	g.svcGate.Store(hold)
	p := g.spawn("SessionStart", "S2", "", true)
	seen(t, hold.reached, "the start's request")
	g.kill(p, true)
	hold.open()
	seen(t, g.served, "the end of the dead hook's request")
	g.holds("S2")
	g.lateOnce("S2", text)
}

// A critical message, which only a local name takes, keeps its text for the
// next point, after a tool call as at a prompt.
func TestHookGoneWithACriticalMessage(t *testing.T) {
	for _, event := range []string{"UserPromptSubmit", "PostToolBatch"} {
		t.Run(event, func(t *testing.T) {
			g := newGoneWorld(t, false)
			g.start("S1")
			const text = "critical text."
			g.w.critical(text)
			hold := newGate(t, false)
			g.svcGate.Store(hold)
			p := g.spawn(event, "S1", "b", true)
			seen(t, hold.reached, "the hook's request")
			g.kill(p, true)
			hold.open()
			seen(t, g.served, "the end of the dead hook's request")
			if s := g.status(text); s != "accepted" {
				t.Fatalf("the message is %s", s)
			}
			if out := g.hook(event, "S1"); strings.Count(out, "| "+text) != 1 {
				t.Fatalf("the next point: %q", out)
			}
		})
	}
}
