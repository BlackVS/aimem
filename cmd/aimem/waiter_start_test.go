package main

// The waiter armed at a Claude Code session's start, and what the start's
// delivery leaves to it: one test for each row of the task's table.

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"aimem/internal/msgstore"
	"aimem/internal/procid"
	"aimem/internal/waitstate"
	"aimem/internal/wiring"
)

const thisAgent = "claude-code_2-1-358_harness"

// wireStart makes dir a project whose session's start arms a waiter.
func wireStart(t *testing.T, dir string, env map[string]string) {
	t.Helper()
	old := wiring.ClaudeVersion
	wiring.ClaudeVersion = func() string { return "2.1.358" }
	defer func() { wiring.ClaudeVersion = old }()
	wiring.Check(dir, wiring.Options{Repair: true})
	if !wiring.WaiterAtStart(dir) {
		t.Fatal("the project has no waiter at the start")
	}
	env["CLAUDE_PROJECT_DIR"], env["CLAUDE_CODE_ENTRYPOINT"], env["AI_AGENT"] = dir, interactiveEntrypoint, thisAgent
}

// startWorld is a waiterWorld before any session: b is registered, waking
// is on, and nothing has started.
func startWorld(t *testing.T) *namesWorld {
	t.Helper()
	lockWaits(t, hangGuard)
	armWait(t, hangGuard)
	w := newNamesWorld(t)
	w.agent("a")
	w.ok("register", "b", "--client", "claude-code", "--role", "test b")
	w.env[msgstore.NameEnv] = "b"
	wireStart(t, w.checkout, w.env)
	w.setWake(true)
	return w
}

// armWait sets how long a start looks for its waiter: long where one comes,
// so a slow machine changes nothing, and short where none does.
func armWait(t *testing.T, d time.Duration) {
	old := startArmWait
	startArmWait = d
	t.Cleanup(func() { startArmWait = old })
}

// startEnv is the start's waiter as the client runs it: a live process.
func (w *namesWorld) startEnv(session, source string) waiterEnv {
	w.t.Helper()
	env := w.waiter("SessionStart", session, map[string]any{"source": source})
	p, st := procid.Lookup(int64(os.Getpid()))
	if st != procid.Alive {
		w.t.Fatal("this process cannot be looked at")
	}
	env.self = p
	return env
}

// begin runs the start's two hooks side by side, as the client does, and
// gives the delivery's text and the waiter's answer.
func (w *namesWorld) begin(session, source string) (string, <-chan bool) {
	w.t.Helper()
	ch, claimed := armedAtStart(w.t, w.startEnv(session, source))
	defer claimed()
	return w.startText(session, source), ch
}

// armedAtStart runs a start's waiter whose pause lasts until claimed is
// called: in the product the pause outlasts the delivery hook's timeout, and
// here no clock says how long a start's claim takes.
func armedAtStart(t *testing.T, env waiterEnv) (ch <-chan bool, claimed func()) {
	gate := gateSettle(t, &env)
	return armed(env), gate.release
}

func (w *namesWorld) startText(session, source string) string {
	w.t.Helper()
	return hookContext(w.t, w.hook("SessionStart", session, map[string]any{"source": source}), "SessionStart")
}

// ends ends the session, once its waiter is armed, and expects no wake.
func (w *namesWorld) ends(session string, ch <-chan bool) {
	w.t.Helper()
	w.armedAt(session, "")
	runWaiter(w.waiter("SessionEnd", session, nil))
	if answer(w.t, ch) {
		w.t.Fatal("the waiter woke the session")
	}
}

// Rows 1 to 3 and 5: a session without a turn is woken for a message that
// came later and for one that waited at the start; the woken turn's prompt
// gives it, once.
func TestStartWaiterWakes(t *testing.T) {
	for _, source := range []string{"startup", "resume", "clear"} {
		for _, waited := range []bool{false, true} {
			t.Run(source+map[bool]string{true: ", it waited", false: ", it came later"}[waited], func(t *testing.T) {
				w := startWorld(t)
				if waited {
					w.mail(true, "wake text")
				}
				text, ch := w.begin("S1", source)
				if text != "" {
					t.Fatalf("the start gave %q", text)
				}
				if l := waiterLooks(w.root, []msgstore.Name{{Name: "b", Holder: "S1"}})["b"]; !waited && l.word != "armed" {
					t.Fatalf("the list: %+v", l)
				}
				if !waited {
					w.mail(true, "wake text")
				}
				if !answer(t, ch) {
					t.Fatal("the session was not woken")
				}
				if got := w.prompt("S1"); strings.Count(got, "| wake text") != 1 {
					t.Fatalf("the woken turn: %q", got)
				}
				if out := w.hook("Stop", "S1", nil); out != "" {
					t.Fatalf("given again: %q", out)
				}
				if r := w.wakes(); len(r) != 1 || r[0].Over {
					t.Fatalf("wakes: %+v", r)
				}
			})
		}
	}
}

// The start's waiter asks nothing before the settle has passed: a refusal
// before the claim would end it for good. A prompt in that time (row 7)
// gives what waits, and nothing wakes for it.
func TestStartWaiterPause(t *testing.T) {
	w := startWorld(t)
	w.mail(true, "waited")
	env := w.startEnv("S1", "startup")
	gate := gateSettle(t, &env)
	ch := armed(env)
	gate.waitEntered(t, ch)
	if s, _, _ := waitstate.Read(w.root, "S1"); s.Token == "" || !s.Start {
		t.Fatalf("not armed before the claim: %+v", s)
	}
	if text := w.startText("S1", "startup"); text != "" {
		t.Fatalf("the start gave %q", text)
	}
	if got := w.prompt("S1"); !strings.Contains(got, "| waited") {
		t.Fatalf("the prompt: %q", got)
	}
	w.hook("Stop", "S1", nil)
	gate.release()
	w.ends("S1", ch)
	if r := w.wakes(); len(r) != 0 {
		t.Fatalf("wakes: %+v", r)
	}
}

// Row 13: the client goes away in the pause.
func TestStartWaiterClientGone(t *testing.T) {
	w := startWorld(t)
	env := w.startEnv("S1", "startup")
	gone := make(chan struct{})
	close(gone)
	env.clientGone, env.settle, env.wait = gone, time.Hour, neverAsks(t)
	if answer(t, armed(env)) {
		t.Fatal("woke a session whose client is gone")
	}
}

// A message that may not wake is not given at the start; the first prompt
// gives it.
func TestStartLeavesAnOrdinaryMessage(t *testing.T) {
	w := startWorld(t)
	w.mail(false, "ordinary text")
	text, ch := w.begin("S1", "startup")
	if text != "" {
		t.Fatalf("the start gave %q", text)
	}
	if got := w.prompt("S1"); !strings.Contains(got, "ordinary text") {
		t.Fatalf("the prompt: %q", got)
	}
	w.ends("S1", ch)
	if r := w.wakes(); len(r) != 0 {
		t.Fatalf("wakes: %+v", r)
	}
}

// Where no waiter can wake the session, the start delivers as it always
// did, and nothing is armed.
func TestStartDeliversWithoutAWaiter(t *testing.T) {
	for _, c := range []struct {
		label, source string
		set           func(t *testing.T, w *namesWorld)
		arms          bool
	}{
		{"waking is off", "startup", func(_ *testing.T, w *namesWorld) { w.setWake(false) }, true},
		{"the client's version is not known", "startup", func(_ *testing.T, w *namesWorld) { delete(w.env, "AI_AGENT") }, false},
		{"an older client", "resume", func(_ *testing.T, w *namesWorld) { w.env["AI_AGENT"] = "claude-code_2-1-337_harness" }, false},
		{"headless", "startup", func(_ *testing.T, w *namesWorld) { w.env["CLAUDE_CODE_ENTRYPOINT"] = "sdk-cli" }, false},
		{"after a compaction", "compact", func(*testing.T, *namesWorld) {}, false},
		{"an earlier wiring", "startup", func(t *testing.T, w *namesWorld) {
			if err := os.Remove(filepath.Join(w.checkout, ".claude", "settings.json")); err != nil {
				t.Fatal(err)
			}
		}, false},
		{"the state cannot be written", "startup", func(t *testing.T, w *namesWorld) {
			armWait(t, 50*time.Millisecond)
			if err := os.WriteFile(waitstate.Dir(w.root), []byte("x"), 0o600); err != nil {
				t.Fatal(err)
			}
		}, false},
	} {
		t.Run(c.label, func(t *testing.T) {
			w := startWorld(t)
			w.mail(true, "waited")
			c.set(t, w)
			env := w.startEnv("S1", c.source)
			if !c.arms {
				env.wait = neverAsks(t)
				if answer(t, armed(env)) {
					t.Fatal("woken")
				}
				if s, _, _ := waitstate.Read(w.root, "S1"); s.Token != "" {
					t.Fatalf("armed: %+v", s)
				}
			}
			var ch <-chan bool
			claimed := func() {}
			if c.arms {
				ch, claimed = armedAtStart(t, env)
			}
			if text := w.startText("S1", c.source); !strings.Contains(text, "| waited") {
				t.Fatalf("the start gave %q", text)
			}
			claimed()
			if got := w.prompt("S1"); got != "" {
				t.Fatalf("given again: %q", got)
			}
			if c.arms {
				w.ends("S1", ch)
			}
		})
	}
}

// A waiter that is not there, or whose process has ended, or that a turn's
// end armed, is no reason to leave the messages: the start looks for a
// while and then delivers.
func TestStartLooksForItsWaiter(t *testing.T) {
	self, _ := procid.Lookup(int64(os.Getpid()))
	for _, c := range []struct {
		label string
		s     waitstate.State
		left  bool
	}{
		{"its waiter lives", waitstate.State{Token: "T", Start: true, PID: self.PID, PIDStart: self.Start}, true},
		{"its process ended", waitstate.State{Token: "T", Start: true, PID: self.PID, PIDStart: self.Start + "x"}, false},
		{"no process recorded", waitstate.State{Token: "T", Start: true}, false},
		{"armed at a turn's end", waitstate.State{Token: "T", PID: self.PID, PIDStart: self.Start}, false},
		{"its arming was undone", waitstate.State{Start: true, PID: self.PID, PIDStart: self.Start}, false},
		{"nothing armed", waitstate.State{}, false},
	} {
		t.Run(c.label, func(t *testing.T) {
			w := startWorld(t)
			if !c.left {
				armWait(t, 50*time.Millisecond)
			}
			w.mail(true, "waited")
			putState(t, w.root, "S1", c.s)
			if text := w.startText("S1", "startup"); (text == "") != c.left {
				t.Fatalf("the start gave %q", text)
			}
			if got := w.prompt("S1"); (got != "") != c.left {
				t.Fatalf("the prompt gave %q", got)
			}
		})
	}
}

// Rows 10, 15 and 16, and waking turned off meanwhile: a start's waiter that
// ends or never wakes leaves the messages to the first prompt.
func TestStartWaiterEndsBeforeItWakes(t *testing.T) {
	for _, c := range []struct {
		label string
		set   func(env *waiterEnv)
	}{
		{"the service does not answer", func(env *waiterEnv) {
			env.wait = func(context.Context, any) (int, []byte, error) { return 0, nil, errors.New("down") }
		}},
		{"its life ends", func(env *waiterEnv) {
			env.life = 1500 * time.Millisecond
			env.wait = func(context.Context, any) (int, []byte, error) { return 200, []byte(`{"waits":false}`), nil }
		}},
		{"its request is refused", func(env *waiterEnv) {
			env.wait = func(context.Context, any) (int, []byte, error) { return 403, []byte(`{}`), nil }
		}},
	} {
		t.Run(c.label, func(t *testing.T) {
			w := startWorld(t)
			w.mail(true, "waited")
			env := w.startEnv("S1", "startup")
			c.set(&env)
			gate := gateSettle(t, &env)
			ch := armed(env)
			if text := w.startText("S1", "startup"); text != "" {
				t.Fatalf("the start gave %q", text)
			}
			gate.release()
			if answer(t, ch) {
				t.Fatal("woken")
			}
			if got := w.prompt("S1"); !strings.Contains(got, "| waited") {
				t.Fatalf("the first prompt: %q", got)
			}
		})
	}
	t.Run("waking is turned off", func(t *testing.T) {
		w := startWorld(t)
		w.mail(true, "waited")
		env := w.startEnv("S1", "startup")
		gate := gateSettle(t, &env)
		ch := armed(env)
		if text := w.startText("S1", "startup"); text != "" {
			t.Fatalf("the start gave %q", text)
		}
		w.setWake(false)
		gate.release()
		if got := w.prompt("S1"); !strings.Contains(got, "| waited") {
			t.Fatalf("the first prompt: %q", got)
		}
		w.ends("S1", ch)
	})
}

// Row 9, and a take-over between the claim and the wake: the message goes
// to the session that holds the name, once, and the other's waiter ends.
func TestStartWaiterTwoSessions(t *testing.T) {
	t.Run("the second is refused", func(t *testing.T) {
		w := startWorld(t)
		w.mail(true, "waited")
		env := w.startEnv("S1", "startup")
		gate := gateSettle(t, &env)
		first := armed(env)
		if text := w.startText("S1", "startup"); text != "" {
			t.Fatalf("the first start gave %q", text)
		}
		text, second := w.begin("S2", "startup")
		if !strings.Contains(text, "is held by another session") || strings.Contains(text, "| waited") {
			t.Fatalf("the second start gave %q", text)
		}
		if answer(t, second) {
			t.Fatal("the session without the name was woken")
		}
		gate.release()
		if !answer(t, first) {
			t.Fatal("the holder was not woken")
		}
		if got := w.prompt("S1"); !strings.Contains(got, "| waited") {
			t.Fatalf("the holder's prompt: %q", got)
		}
	})
	t.Run("the name is taken over before the wake", func(t *testing.T) {
		w := startWorld(t)
		w.mail(true, "waited")
		env := w.startEnv("S1", "startup")
		gate := gateSettle(t, &env)
		first := armed(env)
		w.startText("S1", "startup")
		w.ok("claim", "b", "--session", "S2", "--take-over")
		if got := w.prompt("S2"); !strings.Contains(got, "| waited") {
			t.Fatalf("the new holder's prompt: %q", got)
		}
		gate.release()
		if answer(t, first) {
			t.Fatal("the former holder was woken")
		}
		if got := w.prompt("S1"); strings.Contains(got, "| waited") {
			t.Fatalf("given twice: %q", got)
		}
	})
}

// Row 16a: the end of the session's earlier process, handled late, removes
// the state file. The start's waiter ends, the prompt gives the message and
// the next turn's end arms again.
func TestStartWaiterAndALateEnd(t *testing.T) {
	w := startWorld(t)
	w.mail(true, "waited")
	text, ch := "", (<-chan bool)(nil)
	env := w.startEnv("S1", "resume")
	gate := gateSettle(t, &env)
	ch = armed(env)
	if text = w.startText("S1", "resume"); text != "" {
		t.Fatalf("the start gave %q", text)
	}
	runWaiter(w.waiter("SessionEnd", "S1", nil))
	gate.release()
	if answer(t, ch) {
		t.Fatal("woken without a state file")
	}
	if got := w.prompt("S1"); !strings.Contains(got, "| waited") {
		t.Fatalf("the prompt: %q", got)
	}
	w.hook("Stop", "S1", nil)
	next := armed(w.waiter("Stop", "S1", nil))
	w.armedAt("S1", "")
	w.mail(true, "later")
	if !answer(t, next) {
		t.Fatal("the next turn's end armed nothing that wakes")
	}
}

// lateHook is the input of a hook whose process comes late: it can be read
// once open is closed.
type lateHook struct {
	io.Reader
	open chan struct{}
}

func (l lateHook) Read(p []byte) (int, error) {
	<-l.open
	return l.Reader.Read(p)
}

// A start's waiter that is armed only after its session's end, while the
// client lives (/clear right after a start): it leaves after its pause and
// asks nothing, and the next session gets the message, once.
func TestStartWaiterArmedAfterTheEnd(t *testing.T) {
	late := func(t *testing.T, w *namesWorld, env waiterEnv, session string, end func()) {
		t.Helper()
		env.wait, env.waitHub = neverAsks(t), neverAsks(t)
		in := lateHook{env.in, make(chan struct{})}
		env.in = in
		ch, claimed := armedAtStart(t, env)
		claimed()
		runWaiter(w.waiter("SessionEnd", session, nil))
		end()
		if _, ok, err := waitstate.Read(w.root, session); ok || err != nil {
			t.Fatalf("the state after the end: %v %v", ok, err)
		}
		close(in.open)
		if answer(t, ch) {
			t.Fatal("the ended session was woken")
		}
		if s, _, _ := waitstate.Read(w.root, session); s.Token == "" {
			t.Fatal("the waiter was not armed after the end: the test held nothing")
		}
	}
	t.Run("a local name", func(t *testing.T) {
		w := startWorld(t)
		armWait(t, 50*time.Millisecond)
		w.startText("S1", "startup")
		late(t, w, w.startEnv("S1", "startup"), "S1", func() { w.hook("SessionEnd", "S1", nil) })
		w.mail(true, "later")
		if got := w.startText("S2", "clear"); strings.Count(got, "| later") != 1 {
			t.Fatalf("the next session's start: %q", got)
		}
		if r := w.wakes(); len(r) != 0 {
			t.Fatalf("wakes: %+v", r)
		}
	})
	t.Run("a hub name", func(t *testing.T) {
		_, m, other := startHub(t)
		armWait(t, 50*time.Millisecond)
		m.hook("SessionStart", "s", map[string]any{"source": "startup"})
		late(t, m.w, m.startWaiter("s"), "s", func() { m.hook("SessionEnd", "s", nil) })
		other.send(t, "so", map[string]any{"to": []string{"hub:w1"}, "subject": "q", "text": "later", "reply_required": true, "idempotency_key": "q"})
		if got := m.hook("SessionStart", "s2", map[string]any{"source": "clear"}); strings.Count(got, "| later") != 1 {
			t.Fatalf("the next session's start: %q", got)
		}
		if got := m.names(t, "wakes", "hub:w1"); !strings.Contains(got, "no idle session of this machine waits") || !strings.Contains(got, "no wakes are recorded") {
			t.Fatalf("names wakes: %s", got)
		}
	})
}

// What the late waiter's rule rests on: the start's delivery marks the turn
// on every way out of an armed session's start, and neither the mark nor
// the arming undoes the other, whichever is written first.
func TestStartMarksTheTurn(t *testing.T) {
	down := func(string, string, any) (int, []byte, error) { return 0, nil, errors.New("down") }
	for _, c := range []struct {
		label string
		set   func(w *namesWorld) operatorCall
	}{
		{"claimed", func(*namesWorld) operatorCall { return namesSocket }},
		{"the claim is refused", func(w *namesWorld) operatorCall {
			w.ok("claim", "b", "--session", "S2")
			return namesSocket
		}},
		{"the service does not answer", func(*namesWorld) operatorCall { return down }},
		{"the name has no key file", func(w *namesWorld) operatorCall {
			if err := os.Remove(msgstore.DefaultKeyFile(w.root, "b")); err != nil {
				w.t.Fatal(err)
			}
			return namesSocket
		}},
		{"the name is not registered", func(w *namesWorld) operatorCall {
			w.env[msgstore.NameEnv] = "nobody"
			return namesSocket
		}},
	} {
		for _, first := range []string{"the mark", "the arming"} {
			t.Run(c.label+", "+first+" first", func(t *testing.T) {
				w := startWorld(t)
				armWait(t, 50*time.Millisecond)
				call := c.set(w)
				env := w.startEnv("S1", "startup")
				env.wait = func(context.Context, any) (int, []byte, error) { return 403, []byte(`{}`), nil }
				var ch <-chan bool
				var claimed func()
				arm := func() {
					ch, claimed = armedAtStart(t, env)
					w.armedAt("S1", "")
				}
				if first == "the arming" {
					arm()
				}
				w.hookCall(call, "SessionStart", "S1", map[string]any{"source": "startup"})
				if first == "the mark" {
					arm()
				}
				if s, _, _ := waitstate.Read(w.root, "S1"); s.Turn != waitstate.Idle || s.Token == "" || !s.Start {
					t.Fatalf("the state: %+v", s)
				}
				claimed()
				if answer(t, ch) {
					t.Fatal("woken")
				}
			})
		}
	}
}

// Where the mark is missing after the pause, the waiter leaves and nothing
// is lost: the first prompt gives the message when the mark was not
// written, and the start itself when its delivery is slower than the pause.
func TestStartWaiterWithoutTheMark(t *testing.T) {
	t.Run("the mark was not written", func(t *testing.T) {
		w := startWorld(t)
		w.mail(true, "waited")
		env := w.startEnv("S1", "startup")
		env.wait = neverAsks(t)
		ch, claimed := armedAtStart(t, env)
		if text := w.startText("S1", "startup"); text != "" {
			t.Fatalf("the start gave %q", text)
		}
		if err := waitstate.Update(w.root, "S1", hangGuard, func(s *waitstate.State, _ bool) bool {
			s.Turn, s.TurnAt = "", time.Time{}
			return true
		}); err != nil {
			t.Fatal(err)
		}
		claimed()
		if answer(t, ch) {
			t.Fatal("woken")
		}
		if got := w.prompt("S1"); strings.Count(got, "| waited") != 1 {
			t.Fatalf("the first prompt: %q", got)
		}
	})
	t.Run("the delivery is slower than the pause", func(t *testing.T) {
		w := startWorld(t)
		armWait(t, 50*time.Millisecond)
		w.mail(true, "waited")
		env := w.startEnv("S1", "startup")
		env.wait = neverAsks(t)
		env.self = procid.Process{PID: 1 << 30, Start: "gone"} // its process has ended when the delivery looks
		ch, claimed := armedAtStart(t, env)
		claimed()
		if answer(t, ch) {
			t.Fatal("woken")
		}
		if got := w.startText("S1", "startup"); strings.Count(got, "| waited") != 1 {
			t.Fatalf("the start: %q", got)
		}
	})
}

// Every form of AI_AGENT the guard reads.
func TestStartsInBackground(t *testing.T) {
	for agent, want := range map[string]bool{
		thisAgent: true, "claude-code_2-1-358": true, "claude-code_2-1-359_harness": true, "claude-code_2-2-0_harness": true, "claude-code_3-0-0_harness": true, "claude-code_10-0-0_x": true,
		"": false, " ": false, "claude-code": false, "claude-code_": false, "claude-code_2-1-357_harness": false, "claude-code_2-1-337_harness": false,
		"claude-code_2-1-99_harness": false, "claude-code_2-0-999_harness": false, "claude-code_1-9-999_harness": false,
		"claude-code_2-1_harness": false, "claude-code_2-1-358-1_harness": false, "claude-code_2-1-x_harness": false, "claude-code_2.1.358_harness": false,
		"claude-code_2-1-+358_harness": false, "claude-code_2-1-358 _harness": false, " " + thisAgent: false, thisAgent + "\n": false,
		"Claude-Code_2-1-358_harness": false, "codex_2-1-358_harness": false, "claude-code_9999999-0-0_harness": false, "claude-code_2-1-000358_harness": true, "claude-code_2-1-0000358_harness": false,
	} {
		if got := startsInBackground(agent); got != want {
			t.Errorf("%q: %v", agent, got)
		}
	}
}

// `aimem names wakes NAME` says from when a session waits: what the guard
// recorded for the session that holds the name, else the sentence that
// holds for every version.
func TestNamesWakesSaysFromWhen(t *testing.T) {
	const (
		nobody  = "no idle session of this machine waits for local:b now; "
		general = nobody + "a session waits after its first turn; Claude Code 2.1.358 or later from its start"
		refused = nobody + "its session waits only after its first turn, since its Claude Code is not known to be 2.1.358 or later"
	)
	says := func(t *testing.T, w *namesWorld, want string) {
		t.Helper()
		out := w.ok("wakes", "b")
		if want == "" && strings.Contains(out, "a session waits") || !strings.Contains(out, want) || want == general && strings.Contains(out, "only after") {
			t.Fatalf("want %q in\n%s", want, out)
		}
	}
	w := startWorld(t)
	says(t, w, general) // nobody holds the name

	w.env["AI_AGENT"] = "claude-code_2-1-337_harness"
	runWaiter(w.startEnv("S1", "startup"))
	w.startText("S1", "startup")
	says(t, w, refused)

	// The turn's end arms a waiter, which clears the record.
	w.hook("Stop", "S1", nil)
	env := w.startEnv("S1", "")
	self := env.self
	env = w.waiter("Stop", "S1", nil)
	env.self = self
	ch := armed(env)
	w.armedAt("S1", "")
	says(t, w, "")
	if s, _, _ := waitstate.Read(w.root, "S1"); s.NotAtStart != "" {
		t.Fatalf("the record stayed: %+v", s)
	}
	w.ends("S1", ch)

	// A record of an earlier session is not the present one's.
	runWaiter(w.startEnv("S1", "resume"))
	w.ok("claim", "b", "--session", "S2", "--take-over")
	says(t, w, general)

	// A record that could not be written.
	w = startWorld(t)
	w.env["AI_AGENT"] = ""
	if err := os.WriteFile(waitstate.Dir(w.root), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if runWaiter(w.startEnv("S1", "startup")) {
		t.Fatal("woken")
	}
	if waitsFrom(w.root, "S1", msgstore.ClaudeCode) != strings.TrimPrefix(general, nobody) {
		t.Fatalf("%q", waitsFrom(w.root, "S1", msgstore.ClaudeCode))
	}
}

// Codex and OpenCode: the same sentence, for a local name and a hub name.
func TestNamesWakesAfterTheFirstTurn(t *testing.T) {
	for _, client := range []string{"codex", "opencode"} {
		w := newNamesWorld(t)
		w.ok("register", "b", "--client", client, "--role", "r")
		if out := w.ok("wakes", "b"); !strings.Contains(out, "\n"+firstTurnOnly+"\n") {
			t.Fatalf("%s:\n%s", client, out)
		}
	}
	bound := func(clients ...string) (t hubWakeTarget) {
		t.name = "w1"
		for _, c := range clients {
			t.bound = append(t.bound, msgstore.HubBinding{Hub: "h", Base: "https://hub.test", Name: "w1", Client: c})
		}
		return t
	}
	const every = "a session waits after its first turn; Claude Code 2.1.358 or later from its start"
	for _, c := range []struct {
		clients    []string
		wakes, wOn string
	}{
		{[]string{"codex"}, firstTurnOnly, firstTurnOnly},
		{[]string{"opencode"}, firstTurnOnly, firstTurnOnly},
		{[]string{"codex", "opencode"}, firstTurnOnly, firstTurnOnly},
		{[]string{"claude-code"}, every, ""},
		{nil, every, ""},
		{[]string{"claude-code", "codex"}, every, "Codex: " + firstTurnOnly},
		{[]string{"codex", "claude-code", "opencode"}, every, "Codex and OpenCode: " + firstTurnOnly},
	} {
		if got := askingLine(t.TempDir(), bound(c.clients...), hubAsking{State: "none"}); !strings.HasSuffix(got, "waits for hub:w1 now; "+c.wakes) {
			t.Errorf("%v: %q", c.clients, got)
		}
		if c.wOn != "" {
			if got := firstTurnNote(bound(c.clients...).bound); got != c.wOn {
				t.Errorf("%v: %q", c.clients, got)
			}
		}
	}
}

// Rows 1, 2, 5 and 11 with a hub name, alone and beside a local one, on a
// real hub: the start claims and gives nothing, and the woken turn's prompt
// gives the message once.
func TestStartWaiterHubName(t *testing.T) {
	for _, waited := range []bool{true, false} {
		for _, both := range []bool{false, true} {
			t.Run(map[bool]string{true: "it waited", false: "it came later"}[waited]+map[bool]string{true: ", both names", false: ""}[both], func(t *testing.T) {
				_, m, other := startHub(t)
				if both {
					m.names(t, "register", "b", "--client", "claude-code", "--role", "r")
					m.w.env[msgstore.NameEnv] = "b"
					m.w.setWake(true)
				}
				ask := func() {
					other.send(t, "so", map[string]any{"to": []string{"hub:w1"}, "subject": "q", "text": "Which port?", "reply_required": true, "idempotency_key": "q"})
				}
				if waited {
					ask()
				}
				ch, claimed := armedAtStart(t, m.startWaiter("s"))
				if out := m.hook("SessionStart", "s", map[string]any{"source": "startup"}); out != "" {
					t.Fatalf("the start gave %q", out)
				}
				claimed()
				if !waited {
					m.asking(t, "w1", openAtHub)
					ask()
				}
				if !answer(t, ch) {
					t.Fatal("the session was not woken")
				}
				if out := m.hook("UserPromptSubmit", "s", nil); strings.Count(out, "| Which port?") != 1 {
					t.Fatalf("the woken turn: %q", out)
				}
				if out := m.hook("Stop", "s", nil); strings.Contains(out, "| Which port?") {
					t.Fatalf("given again: %q", out)
				}
			})
		}
	}
}

// startHub is a machine whose checkout is bound to hub:w1 with waking on
// and a wired start, and another whose session so holds hub:w2.
func startHub(t *testing.T) (*hubNamesRig, *machine, *machine) {
	t.Helper()
	return startHubBehind(t, nil)
}

// startHubBehind is startHub with the hub's requests going through wrap.
func startHubBehind(t *testing.T, wrap func(http.Handler) http.Handler) (*hubNamesRig, *machine, *machine) {
	t.Helper()
	lockWaits(t, hangGuard)
	armWait(t, hangGuard)
	g := newHubNamesRig(t, wrap)
	g.adminOK(t, "register", "w1", "--owner", "Alice", "--client", "claude-code", "--role", "a lead")
	g.adminOK(t, "register", "w2", "--owner", "Alice", "--client", "claude-code", "--role", "a worker")
	m, other := newMachine(t, g, "w1", false), newMachine(t, g.otherRoot(t), "w2", false)
	wireStart(t, m.w.checkout, m.w.env)
	m.wakeHub(t, "w1", true)
	other.hook("SessionStart", "so", map[string]any{"source": "startup"})
	return g, m, other
}

func (m *machine) startWaiter(session string) waiterEnv {
	env := m.w.startEnv(session, "startup")
	env.wait, env.waitHub, env.ask = m.hubWaits("/v1/messages/wait"), m.hubWaits("/v1/hub-channel/wait"), 60
	return env
}

// Waking off for the hub name, and a service older than claim_only: the
// start fetches the hub's messages as before, in one more request.
func TestStartHubFetches(t *testing.T) {
	for _, old := range []bool{false, true} {
		t.Run(map[bool]string{true: "an older service", false: "waking is off"}[old], func(t *testing.T) {
			_, m, other := startHub(t)
			other.send(t, "so", map[string]any{"to": []string{"hub:w1"}, "subject": "q", "text": "Which port?", "reply_required": true, "idempotency_key": "q"})
			m.wakeHub(t, "w1", old)
			var points []bool
			call := func(method, path string, body any) (int, []byte, error) {
				if strings.HasPrefix(path, "/v1/hub-channel/points/") {
					raw, _ := json.Marshal(body)
					only := strings.Contains(string(raw), `"claim_only"`)
					if points = append(points, only); only && old {
						return http.StatusBadRequest, []byte(`{"error":"unknown field","code":"invalid"}`), nil
					}
				}
				return m.call(method, path, body)
			}
			ch, claimed := armedAtStart(t, m.startWaiter("s"))
			out := m.w.hookCall(call, "SessionStart", "s", map[string]any{"source": "startup"})
			claimed()
			if strings.Count(out, "| Which port?") != 1 {
				t.Fatalf("the start gave %q", out)
			}
			if want := map[bool]int{true: 2, false: 1}[old]; len(points) != want || points[len(points)-1] {
				t.Fatalf("requests with the field: %v", points)
			}
			m.w.ends("s", ch)
		})
	}
}

// Row 11: the hub gives no answer to the start's claim. The start gives
// nothing, `names wakes` says that the session holds no claim, and the first
// prompt claims and gives.
func TestStartHubClaimWithoutAnAnswer(t *testing.T) {
	_, m, other := startHub(t)
	other.send(t, "so", map[string]any{"to": []string{"hub:w1"}, "subject": "q", "text": "Which port?", "reply_required": true, "idempotency_key": "q"})
	late := func(method, path string, body any) (int, []byte, error) {
		if b, ok := body.(map[string]any); ok && strings.HasSuffix(path, "/points/start") {
			b["deadline"] = time.Now().Add(-time.Second).UTC().Format(time.RFC3339Nano)
		}
		return m.call(method, path, body)
	}
	ch, claimed := armedAtStart(t, m.startWaiter("s"))
	if out := m.w.hookCall(late, "SessionStart", "s", map[string]any{"source": "startup"}); out != "" {
		t.Fatalf("the start gave %q", out)
	}
	claimed()
	m.asking(t, "w1", "holds no claim of hub:w1")
	if out := m.hook("UserPromptSubmit", "s", nil); !strings.Contains(out, "| Which port?") {
		t.Fatalf("the prompt: %q", out)
	}
	m.w.ends("s", ch)
}

// The guard's record for the session that holds a hub name, read through
// this machine's own claim file.
func TestNamesWakesHubRecord(t *testing.T) {
	_, m, _ := startHub(t)
	if out := m.names(t, "wakes", "hub:w1"); !strings.Contains(out, "now; a session waits after its first turn; Claude Code") {
		t.Fatalf("no session:\n%s", out)
	}
	m.w.env["AI_AGENT"] = "claude-code_2-1-337_harness"
	if answer(t, armed(m.startWaiter("s"))) {
		t.Fatal("woken")
	}
	m.hook("SessionStart", "s", map[string]any{"source": "startup"})
	if out := m.names(t, "wakes", "hub:w1"); !strings.Contains(out, "now; its session waits only after its first turn, since") {
		t.Fatalf("the refused start:\n%s", out)
	}
	// Another session's claim: the record is not its own.
	m.hook("SessionEnd", "s", nil)
	m.hook("SessionStart", "s2", map[string]any{"source": "compact"})
	if out := m.names(t, "wakes", "hub:w1"); !strings.Contains(out, "now; a session waits after its first turn; Claude Code") {
		t.Fatalf("a later session:\n%s", out)
	}
}

// A checkout with both names leaves at the start only the messages of the
// name that has waking on.
func TestStartDecidesForEachName(t *testing.T) {
	for _, local := range []bool{true, false} {
		t.Run(map[bool]string{true: "waking on for the local name", false: "waking on for the hub name"}[local], func(t *testing.T) {
			_, m, other := startHub(t)
			m.names(t, "register", "b", "--client", "claude-code", "--role", "r")
			m.names(t, "register", "a", "--client", "claude-code", "--role", "r")
			m.names(t, "claim", "a", "--session", "s-a")
			m.w.env[msgstore.NameEnv] = "b"
			m.w.setWake(local)
			m.wakeHub(t, "w1", !local)
			if code, data, err := m.call(http.MethodPost, "/v1/messages", map[string]any{"name": "a", "session": "s-a", "to": []string{"b"}, "subject": "s", "text": "local text", "important": true, "idempotency_key": "l"}); err != nil || code != 200 {
				t.Fatalf("send: %d %s %v", code, data, err)
			}
			other.send(t, "so", map[string]any{"to": []string{"hub:w1"}, "subject": "q", "text": "hub text", "reply_required": true, "idempotency_key": "q"})
			ch, claimed := armedAtStart(t, m.startWaiter("s"))
			out := m.hook("SessionStart", "s", map[string]any{"source": "startup"})
			claimed()
			if strings.Contains(out, "| local text") == local || strings.Contains(out, "| hub text") != local {
				t.Fatalf("the start gave %q", out)
			}
			if !answer(t, ch) {
				t.Fatal("the session was not woken")
			}
			out = m.hook("UserPromptSubmit", "s", nil)
			if strings.Contains(out, "| local text") != local || strings.Contains(out, "| hub text") == local {
				t.Fatalf("the woken turn: %q", out)
			}
		})
	}
}

// A compaction between the start and the wake gives what waits, and the
// start's waiter, which goes on, finds nothing.
func TestStartWaiterAndACompaction(t *testing.T) {
	w := startWorld(t)
	w.mail(true, "waited")
	env := w.startEnv("S1", "startup")
	ch, claimed := armedAtStart(t, env)
	if text := w.startText("S1", "startup"); text != "" {
		t.Fatalf("the start gave %q", text)
	}
	if runWaiter(w.startEnv("S1", "compact")) {
		t.Fatal("woke at a compaction")
	}
	if text := w.startText("S1", "compact"); strings.Count(text, "| waited") != 1 {
		t.Fatalf("the compaction gave %q", text)
	}
	claimed()
	if got := w.prompt("S1"); got != "" {
		t.Fatalf("given again: %q", got)
	}
	w.ends("S1", ch)
	if r := w.wakes(); len(r) != 0 {
		t.Fatalf("wakes: %+v", r)
	}
}

// A message over the hourly bound is not given at the start and wakes
// nobody; the first prompt gives it.
func TestStartLeavesAMessageOverTheBound(t *testing.T) {
	w := startWorld(t)
	db, err := msgstore.Open(w.root)
	if err != nil {
		t.Fatal(err)
	}
	_, err = db.SetWakeBound("b", 1, "test")
	db.Close()
	if err != nil {
		t.Fatal(err)
	}
	_, ch := w.begin("S1", "startup")
	w.mail(true, "first")
	if !answer(t, ch) {
		t.Fatal("the first message did not wake")
	}
	if got := w.prompt("S1"); !strings.Contains(got, "| first") {
		t.Fatalf("the woken turn: %q", got)
	}
	w.hook("Stop", "S1", nil)
	w.mail(true, "second")
	text, ch := w.begin("S1", "resume")
	if text != "" {
		t.Fatalf("the start gave %q", text)
	}
	for end := time.Now().Add(hangGuard); len(w.wakes()) < 2; time.Sleep(20 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("the bound was not reached")
		}
	}
	if got := w.prompt("S1"); strings.Count(got, "| second") != 1 {
		t.Fatalf("the first prompt: %q", got)
	}
	w.ends("S1", ch)
	if r := w.wakes(); len(r) != 2 || !r[0].Over && !r[1].Over {
		t.Fatalf("wakes: %+v", r)
	}
}

// A session whose client was killed inside a turn, resumed: the start
// marks it idle, and a wake that turn left owed is given once.
func TestStartWaiterAfterAKilledTurn(t *testing.T) {
	for _, owed := range []bool{false, true} {
		w := startWorld(t)
		s := waitstate.State{Session: "S1", Turn: waitstate.Running, Token: "OLD", PID: 1 << 30, PIDStart: "gone"}
		if owed {
			s.OwedAt = time.Now().Add(-time.Minute)
		}
		putState(t, w.root, "S1", s)
		w.mail(true, "waited")
		text, ch := w.begin("S1", "resume")
		if text != "" {
			t.Fatalf("owed %v: the start gave %q", owed, text)
		}
		if !answer(t, ch) {
			t.Fatalf("owed %v: not woken", owed)
		}
		if got := w.prompt("S1"); strings.Count(got, "| waited") != 1 {
			t.Fatalf("owed %v: the woken turn: %q", owed, got)
		}
		// The wake cleared what was owed: the turn's end gives no second one.
		w.hook("Stop", "S1", nil)
		before := w.armedAt("S1", "")
		next := armed(w.waiter("Stop", "S1", nil))
		w.armedAt("S1", before)
		if s, _, _ := waitstate.Read(w.root, "S1"); !s.OwedAt.IsZero() {
			t.Fatalf("owed %v: still owed: %+v", owed, s)
		}
		w.ends("S1", next)
	}
}
