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
// It wakes only a thread Codex says is idle, on an app server version the
// document lists as observed. Anything else (no socket, a socket that is
// not the user's, another version, a thread not loaded, an answer in a
// form it does not know) wakes nothing and is recorded once in a status
// file that `aimem names status` shows; nothing reaches the terminal.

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

// observedCodex are the app server versions the waiter was observed on.
// Another version wakes nothing until a release names it (criterion 5 of
// the task: another version is not woken unless the document says how it
// was shown).
var observedCodex = []string{"0.174.0"}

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
	home   string // the Codex home the app server uses
	socket string
	thread string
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
// a usable socket, an observed version, and a thread Codex has loaded
// (idle, or active with a turn). A session that cannot is never asked
// for, so no wake is recorded for it.
func codexArm(env waiterEnv, in hookInput) (*codexTarget, string, bool) {
	home := codexHome(in.TranscriptPath, env.getenv)
	if home == "" {
		return nil, "", false
	}
	t := &codexTarget{home: home, socket: codexSocket(home), thread: in.Session}
	st, ok := codexRead(env, t)
	return t, st, ok && (st == codexapp.Idle || st == codexapp.Active)
}

// codexRead reads the thread's status after checking the socket and the
// version, and records the reason when it cannot.
func codexRead(env waiterEnv, t *codexTarget) (string, bool) {
	c, ok := codexConnect(env, t)
	if !ok {
		return "", false
	}
	defer c.Close()
	st, err := c.ThreadStatus(t.thread)
	if err != nil {
		recordCodex(env.root, t.home, "the thread's status could not be read: "+codexReason(err), "")
		return "", false
	}
	if st != codexapp.Idle && st != codexapp.Active {
		recordCodex(env.root, t.home, "a session not on Codex's shared app server (its thread is "+st+"), which is not woken", "")
	}
	return st, true
}

func codexConnect(env waiterEnv, t *codexTarget) (codexConn, bool) {
	if err := env.checkSocket(t.socket); err != nil {
		recordCodex(env.root, t.home, err.Error(), "")
		return nil, false
	}
	c, v, err := codexDial(t.socket)
	if err != nil {
		recordCodex(env.root, t.home, "Codex's control socket did not answer: "+codexReason(err), "")
		return nil, false
	}
	if !slices.Contains(observedCodex, v) {
		c.Close()
		recordCodex(env.root, t.home, "Codex's app server "+v+" is not a version the waiter was observed on ("+strings.Join(observedCodex, ", ")+")", v)
		return nil, false
	}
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
		recordCodex(env.root, t.home, "the thread's status could not be read: "+codexReason(err), "")
	case st == codexapp.Active:
		now := time.Now().UTC()
		waitstate.Update(env.root, t.thread, waiterLockWait, func(s *waitstate.State, ok bool) bool {
			if !ok || !now.After(s.OwedAt) {
				return false
			}
			s.OwedAt = now
			return true
		})
	case st != codexapp.Idle:
		recordCodex(env.root, t.home, "a session not on Codex's shared app server (its thread is "+st+"), which is not woken", "")
	default:
		if err := c.StartTurn(t.thread, waiterLine); err != nil {
			recordCodex(env.root, t.home, "the turn could not be started: "+codexReason(err), "")
			return
		}
		recordCodex(env.root, t.home, "", "")
	}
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
	Reason  string    `json:"reason,omitempty"` // "": the last wake was given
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
		if json.Unmarshal(b, &old) == nil && old.Reason == reason && (version == "" || old.Version == version) {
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
		if s.Reason == "" {
			fmt.Fprintf(w, "Codex waiter (%s): it last woke a session at %s\n", s.Home, s.At.Local().Format(time.DateTime))
			continue
		}
		fmt.Fprintf(w, "Codex waiter (%s): wakes nothing since %s: %s\n", s.Home, s.At.Local().Format(time.DateTime), s.Reason)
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
