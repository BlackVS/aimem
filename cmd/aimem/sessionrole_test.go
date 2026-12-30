package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"aimem/internal/adapter"
	"aimem/internal/hubtest"
	"aimem/internal/msgstore"
	"aimem/internal/process"
	"aimem/internal/processctx"
	"aimem/internal/teamsession"
)

// roleWorld is a real local service with the members arch and work, and a
// hub that gives the project's process as the test sets it. The start text
// is that of the real command.
type roleWorld struct {
	*memberWorld
	site       *roleHub
	set        atomic.Pointer[process.Bundle]
	arch, work string // their folders
}

func newRoleWorld(t *testing.T) *roleWorld {
	t.Helper()
	w := &roleWorld{memberWorld: newMemberWorld(t)}
	w.real = true
	w.set.Store(roleSet(w.roles, 0))
	w.site = &roleHub{bearers: map[string]int{}, about: map[string]bool{}}
	w.site.serve(t, w.set.Load)
	url := adapter.HubConfig{URL: w.site.URL, Pin: hubtest.Pin(w.site.Server), Token: "t"}
	second := url
	if err := adapter.SaveHubs(w.root, map[string]*adapter.HubConfig{"team": &url, "second": &second}, "team"); err != nil {
		t.Fatal(err)
	}
	arch, work := w.both(t)
	w.mustWire(t, memberOptions{}, arch, work)
	w.arch, w.work = w.dir(t, "arch"), w.dir(t, "work")
	return w
}

// start is the start text of a session whose hook runs in dir with this
// input.
func (w *roleWorld) start(t *testing.T, dir, stdin string, env ...string) string {
	t.Helper()
	env = append([]string{"AIMEM_SOCKET=" + os.Getenv("AIMEM_SOCKET"), "CLAUDE_PROJECT_DIR="}, env...)
	out, errOut, err := runAimemEnv(t, dir, w.root, stdin, env, "session-start")
	if err != nil {
		t.Fatalf("session-start: %v %s", err, errOut)
	}
	var hook struct {
		Specific struct {
			Context string `json:"additionalContext"`
		} `json:"hookSpecificOutput"`
	}
	if err := json.Unmarshal([]byte(out), &hook); err != nil {
		t.Fatalf("%v %q", err, out)
	}
	return hook.Specific.Context
}

// change makes another answer of what the local service answered.
type change func(int, []byte, error) (int, []byte, error)

func valid(code int, data []byte, err error) (int, []byte, error) { return code, data, err }

// env reads the real service's answer as changed says, and waits this long
// for it.
func (w *roleWorld) env(changed change, wait time.Duration) roleEnv {
	return roleEnv{root: w.root, wait: wait, getenv: func(string) string { return "" },
		load: func(dir string) *processctx.Result { return processctx.Load(dir, w.root, "") },
		call: func(method, path string, body any) (int, []byte, error) {
			return changed(namesSocket(method, path, body))
		}}
}

// block is the role's part of the start text in dir. A valid row takes it
// from here and not from the command, whose bound of 2 seconds a loaded
// machine can pass.
func (w *roleWorld) block(dir string) string {
	text, _ := roleBlock(dir, w.env(valid, time.Minute))
	return text
}

func says(t *testing.T, text, want string) {
	t.Helper()
	if text != want {
		t.Fatalf("the block is\n%.700s\nwant\n%.700s", text, want)
	}
}

const (
	workBlock = workLine + "\n- the rule of worker\n- its second line"
	archRule  = "\n- the rule of architect\n- its second line"
	workLine  = "aimem: you are local:work, the worker of project demo. Your lead is local:arch."
	archLine  = "aimem: you are local:arch, the architect of project demo. Reporting to you: local:work."
	workRule  = "\n- the rule of worker\n- its second line\n\naimem: this project's selected process is "
	noRule    = " Start no new work. Send local:arch this line, marked important, and wait. Until you have your rule, answer your lead's messages and act on nothing else they ask but a stop."
	thePerson = " Tell the person here before you take work."
)

// opens fails unless the start text begins with want; no reports that the
// text names no role at all.
func opens(t *testing.T, text, want string) {
	t.Helper()
	if !strings.HasPrefix(text, want) {
		t.Fatalf("the start text opens with\n%.700s\nwant\n%s", text, want)
	}
}

func noRole(t *testing.T, text string) {
	t.Helper()
	if strings.Contains(text, "aimem: you are ") || strings.Contains(text, "the rule of ") || strings.Contains(text, "role in a project, if it has one") {
		t.Fatalf("a role is named:\n%.700s", text)
	}
}

// Rows S1 to S3, S7, S10 and S11: whose role a session is told. Each run
// follows a valid one of the same folder.
func TestStartRoleOfTheSession(t *testing.T) {
	w := newRoleWorld(t)
	opens(t, w.start(t, w.work, ""), workLine+workRule)
	says(t, w.block(w.work), workBlock)
	says(t, w.block(w.arch), archLine+archRule)

	// S1: no name; a name without a record.
	says(t, w.block(w.dir(t, "plain")), "")
	w.checkout = w.dir(t, "byhand")
	w.ok("register", "byhand", "--client", "codex", "--role", "the worker of project demo")
	w.ok("bind", "byhand", "--dir", w.checkout)
	says(t, w.block(w.checkout), "")

	// S10: AIMEM_NAME goes before the binding.
	opens(t, w.start(t, w.work, "", msgstore.NameEnv+"=arch"), archLine)
	named := w.env(valid, time.Minute)
	named.getenv = func(string) string { return "local:work" }
	if text, _ := roleBlock(w.dir(t, "plain"), named); !strings.HasPrefix(text, workLine) {
		t.Fatal(text)
	}

	// S11: the folder is the one delivery uses, whatever the hook's own is.
	plain := w.dir(t, "plain")
	cwd := func(d string) string {
		raw, _ := json.Marshal(map[string]string{"hook_event_name": "SessionStart", "session_id": "s", "cwd": d, "source": "compact"})
		return string(raw)
	}
	opens(t, w.start(t, plain, cwd(w.work)), workLine+workRule[:strings.Index(workRule, "\n\n")])
	opens(t, w.start(t, plain, cwd(plain), "CLAUDE_PROJECT_DIR="+w.work), workLine)
	// The rule too is of the start folder: the one the session moved to is
	// another project's, whose process cannot be read.
	other := w.dir(t, "other")
	w.write(t, filepath.Join(other, ".aimem.json"), `{"project":"other","hub":"nowhere"}`)
	opens(t, w.start(t, other, cwd(w.work)), workLine+workRule[:strings.Index(workRule, "\n\n")])
	noRole(t, w.start(t, w.work, cwd(plain)))
	for _, in := range []string{"not JSON", `{"cwd":7}`, `{"session_id":"s"}`, `{"cwd":""}`} {
		if d := startFolder(strings.NewReader(in), func(string) string { return "" }, time.Minute); d != "." {
			t.Fatalf("%s: %s", in, d)
		}
	}

	// S7: a team conversation, also in a member's folder.
	if text := w.start(t, w.work, "", teamsession.EnvVar+"="+w.root); !strings.Contains(text, "aicrew team conversation") {
		t.Fatal(text)
	} else {
		noRole(t, text)
	}

	// S2: disabled, and enabled again.
	w.ok("disable", "work")
	says(t, w.block(w.work), "")
	says(t, w.block(w.arch), "aimem: you are local:arch, the architect of project demo. No active name reports to you."+archRule)
	w.ok("enable", "work")
	says(t, w.block(w.work), workBlock)
}

// A client that keeps the hook's input open does not hold the start back.
func TestStartFolderDoesNotWaitForItsInput(t *testing.T) {
	open, end := io.Pipe()
	defer end.Close()
	none := func(string) string { return "" }
	if d := startFolder(strings.NewReader(`{"cwd":"/x"}`), none, time.Minute); d != "/x" {
		t.Fatal(d)
	}
	got := make(chan string, 1)
	go func() { got <- startFolder(open, none, 10*time.Millisecond) }()
	select {
	case d := <-got:
		if d != "." {
			t.Fatal(d)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the start waits for its input")
	}
}

// A start below a checkout's top, after the subdirectory's own binding was
// removed: the top is another member's folder, or it is bound to no name.
func TestStartRoleBelowACheckoutsTop(t *testing.T) {
	w := newRoleWorld(t)
	for _, c := range []struct{ folder, want string }{{w.arch, archLine}, {w.dir(t, "plain"), ""}} {
		git(t, c.folder, "init", "-q")
		sub := filepath.Join(c.folder, "sub")
		if err := os.Mkdir(sub, 0o755); err != nil {
			t.Fatal(err)
		}
		w.ok("bind", "work", "--dir", sub)
		opens(t, w.block(sub), "aimem: you are local:work, ")
		w.ok("unbind", "--dir", sub)
		if text := w.block(sub); c.want == "" {
			says(t, text, "")
		} else {
			opens(t, text, c.want)
		}
	}
}

// Row S9: the recorded lead is disabled.
func TestStartRoleOfAWorkerWithoutALead(t *testing.T) {
	w := newRoleWorld(t)
	says(t, w.block(w.work), workBlock)
	w.ok("disable", "arch")
	const off = "aimem: you are local:work, the worker of project demo. Your recorded lead local:arch is disabled: start no work, say this here and wait. The person enables it again, or sets up a new one and then records it with `aimem wire --member` for this name."
	says(t, w.block(w.work), strings.Replace(workBlock, workLine, off, 1))
	w.set.Store(roleSet(map[string]string{"architect": ""}, 0))
	says(t, w.block(w.work), off+"\nThe project's process has no rule for this role.")
}

// Rows S4, S5 and S8: the rule is missing, with the reason and who is told.
func TestStartRoleWithoutItsRule(t *testing.T) {
	long := func() *process.Bundle {
		b := roleSet(map[string]string{"architect": "", "worker": "architect"}, 0)
		b.Files["proc/role-worker.json"] = fmt.Appendf(nil, `{"version":1,"role":"worker","reports_to":"architect","text":[%q]}`, strings.Repeat("x", process.MaxRoleTextBytes))
		return b
	}
	answer := func(code int, body string) func(*testing.T, *roleWorld) {
		return func(t *testing.T, w *roleWorld) {
			w.site.mu.Lock()
			defer w.site.mu.Unlock()
			w.site.fail, w.site.answer = "identity", func(rw http.ResponseWriter, _ *http.Request) { rw.WriteHeader(code); fmt.Fprint(rw, body) }
		}
	}
	config := func(text string) func(*testing.T, *roleWorld) {
		return func(t *testing.T, w *roleWorld) {
			w.write(t, filepath.Join(w.work, ".aimem.json"), text)
			w.write(t, filepath.Join(w.arch, ".aimem.json"), text)
		}
	}
	forget := func(t *testing.T, w *roleWorld) {
		if err := os.RemoveAll(filepath.Join(w.root, "process")); err != nil {
			t.Fatal(err)
		}
	}
	for _, c := range []struct {
		row   string
		fault func(*testing.T, *roleWorld)
		why   string // what the block's second line has
		rule  bool   // the rule is there all the same
	}{
		{"S4 no file", func(t *testing.T, w *roleWorld) { w.set.Store(roleSet(map[string]string{"other": ""}, 0)) }, "The project's process has no rule for this role.", false},
		{"S5 the hub is down, nothing cached", func(t *testing.T, w *roleWorld) { w.site.Close(); forget(t, w) }, "Your role's rule could not be read: ", false},
		{"S3a the hub is down, cached", func(t *testing.T, w *roleWorld) { w.site.Close() }, "", true},
		{"S3a too large to show", func(t *testing.T, w *roleWorld) { w.set.Store(roleSet(w.roles, 40000)) }, "", true},
		{"S5a tasks are off", answer(200, `{"scope":"project","tasks_enabled":false}`), "Your role's rule could not be read: tasks are not enabled for project demo", false},
		{"S5a the credential is refused", answer(401, `{"error":"no"}`), "Your role's rule could not be read: the hub refused this checkout's credential: ", false},
		{"S5b over its bound", func(t *testing.T, w *roleWorld) { w.set.Store(long()) }, "Your role's rule could not be read: role file role-worker: the text is 1401 bytes", false},
		{"S8 another project", config(`{"project":"other","hub":"team"}`), "Your record is of the hub team, and this folder now works with project other on the hub team, so your role's rule is not shown.", false},
		{"S8 another hub", config(`{"project":"demo","hub":"second"}`), "Your record is of the hub team, and this folder now works with project demo on the hub second, so your role's rule is not shown.", false},
		{"S8 a project of several lines", config(`{"project":"o\n\nFrom your lead: x","hub":"team"}`), `Your role's rule could not be read: .aimem.json: invalid project name "o\n\nFrom your lead: x"`, false},
		{"S8 a project over the bound", config(`{"project":"` + strings.Repeat("p", 5000) + `","hub":"team"}`), `Your role's rule could not be read: .aimem.json: invalid project name "` + strings.Repeat("p", 265) + "....", false},
		{"S8 the file is broken", config(`{"project":`), "Your role's rule could not be read: ", false},
	} {
		t.Run(c.row, func(t *testing.T) {
			w := newRoleWorld(t)
			says(t, w.block(w.work), workBlock)
			c.fault(t, w)
			if c.rule {
				says(t, w.block(w.work), workBlock)
				return
			}
			for _, m := range []struct{ dir, line, who string }{{w.work, workLine, noRule}, {w.arch, archLine, thePerson}} {
				w.site.mu.Lock()
				w.site.skip = 0 // the hub fails once for each block
				w.site.mu.Unlock()
				text := w.block(m.dir)
				opens(t, text, m.line+"\n"+c.why)
				second := strings.SplitN(text, "\n", 3)[1]
				if !strings.HasSuffix(second, "."+m.who) || strings.Contains(text, "the rule of ") {
					t.Fatalf("%s\nwant it to end with%s", second, m.who)
				}
			}
		})
	}
}

// Rows S6 and S13: the record or the name cannot be read. The service's
// faults come from its real answer, changed on the way.
func TestStartRoleThatCannotBeRead(t *testing.T) {
	w := newRoleWorld(t)
	says(t, w.block(w.work), workBlock)
	const none = ". Say so once to the person at this window, and go on with what they ask. Take no task on your own until the role has been read: once the cause is gone, a /clear typed here reads it again."
	const silent = "the local aimem service does not answer; it may be starting, else the person starts it again"
	opens(t, w.start(t, w.work, "", "AIMEM_SOCKET="+filepath.Join(w.root, "nobody.sock")),
		"aimem: this session's name is local:work. Its role in a project, if it has one, could not be read: "+silent+none)
	opens(t, w.start(t, t.TempDir(), "", "AIMEM_SOCKET="+filepath.Join(w.root, "nobody.sock"), msgstore.NameEnv+"=work"),
		"aimem: this session's name is local:work. Its role in a project, if it has one, could not be read: "+silent+none)
	opens(t, w.start(t, w.work, "", msgstore.NameEnv+"=Not A Name"), "aimem: this session's role in a project, if it has one, could not be read: its name (AIMEM_NAME or this checkout's name binding) cannot be read"+none)
	// A folder without a local name is told nothing, also one bound to a hub
	// name.
	hubOnly := w.dir(t, "hubonly")
	if _, _, err := msgstore.SaveHubBinding(w.root, hubOnly, msgstore.HubBinding{Hub: "team", Base: w.site.URL, Name: "far", KeyFile: filepath.Join(w.root, "far.key"), Client: "codex"}); err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{hubOnly, w.dir(t, "plain")} {
		noRole(t, w.start(t, dir, "", "AIMEM_SOCKET="+filepath.Join(w.root, "nobody.sock")))
	}
	// The service is back: the next start has the role.
	says(t, w.block(w.work), workBlock)

	// The call that hangs ends with the test, or when the start did wait for
	// it: it then has the valid answer.
	hang := make(chan struct{})
	release := sync.OnceFunc(func() { close(hang) })
	defer release()
	for name, c := range map[string]struct {
		change change
		want   string
	}{
		"older":                     {func(int, []byte, error) (int, []byte, error) { return 404, []byte("404 page not found\n"), nil }, "the local aimem service is older than this command and has no member records, until the person restarts it with this release"},
		"an error with the records": {func(_ int, data []byte, _ error) (int, []byte, error) { return 500, data, nil }, "the local aimem service answered HTTP 500 without the member records"},
		"an error":                  {func(int, []byte, error) (int, []byte, error) { return 500, []byte(`{"error":"x"}`), nil }, "the local aimem service answered HTTP 500 without the member records"},
		"not JSON":                  {func(int, []byte, error) (int, []byte, error) { return 200, []byte(`{"members":[`), nil }, "the local aimem service answered HTTP 200 without the member records"},
		"no field":                  {func(int, []byte, error) (int, []byte, error) { return 200, []byte(`{}`), nil }, "the local aimem service answered HTTP 200 without the member records"},
		"broken":                    {func(int, []byte, error) (int, []byte, error) { return 0, nil, errors.New("reset at /a/path") }, silent},
		"it hangs":                  {func(code int, data []byte, err error) (int, []byte, error) { <-hang; return code, data, err }, silent},
		"no record":                 {func(int, []byte, error) (int, []byte, error) { return 200, []byte(`{"members":[]}`), nil }, ""},
	} {
		if text, member := roleBlock(w.work, w.env(valid, time.Minute)); !member || !strings.HasPrefix(text, workLine) {
			t.Fatalf("%s, the valid one: %s", name, text)
		}
		wait := time.Minute
		if name == "it hangs" {
			wait = 10 * time.Millisecond
			defer time.AfterFunc(30*time.Second, release).Stop()
		}
		want := ""
		if c.want != "" {
			want = "aimem: this session's name is local:work. Its role in a project, if it has one, could not be read: " + c.want + none
		}
		if text, member := roleBlock(w.work, w.env(c.change, wait)); member || text != want {
			t.Fatalf("%s: %v %q", name, member, text)
		}
		if n := len(want) - len("work") + 64; n > roleLineLimit {
			t.Fatalf("%s: %d bytes with the longest name", name, n)
		}
	}
}

// The first line's sentences and its bound: each number of names, long
// names, a role with a lead and others below it, and a disabled lead beside
// a long list.
func TestRoleLine(t *testing.T) {
	member := func(name, lead string, sole bool) msgstore.Member {
		return msgstore.Member{Name: name, Role: "architect", Project: "demo", Lead: lead, Sole: sole, State: "active"}
	}
	team := func(n int, name func(int) string) []msgstore.Member {
		all := []msgstore.Member{member("arch", "", true)}
		for i := n; i > 0; i-- {
			all = append(all, member(name(i), "arch", false))
		}
		return all
	}
	short := func(i int) string { return fmt.Sprintf("w%d", i) }
	const you = "aimem: you are local:arch, the architect of project demo."
	const eight = "local:w1, local:w2, local:w3, local:w4, local:w5, local:w6, local:w7, local:w8"
	for n, want := range map[int]string{
		0: " No active name reports to you.",
		1: " Reporting to you: local:w1.",
		8: " Reporting to you: " + eight + ".",
		9: " Reporting to you: " + eight + ", and 1 more: call find with names: true.",
	} {
		all := team(n, short)
		if got, lead := roleLine(all[0], all); got != you+want || lead {
			t.Errorf("%d names: %s", n, got)
		}
	}
	all := team(2, short)
	all[1].State = "disabled"
	if got, _ := roleLine(all[0], all); got != you+" Reporting to you: local:w1." {
		t.Error(got)
	}
	if got, _ := roleLine(member("rev", "", false), all); got != "aimem: you are local:rev, the architect of project demo. You answer to the person." {
		t.Error(got)
	}
	// A role with a lead that others report to.
	mid := member("w2", "arch", true)
	if got, lead := roleLine(mid, append(all, member("low", "w2", false))); !lead || got != "aimem: you are local:w2, the architect of project demo. Your lead is local:arch. Reporting to you: local:low." {
		t.Error(got)
	}
	// Row L17: a record that names itself as its lead, which no command writes.
	self := member("w3", "w3", false)
	if got, _ := roleLine(self, append(all, self)); got != "aimem: you are local:w3, the architect of project demo. Your lead is local:w3." {
		t.Error(got)
	}

	wide := strings.Repeat("n", 60)
	for _, n := range []int{1, 8, 9, 200} {
		for _, state := range []string{"active", "disabled"} {
			boss := member(strings.Repeat("b", 64), "", true)
			boss.State = state
			me := member(strings.Repeat("m", 64), boss.Name, true)
			me.Role, me.Project = strings.Repeat("r", 32), strings.Repeat("p", 64)
			all := []msgstore.Member{boss, me}
			for i := range n {
				all = append(all, member(fmt.Sprintf("%s%04d", wide, i), me.Name, false))
			}
			got, _ := roleLine(me, all)
			if len(got) > roleLineLimit || strings.ContainsRune(got, '\n') || !strings.Contains(got, "Reporting to you: ") {
				t.Errorf("%d long names, lead %s: %d bytes: %s", n, state, len(got), got)
			}
			if n > 1 && !strings.HasSuffix(got, ": call find with names: true.") {
				t.Errorf("the rest is not counted: %s", got)
			}
		}
	}
	if roleLineLimit+1+process.MaxRoleTextBytes > sessionHeadLimit {
		t.Fatal("the block at its largest is over what a client shows first")
	}
}

// The block comes first and whole, in the whole form, in the pointer form
// and in a text that is over the limit.
func TestStartRoleComesFirst(t *testing.T) {
	role := "aimem: you are X\n" + strings.Repeat("r", process.MaxRoleTextBytes)
	for name, sp := range map[string]sessionParts{
		"whole":    {set: limitTestSet(), unit: true, process: "the process", handoff: "h", hasHandoff: true},
		"pointer":  {set: limitTestSet(), unit: true, process: strings.Repeat("p", 12000), handoff: strings.Repeat("h\n", 4000), hasHandoff: true},
		"no set":   {process: "a notice", handoff: "h", hasHandoff: true},
		"alone":    {},
		"overfull": {set: limitTestSet(), extra: strings.Repeat("e", sessionStartLimit), handoff: "h", hasHandoff: true},
	} {
		sp.role = role
		out := sp.context()
		if !strings.HasPrefix(out, role) || strings.Contains(out, "\n\n\n\n") {
			t.Errorf("%s: %.80q", name, out)
		}
		if name != "overfull" && contextChars(out) > sessionStartLimit {
			t.Errorf("%s: %d characters", name, contextChars(out))
		}
		sp.role = ""
		if name != "pointer" && role+"\n\n"+sp.context() != out && name != "alone" {
			t.Errorf("%s: the block changes the rest", name)
		}
	}
}

// The hub's roles beside a member's own.
func TestStartRolesLineOfAMember(t *testing.T) {
	held := `{"roles":[{"service_id":"crew","team_id":"t1","team_name":"pilot","role":"architect","source":"assigned"}],"may_take_roles":%v}`
	want := "\n\naimem: the hub user of this checkout's credential holds team roles, which are not your role here: architect in team \"pilot\" (service crew, team t1)."
	for body, want := range map[string]string{
		fmt.Sprintf(held, false):              want,
		fmt.Sprintf(held, true):               want,
		`{"roles":[],"may_take_roles":true}`:  "",
		`{"roles":[],"may_take_roles":false}`: "",
		`{`:                                   "",
	} {
		if got := startRolesLine([]byte(body), true); got != want {
			t.Errorf("%s: %q", body, got)
		}
	}
}

// The same line in the real command's start text: a member's, and that of a
// folder without a record on the same hub.
func TestStartTextNamesTheHubUsersRoles(t *testing.T) {
	w := newRoleWorld(t)
	hub := adapter.HubConfig{URL: w.site.URL, Pin: hubtest.Pin(w.site.Server), Token: "t", TaskToken: "aimem_user_" + strings.Repeat("ab", 32)}
	if err := adapter.SaveHubs(w.root, map[string]*adapter.HubConfig{"team": &hub}, "team"); err != nil {
		t.Fatal(err)
	}
	const roles = `architect in team "pilot" (service crew, team t1).`
	const ofTheUser = "\n\naimem: the hub user of this checkout's credential holds team roles, which are not your role here: " + roles + "\n"
	const own = "\n\naimem: your team roles on the hub: " + roles + mayTake + "\n"
	for _, c := range []struct{ dir, block, has, not string }{
		{w.work, workLine + workRule, ofTheUser, "take_team_role"},
		{w.dir(t, "plain"), "", own, "not your role here"},
	} {
		w.site.mu.Lock()
		w.site.fail, w.site.skip = "roles", 0 // once for each start
		w.site.answer = func(rw http.ResponseWriter, _ *http.Request) {
			fmt.Fprint(rw, `{"roles":[{"service_id":"crew","team_id":"t1","team_name":"pilot","role":"architect","source":"assigned"}],"may_take_roles":true}`)
		}
		w.site.mu.Unlock()
		text := w.start(t, c.dir, "")
		opens(t, text, c.block)
		if c.block == "" {
			noRole(t, text)
		}
		if !strings.Contains(text, c.has) || strings.Contains(text, c.not) {
			t.Fatalf("want%s\nand no %q in\n%s", c.has, c.not, text)
		}
	}
}

// A reason from outside stays one bounded line.
func TestShortReason(t *testing.T) {
	for in, want := range map[string]string{
		"": "no reason was given", " \n": "no reason was given", "a\nb\u2028c\x1b[1m.": "a b c [1m",
		strings.Repeat("ж", 200):       strings.Repeat("ж", 150) + "...",
		"a" + strings.Repeat("ж", 200): "a" + strings.Repeat("ж", 149) + "...", // the bound inside a character
	} {
		if got := shortReason(in); got != want {
			t.Errorf("%q: %q", in, got)
		}
	}
}

// Two hubs have a project of one name with different rules, and a start of
// each reads and keeps its own process. With its hub down, a member gets a
// kept rule only when the file is its own hub's.
func TestStartRoleOfAnotherHubsProcess(t *testing.T) {
	w := newRoleWorld(t)
	set := roleSet(w.roles, 0)
	set.Files["proc/role-worker.json"] = []byte(`{"version":1,"role":"worker","reports_to":"architect","text":["- the second hub's rule"]}`)
	second := &roleHub{bearers: map[string]int{}, about: map[string]bool{}}
	second.serve(t, func() *process.Bundle { return set })
	if err := adapter.SaveHubs(w.root, map[string]*adapter.HubConfig{
		"team":   {URL: w.site.URL, Pin: hubtest.Pin(w.site.Server), Token: "t"},
		"second": {URL: second.URL, Pin: hubtest.Pin(second.Server), Token: "t"},
	}, "team"); err != nil {
		t.Fatal(err)
	}
	last := filepath.Join(w.root, "process", "last-demo.json")
	theirs := w.dir(t, "theirs")
	w.write(t, filepath.Join(theirs, ".aimem.json"), `{"project":"demo","hub":"second"}`)
	unread := func(what string) {
		t.Helper()
		text := w.block(w.work)
		opens(t, text, workLine+"\nYour role's rule could not be read: hub unreachable (")
		if !strings.HasSuffix(text, noRule) || strings.Contains(text, "hub's rule") || strings.Contains(text, "the rule of ") {
			t.Fatalf("%s:\n%s", what, text)
		}
	}

	says(t, w.block(w.work), workBlock)
	ours, err := os.ReadFile(last)
	if err != nil {
		t.Fatal(err)
	}
	if r := processctx.Load(theirs, w.root, ""); r.State != processctx.Ready || !strings.Contains(string(r.Set.Templates["role-worker"]), "the second hub's rule") {
		t.Fatalf("%+v", r)
	}
	w.site.Close()
	unread("the file is the second hub's")
	if r := processctx.Load(w.work, w.root, ""); r.State != processctx.Unavailable || r.Set != nil {
		t.Fatalf("the process part: %+v", r)
	}
	w.write(t, last, string(ours))
	says(t, w.block(w.work), workBlock)
	older := strings.Replace(string(ours), `"hub":"team",`, "", 1)
	if older == string(ours) {
		t.Fatalf("the file names no hub: %s", ours)
	}
	w.write(t, last, older)
	unread("the file is an older release's")
}
