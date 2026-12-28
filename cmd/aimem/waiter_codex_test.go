package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"aimem/internal/codexapp"
	"aimem/internal/codexapp/codexapptest"
	"aimem/internal/msgstore"
	"aimem/internal/procid"
	"aimem/internal/waitstate"
)

// codexWorld is a waiter world whose session S1 runs under Codex: no
// Claude Code variable, a host named codex, and a fake control socket in
// the Codex home its transcript lives under.
type codexWorld struct {
	*namesWorld
	fake *codexapptest.Server
	home string
}

func newCodexWorld(t *testing.T) *codexWorld {
	t.Helper()
	w := waiterWorld(t, true)
	delete(w.env, "CLAUDE_CODE_ENTRYPOINT")
	delete(w.env, "CLAUDE_PROJECT_DIR")
	home, err := os.MkdirTemp("", "cxh")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(home) })
	sock := codexSocket(home)
	if err := os.MkdirAll(filepath.Dir(sock), 0o700); err != nil {
		t.Fatal(err)
	}
	dialWithin(t, time.Minute)
	fake := codexapptest.NewAt(t, sock)
	fake.SetUserAgent("someclient/" + observedCodex[0] + " (x)")
	return &codexWorld{namesWorld: w, fake: fake, home: home}
}

// dialWithin gives each use of the app server's socket d: an app server
// the machine paused still answers within it.
func dialWithin(t *testing.T, d time.Duration) {
	old := codexDial
	codexDial = func(socket string) (codexConn, string, error) {
		c, err := codexapp.Dial(socket, version, time.Now().Add(d))
		if err != nil {
			return nil, "", err
		}
		return c, c.Version, nil
	}
	t.Cleanup(func() { codexDial = old })
}

func (c *codexWorld) stop() waiterEnv {
	env := c.waiter("Stop", "S1", map[string]any{
		"cwd":             c.checkout,
		"transcript_path": filepath.Join(c.home, "sessions", "2026", "12", "08", "rollout.jsonl"),
	})
	env.hostName = func() string { return "codex" }
	env.checkSocket = func(string) error { return nil }
	return env
}

func (c *codexWorld) stopLife(life time.Duration) waiterEnv {
	env := c.stop()
	env.life = life
	return env
}

type codexAnswer struct {
	wake   bool
	target *codexTarget
}

func armedCodex(env waiterEnv) <-chan codexAnswer {
	ch := make(chan codexAnswer, 1)
	go func() { w, t := runWaiterFor(env); ch <- codexAnswer{w, t} }()
	return ch
}

func (c *codexWorld) status() codexStatus {
	c.t.Helper()
	b, err := os.ReadFile(codexStatusPath(c.root, c.home))
	if err != nil {
		c.t.Fatal(err)
	}
	var s codexStatus
	if err := json.Unmarshal(b, &s); err != nil {
		c.t.Fatal(err)
	}
	return s
}

func waitFor(t *testing.T, ch <-chan codexAnswer) codexAnswer {
	t.Helper()
	select {
	case a := <-ch:
		return a
	case <-time.After(hangGuard):
		t.Fatal("the waiter gave no answer")
	}
	return codexAnswer{}
}

// Rows 6 and 7: an idle Codex session is armed, and an important message
// wakes it with a turn carrying the fixed line in its own thread; the
// waiter uses only the three calls on the socket.
func TestCodexWaiterWakesWithATurn(t *testing.T) {
	c := newCodexWorld(t)
	env := c.stop()
	ch := armedCodex(env)
	c.armedAt("S1", "")
	s, _, _ := waitstate.Read(c.root, "S1")
	if s.Client != "codex" || s.CodexStatus != "" {
		t.Fatalf("state: client %q, Codex status at arming %q", s.Client, s.CodexStatus)
	}
	time.Sleep(testSettle)
	c.mail(true, "wake text")
	a := waitFor(t, ch)
	if !a.wake || a.target == nil || a.target.thread != "S1" {
		t.Fatalf("answer %+v", a)
	}
	codexWake(env, a.target)
	reqs := c.fake.Requests()
	var turns []codexapptest.Request
	for _, r := range reqs {
		if !slices.Contains([]string{"initialize", "initialized", "thread/read", "turn/start"}, r.Method) {
			t.Errorf("a call outside the bound: %s", r.Method)
		}
		if r.Method == "turn/start" {
			turns = append(turns, r)
		}
	}
	if len(turns) != 1 || turns[0].Params["threadId"] != "S1" ||
		!strings.Contains(string(mustJSON(t, turns[0].Params["input"])), waiterLine) {
		t.Fatalf("turns %+v", turns)
	}
	if st := c.status(); st.Reason != "" {
		t.Fatalf("status after a wake: %+v", st)
	}
}

func mustJSON(t *testing.T, v any) []byte {
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// Row 8: Codex says a turn runs when the wake comes: no turn is started,
// and the wake is owed to that turn's end.
func TestCodexWaiterActiveOwes(t *testing.T) {
	c := newCodexWorld(t)
	env := c.stop()
	ch := armedCodex(env)
	c.armedAt("S1", "")
	time.Sleep(testSettle)
	c.mail(true, "wake text")
	a := waitFor(t, ch)
	if !a.wake {
		t.Fatal("no wake")
	}
	// The known "type" says active; a renamed "Type" beside it is ignored.
	c.fake.SetRaw("thread/read", `{"thread":{"id":"S1","status":{"type":"active","Type":"idle"}}}`)
	codexWake(env, a.target)
	if slices.Contains(c.fake.Methods(), "turn/start") {
		t.Fatal("a turn was started in an active thread")
	}
	s, _, _ := waitstate.Read(c.root, "S1")
	if s.OwedAt.IsZero() || s.CodexStatus != codexapp.Active {
		t.Fatalf("state after an active thread: owed %v, status %q", s.OwedAt, s.CodexStatus)
	}
}

// What cannot be woken is not armed, starts no turn, and is recorded once
// in the status file, which names the reason.
func TestCodexWaiterRefusals(t *testing.T) {
	for _, tc := range []struct {
		name   string
		set    func(c *codexWorld, env *waiterEnv)
		reason string
	}{
		{"an error answer", func(c *codexWorld, _ *waiterEnv) { c.fake.SetStatus("") }, "could not be read"},
		{"an unknown status type", func(c *codexWorld, _ *waiterEnv) {
			c.fake.SetRaw("thread/read", `{"thread":{"id":"S1","status":{"type":"sleeping"}}}`)
		}, "a form aimem does not know"},
		{"a renamed field", func(c *codexWorld, _ *waiterEnv) {
			c.fake.SetRaw("thread/read", `{"thread":{"id":"S1","state":{"type":"idle"}}}`)
		}, "a form aimem does not know"},
		{"a refused initialize", func(c *codexWorld, _ *waiterEnv) { c.fake.Refuse("initialize") }, "did not answer"},
		{"a socket not the user's", func(_ *codexWorld, env *waiterEnv) {
			env.checkSocket = func(string) error { return os.ErrPermission }
		}, "permission"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := newCodexWorld(t)
			for i := range 2 {
				env := c.stop()
				tc.set(c, &env)
				if a := waitFor(t, armedCodex(env)); a.wake {
					t.Fatal("woken")
				}
				if s, _, _ := waitstate.Read(c.root, "S1"); s.Token != "" {
					t.Fatal("armed")
				}
				st := c.status()
				if !strings.Contains(st.Reason, tc.reason) {
					t.Fatalf("reason %q, want %q", st.Reason, tc.reason)
				}
				if i == 0 {
					first := st.At
					time.Sleep(20 * time.Millisecond)
					defer func() {
						if c.status().At != first {
							t.Error("the same reason was recorded twice")
						}
					}()
				}
			}
			if slices.Contains(c.fake.Methods(), "turn/start") {
				t.Fatal("a turn was started")
			}
			var out bytes.Buffer
			printCodexStatus(&out, c.root)
			if !strings.Contains(out.String(), "wakes nothing since") || !strings.Contains(out.String(), tc.reason) ||
				tc.name != "a socket not the user's" && tc.name != "a refused initialize" && !strings.Contains(out.String(), "app server "+observedCodex[0]+", observed;") {
				t.Fatalf("names status line: %q", out.String())
			}
		})
	}
}

// A thread not loaded or in a system error is a fact about one session:
// not armed, and nothing recorded for the home, whose line keeps saying
// that its answers have the known form.
func TestCodexWaiterSessionFacts(t *testing.T) {
	for _, st := range []string{codexapp.NotLoaded, codexapp.SystemError} {
		c := newCodexWorld(t)
		if a := waitFor(t, armedCodex(c.stopLife(time.Second))); a.wake {
			t.Fatal("woken")
		}
		before := c.status()
		c.fake.SetStatus(st)
		if a := waitFor(t, armedCodex(c.stop())); a.wake || a.target != nil {
			t.Fatalf("%s: armed %+v", st, a)
		}
		if after := c.status(); after != before || after.Reason != "" {
			t.Fatalf("%s: the home's status changed: %+v", st, after)
		}
	}
}

// `aimem names list` says why a Codex session has no waiter, where the
// platform shows it, and keeps "-" elsewhere: the reason stands in the
// holder's own file, an earlier waiter that still runs is shown first, and
// an arming clears it.
func TestCodexNoWaiterReason(t *testing.T) {
	defer func(f func(procid.Process) procid.State) { checkProcess = f }(checkProcess)
	look := func(c *codexWorld) waiterLook {
		return waiterLooks(c.root, []msgstore.Name{{Name: "b", Holder: "S1"}})["b"]
	}
	for _, tc := range []struct {
		name string
		set  func(c *codexWorld, env *waiterEnv)
		want string
	}{
		{"not loaded", func(c *codexWorld, _ *waiterEnv) { c.fake.SetStatus(codexapp.NotLoaded) }, "none: not on Codex's shared app server"},
		{"system error", func(c *codexWorld, _ *waiterEnv) { c.fake.SetStatus(codexapp.SystemError) }, "none: Codex reports an error for this session"},
		{"an answer in another form", func(c *codexWorld, _ *waiterEnv) { c.fake.SetRaw("thread/read", `{}`) }, "none: Codex's control socket cannot be used (aimem names status NAME)"},
		{"a refused socket", func(_ *codexWorld, env *waiterEnv) {
			env.checkSocket = func(string) error { return os.ErrPermission }
		}, "none: Codex's control socket cannot be used (aimem names status NAME)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := newCodexWorld(t)
			env := c.stop()
			tc.set(c, &env)
			if a := waitFor(t, armedCodex(env)); a.wake || a.target != nil {
				t.Fatalf("armed: %+v", a)
			}
			got := look(c)
			if !showNoWaiter {
				if s, _, _ := waitstate.Read(c.root, "S1"); s.NoWaiter != "" || s.Name != "" || got.column() != "-" {
					t.Fatalf("this platform shows no reason: %+v %q", s, got.column())
				}
				return
			}
			if got.column() != tc.want {
				t.Fatalf("list: %q, want %q", got.column(), tc.want)
			}
			var out bytes.Buffer
			printWaiter(&out, got)
			if !strings.HasPrefix(out.String(), "waiter: "+tc.want+", session S1, client codex, since 2") {
				t.Fatalf("status: %q", out.String())
			}
			// Another session holds the name now: this file is not its reason.
			if l := waiterLooks(c.root, []msgstore.Name{{Name: "b", Holder: "S2"}})["b"]; l.column() != "-" {
				t.Fatalf("shown for another holder: %q", l.column())
			}

			// An earlier waiter of the session, still running, then gone.
			waitstate.Update(c.root, "S1", time.Second, func(s *waitstate.State, _ bool) bool {
				s.Token, s.PID, s.PIDStart, s.ArmedAt = "T", 7, "t7", time.Now()
				return true
			})
			for st, want := range map[procid.State]string{procid.Alive: "armed since ", procid.Unknown: "unknown", procid.Gone: tc.want} {
				checkProcess = func(procid.Process) procid.State { return st }
				if l := look(c); !strings.HasPrefix(l.column(), want) {
					t.Errorf("with a waiter in state %v: %q, want %q", st, l.column(), want)
				}
			}
		})
	}
	t.Run("an arming clears it", func(t *testing.T) {
		c := newCodexWorld(t)
		waitstate.Update(c.root, "S1", time.Second, func(s *waitstate.State, _ bool) bool {
			s.Session, s.Name, s.Client, s.NoWaiter, s.NoWaiterAt = "S1", "b", "codex", noWaiterSocket, time.Now()
			return true
		})
		waitFor(t, armedCodex(c.stopLife(time.Second)))
		if s, _, _ := waitstate.Read(c.root, "S1"); s.Token == "" || s.NoWaiter != "" || !s.NoWaiterAt.IsZero() {
			t.Fatalf("after an arming: %+v", s)
		}
	})
	t.Run("a word this aimem does not know", func(t *testing.T) {
		c := newCodexWorld(t)
		waitstate.Update(c.root, "S1", time.Second, func(s *waitstate.State, _ bool) bool {
			s.Name, s.NoWaiter = "b", "later-word"
			return true
		})
		if l := look(c); l.column() != "none" {
			t.Fatalf("%q", l.column())
		}
	})
}

// A failed arming ends an earlier waiter of the session that waits for
// another name, as an arming that works does: it finishes its open request
// and asks no more, and the file no longer calls its process the new
// name's waiter. One that waits for the same name goes on.
func TestCodexFailedArmingEndsAnotherNamesWaiter(t *testing.T) {
	defer func(f func(procid.Process) procid.State) { checkProcess = f }(checkProcess)
	checkProcess = func(procid.Process) procid.State { return procid.Alive }
	const reason = "none: not on Codex's shared app server"
	for _, tc := range []struct {
		name      string
		old, new  string // the local names bound at the two turn ends; "" is a hub name only
		hub, goes bool
		a, b      string // the list's column of a and b afterwards, where a reason is shown
	}{
		{"another local name", "a", "b", false, true, "-", reason},
		{"a hub name only, then a local name", "", "b", true, true, "-", reason},
		{"a local name, then a hub name only", "a", "", true, true, "-", "-"},
		{"the same local name", "b", "b", false, false, "-", "armed"},
		{"the same hub name only", "", "", true, false, "-", "-"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := newCodexWorld(t)
			if tc.hub {
				bindTestHub(t, c.root, c.checkout)
			}
			delete(c.env, msgstore.NameEnv)
			bind := func(n string) {
				if delete(c.env, msgstore.NameEnv); n != "" {
					c.env[msgstore.NameEnv] = n
				}
			}
			// The service of the first waiter: each request is answered
			// "nothing waits" when the test says so.
			asked, reply := make(chan struct{}, 8), make(chan struct{})
			wait := func(ctx context.Context, _ any) (int, []byte, error) {
				asked <- struct{}{}
				select {
				case <-reply:
					return 200, []byte(`{"waits":false}`), nil
				case <-ctx.Done():
					return 0, nil, ctx.Err()
				}
			}
			bind(tc.old)
			env := c.stop()
			env.self = procid.Process{PID: 7, Start: "t7"}
			env.wait, env.waitHub = wait, wait
			first := armedCodex(env)
			within(t, asked, "the first waiter did not ask")
			before, _, _ := waitstate.Read(c.root, "S1")

			bind(tc.new)
			c.fake.SetStatus(codexapp.NotLoaded)
			failed := c.stop()
			failed.waitHub = wait
			if a := waitFor(t, armedCodex(failed)); a.wake || a.target != nil {
				t.Fatalf("armed: %+v", a)
			}
			s, _, _ := waitstate.Read(c.root, "S1")
			if tc.goes != (s.Token == "" && s.PID == 0 && s.PIDStart == "") || !tc.goes && s.Token != before.Token {
				t.Fatalf("the file afterwards: %+v", s)
			}
			if tc.goes && s.ArmedAt.Before(before.ArmedAt) {
				t.Fatalf("a wake of the old waiter would not wait for this turn's end: %+v", s)
			}
			looks := waiterLooks(c.root, []msgstore.Name{{Name: "a", Holder: "S1"}, {Name: "b", Holder: "S1"}})
			for n, want := range map[string]string{"a": tc.a, "b": tc.b} {
				if want == reason && !showNoWaiter {
					want = "-"
				}
				list, _, _ := strings.Cut(looks[n].column(), " since ")
				status, _, _ := strings.Cut(holderWaiter(c.root, "S1", n).column(), " since ")
				if list != want || status != want {
					t.Errorf("%s: list %q, status %q, want %q", n, list, status, want)
				}
			}
			// Its open request ends: the old waiter asks again or leaves.
			reply <- struct{}{}
			if !tc.goes {
				within(t, asked, "the waiter for the same name asks no more")
				waitstate.Remove(c.root, "S1", hangGuard)
			}
			if a := waitFor(t, first); a.wake {
				t.Fatal("woken")
			}
			if len(asked) > 0 {
				t.Fatal("the old waiter asked again")
			}
		})
	}
}

func within(t *testing.T, ch <-chan struct{}, why string) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(hangGuard):
		t.Fatal(why)
	}
}

// A refusal is shown, and a later good arming replaces it: the line never
// shows a fault that has gone.
func TestCodexStatusRecovers(t *testing.T) {
	c := newCodexWorld(t)
	env := c.stop()
	env.checkSocket = func(string) error { return os.ErrPermission }
	waitFor(t, armedCodex(env))
	var out bytes.Buffer
	printCodexStatus(&out, c.root)
	if !strings.Contains(out.String(), "wakes nothing since") {
		t.Fatalf("after the refusal: %q", out.String())
	}
	waitFor(t, armedCodex(c.stopLife(time.Second)))
	out.Reset()
	printCodexStatus(&out, c.root)
	if !strings.Contains(out.String(), "app server "+observedCodex[0]+", observed; answers in the known form since") || strings.Contains(out.String(), "wakes nothing") {
		t.Fatalf("after a good arming: %q", out.String())
	}
}

// A version not on the list is woken on the form of its answers, and the
// status line says so.
func TestCodexWaiterOtherVersionOnTheForm(t *testing.T) {
	c := newCodexWorld(t)
	c.fake.SetUserAgent("someclient/0.181.0 (Linux; x86_64)")
	env := c.stop()
	ch := armedCodex(env)
	c.armedAt("S1", "")
	time.Sleep(testSettle)
	c.mail(true, "wake text")
	a := waitFor(t, ch)
	if !a.wake {
		t.Fatal("no wake")
	}
	codexWake(env, a.target)
	if !slices.Contains(c.fake.Methods(), "turn/start") {
		t.Fatal("no turn on a version of the known form")
	}
	var out bytes.Buffer
	printCodexStatus(&out, c.root)
	if !strings.Contains(out.String(), "app server 0.181.0, woken on the form; answers in the known form since") {
		t.Fatalf("status line %q", out.String())
	}
}

// turn/start's answer is checked after the fact. A refusal starts no turn:
// the wake is owed again and the turn idle. An answer in an unknown form
// may have started one, so that wake stays given. Both are recorded.
func TestCodexWaiterTurnStartAnswers(t *testing.T) {
	for _, refused := range []bool{true, false} {
		c := newCodexWorld(t)
		if refused {
			c.fake.Refuse("turn/start")
		} else {
			c.fake.SetRaw("turn/start", `{"started":true}`)
		}
		env := c.stop()
		ch := armedCodex(env)
		c.armedAt("S1", "")
		time.Sleep(testSettle)
		c.mail(true, "wake text")
		a := waitFor(t, ch)
		if !a.wake {
			t.Fatal("no wake")
		}
		codexWake(env, a.target)
		s, _, _ := waitstate.Read(c.root, "S1")
		if refused && (s.Turn != waitstate.Idle || s.OwedAt.IsZero()) {
			t.Fatalf("refused: turn %q owed %v", s.Turn, s.OwedAt)
		}
		if !refused && (s.Turn != waitstate.Running || !s.OwedAt.IsZero()) {
			t.Fatalf("unknown form: turn %q owed %v", s.Turn, s.OwedAt)
		}
		if st := c.status(); !strings.Contains(st.Reason, "the turn could not be started") || st.Version != observedCodex[0] {
			t.Fatalf("status %+v", st)
		}
	}
}

// Every turn/start cell of the form table, through the waiter: only a
// refusal owes the wake again (the turn idle, the wake owed); every other
// outcome, the answer that never comes included, leaves it given.
func TestCodexWaiterTurnStartTable(t *testing.T) {
	c := newCodexWorld(t)
	env := c.stop()
	ch := armedCodex(env)
	c.armedAt("S1", "")
	time.Sleep(testSettle)
	c.mail(true, "wake text")
	a := waitFor(t, ch)
	if !a.wake {
		t.Fatal("no wake")
	}
	given, _, _ := waitstate.Read(c.root, "S1")
	if given.Turn != waitstate.Running || !given.OwedAt.IsZero() {
		t.Fatalf("the decided wake: turn %q owed %v", given.Turn, given.OwedAt)
	}
	n := 0
	for _, cell := range codexapptest.Cells() {
		if cell.Method != "turn/start" {
			continue
		}
		n++
		// A cell whose answer never comes ends at the socket's deadline,
		// which leaves the wake given: so does a deadline the machine's
		// pause runs out, which then never turns a cell red. Only a
		// refusal owes the wake, and its answer comes: it gets a deadline
		// no pause runs out.
		if cell.Want == codexapptest.Refusal {
			dialWithin(t, hangGuard)
		} else {
			dialWithin(t, 500*time.Millisecond)
		}
		waitstate.Update(c.root, "S1", hangGuard, func(s *waitstate.State, _ bool) bool { *s = given; return true })
		c.fake.SetMessage("turn/start", cell.Message)
		codexWake(env, a.target)
		s, _, _ := waitstate.Read(c.root, "S1")
		owed := s.Turn == waitstate.Idle && !s.OwedAt.IsZero()
		kept := s.Turn == waitstate.Running && s.OwedAt.IsZero()
		if cell.Want == codexapptest.Refusal && !owed || cell.Want != codexapptest.Refusal && !kept {
			t.Errorf("%s/%s (%s): turn %q owed %v", cell.Member, cell.Kind, cell.Want, s.Turn, s.OwedAt)
		}
	}
	if n < 50 {
		t.Fatalf("only %d turn/start cells", n)
	}

	// Every thread/read cell that is not read: the wake's status read
	// starts no turn.
	c.fake.ClearMessage("turn/start")
	n = 0
	for _, cell := range codexapptest.Cells() {
		if cell.Method != "thread/read" || cell.Want == codexapptest.Read {
			continue
		}
		n++
		dialWithin(t, 500*time.Millisecond) // a deadline run out starts no turn either
		waitstate.Update(c.root, "S1", hangGuard, func(s *waitstate.State, _ bool) bool { *s = given; return true })
		c.fake.SetMessage("thread/read", cell.Message)
		before := countMethod(c.fake.Methods(), "turn/start")
		codexWake(env, a.target)
		if after := countMethod(c.fake.Methods(), "turn/start"); after != before {
			t.Errorf("%s/%s (%s): a turn was started", cell.Member, cell.Kind, cell.Want)
		}
	}
	if n < 30 {
		t.Fatalf("only %d thread/read cells", n)
	}
}

func countMethod(methods []string, m string) int {
	n := 0
	for _, x := range methods {
		if x == m {
			n++
		}
	}
	return n
}

// A Codex app server started from a Claude Code terminal inherits
// CLAUDE_CODE_ENTRYPOINT: its hooks still arm Codex's waiter.
func TestCodexWaiterInheritedEntrypoint(t *testing.T) {
	c := newCodexWorld(t)
	c.env["CLAUDE_CODE_ENTRYPOINT"] = interactiveEntrypoint
	env := c.stop()
	env.life = time.Second
	waitFor(t, armedCodex(env))
	if s, _, _ := waitstate.Read(c.root, "S1"); s.Client != "codex" {
		t.Fatalf("client %q", s.Client)
	}
}

// A stale temporary file of a killed writer does not stop the record.
func TestCodexStatusStaleTemp(t *testing.T) {
	root, home := t.TempDir(), "/h"
	recordCodex(root, home, "first", "")
	stale := codexStatusPath(root, home) + ".tmp"
	if err := os.WriteFile(stale, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	recordCodex(root, home, "second", "")
	var out bytes.Buffer
	printCodexStatus(&out, root)
	if !strings.Contains(out.String(), "second") {
		t.Fatalf("%q", out.String())
	}
}

// A Stop whose host is not Codex and that is not an interactive Claude
// Code session arms nothing and touches no socket.
func TestCodexWaiterOtherHosts(t *testing.T) {
	c := newCodexWorld(t)
	for _, host := range []string{"opencode", "node", ""} {
		env := c.stop()
		env.hostName = func() string { return host }
		if a := waitFor(t, armedCodex(env)); a.wake || a.target != nil {
			t.Fatalf("host %q: %+v", host, a)
		}
	}
	if m := c.fake.Methods(); len(m) != 0 {
		t.Fatalf("the socket was used: %v", m)
	}
}

func TestCodexHome(t *testing.T) {
	env := func(m map[string]string) func(string) string { return func(k string) string { return m[k] } }
	if h := codexHome("/u/.codex/sessions/2026/x.jsonl", env(nil)); filepath.ToSlash(h) != "/u/.codex" {
		t.Errorf("from the transcript: %q", h)
	}
	if h := codexHome("/a/sessions/b/sessions/c.jsonl", env(nil)); filepath.ToSlash(h) != "/a/sessions/b" {
		t.Errorf("the last /sessions/: %q", h)
	}
	if h := codexHome("", env(map[string]string{"CODEX_HOME": "/ch"})); h != "/ch" {
		t.Errorf("CODEX_HOME: %q", h)
	}
	if h := codexHome("", env(nil)); filepath.Base(h) != ".codex" {
		t.Errorf("the default: %q", h)
	}
}
