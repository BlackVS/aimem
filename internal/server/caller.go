package server

// The guard of rule W4 (docs/DESIGN-agent-messaging.md, section 6a): an
// operator's command on the local socket is carried out for a person at a
// terminal and refused when its caller is an agent's session. The service
// reads the calling process from the socket and three signs of it: no
// controlling terminal, a client's marker variable in its environment, and
// a client's executable among the process and its ancestors. Any one sign
// refuses, and so does a caller the service cannot read.
//
// On Windows the guard rests on the ancestor sign alone (caller_windows.go).
// The stated limit: an agent that deliberately disguises its origin, on the
// same host and under the same OS user, is not stopped.

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"strings"
)

// clientMarkers are the variables each client sets for its tool calls, one
// exact name per client and never a prefix: a person's shell profile may
// hold a CLAUDE_CODE_* or CODEX_* setting of its own (measured on Claude
// Code 2.1.286, Codex CLI 0.172.0 and OpenCode 2.4.2).
var clientMarkers = []string{"CLAUDECODE", "CODEX_THREAD_ID", "OPENCODE"}

// clientNames are the clients' executables, matched on the base name with
// any ".exe" dropped (OpenCode's file is opencode.exe on Linux too).
var clientNames = []string{"claude", "codex", "opencode"}

// maxAncestors bounds the walk up the process tree.
const maxAncestors = 64

// errNoPeer is a socket or platform that names no calling process.
var errNoPeer = errors.New("the platform gives no calling process for this socket")

// errExited is a process no longer there. Where the platform does not
// reparent an orphan (Windows), an ancestor that exited ends the walk;
// the calling process itself having exited is a caller the service cannot
// read.
var errExited = errors.New("the process has exited")

// proc is what the guard reads of one process.
type proc struct {
	ppid  int
	uid   int
	tty   bool     // it has a controlling terminal
	names []string // its executable's base name, and on Linux its comm
	env   []string // NAME=value, read for the calling process only
	start int64    // its start time where the platform gives it, else 0
}

// procReader reads the calling process of a connection and the processes
// above it. read gives names only for a process of the account uid, and
// the environment only when env is set.
type procReader interface {
	peerPID(c net.Conn) (int, error)
	read(pid int, env bool, uid int) (proc, error)
}

// callerProcs is the platform's reader; a test of this package replaces it.
var callerProcs procReader = osProcs{}

// CallerForTests makes every caller of the socket a person at a terminal,
// or an agent's session, so a test of another package can run an operator's
// command. Nothing outside tests calls it.
func CallerForTests(person bool) (restore func()) {
	old := callerProcs
	callerProcs = fixedCaller(person)
	return func() { callerProcs = old }
}

type fixedCaller bool

func (fixedCaller) peerPID(net.Conn) (int, error) { return 1, nil }

func (person fixedCaller) read(int, bool, int) (proc, error) {
	if person {
		return proc{tty: true, names: []string{"sh"}}, nil
	}
	return proc{tty: true, names: []string{"claude"}}, nil
}

type connKey struct{}

// withConn keeps the accepted connection in the request's context, so the
// guard can ask the socket who called.
func withConn(ctx context.Context, c net.Conn) context.Context {
	return context.WithValue(ctx, connKey{}, c)
}

// agentSign is "" when the caller is a person at a terminal, else the sign
// that makes it an agent's session. An error is a caller the service could
// not read, which the guard refuses as well.
func agentSign(src procReader, c net.Conn) (string, error) {
	if c == nil {
		return "", errNoPeer
	}
	pid, err := src.peerPID(c)
	if err != nil {
		return "", err
	}
	if pid <= 0 {
		return "", errors.New("the socket names no process")
	}
	p, err := src.read(pid, true, -1)
	if err != nil {
		return "", fmt.Errorf("process %d: %w", pid, err)
	}
	if !ancestorsOnly {
		if !p.tty {
			return fmt.Sprintf("process %d has no terminal", pid), nil
		}
		if m := marker(p.env); m != "" {
			return fmt.Sprintf("process %d carries %s", pid, m), nil
		}
	}
	if n := clientName(p.names); n != "" {
		return fmt.Sprintf("process %d is %s", pid, n), nil
	}
	cur := p
	for i := 0; cur.ppid > 0; i++ {
		if i == maxAncestors {
			return "", fmt.Errorf("process %d has more than %d ancestors", pid, maxAncestors)
		}
		q, err := src.read(cur.ppid, false, p.uid)
		if errors.Is(err, errExited) {
			return "", nil
		}
		if err != nil {
			return "", fmt.Errorf("process %d, an ancestor of %d: %w", cur.ppid, pid, err)
		}
		// A client runs as the person's account; the walk ends at another
		// account's process (sshd, login, init's helpers).
		if q.uid != p.uid {
			return "", nil
		}
		// A "parent" that started after its child holds a reused id.
		if q.start != 0 && cur.start != 0 && q.start > cur.start {
			return "", nil
		}
		if n := clientName(q.names); n != "" {
			return fmt.Sprintf("process %d runs under %s (process %d)", pid, n, cur.ppid), nil
		}
		cur = q
	}
	return "", nil
}

// marker is the first client marker set in env, or "".
func marker(env []string) string {
	for _, kv := range env {
		k, _, _ := strings.Cut(kv, "=")
		for _, m := range clientMarkers {
			if k == m {
				return m
			}
		}
	}
	return ""
}

// clientName is the client one of names belongs to, or "".
func clientName(names []string) string {
	for _, n := range names {
		n = strings.TrimSuffix(strings.ToLower(n), ".exe")
		for _, c := range clientNames {
			if n == c {
				return c
			}
		}
	}
	return ""
}

// operatorOnly carries out nothing itself: it reports whether the request
// may run an operator's command, and writes the refusal when it may not.
// action names the command ("releasing a held conversation"); tell is what
// the session passes on to its person.
func (s *Server) operatorOnly(w http.ResponseWriter, r *http.Request, action, tell string) bool {
	c, _ := r.Context().Value(connKey{}).(net.Conn)
	sign, err := agentSign(callerProcs, c)
	if err == nil && sign == "" {
		return true
	}
	why := "this request comes from an agent's session (" + sign + ")"
	if err != nil {
		why = "the service could not tell who called (" + err.Error() + "), so it counts the request as an agent's session"
	}
	s.fail(w, http.StatusForbidden, fmt.Errorf("refused: %s is the operator's command, and %s. Tell your person that %s; do not look for another way", action, why, tell))
	return false
}
