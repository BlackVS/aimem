package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"aimem/internal/msgstore"
	"aimem/internal/procid"
	"aimem/internal/waitstate"
)

// Who asks `aimem names status` crossed with the name's state: the holder's
// waiter and the Codex homes are printed to every caller while a session
// holds the name, and whoever does not hold it is refused as before.
func TestNamesStatusCallers(t *testing.T) {
	defer func(f func(procid.Process) procid.State) { checkProcess = f }(checkProcess)
	checkProcess = func(procid.Process) procid.State { return procid.Alive }
	at := time.Date(2026, 12, 24, 10, 0, 0, 0, time.UTC)
	when := at.Local().Format(time.DateTime)
	codexLine := "Codex waiter (HOME): app server " + observedCodex[0] + ", observed; wakes nothing since " + when + ": the reason\n"
	const (
		noID = "this session has no session id from its client, so it cannot be told apart from another session; it does not hold the name b"
		free = "the name b is not claimed; a session takes it at its start: a person starts or restarts the session in the name's checkout"
	)

	// Why another session does not hold a name that S1 holds, by client. Of
	// the two, only Claude Code gives its processes the session's id: a
	// command inside a Codex session asks as a plain terminal does.
	others := map[string]string{
		msgstore.ClaudeCode: msgstore.OtherSession("S2", "S1"),
		"codex":             "the name b is held by another session: this session's id is not the one the claim recorded",
	}
	callers := []struct {
		name, env string
		args      []string
	}{
		{"the holding session", "S1", nil},
		{"another session", "S2", nil},
		{"a plain terminal", "", nil},
		{"--session of the holder", "", []string{"--session", "S1"}},
		{"--session of another", "S1", []string{"--session", "S2"}},
	}
	environ := func(id string) map[string]string {
		return map[string]string{"CODEX_THREAD_ID": id, "CLAUDE_CODE_SESSION_ID": id}
	}
	states := []struct {
		name string
		held bool
		set  func(w *namesWorld)
		want string
	}{
		{"held, with a waiter", true, func(w *namesWorld) {
			putState(t, w.root, "S1", waitstate.State{Token: "T", Name: "b", Client: "codex", PID: 7, PIDStart: "s", ArmedAt: at, Turn: "idle", TurnAt: at})
		}, "waiter: armed, session S1, client codex, process 7, armed at " + when + "; turn idle since " + when + "\n" + codexLine},
		{"held, a reason kept", true, func(w *namesWorld) {
			putState(t, w.root, "S1", waitstate.State{Name: "b", Client: "codex", NoWaiter: noWaiterSocket, NoWaiterAt: at})
		}, "waiter: none: Codex's control socket cannot be used (aimem names status NAME), session S1, client codex, since " + when + "\n" + codexLine},
		{"held, nothing kept", true, func(*namesWorld) {}, "waiter: none on this machine\n" + codexLine},
		{"held, a state file that cannot be read", true, func(w *namesWorld) {
			if err := os.MkdirAll(waitstate.Dir(w.root), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(waitstate.Path(w.root, "S1"), []byte("not json"), 0o600); err != nil {
				t.Fatal(err)
			}
		}, "waiter: unknown (a waiter's state file could not be read)\n" + codexLine},
		{"held, a former holder's armed file", true, func(w *namesWorld) {
			putState(t, w.root, "S0", waitstate.State{Token: "T", Name: "b", Client: "codex", PID: 7, PIDStart: "s", ArmedAt: at})
		}, "waiter: none on this machine\n" + codexLine},
		{"held, the holder's file names another name", true, func(w *namesWorld) {
			putState(t, w.root, "S1", waitstate.State{Token: "T", Name: "a", Client: "codex", PID: 7, PIDStart: "s", ArmedAt: at})
			putState(t, w.root, "S0", waitstate.State{Token: "T", Name: "b", Client: "codex", PID: 7, PIDStart: "s", ArmedAt: at})
		}, "waiter: none on this machine\n" + codexLine},
		{"held, the holder waits for a hub name alone", true, func(w *namesWorld) {
			putState(t, w.root, "S1", waitstate.State{Token: "T", Client: "codex", PID: 7, PIDStart: "s", ArmedAt: at})
		}, "waiter: none on this machine\n" + codexLine},
		{"held, an older release's file", true, func(w *namesWorld) {
			if err := os.MkdirAll(waitstate.Dir(w.root), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(waitstate.Path(w.root, "S1"), []byte(`{"turn":"idle","turn_at":"2026-12-07T10:00:00Z","token":"t1","armed_at":"2026-12-07T10:00:01Z"}`), 0o600); err != nil {
				t.Fatal(err)
			}
		}, "waiter: unknown, session S1, client , process 0, armed at " + time.Date(2026, 12, 7, 10, 0, 1, 0, time.UTC).Local().Format(time.DateTime) +
			"; turn idle since " + time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC).Local().Format(time.DateTime) + "\n" + codexLine},
		{"not held", false, func(w *namesWorld) {
			putState(t, w.root, "S1", waitstate.State{Token: "T", Name: "b", Client: "codex", PID: 7, PIDStart: "s", ArmedAt: at})
		}, ""},
	}
	for client, other := range others {
		for _, st := range states {
			t.Run(client+", "+st.name, func(t *testing.T) {
				w := newNamesWorld(t)
				w.ok("register", "b", "--client", client, "--role", "r")
				if st.held {
					w.ok("claim", "b", "--session", "S1")
				}
				st.set(w)
				recordCodex(w.root, "HOME", "the reason", observedCodex[0])
				setCodexStatusTime(t, w.root, at)
				for _, c := range callers {
					asks := c.env
					if client == "codex" {
						asks = ""
					}
					if c.args != nil {
						asks = c.args[1]
					}
					want, refusal := st.want, "this session does not hold local:b: "+other
					switch {
					case asks == "":
						refusal = "this session does not hold local:b: " + noID
					case !st.held:
						refusal = "this session does not hold local:b: " + free
					case asks == "S1":
						want, refusal = "this session (S1) holds local:b\n"+st.want, ""
					}
					w.env = environ(c.env)
					out, err := w.run(append([]string{"status", "b"}, c.args...)...)
					if out != want {
						t.Errorf("%s: printed\n%s\nwant\n%s", c.name, out, want)
					}
					if got := errText(err); got != refusal {
						t.Errorf("%s: refused with %q, want %q", c.name, got, refusal)
					}
				}
			})
		}
	}

	// After a take-over the list falls back to the newest armed file that
	// names the name, as the guide says; the status does not.
	t.Run("a take-over, the list and the status", func(t *testing.T) {
		w := newNamesWorld(t)
		w.ok("register", "b", "--client", "codex", "--role", "r")
		w.ok("claim", "b", "--session", "S1")
		putState(t, w.root, "S1", waitstate.State{Token: "T", Name: "b", Client: "codex", PID: 7, PIDStart: "s", ArmedAt: at})
		w.ok("claim", "b", "--session", "S2", "--take-over")
		if out := w.ok("list"); !strings.Contains(out, "armed since "+when) {
			t.Errorf("list: %s", out)
		}
		if out := w.ok("status", "b", "--session", "S2"); out != "this session (S2) holds local:b\nwaiter: none on this machine\n" {
			t.Errorf("status: %q", out)
		}
	})

	t.Run("the state files cannot be listed", func(t *testing.T) {
		w := newNamesWorld(t)
		w.ok("register", "b", "--client", "codex", "--role", "r")
		w.ok("claim", "b", "--session", "S1")
		if err := os.WriteFile(waitstate.Dir(w.root), nil, 0o600); err != nil {
			t.Fatal(err)
		}
		if out := w.ok("status", "b", "--session", "S1"); !strings.Contains(out, "waiter: unknown") {
			t.Errorf("status: %q", out)
		}
	})

	t.Run("a name nobody registered", func(t *testing.T) {
		w := newNamesWorld(t)
		recordCodex(w.root, "HOME", "the reason", observedCodex[0])
		for _, c := range callers {
			w.env = environ(c.env)
			if out, err := w.run(append([]string{"status", "b"}, c.args...)...); err == nil || out != "" {
				t.Errorf("%s: %q %v", c.name, out, err)
			}
		}
	})

	t.Run("the holder cannot be read", func(t *testing.T) {
		w := newNamesWorld(t)
		w.ok("register", "b", "--client", "codex", "--role", "r")
		w.ok("claim", "b", "--session", "S1")
		var out strings.Builder
		call := func(method, path string, body any) (int, []byte, error) {
			if path == "/v1/names/b" {
				return 500, nil, nil
			}
			return namesSocket(method, path, body)
		}
		err := runNames([]string{"status", "b", "--session", "S2"}, namesEnv{call: call, root: w.root, dir: w.checkout, getenv: func(string) string { return "" }, out: &out})
		if got := errText(err); got != "this session does not hold local:b: "+others["codex"] || out.String() != "" {
			t.Errorf("%q %q", got, out.String())
		}
	})
}

func errText(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

// setCodexStatusTime gives the one recorded Codex home a fixed time.
func setCodexStatusTime(t *testing.T, root string, at time.Time) {
	t.Helper()
	files, _ := filepath.Glob(filepath.Join(codexStatusDir(root), "*.json"))
	if len(files) != 1 {
		t.Fatalf("status files: %q", files)
	}
	var s codexStatus
	b, err := os.ReadFile(files[0])
	if err == nil {
		err = json.Unmarshal(b, &s)
	}
	if err != nil {
		t.Fatal(err)
	}
	s.At = at
	b, _ = json.Marshal(s)
	if err := os.WriteFile(files[0], b, 0o600); err != nil {
		t.Fatal(err)
	}
}

// The closed table of the status's reading: every combination of the
// fields of the holder's file that decide it, and the states outside the
// file. An empty name with a reason is written by no code path: a reason is
// kept only with a local name.
func TestHolderWaiterStates(t *testing.T) {
	defer func(f func(procid.Process) procid.State) { checkProcess = f }(checkProcess)
	state := map[string]procid.State{"alive": procid.Alive, "gone": procid.Gone, "unknown": procid.Unknown}
	const reason = "none: Codex's control socket cannot be used (aimem names status NAME)"
	rows := 0
	for _, c := range []struct {
		name, token, why, process string
		want                      string
	}{
		{"b", "", "", "none", "-"},
		{"b", "", "socket", "none", reason},
		{"b", "T", "", "none", "unknown"},
		{"b", "T", "", "alive", "armed"},
		{"b", "T", "", "gone", "ended"},
		{"b", "T", "", "unknown", "unknown"},
		{"b", "T", "socket", "none", "unknown"},
		{"b", "T", "socket", "alive", "armed"},
		{"b", "T", "socket", "gone", reason},
		{"b", "T", "socket", "unknown", "unknown"},
		{"a", "", "", "none", "-"},
		{"a", "", "socket", "none", "-"},
		{"a", "T", "", "none", "-"},
		{"a", "T", "", "alive", "-"},
		{"a", "T", "", "gone", "-"},
		{"a", "T", "", "unknown", "-"},
		{"a", "T", "socket", "none", "-"},
		{"a", "T", "socket", "alive", "-"},
		{"a", "T", "socket", "gone", "-"},
		{"a", "T", "socket", "unknown", "-"},
		{"", "", "", "none", "-"},
		{"", "", "socket", "none", reason},
		{"", "T", "", "none", "unknown"},
		{"", "T", "", "alive", "-"},
		{"", "T", "", "gone", "-"},
		{"", "T", "", "unknown", "-"},
		{"", "T", "socket", "none", "unknown"},
		{"", "T", "socket", "alive", "-"},
		{"", "T", "socket", "gone", "-"},
		{"", "T", "socket", "unknown", "-"},
	} {
		rows++
		root := t.TempDir()
		s := waitstate.State{Name: c.name, Token: c.token, NoWaiter: c.why, ArmedAt: time.Now()}
		if c.process != "none" {
			s.PID, s.PIDStart = 7, "s"
		}
		checkProcess = func(procid.Process) procid.State { return state[c.process] }
		putState(t, root, "H", s)
		// The list says the same of the holder's file alone. A file that
		// names b and holds neither a waiter nor a reason, which no release
		// writes, is unknown there: it goes on to the files that name b.
		listed := c.want
		if c.name == "b" && c.token == "" && c.why == "" {
			listed = "unknown"
		}
		if got, _, _ := strings.Cut(waiterLooks(root, []msgstore.Name{{Name: "b", Holder: "H"}})["b"].column(), " since "); got != listed {
			t.Errorf("the list: name %q, token %q, reason %q, process %s: %q, want %q", c.name, c.token, c.why, c.process, got, listed)
		}
		// Another session's armed file never speaks for the holder.
		putState(t, root, "OTHER", waitstate.State{Name: "b", Token: "T", PID: 8, PIDStart: "s", ArmedAt: time.Now()})
		if c.name == "" && c.process != "none" {
			// A hub-only waiter: the list goes on to the files that name b.
			if l := waiterLooks(root, []msgstore.Name{{Name: "b", Holder: "H"}})["b"]; l.state.Session != "OTHER" {
				t.Errorf("the list beside another file: token %q, reason %q, process %s: %+v", c.token, c.why, c.process, l)
			}
		}
		got, _, _ := strings.Cut(holderWaiter(root, "H", "b").column(), " since ")
		if got != c.want {
			t.Errorf("name %q, token %q, reason %q, process %s: %q, want %q", c.name, c.token, c.why, c.process, got, c.want)
		}
	}
	if rows != 30 {
		t.Fatalf("%d rows, want 30", rows)
	}

	root := t.TempDir()
	if got := holderWaiter(root, "H", "b").column(); got != "-" {
		t.Errorf("no file: %q", got)
	}
	putState(t, root, "OTHER", waitstate.State{Name: "b"})
	if err := os.WriteFile(waitstate.Path(root, "H"), []byte("not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := holderWaiter(root, "H", "b").column(); got != "unknown" {
		t.Errorf("an unreadable file: %q", got)
	}
	root = t.TempDir()
	if err := os.WriteFile(waitstate.Dir(root), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if got := holderWaiter(root, "H", "b").column(); got != "unknown" {
		t.Errorf("a directory that cannot be listed: %q", got)
	}
}

// Every way a session comes to hold a local name, with the file that its own
// waiter writes at the end of a turn: the status says "armed" for exactly
// the name that waiter waits for.
func TestNamesStatusWaysToHold(t *testing.T) {
	lockWaits(t, hangGuard)
	self, st := procid.Lookup(int64(os.Getpid()))
	if st != procid.Alive {
		t.Fatalf("this process: %v", st)
	}
	bind := func(w *namesWorld, name string) { w.ok("bind", name) }
	claim := func(w *namesWorld, name, session string, more ...string) {
		w.ok(append([]string{"claim", name, "--session", session}, more...)...)
	}
	for _, tc := range []struct {
		name string
		set  func(w *namesWorld)
		arms []string          // the sessions whose turn ends, in this order
		want map[string]string // the name, and what its status says
	}{
		{"the checkout's binding", func(w *namesWorld) { bind(w, "b"); claim(w, "b", "S1") }, []string{"S1"},
			map[string]string{"b": "armed, session S1"}},
		{"a claim by hand, in a checkout with no binding", func(w *namesWorld) { claim(w, "b", "S1") }, nil,
			map[string]string{"b": "none on this machine"}},
		{"two local names in one session", func(w *namesWorld) { bind(w, "a"); claim(w, "a", "S1"); claim(w, "b", "S1") }, []string{"S1"},
			map[string]string{"a": "armed, session S1", "b": "none on this machine"}},
		{"AIMEM_NAME over the binding", func(w *namesWorld) {
			bind(w, "a")
			w.env[msgstore.NameEnv] = "b"
			claim(w, "a", "S1")
			claim(w, "b", "S1")
		}, []string{"S1"}, map[string]string{"a": "none on this machine", "b": "armed, session S1"}},
		{"a claim by hand, in a checkout bound to a hub name", func(w *namesWorld) { bindTestHub(t, w.root, w.checkout); claim(w, "b", "S1") }, []string{"S1"},
			map[string]string{"b": "none on this machine"}},
		{"a hub name bound beside the local one", func(w *namesWorld) {
			bindTestHub(t, w.root, w.checkout)
			bind(w, "b")
			claim(w, "b", "S1")
		}, []string{"S1"}, map[string]string{"b": "armed, session S1"}},
		{"a take-over, before the new holder's turn ends", func(w *namesWorld) {
			bind(w, "b")
			claim(w, "b", "S1")
			putState(t, w.root, "S1", waitstate.State{Token: "T", Name: "b", PID: self.PID, PIDStart: self.Start, ArmedAt: time.Now()})
			claim(w, "b", "S2", "--take-over")
		}, nil, map[string]string{"b": "none on this machine"}},
		{"a take-over, after the new holder's turn ended", func(w *namesWorld) {
			bind(w, "b")
			claim(w, "b", "S1")
			putState(t, w.root, "S1", waitstate.State{Token: "T", Name: "b", PID: self.PID, PIDStart: self.Start, ArmedAt: time.Now()})
			claim(w, "b", "S2", "--take-over")
		}, []string{"S2"}, map[string]string{"b": "armed, session S2"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newNamesWorld(t)
			w.env["CLAUDE_CODE_ENTRYPOINT"] = interactiveEntrypoint
			for _, n := range []string{"a", "b"} {
				w.ok("register", n, "--client", "claude-code", "--role", "r")
			}
			tc.set(w)
			for _, s := range tc.arms {
				env := w.waiter("Stop", s, map[string]any{"cwd": w.checkout})
				env.self = self
				env.waitHub = func(ctx context.Context, _ any) (int, []byte, error) {
					<-ctx.Done()
					return 0, nil, ctx.Err()
				}
				ch := armed(env)
				w.armedAt(s, "")
				defer func() {
					waitstate.Remove(w.root, s, hangGuard)
					if answer(t, ch) {
						t.Error("the waiter woke the session")
					}
				}()
			}
			for n, want := range tc.want {
				out, err := w.run("status", n)
				if !strings.HasPrefix(out, "waiter: "+want) || err == nil {
					t.Errorf("%s: %q %v, want %q", n, out, err, want)
				}
			}
		})
	}
}
