package main

import (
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
		free = "the name b is not claimed; a session claims it at its start with `aimem names claim`"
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
