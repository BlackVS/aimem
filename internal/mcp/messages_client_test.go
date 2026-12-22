package mcp

import (
	"errors"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"aimem/internal/msgstore"
	"aimem/internal/procid"
)

// The rows of task 01a29ddf: Claude Code changes its session (/resume,
// /clear, /branch) without telling the MCP server it started, so a call is
// made as the session that holds the name in the server's own client
// process, and as nobody else's. The service looks at real processes here.

const claudeHelper = "AIMEM_MCP_TEST_CLAUDE"

// claudeProcess is a running process whose program is called program: a
// copy of this test binary that waits for its input to end. stop ends it.
func claudeProcess(t *testing.T, program string) (p procid.Process, stop func()) {
	t.Helper()
	switch runtime.GOOS {
	case "linux", "darwin", "windows":
	default:
		t.Skip("no process lookup on " + runtime.GOOS)
	}
	if runtime.GOOS == "windows" {
		program += ".exe"
	}
	exe := filepath.Join(t.TempDir(), program)
	src, err := os.Open(os.Args[0])
	if err != nil {
		t.Fatal(err)
	}
	defer src.Close()
	dst, err := os.OpenFile(exe, os.O_CREATE|os.O_WRONLY, 0o700)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.Copy(dst, src); err != nil {
		t.Fatal(err)
	}
	if err := dst.Close(); err != nil {
		t.Fatal(err)
	}
	c := exec.Command(exe)
	c.Env = append(os.Environ(), claudeHelper+"=1")
	in, err := c.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Start(); err != nil {
		t.Fatal(err)
	}
	stopped := false
	stop = func() {
		if !stopped {
			stopped = true
			in.Close()
			c.Wait()
		}
	}
	t.Cleanup(stop)
	p, st := procid.Lookup(int64(c.Process.Pid))
	if st != procid.Alive {
		t.Fatalf("the process reads as %v", st)
	}
	return p, stop
}

// start is the session-start hook's claim of name in the client process p;
// end is the session-end hook's release.
func (m *messaging) start(name, session string, p procid.Process) {
	m.t.Helper()
	var out map[string]any
	if err := (&srv{api: m.api}).post("/v1/names/"+name+"/claim", map[string]any{"key": "k-" + name, "session": session, "pid": p.PID}, &out); err != nil {
		m.t.Fatal(err)
	}
}

func (m *messaging) end(name, session string) {
	m.t.Helper()
	var out map[string]any
	if err := (&srv{api: m.api}).post("/v1/names/"+name+"/release", map[string]any{"key": "k-" + name, "session": session}, &out); err != nil {
		m.t.Fatal(err)
	}
}

// server is the MCP server the client process p started while its session
// was own.
func (m *messaging) server(name, own string, p procid.Process) *srv {
	s := m.agent(map[string]string{msgstore.NameEnv: name, "CLAUDE_CODE_SESSION_ID": own})
	s.client = p
	return s
}

// The table for a local name, from the MCP server's side.
func TestSessionChangedInARunningClient(t *testing.T) {
	const other = "this process has session id s-old, and the claim records session s-new.\nIf this is the session that should hold the name, reconnect"
	p1, _ := claudeProcess(t, "claude")
	p2, stop2 := claudeProcess(t, "claude")
	node, _ := claudeProcess(t, "node")
	reused := p1
	reused.Start += "0"
	for name, c := range map[string]struct {
		claim  func(m *messaging)
		own    string
		server procid.Process
		refuse string // "": the call is made
	}{
		"1: the same id": {func(m *messaging) { m.start("arch", "s-old", p1) }, "s-old", p1, ""},
		"2: a clear, a resume, a branch, or a short first session at the start": {func(m *messaging) {
			m.start("arch", "s-old", p1)
			m.end("arch", "s-old")
			m.start("arch", "s-new", p1)
		}, "s-old", p1, ""},
		"3: another client":                 {func(m *messaging) { m.start("arch", "s-new", p1) }, "s-old", node, other},
		"4: resumed in a second client":     {func(m *messaging) { m.start("arch", "s-old", p1); m.start("arch", "s-old", node) }, "s-old", p1, ""},
		"5: the same, from an earlier id":   {func(m *messaging) { m.start("arch", "s-new", p1); m.start("arch", "s-new", node) }, "s-old", p1, other},
		"6: a person's take-over":           {func(m *messaging) { m.start("arch", "s-old", p1); m.claim("arch", "s-new", true) }, "s-old", p1, other},
		"7: the number reused":              {func(m *messaging) { m.start("arch", "s-new", p1) }, "s-old", reused, other},
		"8: the recorded process is gone":   {func(m *messaging) { m.start("arch", "s-new", p2); stop2() }, "s-old", p2, other},
		"9: no process recorded":            {func(m *messaging) { m.claim("arch", "s-new", false) }, "s-old", p1, other},
		"9: no process found by the server": {func(m *messaging) { m.start("arch", "s-new", p1) }, "s-old", procid.Process{}, other},
		"node is left out":                  {func(m *messaging) { m.start("arch", "s-new", node) }, "s-old", node, other},
		"11: no own id":                     {func(m *messaging) { m.start("arch", "s-new", p1) }, "", p1, "has no session id from its client"},
		"11: an own id of 129 characters":   {func(m *messaging) { m.start("arch", "s-new", p1) }, strings.Repeat("x", 129), p1, "a session id that aimem does not accept"},
		"12: disabled": {func(m *messaging) {
			m.start("arch", "s-new", p1)
			if err := m.operator(http.MethodPut, "/v1/names/arch/state", map[string]any{"state": "disabled"}); err != nil {
				m.t.Fatal(err)
			}
		}, "s-old", p1, "is disabled"},
		"12: between two sessions":       {func(m *messaging) { m.start("arch", "s-old", p1); m.end("arch", "s-old") }, "s-older", p1, "is not claimed"},
		"13: the end's release was lost": {func(m *messaging) { m.start("arch", "s-new", p1) }, "s-old", p1, ""},
	} {
		t.Run(name, func(t *testing.T) {
			m := newMessaging(t)
			m.named("worker")
			m.register("arch", "claude-code")
			c.claim(m)
			s := m.server("arch", c.own, c.server)
			text, isErr := call(t, s, "send", sendTo("worker", "k"))
			dir, dirErr := call(t, s, "find", map[string]any{"names": true})
			if dirErr {
				t.Fatalf("find names: %s", dir)
			}
			if c.refuse == "" {
				if isErr || !strings.Contains(text, "from local:arch") || !strings.HasPrefix(dir, "You act as local:arch.\n1 name") {
					t.Fatalf("%v %s\n%s", isErr, text, dir)
				}
				if text, isErr := call(t, s, "find", map[string]any{"message": "local:c1#1"}); isErr {
					t.Fatalf("find: %s", text)
				}
				return
			}
			if !isErr || !strings.HasPrefix(text, "error: this session does not act as local:arch: ") && !strings.HasPrefix(text, "this session does not act as local:arch: ") || !strings.Contains(text, c.refuse) {
				t.Fatalf("%v %s", isErr, text)
			}
			if !strings.HasPrefix(dir, "You act as no name on this machine: ") || !strings.Contains(dir, "\n1 name you may write to") {
				t.Fatalf("find names: %s", dir)
			}
			if c.own != "" && strings.Contains(text+dir, strings.Repeat("x", 129)) {
				t.Fatal("an id that is not valid is repeated")
			}
			if text, _ := call(t, m.agent(map[string]string{msgstore.NameEnv: "worker", "CLAUDE_CODE_SESSION_ID": "s-worker"}), "find", map[string]any{"message": "local:c1#1"}); !strings.Contains(text, "no conversation") {
				t.Fatalf("a refused send stored a message: %s", text)
			}
		})
	}
}

// refuseHolder is a service that stops answering at the holder's route: the
// transport's error carries the request's URL. asked counts the requests.
type refuseHolder struct {
	rt    http.RoundTripper
	asked int
}

func (r *refuseHolder) RoundTrip(q *http.Request) (*http.Response, error) {
	if strings.HasSuffix(q.URL.Path, "/holder") {
		r.asked++
		return nil, errors.New("the connection was closed")
	}
	return r.rt.RoundTrip(q)
}

// Row 11 with a service that does not answer: an id that is not valid is in
// no request of the listing, so no transport error can carry it.
func TestListingAsksNothingAboutAnInvalidID(t *testing.T) {
	p, _ := claudeProcess(t, "claude")
	for name, own := range map[string]string{"129 characters": strings.Repeat("x", 129), "a character no id has": "xxxx xxxx", "none": ""} {
		t.Run(name, func(t *testing.T) {
			m := newMessaging(t)
			m.named("worker")
			m.register("arch", "claude-code")
			m.start("arch", "s-new", p)
			s := m.server("arch", own, p)
			rt := &refuseHolder{rt: m.api.Transport}
			m.api.Transport = rt
			text, isErr := call(t, s, "find", map[string]any{"names": true})
			if isErr || rt.asked != 0 || strings.Contains(text, "xxxx") ||
				!strings.HasPrefix(text, "You act as no name on this machine: the client gave this session no session id that aimem accepts.\n1 name you may write to") {
				t.Fatalf("%d requests about the holder; %v %s", rt.asked, isErr, text)
			}
		})
	}
	t.Run("a valid id is asked about", func(t *testing.T) {
		m := newMessaging(t)
		m.register("arch", "claude-code")
		s := m.server("arch", "s-old", p)
		rt := &refuseHolder{rt: m.api.Transport}
		m.api.Transport = rt
		if text, isErr := call(t, s, "find", map[string]any{"names": true}); !isErr || rt.asked == 0 || strings.Contains(text, "You act as no name") {
			t.Fatalf("%d requests about the holder; %v %s", rt.asked, isErr, text)
		}
	})
}

// afterAnswer runs then after the first answer to a path that holds want.
type afterAnswer struct {
	rt   http.RoundTripper
	want string
	then func()
	edit func(body string) string
}

func (a *afterAnswer) RoundTrip(r *http.Request) (*http.Response, error) {
	resp, err := a.rt.RoundTrip(r)
	if err != nil || !strings.Contains(r.URL.String(), a.want) {
		return resp, err
	}
	raw, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	body := string(raw)
	if a.edit != nil {
		body = a.edit(body)
	}
	resp.Body = io.NopCloser(strings.NewReader(body))
	if then := a.then; then != nil {
		a.then = nil
		then()
	}
	return resp, nil
}

// The name changes hands between the question and the call: the store
// refuses the call, by the claim of that moment.
func TestHolderChangesBeforeTheCall(t *testing.T) {
	p, _ := claudeProcess(t, "claude")
	m := newMessaging(t)
	m.named("worker")
	m.register("arch", "claude-code")
	m.start("arch", "s-new", p)
	s := m.server("arch", "s-old", p)
	asked := &afterAnswer{rt: m.api.Transport, want: "/holder?", then: func() { m.claim("arch", "s-third", true) }}
	s.api = &http.Client{Transport: asked}
	text, isErr := call(t, s, "send", sendTo("worker", "k"))
	if asked.then != nil {
		t.Fatal("the service was not asked")
	}
	if !isErr || !strings.Contains(text, "this process has session id s-new, and the claim records session s-third") {
		t.Fatalf("%v %s", isErr, text)
	}
}

// An older service's answer has no session: the call goes under the own id.
func TestHolderAnswerOfAnOlderService(t *testing.T) {
	p, _ := claudeProcess(t, "claude")
	m := newMessaging(t)
	m.named("worker")
	m.register("arch", "claude-code")
	m.start("arch", "s-new", p)
	s := m.server("arch", "s-old", p)
	s.api = &http.Client{Transport: &afterAnswer{rt: m.api.Transport, want: "/holder?", edit: func(b string) string {
		if !strings.Contains(b, `"session":"s-new"`) {
			t.Errorf("the service's answer: %s", b)
		}
		return strings.Replace(b, `"session":`, `"unknown":`, 1)
	}}}
	if text, isErr := call(t, s, "send", sendTo("worker", "k")); !isErr || !strings.Contains(text, "this process has session id s-old") {
		t.Fatalf("%v %s", isErr, text)
	}
}

// A hub name: send, find and the listing are made as the session the
// service names for this client process, else as the own id; a name of
// another client is never asked about.
func TestHubSessionChangedInARunningClient(t *testing.T) {
	p := procid.Process{PID: 7, Start: "t1", Exe: "claude"}
	for name, c := range map[string]struct {
		server procid.Process
		client string
		want   string
	}{
		"the same process":     {p, "claude-code", "s-now"},
		"another process":      {procid.Process{PID: 8, Start: "t1"}, "claude-code", "s-hub"},
		"no process":           {procid.Process{}, "claude-code", "s-hub"},
		"a name of OpenCode's": {p, "opencode", "ses_own"},
	} {
		t.Run(name, func(t *testing.T) {
			m, fake := newHubMessaging(t)
			fake.holder, fake.in = "s-now", p
			s := m.hubAgent(false)
			s.client = c.server
			if c.client != "claude-code" {
				if _, _, err := msgstore.SaveHubBinding(m.root, s.local.dir, msgstore.HubBinding{Hub: "h1", Base: "https://hub.example:8443",
					Name: "w1", KeyFile: filepath.Join(t.TempDir(), "w1.key"), Client: c.client}); err != nil {
					t.Fatal(err)
				}
			}
			for tool, args := range map[string]map[string]any{"send": sendTo("hub:w2", "k"), "find": {"status": "unread"}} {
				fake.session = "none"
				if text, isErr := callMeta(t, s, tool, args, ocMeta("ses_own")); isErr || fake.session != c.want {
					t.Fatalf("%s as %q, want %q: %s", tool, fake.session, c.want, text)
				}
			}
			fake.session = "none"
			if text, isErr := callMeta(t, s, "find", map[string]any{"names": true}, ocMeta("ses_own")); isErr || fake.session != c.want {
				t.Fatalf("names as %q, want %q: %s", fake.session, c.want, text)
			}
		})
	}
}
