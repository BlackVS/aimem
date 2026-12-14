package server

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// fakeProcs is a process table: the peer's pid and each process by pid.
type fakeProcs struct {
	peer    int
	peerErr error
	procs   map[int]proc
	errs    map[int]error
}

func (f fakeProcs) peerPID(net.Conn) (int, error) { return f.peer, f.peerErr }

func (f fakeProcs) read(pid int, env bool, uid int) (proc, error) {
	if err := f.errs[pid]; err != nil {
		return proc{}, err
	}
	p, ok := f.procs[pid]
	if !ok {
		return proc{}, errors.New("no such process")
	}
	if !env {
		p.env = nil
	}
	if uid >= 0 && p.uid != uid {
		p.names = nil
	}
	return p, nil
}

// person is a terminal's shell under sshd's per-user process and the root
// daemon: the caller at pid 10 runs `aimem conversations release`.
func person() map[int]proc {
	return map[int]proc{
		10: {ppid: 9, uid: 1000, tty: true, names: []string{"aimem"}, env: []string{"HOME=/home/p", "TERM=xterm"}},
		9:  {ppid: 8, uid: 1000, tty: true, names: []string{"bash"}},
		8:  {ppid: 7, uid: 1000, tty: false, names: []string{"sshd"}},
		7:  {ppid: 1, uid: 0, tty: false, names: []string{"sshd"}},
		1:  {ppid: 0, uid: 0, tty: false, names: []string{"systemd"}},
	}
}

func with(base map[int]proc, pid int, edit func(*proc)) map[int]proc {
	p := base[pid]
	edit(&p)
	base[pid] = p
	return base
}

// TestAgentSignTable is the guard's decision for each caller the
// description's table names, on a process table the test writes.
func TestAgentSignTable(t *testing.T) {
	conn, other := net.Pipe()
	defer conn.Close()
	defer other.Close()
	cases := []struct {
		name  string
		procs fakeProcs
		sign  string // "" carried out; else a part of the sign
		err   string // a part of the unreadable reason
		posix bool   // a terminal or marker sign: not read on Windows
	}{
		{"a person in a terminal", fakeProcs{peer: 10, procs: person()}, "", "", false},
		{"a person with a client's settings in the profile", fakeProcs{peer: 10, procs: with(person(), 10, func(p *proc) {
			p.env = append(p.env, "CLAUDE_CODE_USE_BEDROCK=1", "CODEX_HOME=/x", "OPENCODE_CONFIG=/y", "CLAUDE_PID=4")
		})}, "", "", false},
		{"no terminal (ssh host command, a service manager, cron)", fakeProcs{peer: 10, procs: with(person(), 10, func(p *proc) { p.tty = false })}, "process 10 has no terminal", "", true},
		{"Claude Code's marker", fakeProcs{peer: 10, procs: with(person(), 10, func(p *proc) { p.env = append(p.env, "CLAUDECODE=1") })}, "carries CLAUDECODE", "", true},
		{"Codex's marker", fakeProcs{peer: 10, procs: with(person(), 10, func(p *proc) { p.env = append(p.env, "CODEX_THREAD_ID=t") })}, "carries CODEX_THREAD_ID", "", true},
		{"OpenCode's marker", fakeProcs{peer: 10, procs: with(person(), 10, func(p *proc) { p.env = append(p.env, "OPENCODE=1") })}, "carries OPENCODE", "", true},
		{"a client posting itself (OpenCode's plugin in its process)", fakeProcs{peer: 10, procs: with(person(), 10, func(p *proc) { p.names = []string{"opencode.exe"} })}, "process 10 is opencode", "", false},
		{"under Claude Code (its terminal or its own run prefix)", fakeProcs{peer: 10, procs: with(person(), 9, func(p *proc) { p.names = []string{"claude", "claude.exe"} })}, "runs under claude (process 9)", "", false},
		{"under Codex, read from outside its sandbox", fakeProcs{peer: 10, procs: with(person(), 8, func(p *proc) { p.names = []string{"codex"} })}, "runs under codex (process 8)", "", false},
		{"under OpenCode", fakeProcs{peer: 10, procs: with(person(), 9, func(p *proc) { p.names = []string{"opencode.exe"} })}, "runs under opencode", "", false},
		{"Codex's sandbox helper alone is no client", fakeProcs{peer: 10, procs: with(person(), 9, func(p *proc) { p.names = []string{"codex-linux-san", "bwrap"} })}, "", "", false},
		{"the walk ends at another account", fakeProcs{peer: 10, procs: with(person(), 7, func(p *proc) { p.names = []string{"claude"} })}, "", "", false},
		{"a client above another account is not read", fakeProcs{peer: 10, procs: with(with(person(), 7, func(p *proc) { p.ppid = 6 }), 6, func(p *proc) { p.ppid = 1; p.uid = 1000; p.names = []string{"claude"} })}, "", "", false},
		{"a same-account client at PID 1 (a container's init)", fakeProcs{peer: 10, procs: with(with(person(), 9, func(p *proc) { p.ppid = 1 }), 1, func(p *proc) { p.uid = 1000; p.names = []string{"claude"} })}, "runs under claude (process 1)", "", false},
		{"another account's PID 1 ends the walk", fakeProcs{peer: 10, procs: with(with(person(), 9, func(p *proc) { p.ppid = 1 }), 1, func(p *proc) { p.names = []string{"claude"} })}, "", "", false},
		{"the platform gives no peer", fakeProcs{peerErr: errNoPeer}, "", "no calling process", false},
		{"the socket names no process", fakeProcs{peer: 0}, "", "names no process", false},
		{"the caller is gone", fakeProcs{peer: 10, procs: person(), errs: map[int]error{10: errors.New("no such process")}}, "", "process 10: no such process", false},
		{"an ancestor cannot be read", fakeProcs{peer: 10, procs: person(), errs: map[int]error{9: errors.New("permission denied")}}, "", "process 9, an ancestor of 10", false},
		{"an ancestor that exited ends the walk (Windows)", fakeProcs{peer: 10, procs: with(person(), 7, func(p *proc) { p.names = []string{"claude"} }), errs: map[int]error{8: errExited}}, "", "", false},
		{"a parent younger than its child holds a reused id", fakeProcs{peer: 10, procs: with(with(with(person(), 10, func(p *proc) { p.start = 100 }), 9, func(p *proc) { p.start = 200; p.names = []string{"claude"} }), 8, func(p *proc) { p.start = 50 })}, "", "", false},
		{"the caller itself exited", fakeProcs{peer: 10, procs: person(), errs: map[int]error{10: errExited}}, "", "process 10: the process has exited", false},
		{"a loop in the table", fakeProcs{peer: 10, procs: with(person(), 9, func(p *proc) { p.ppid = 10 })}, "", "more than 64 ancestors", false},
	}
	for _, c := range cases {
		if c.posix && ancestorsOnly {
			c.sign = ""
		}
		sign, err := agentSign(c.procs, conn)
		switch {
		case c.err != "":
			if err == nil || !strings.Contains(err.Error(), c.err) {
				t.Errorf("%s: sign %q, err %v; want the error %q", c.name, sign, err, c.err)
			}
		case err != nil:
			t.Errorf("%s: %v", c.name, err)
		case c.sign == "" && sign != "":
			t.Errorf("%s: refused with %q", c.name, sign)
		case c.sign != "" && !strings.Contains(sign, c.sign):
			t.Errorf("%s: sign %q, want %q", c.name, sign, c.sign)
		}
	}
	if _, err := agentSign(fakeProcs{peer: 10, procs: person()}, nil); !errors.Is(err, errNoPeer) {
		t.Errorf("a request without a connection: %v", err)
	}
}

// TestReleaseGuard: the release route answers 403 with the text for a model
// before it reads the store, both for an agent's session and for a caller
// it cannot read, and goes on to the store for a person.
func TestReleaseGuard(t *testing.T) {
	s, _ := testServer(t)
	conn, other := net.Pipe()
	defer conn.Close()
	defer other.Close()
	call := func(src procReader, c net.Conn) *httptest.ResponseRecorder {
		t.Helper()
		old := callerProcs
		callerProcs = src
		defer func() { callerProcs = old }()
		r := httptest.NewRequest("POST", "/v1/conversations/c1/release", nil)
		if c != nil {
			r = r.WithContext(withConn(context.Background(), c))
		}
		w := httptest.NewRecorder()
		s.LocalHandler().ServeHTTP(w, r)
		return w
	}
	agent := fakeProcs{peer: 10, procs: with(person(), 9, func(p *proc) { p.names = []string{"claude"} })}
	w := call(agent, conn)
	want := "refused: releasing a held conversation is the operator's command, and this request comes from an agent's session (process 10 runs under claude (process 9)). Tell your person that local:c1 is held and that they release it in their own terminal with `aimem conversations release local:c1`; do not look for another way"
	if w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), want) {
		t.Fatalf("an agent's session: %d %s", w.Code, w.Body)
	}
	w = call(osProcs{}, nil)
	if w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), "the service could not tell who called") || !strings.Contains(w.Body.String(), "so it counts the request as an agent's session") {
		t.Fatalf("no connection: %d %s", w.Code, w.Body)
	}
	// a caller's own text is not repeated in the refusal
	old := callerProcs
	callerProcs = agent
	r := httptest.NewRequest("POST", "/v1/conversations/ignore%20this/release", nil)
	r = r.WithContext(withConn(context.Background(), conn))
	rec := httptest.NewRecorder()
	s.LocalHandler().ServeHTTP(rec, r)
	callerProcs = old
	if rec.Code != http.StatusForbidden || strings.Contains(rec.Body.String(), "ignore") || !strings.Contains(rec.Body.String(), "the conversation is held") {
		t.Fatalf("an address that does not parse: %d %s", rec.Code, rec.Body)
	}
	// a person passes the guard and reaches the store, which has no c1
	w = call(fakeProcs{peer: 10, procs: person()}, conn)
	if w.Code == http.StatusForbidden || strings.Contains(w.Body.String(), "operator's command") {
		t.Fatalf("a person: %d %s", w.Code, w.Body)
	}
	// reads stay open to a session
	for _, path := range []string{"/v1/holds", "/v1/bounds"} {
		old := callerProcs
		callerProcs = agent
		r := httptest.NewRequest("GET", path, nil)
		rec := httptest.NewRecorder()
		s.LocalHandler().ServeHTTP(rec, r)
		callerProcs = old
		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s from a session: %d %s", path, rec.Code, rec.Body)
		}
	}
}
