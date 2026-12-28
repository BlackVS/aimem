package main

// Codex's waiter (docs/MESSAGES.md, "The waiter in Codex"). It is the same
// `aimem waiter` as Claude Code's, armed by an async entry at Codex's
// Stop; only the arming and the wake differ. It wakes the session with a
// turn started on Codex's app-server control socket, in the thread whose
// id is the hook's session id (the lab, app server 0.174.0: the two are
// equal). On that socket it uses `initialize` with its `initialized`
// notification, `thread/read` for the holder's thread, and `turn/start`
// in the holder's thread, and nothing else.
//
// It wakes on any app server version whose answers have the known form
// (the owner's criterion 5, 2026-12-08), and only a thread Codex says is
// idle. Anything else (no socket, a socket that is not the user's, an
// answer in a form it does not know, an error, a thread not loaded)
// wakes nothing and is recorded once, with the server's version, in a
// status file that `aimem names status` shows; nothing reaches the
// terminal. A change of meaning behind an unchanged form is not detected
// here: the lab run on the current Codex before each release finds it.

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"aimem/internal/codexapp"
	"aimem/internal/privatefile"
	"aimem/internal/procid"
	"aimem/internal/waitstate"
)

// codexWord says whether a version was observed on this platform
// (observedCodex, one list per platform; docs/MESSAGES.md, "The waiter in
// Codex", names the same versions) or is woken on the form of its answers.
func codexWord(v string) string {
	if slices.Contains(observedCodex, v) {
		return "observed"
	}
	return "woken on the form"
}

// codexDialWait bounds one use of the socket.
const codexDialWait = 5 * time.Second

// codexConn is what the waiter needs of a connection; tests give a fake.
type codexConn interface {
	ThreadStatus(thread string) (string, error)
	StartTurn(thread, text string) error
	Close() error
}

// codexTarget is a Codex session the waiter serves.
type codexTarget struct {
	home    string // the Codex home the app server uses
	socket  string
	thread  string
	version string   // the app server's, once connected
	gave    channels // the names the wake is for
}

// codexDial connects and checks the version; tests replace it.
var codexDial = func(socket string) (codexConn, string, error) {
	c, err := codexapp.Dial(socket, version, time.Now().Add(codexDialWait))
	if err != nil {
		return nil, "", err
	}
	return c, c.Version, nil
}

// codexHome is the Codex home of a session: the part of its transcript's
// path before the last "/sessions/" (Codex keeps a session's rollout under
// <CODEX_HOME>/sessions/), else Codex's own rule, CODEX_HOME or ~/.codex.
func codexHome(transcript string, getenv func(string) string) string {
	t := filepath.ToSlash(transcript)
	if i := strings.LastIndex(t, "/sessions/"); i > 0 {
		return filepath.FromSlash(t[:i])
	}
	if h := getenv("CODEX_HOME"); h != "" {
		return h
	}
	if h, err := os.UserHomeDir(); err == nil {
		return filepath.Join(h, ".codex")
	}
	return ""
}

// codexSocket is the control socket of a Codex home
// (app_server_control_socket_path, codex-rs app-server-transport).
func codexSocket(home string) string {
	return filepath.Join(home, "app-server-control", "app-server-control.sock")
}

// codexArm decides, at arming, whether this Codex session can be woken:
// a usable socket, answers in the known form, and a thread Codex has
// loaded (idle, or active with a turn). A session that cannot is never
// asked for, so no wake is recorded for it.
//
// The status file is the Codex home's, so it records only what is true of
// the home: the socket, the form of the answers and the version. A thread
// that is not loaded or in a system error is a fact about one session (a
// `codex exec` run, a terminal outside the shared app server), recorded
// in no home's file, while the home's other sessions are woken.
//
// Without a target it answers why: one of the noWaiter words.
func codexArm(env waiterEnv, in hookInput) (*codexTarget, string) {
	home := codexHome(in.TranscriptPath, env.getenv)
	if home == "" {
		return nil, noWaiterSocket
	}
	t := &codexTarget{home: home, socket: codexSocket(home), thread: in.Session}
	c, ok := codexConnect(env, t)
	if !ok {
		return nil, noWaiterSocket
	}
	defer c.Close()
	st, err := c.ThreadStatus(t.thread)
	switch {
	case err != nil:
		recordCodex(env.root, t.home, "the thread's status could not be read: "+codexReason(err), t.version)
		return nil, noWaiterSocket
	case st == codexapp.SystemError:
		return nil, noWaiterError
	case st != codexapp.Idle && st != codexapp.Active:
		return nil, noWaiterNotShared
	}
	recordCodex(env.root, t.home, "", t.version)
	return t, ""
}

// Why a Codex session has no waiter, as its state file keeps it.
const (
	noWaiterNotShared = "not-shared"
	noWaiterError     = "error"
	noWaiterSocket    = "socket"
)

// noWaiterReason is a kept word's text in `aimem names list`; "" for a
// word this aimem does not know.
func noWaiterReason(word string) string {
	switch word {
	case noWaiterNotShared:
		return "not on Codex's shared app server"
	case noWaiterError:
		return "Codex reports an error for this session"
	case noWaiterSocket:
		return "Codex's control socket cannot be used (aimem names status NAME)"
	}
	return ""
}

// noteNoWaiter keeps in the session's state file why no waiter was armed at
// this turn's end. An earlier waiter of the same name may still run, so its
// fields stay. One that waits for another name than the checkout's present
// one ends as at an arming that works: its token is gone, so it finishes
// its open request and asks no more, and a wake it still decides waits for
// this turn's end (settled).
func noteNoWaiter(env waiterEnv, session, name, why string) {
	now := time.Now().UTC()
	waitstate.Update(env.root, session, waiterLockWait, func(s *waitstate.State, _ bool) bool {
		polls, known := waiterName(*s)
		ends := s.Token != "" && known && polls != name
		if ends {
			s.Token, s.ArmedAt = "", now
			s.Name, s.Client, s.PID, s.PIDStart = "", "", 0, ""
			s.CodexStatus, s.CodexStatusAt = "", time.Time{}
		}
		if !showNoWaiter || name == "" { // the list shows local names only
			return ends
		}
		s.Session, s.Name, s.Client = session, name, "codex"
		s.NoWaiter, s.NoWaiterAt = why, now
		return true
	})
}

// codexConnect checks the socket, connects, and keeps the server's
// version on t.
func codexConnect(env waiterEnv, t *codexTarget) (codexConn, bool) {
	if err := env.checkSocket(t.socket); err != nil {
		recordCodex(env.root, t.home, err.Error(), t.version)
		return nil, false
	}
	c, v, err := codexDial(t.socket)
	if err != nil {
		recordCodex(env.root, t.home, "Codex's control socket did not answer: "+codexReason(err), t.version)
		return nil, false
	}
	t.version = v
	return c, true
}

// codexReason is an error's kind for the status file, never an answer's
// text.
func codexReason(err error) string {
	var rpc *codexapp.RPCError
	switch {
	case errors.As(err, &rpc):
		return rpc.Error()
	case errors.Is(err, codexapp.ErrForm):
		return "an answer in a form aimem does not know"
	}
	return "no answer"
}

// codexWake wakes the session after the waiter decided to: a turn with the
// fixed line when Codex says the thread is idle. When Codex says a turn
// runs, the wake is owed, as for a turn the state file shows running: that
// turn's end arms a waiter that gives it. Anything else wakes nothing.
func codexWake(env waiterEnv, t *codexTarget) {
	c, ok := codexConnect(env, t)
	if !ok {
		return
	}
	defer c.Close()
	st, err := c.ThreadStatus(t.thread)
	if err == nil {
		noteCodexStatus(env.root, t.thread, st)
	}
	switch {
	case err != nil:
		recordCodex(env.root, t.home, "the thread's status could not be read: "+codexReason(err), t.version)
	case st == codexapp.Active:
		now := time.Now().UTC()
		waitstate.Update(env.root, t.thread, waiterLockWait, func(s *waitstate.State, ok bool) bool {
			return ok && owe(s, t.gave, now)
		})
	case st != codexapp.Idle:
		// The thread unloaded since the arming, or failed: a fact about
		// this session, not the home's.
	default:
		if err := c.StartTurn(t.thread, waiterLine); err != nil {
			recordCodex(env.root, t.home, "the turn could not be started: "+codexReason(err), t.version)
			var rpc *codexapp.RPCError
			if errors.As(err, &rpc) {
				// Codex refused: no turn runs. The service counted the
				// wake already (W3); here it is not given, so it is owed
				// again and the turn is idle for the next waiter. An answer
				// in an unknown form may have started a turn, so that one
				// stays given.
				unGive(env.root, t.thread, t.gave)
			}
			return
		}
		recordCodex(env.root, t.home, "", t.version)
	}
}

// unGive undoes the waiter's mark of a wake that was not given.
func unGive(root, session string, gave channels) {
	now := time.Now().UTC()
	waitstate.Update(root, session, waiterLockWait, func(s *waitstate.State, ok bool) bool {
		if !ok {
			return false
		}
		s.Turn, s.TurnAt = waitstate.Idle, now
		owe(s, gave, now)
		return true
	})
}

// noteCodexStatus keeps the thread's status as Codex last gave it, for
// the operator's view.
func noteCodexStatus(root, session, st string) {
	now := time.Now().UTC()
	waitstate.Update(root, session, waiterLockWait, func(s *waitstate.State, ok bool) bool {
		if !ok {
			return false
		}
		s.CodexStatus, s.CodexStatusAt = st, now
		return true
	})
}

// codexStatus is one Codex home's status file.
type codexStatus struct {
	Home    string    `json:"home"`
	Reason  string    `json:"reason,omitempty"` // "": the answers have the known form
	Version string    `json:"version,omitempty"`
	At      time.Time `json:"at"`
}

func codexStatusDir(root string) string { return filepath.Join(root, "codex-waiter") }

func codexStatusPath(root, home string) string {
	sum := sha256.Sum256([]byte(home))
	return filepath.Join(codexStatusDir(root), hex.EncodeToString(sum[:8])+".json")
}

// recordCodex writes a Codex home's status when its reason changes, so
// the file says each reason once, with the time it first held.
func recordCodex(root, home, reason, version string) {
	p := codexStatusPath(root, home)
	if b, err := os.ReadFile(p); err == nil {
		var old codexStatus
		if json.Unmarshal(b, &old) == nil && old.Reason == reason && old.Version == version {
			return
		}
	}
	if privatefile.MkdirPrivate(codexStatusDir(root)) != nil {
		return
	}
	b, err := json.Marshal(codexStatus{Home: home, Reason: reason, Version: version, At: time.Now().UTC()})
	if err != nil {
		return
	}
	// The temporary file is this process's own: one that a writer killed
	// before its rename left behind never blocks a later write.
	tmp := p + "." + strconv.Itoa(os.Getpid()) + ".tmp"
	f, err := privatefile.Create(tmp)
	if err != nil {
		return
	}
	_, werr := f.Write(b)
	if cerr := f.Close(); werr != nil || cerr != nil {
		os.Remove(tmp)
		return
	}
	if os.Rename(tmp, p) != nil {
		os.Remove(tmp)
	}
}

// printCodexStatus writes one line per Codex home whose waiter recorded a
// reason, for `aimem names status`.
func printCodexStatus(w io.Writer, root string) {
	ents, err := os.ReadDir(codexStatusDir(root))
	if err != nil {
		return
	}
	for _, e := range ents {
		if !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		b, err := os.ReadFile(filepath.Join(codexStatusDir(root), e.Name()))
		var s codexStatus
		if err != nil || json.Unmarshal(b, &s) != nil {
			fmt.Fprintln(w, "Codex waiter: a status file could not be read")
			continue
		}
		server := "app server version unknown"
		if s.Version != "" {
			server = "app server " + s.Version + ", " + codexWord(s.Version)
		}
		if s.Reason == "" {
			fmt.Fprintf(w, "Codex waiter (%s): %s; answers in the known form since %s\n", s.Home, server, s.At.Local().Format(time.DateTime))
			continue
		}
		fmt.Fprintf(w, "Codex waiter (%s): %s; wakes nothing since %s: %s\n", s.Home, server, s.At.Local().Format(time.DateTime), s.Reason)
	}
}

// watchProcess is closed when p is no longer running; nil when p is not
// known. Codex's waiter watches its host, the app server, which may not
// be its parent when a shell between them did not replace itself.
func watchProcess(p procid.Process) <-chan struct{} {
	if p.PID <= 0 || p.Start == "" || procid.Check(p) != procid.Alive {
		return nil
	}
	gone := make(chan struct{})
	go func() {
		defer quietOnPanic()
		for {
			time.Sleep(2 * time.Second)
			if procid.Check(p) == procid.Gone {
				close(gone)
				return
			}
		}
	}()
	return gone
}
