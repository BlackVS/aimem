package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"aimem/internal/filelock"
	"aimem/internal/msgstore"
	"aimem/internal/procid"
	"aimem/internal/waitstate"
)

// putState writes a session's state file as a waiter would.
func putState(t *testing.T, root, session string, s waitstate.State) {
	t.Helper()
	s.Session = session
	if err := waitstate.Update(root, session, time.Second, func(st *waitstate.State, _ bool) bool { *st = s; return true }); err != nil {
		t.Fatal(err)
	}
}

// The column says "armed" only for a process with the recorded id AND
// start time: the same id with another start time (an id the system gave
// to another process) is "ended". A file without a process is unknown.
func TestWaiterLooksLiveness(t *testing.T) {
	self, st := procid.Lookup(int64(os.Getpid()))
	if st != procid.Alive {
		t.Skip("this platform cannot look at a process")
	}
	root := t.TempDir()
	armed := time.Date(2026, 12, 8, 9, 0, 0, 0, time.UTC)
	putState(t, root, "S1", waitstate.State{Name: "a", Client: "codex", PID: self.PID, PIDStart: self.Start, ArmedAt: armed})
	putState(t, root, "S2", waitstate.State{Name: "b", Client: "codex", PID: self.PID, PIDStart: self.Start + "x", ArmedAt: armed})
	putState(t, root, "S3", waitstate.State{Name: "c", Client: "claude", ArmedAt: armed})
	names := []msgstore.Name{{Name: "a"}, {Name: "b"}, {Name: "c"}, {Name: "d"}}
	got := waiterLooks(root, names)
	for name, want := range map[string]string{"a": "armed", "b": "ended", "c": "unknown", "d": ""} {
		if got[name].word != want {
			t.Errorf("%s: %q, want %q", name, got[name].word, want)
		}
	}
	if c := got["a"].column(); !strings.HasPrefix(c, "armed since ") {
		t.Errorf("column %q", c)
	}
	if c := got["d"].column(); c != "-" {
		t.Errorf("no file: column %q", c)
	}
}

// Two files name one name: the holder's speaks, whatever their times;
// without the holder's, the most recently armed one.
func TestWaiterLooksWhichFile(t *testing.T) {
	defer func(f func(procid.Process) procid.State) { checkProcess = f }(checkProcess)
	checkProcess = func(p procid.Process) procid.State {
		if p.PID == 2 {
			return procid.Alive
		}
		return procid.Gone
	}
	root := t.TempDir()
	early, late := time.Now().Add(-time.Hour), time.Now()
	putState(t, root, "OLD", waitstate.State{Name: "a", PID: 1, PIDStart: "s", ArmedAt: late})
	putState(t, root, "HOLDER", waitstate.State{Name: "a", PID: 2, PIDStart: "s", ArmedAt: early})
	got := waiterLooks(root, []msgstore.Name{{Name: "a", Holder: "HOLDER"}})["a"]
	if got.state.Session != "HOLDER" || got.word != "armed" {
		t.Errorf("holder's file: %+v", got)
	}
	got = waiterLooks(root, []msgstore.Name{{Name: "a", Holder: "NOBODY"}})["a"]
	if got.state.Session != "OLD" || got.word != "ended" {
		t.Errorf("most recently armed: %+v", got)
	}
}

// The holder's own file, found by its session's file name, speaks for the
// name: a file of the base release (a token and an arming time, no name
// and no process) reads unknown, and an unreadable holder's file reads
// unknown even beside a former holder's readable file that names the name.
func TestWaiterLooksHolderFile(t *testing.T) {
	defer func(f func(procid.Process) procid.State) { checkProcess = f }(checkProcess)
	checkProcess = func(procid.Process) procid.State { return procid.Alive }
	root := t.TempDir()
	if err := os.MkdirAll(waitstate.Dir(root), 0o700); err != nil {
		t.Fatal(err)
	}
	base := `{"turn":"idle","turn_at":"2026-12-07T10:00:00Z","token":"t1","armed_at":"2026-12-07T10:00:01Z"}`
	if err := os.WriteFile(waitstate.Path(root, "H"), []byte(base), 0o600); err != nil {
		t.Fatal(err)
	}
	got := waiterLooks(root, []msgstore.Name{{Name: "a", Holder: "H"}})["a"]
	if got.word != "unknown" || got.column() != "unknown" {
		t.Errorf("the base release's armed file: %+v", got)
	}

	putState(t, root, "OLD", waitstate.State{Name: "a", PID: 1, PIDStart: "s", ArmedAt: time.Now()})
	if err := os.WriteFile(waitstate.Path(root, "H"), []byte("not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	got = waiterLooks(root, []msgstore.Name{{Name: "a", Holder: "H"}})["a"]
	if got.word != "unknown" || got.state.Session == "OLD" {
		t.Errorf("an unreadable holder's file beside a former holder's: %+v", got)
	}
	var out bytes.Buffer
	printWaiter(&out, got)
	if !strings.Contains(out.String(), "could not be read") {
		t.Errorf("status line: %q", out.String())
	}
}

// One session holds two names and its waiter polls one of them. The
// record that names A speaks for A only: B shows no waiter. An
// unreadable holder's file, or one of the base release with no name,
// cannot say which name it polls, so both names read unknown.
func TestWaiterLooksTwoNamesOneHolder(t *testing.T) {
	defer func(f func(procid.Process) procid.State) { checkProcess = f }(checkProcess)
	checkProcess = func(procid.Process) procid.State { return procid.Alive }
	names := []msgstore.Name{{Name: "a", Holder: "S"}, {Name: "b", Holder: "S"}}
	root := t.TempDir()

	putState(t, root, "S", waitstate.State{Name: "a", Token: "t", PID: 1, PIDStart: "s", ArmedAt: time.Now()})
	got := waiterLooks(root, names)
	if got["a"].word != "armed" || got["b"].word != "" || got["b"].column() != "-" {
		t.Errorf("a record that names a: a %+v, b %+v", got["a"], got["b"])
	}

	for _, body := range []string{"not json", `{"token":"t1","armed_at":"2026-12-07T10:00:01Z"}`} {
		if err := os.WriteFile(waitstate.Path(root, "S"), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		got = waiterLooks(root, names)
		if got["a"].word != "unknown" || got["b"].word != "unknown" {
			t.Errorf("%s: a %+v, b %+v", body, got["a"], got["b"])
		}
	}
}

// A file that cannot be read, and a directory whose lock is not had in
// time, leave the names "unknown", never "-".
func TestWaiterLooksUnreadable(t *testing.T) {
	root := t.TempDir()
	putState(t, root, "S1", waitstate.State{Name: "a"})
	if err := os.WriteFile(filepath.Join(waitstate.Dir(root), "ffff.json"), []byte("not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	got := waiterLooks(root, []msgstore.Name{{Name: "a"}, {Name: "b"}})
	if got["b"].word != "unknown" || got["b"].column() != "unknown" {
		t.Errorf("a name no readable file names, beside a damaged file: %+v", got["b"])
	}

	lf, err := os.OpenFile(filepath.Join(waitstate.Dir(root), ".lock"), os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer lf.Close()
	if ok, err := filelock.TryLock(lf); !ok || err != nil {
		t.Fatalf("lock: %v %v", ok, err)
	}
	defer filelock.Unlock(lf)
	got = waiterLooks(root, []msgstore.Name{{Name: "a"}, {Name: "b"}})
	for _, n := range []string{"a", "b"} {
		if got[n].word != "unknown" {
			t.Errorf("%s with the lock held: %+v", n, got[n])
		}
	}
}

func TestPrintWaiter(t *testing.T) {
	var b bytes.Buffer
	at := time.Date(2026, 12, 8, 9, 0, 0, 0, time.UTC)
	printWaiter(&b, waiterLook{word: "armed", state: waitstate.State{Session: "S1", Client: "codex", PID: 7, ArmedAt: at,
		Turn: waitstate.Idle, TurnAt: at, CodexStatus: "idle", CodexStatusAt: at}})
	printWaiter(&b, waiterLook{})
	printWaiter(&b, waiterLook{word: "unknown"})
	out := b.String()
	for _, want := range []string{"waiter: armed, session S1, client codex, process 7", "turn idle since", "Codex said idle at its last wake check,",
		"waiter: none on this machine", "waiter: unknown (a waiter's state file could not be read)"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in:\n%s", want, out)
		}
	}
}
