package main

import (
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// The answers that `aimem project onboard` must not take for something
// else: a redirect of the local service, and a text that only quotes the
// service's answer for an unknown project.

// answers is a stand-in that gives the answer h to the requests that match,
// and counts them. A request with the mark that redirectTo puts on its
// target is counted as followed and goes on to the real service.
type answers struct {
	match          func(r *http.Request) bool
	h              http.HandlerFunc
	hits, followed int
}

func (a *answers) serve(next http.Handler, w http.ResponseWriter, r *http.Request) {
	if strings.Contains(r.URL.RawQuery, followedMark) {
		a.followed++
	} else if a.match != nil && a.match(r) {
		a.hits++
		a.h(w, r)
		return
	}
	next.ServeHTTP(w, r)
}

// give answers METHOD on path with h from now on.
func (a *answers) give(method, path string, h http.HandlerFunc) {
	*a = answers{h: h, match: func(r *http.Request) bool { return r.Method == method && r.URL.Path == path }}
}

func text(code int, body string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(code)
		io.WriteString(w, body)
	}
}

func redirectTo(code int, to string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		if to != "" {
			mark := "?"
			if strings.Contains(to, "?") {
				mark = "&"
			}
			to += mark + followedMark
			w.Header().Set("Location", to)
		}
		w.WriteHeader(code)
		io.WriteString(w, `{"error":"see `+to+`"}`)
	}
}

const (
	followedMark = "elsewhere=1"

	quotesIt = "HTTP 404: unknown project"
	redirect = "a redirect, which aimem does not follow"

	// Answers that name the reason twice. Go's decoder keeps the last one
	// that is not null.
	twoReasons    = `{"error":"unknown project, or no grant on it","Error":"unknown project"}`
	sameNameTwice = `{"error":"unknown project, or no grant on it","error":"unknown project"}`
	reasonAndNull = `{"error":"unknown project","ERROR":null}`
)

var redirectCodes = []int{301, 302, 303, 307, 308}

// record writes three records of p that differ from what the tests name.
func (g *recordsRig) record(p string) {
	g.set(p, "repository", `{"kind":"gitea","url":"`+repoA+`","access":"write"}`)
	g.set(p, "review_gates", `{"external_review":"required","external_reviewer":"review-bot"}`)
	g.set(p, "review_scope_owners", `{"accounts":["ann","bob"]}`)
}

// The answer for an unknown project is a 404 with exactly that reason, in
// the error field or as the whole plain text.
func TestUnknownProjectAnswer(t *testing.T) {
	g := newRecordsRig(t)
	var a answers
	standIn(t, a.serve)
	for _, tc := range []struct {
		code int
		body string
		none bool // it reads as "nothing recorded"
	}{
		{404, `{"error":"unknown project"}`, true},
		{404, `{"error":"unknown\u0020project","code":"x"}`, true},
		{404, `{"Error":"unknown project"}`, true},
		{404, "unknown project\n", true},
		{404, `{"error":"unknown  project"}`, false},
		{404, `{"error":" unknown project"}`, false},
		{404, `{"error":"Unknown project"}`, false},
		{404, `{"error":"unknown project, or no grant on it"}`, false},
		{404, `{"error":"` + quotesIt + `"}`, false},
		{404, twoReasons, false},
		{404, sameNameTwice, false},
		{404, reasonAndNull, false},
		{404, `{"error":"unknown project","code":"x","code":"y"}`, false},
		{404, `{"error":"unknown project"} {"error":"other"}`, false},
		{404, "unknown project x", false},
		{404, "404 page not found\n", false},
		{404, "", false},
		{400, `{"error":"unknown project"}`, false},
		{403, `{"error":"` + quotesIt + `"}`, false},
		{500, `{"error":"` + quotesIt + `"}`, false},
		{201, `{"error":"` + quotesIt + `"}`, false},
	} {
		for _, route := range []string{"/repository", "/review-gates"} {
			g.record("p")
			a.give(http.MethodGet, "/v1/projects/p"+route, text(tc.code, tc.body))
			have := readProjectRecords("p")
			err, none := have.repoErr, have.repo == nil
			if route == "/review-gates" {
				err, none = have.gatesErr, have.gates == nil && len(have.owners.Accounts) == 0
			}
			if (err == nil) != tc.none || !none || a.hits != 1 {
				t.Errorf("%s, %d %s: error %v, nothing read %v, %d requests", route, tc.code, tc.body, err, none, a.hits)
			}
		}
	}
}

// A read that is no answer about the project stops a run that names
// another value, before any change.
func TestOnboardReadsNoOtherAnswer(t *testing.T) {
	g := newRecordsRig(t)
	g.set("elsewhere", "tasks_enabled", "on")
	var a answers
	standIn(t, a.serve)
	n := 0
	for _, opt := range []struct {
		route string
		args  []string
	}{
		{"/repository", []string{"--repo-kind", "gitea", "--repo-url", repoB}},
		{"/review-gates", []string{"--external", "none"}},
		{"/review-gates", []string{"--scope-owner", "carol"}},
	} {
		// PROJECT in an answer stands for the project of the row.
		check := func(what, want string, h func(p string) http.HandlerFunc) {
			t.Helper()
			n++
			p := fmt.Sprintf("p%d", n)
			g.record(p)
			before := g.stored(p)
			a.give(http.MethodGet, "/v1/projects/"+p+opt.route, h(p))
			out, err := g.onboard(p, opt.args...)
			if a.hits != 1 || a.followed != 0 {
				t.Errorf("%q, %s: %d requests and %d followed", opt.args, what, a.hits, a.followed)
			}
			a = answers{}
			if err == nil || !strings.HasPrefix(err.Error(), "nothing changed: ") || !strings.Contains(err.Error(), want) || strings.Contains(err.Error(), followedMark) || out != "" {
				t.Errorf("%q, %s: %v\n%s", opt.args, what, err, out)
			}
			g.wantStored(fmt.Sprintf("%q, %s", opt.args, what), p, before)
		}
		answer := func(code int, body string) func(string) http.HandlerFunc {
			return func(p string) http.HandlerFunc { return text(code, strings.ReplaceAll(body, "PROJECT", p)) }
		}
		check("404 of a service without the route", "could not be read", answer(404, "404 page not found\n"))
		check("404 with a longer reason", "HTTP 404: unknown project, or", answer(404, `{"error":"unknown project, or no grant on it"}`))
		for _, body := range []string{twoReasons, sameNameTwice, reasonAndNull} {
			check("404 "+body, "HTTP 404: "+body, answer(404, body))
		}
		for _, code := range []int{201, 403, 500} {
			check(fmt.Sprint(code, " that quotes it"), fmt.Sprintf("HTTP %d: %s", code, quotesIt), answer(code, `{"error":"`+quotesIt+`"}`))
		}
		for _, body := range []string{ // refused by the decoder
			`{"project":"` + quotesIt + `","status":"not_set","review_gates":null,"repository":null}`,
			`{"project":"PROJECT","status":"set","review_gates":{"external_review":"` + quotesIt + `"},"repository":{"kind":"` + quotesIt + `"}}`,
			`{"project":"PROJECT","status":"not_set","review_gates":null,"repository":"` + quotesIt + `","scope_owners":{"status":"` + quotesIt + `"}}`,
		} {
			check("200 "+body, "", answer(200, body))
		}
		if opt.route == "/review-gates" {
			check("200 with the status", quotesIt, answer(200, `{"project":"PROJECT","status":"`+quotesIt+`","review_gates":null}`))
		}
		for _, code := range redirectCodes {
			want := fmt.Sprintf("HTTP %d: %s", code, redirect)
			for _, to := range []string{"/v1/projects/nowhere" + opt.route, "/v1/projects/elsewhere" + opt.route, "SAME", ""} {
				check(fmt.Sprintf("%d to %q", code, to), want, func(p string) http.HandlerFunc {
					return redirectTo(code, strings.ReplaceAll(to, "SAME", "/v1/projects/"+p+opt.route))
				})
			}
		}
		for _, code := range []int{300, 304} {
			check(fmt.Sprint(code), fmt.Sprintf("HTTP %d", code), func(string) http.HandlerFunc {
				return func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(code) }
			})
		}
	}
}

// A redirected write of a record is sent once, to no other project, and
// ends the run with the outcome not known.
func TestOnboardWritesNowhereElse(t *testing.T) {
	g := newRecordsRig(t)
	g.record("elsewhere")
	other := g.stored("elsewhere")
	var a answers
	standIn(t, a.serve)
	n := 0
	for _, opt := range []struct {
		route, what string
		args        []string
	}{
		{"/repository", "the repository", []string{"--repo-kind", "gitea", "--repo-url", repoB}},
		{"/review-gates", "the review gates", []string{"--external", "none"}},
	} {
		for _, code := range redirectCodes {
			for _, to := range []string{"/v1/projects/nowhere" + opt.route, "/v1/projects/elsewhere" + opt.route, "SAME", ""} {
				n++
				p := fmt.Sprintf("p%d", n)
				what := fmt.Sprintf("%s, %d to %q", opt.what, code, to)
				path := "/v1/projects/" + p + opt.route
				a.give(http.MethodPut, path, redirectTo(code, strings.ReplaceAll(to, "SAME", path)))
				out, err := g.onboard(p, opt.args...)
				if a.hits != 1 || a.followed != 0 {
					t.Errorf("%s: %d requests and %d followed", what, a.hits, a.followed)
				}
				a = answers{}
				if want := fmt.Sprintf("recording %s: HTTP %d: %s", opt.what, code, redirect) + notKnown(p); err == nil || err.Error() != want || strings.Contains(out, ": recorded") {
					t.Errorf("%s: %v\nwant %s\n%s", what, err, want, out)
				}
				g.wantStored(what, p, "- #0 | - #0 | - #0")
				g.wantStored(what+", the other project", "elsewhere", other)
			}
		}
	}
}

// userID is an id in a request's path.
var userID = regexp.MustCompile(`[0-9a-f]{8}-[0-9a-f-]{27}`)

// onboardRequest is r with P for the run's project, O for another one and U
// for a user.
func onboardRequest(r *http.Request, p string) string {
	uri := userID.ReplaceAllString(r.URL.RequestURI(), "U")
	if rest, ok := strings.CutPrefix(uri, "/v1/projects/"); ok {
		name, route, _ := strings.Cut(rest, "/")
		if name == p {
			name = "P"
		} else {
			name = "O"
		}
		uri = name + "/" + route
	}
	return r.Method + " " + uri
}

// Every request that an onboard run can send, each answered with a
// redirect: it is sent once, the target gets nothing, and no step is
// reported as done. The list is closed: the runs below send all of it, and
// a request that is not in it fails the test. A step that onboard gains
// belongs here.
func TestOnboardFollowsNoRedirect(t *testing.T) {
	g := newRecordsRig(t)
	repo, _ := defaultRig(t)
	if _, err := stdoutOf(t, func() error { return processCmd([]string{"default", "set", repo, "v1"}) }); err != nil {
		t.Fatal(err)
	}
	g.record("elsewhere")
	var a answers
	var seen []string // of one run
	project := ""
	list := map[string]bool{}
	standIn(t, func(next http.Handler, w http.ResponseWriter, r *http.Request) {
		if project != "" && !strings.Contains(r.URL.RawQuery, followedMark) {
			q := onboardRequest(r, project)
			seen = append(seen, q)
			if !list[q] {
				t.Errorf("onboard sent %s, which is not in the list", q)
				text(http.StatusNotImplemented, "not in the list")(w, r)
				return
			}
		}
		a.serve(next, w, r)
	})

	const R = "HTTP 307: " + redirect
	const noReadiness = "\ncould not read the project's readiness: " + R + "\n"
	nothing := "no project"
	empty := "- #0 | - #0 | - #0"
	written := "gitea " + repoA + " write #1 | required review-bot #1 | [ann bob] #1"
	all := opts(optRepo, optGates, optOwn)
	rows := []struct {
		request string
		nth     int    // which of the run's requests of this kind
		run     string // "process", "default", or "hint": only the repository named
		to      string // the target; "" is the same route of another project
		err     string // the whole error, "" for none; P is the project
		out     string // what the output holds
		not     string // what it does not hold
		stored  string
	}{
		{"GET /v1/access", 1, "process", "/v1/access", R, "", "onboarding", nothing},
		{"GET /v1/access", 2, "process", "/v1/access", "", noReadiness, "readiness: ready", written},
		{"GET P/process", 1, "process", "", R, "", "onboarding", nothing},
		{"GET P/repository", 1, "process", "", "nothing changed: the project's repository could not be read: " + R, "", "onboarding", nothing},
		{"GET O/repository", 1, "hint", "", "", "    projects whose records could not be read, and are left out here: 1\n", "", "gitea " + repoA + " write #1 | - #0 | - #0"},
		{"GET P/review-gates", 1, "process", "", "nothing changed: project P's review gates could not be read from this host's store: " + R + `; unknown, not "no external review"`, "", "onboarding", nothing},
		{"GET O/review-gates", 1, "hint", "", "", "    projects whose records could not be read, and are left out here: 1\n", "", "gitea " + repoA + " write #1 | - #0 | - #0"},
		{"GET /v1/projects?tasks_enabled=true", 1, "process", "/v1/projects", R, "", "  tasks: ", nothing},
		{"PUT P/meta/tasks", 1, "process", "", "turning tasks on: " + R, "", "  tasks: ", nothing},
		{"PUT P/process", 1, "process", "", "selecting the process: " + R, "  tasks: turned on\n", "  process: ", empty},
		{"PUT P/access/user/U?access=write", 1, "process", "", "granting user USER: " + R, "  process: selected ", "  grant: ", empty},
		{"POST /v1/access/tokens", 1, "process", "/v1/access/tokens", "issuing the token: " + R, "  grant: granted user USER\n", "  token: ", empty},
		{"PUT P/repository", 1, "process", "", "recording the repository: " + R + "NOTKNOWN", "  token: issued ", "  repository: ", empty},
		{"PUT P/review-gates", 1, "process", "", "recording the review gates and the scope owners: " + R + "NOTKNOWN", "  repository: recorded, ", "  review gates: ", "gitea " + repoA + " write #1 | - #0 | - #0"},
		{"GET /v1/projects", 1, "hint", "/v1/projects", "", "; the hub's other projects could not be read (" + R + ")\n", "name as their external reviewer", "gitea " + repoA + " write #1 | - #0 | - #0"},
		{"GET P/meta/tasks", 1, "process", "", "", noReadiness, "readiness: ready", written},
		{"GET P/grants", 1, "process", "", "", "readiness: ready for work\n", "", written},
		// The kept set, asked before the first change: the set is imported.
		{"GET P/process?history=1", 1, "process", "", "", "  process: selected ", "", written},
		{"GET P/process?history=1", 2, "process", "", "", noReadiness, "readiness: ready", written},
		{"GET /v1/process-default", 1, "default", "/v1/nothing", "the hub's default process was not applied: reading the hub's default process: " + R, "  tasks: turned on\n", "  process: ", empty},
		{"GET /v1/process-default/set", 1, "default", "/v1/nothing", "the hub's default process was not applied: the default process aimem (tag v1): reading the default's kept set: " + R, "  tasks: turned on\n", "  process: ", empty},
	}
	for _, r := range rows {
		list[r.request] = true
	}

	n := 0
	// run is one onboard of a new project for a new user.
	run := func(kind string) (user, file, out string, err error) {
		n++
		user, file = fmt.Sprintf("user-%d", n), filepath.Join(t.TempDir(), "token")
		if out, err := stdoutOf(t, func() error { return accessCmd([]string{"user-add", "--user-name", user}) }); err != nil {
			t.Fatalf("%v\n%s", err, out)
		}
		p := fmt.Sprintf("p%d", n)
		args := []string{"onboard", p, "--user", user, "--output", file}
		switch kind {
		case "process":
			args = opts(args, []string{"--process", repo, "v1"}, all)
		case "default":
			args = opts(args, all)
		case "hint":
			args = opts(args, []string{"--process", repo, "v1"}, optRepo)
		}
		seen, project = nil, p
		out, err = g.run(args...)
		project = ""
		return user, file, out, err
	}

	sent := map[string]bool{}
	for _, kind := range []string{"process", "default", "hint"} {
		if _, _, out, err := run(kind); err != nil || !strings.Contains(out, "\nreadiness: ready for work\n") {
			t.Fatalf("%s, the control: %v\n%s", kind, err, out)
		}
		for _, q := range seen {
			sent[q] = true
		}
	}
	for q := range list {
		if !sent[q] {
			t.Errorf("no run sent %s, which is in the list", q)
		}
	}

	other := g.stored("elsewhere")
	for _, r := range rows {
		what := fmt.Sprintf("%s (%d)", r.request, r.nth)
		count := 0
		p := fmt.Sprintf("p%d", n+1)
		a = answers{
			match: func(q *http.Request) bool {
				if project == "" || onboardRequest(q, project) != r.request {
					return false
				}
				count++
				return count == r.nth
			},
			h: func(w http.ResponseWriter, q *http.Request) {
				to := r.to
				if to == "" { // the same route of a project that exists
					parts := strings.SplitN(q.URL.RequestURI(), "/", 5)
					to = "/v1/projects/elsewhere/" + parts[4]
				}
				redirectTo(http.StatusTemporaryRedirect, to)(w, q)
			},
		}
		user, file, out, err := run(r.run)
		if a.hits != 1 || a.followed != 0 || !strings.HasPrefix(r.request, "GET ") && count != 1 {
			t.Errorf("%s: answered %d times, asked %d times, followed %d times", what, a.hits, count, a.followed)
		}
		a = answers{}
		want := strings.NewReplacer("project P's", "project "+p+"'s", "USER", user, "NOTKNOWN", notKnown(p)).Replace(r.err)
		if got := fmt.Sprint(err); r.err == "" && err != nil || r.err != "" && got != want {
			t.Errorf("%s: error %s\nwant %s", what, got, want)
		}
		if hold := strings.ReplaceAll(r.out, "USER", user); !strings.Contains(out, hold) || r.not != "" && strings.Contains(out, r.not) || strings.Contains(out, followedMark) {
			t.Errorf("%s: the output needs %q and not %q\n%s", what, hold, r.not, out)
		}
		g.wantStored(what, p, r.stored)
		g.wantStored(what+", the target", "elsewhere", other)
		// The secret is there exactly when the output says so.
		secret, _ := os.ReadFile(file)
		if issued := strings.Contains(out, "  token: issued "); issued != (len(secret) > 0) {
			t.Errorf("%s: the output says issued: %v, the file has %d bytes", what, issued, len(secret))
		}
	}
}

// The other commands on the six helpers: one each.
func TestRedirectIsNoAnswer(t *testing.T) {
	g := newRecordsRig(t)
	repo, _ := defaultRig(t)
	g.record("elsewhere")
	g.set("p", "tasks_enabled", "on")
	other := g.stored("elsewhere")
	process := func(args ...string) func() error { return func() error { return processCmd(args) } }
	for _, fn := range []func() error{process("select", repo, "v1", "-p", "p"), process("default", "set", repo, "v1")} {
		if out, err := stdoutOf(t, fn); err != nil {
			t.Fatalf("%v\n%s", err, out)
		}
	}
	var a answers
	standIn(t, a.serve)
	const R = "HTTP 307: " + redirect
	for _, tc := range []struct {
		helper, method, path, to string
		run                      func() error
		err                      string // the whole error, "" for none
	}{
		{"localJSON", http.MethodPut, "/v1/projects/p/repository", "/v1/projects/elsewhere/repository",
			func() error {
				return projectNamespaceCmd([]string{"repo", "set", "--project", "p", "--kind", "gitea", "--url", repoB})
			}, R},
		{"accessDo", http.MethodPost, "/v1/access/users", "/v1/access/users",
			func() error { return accessCmd([]string{"user-add", "--user-name", "late-worker"}) }, R},
		{"currentSelection", http.MethodGet, "/v1/projects/p/process", "/v1/projects/elsewhere/process",
			process("select", repo, "v2", "-p", "p", "--expect", "v1"), "--expect v1: reading the current selection: " + R},
		{"keptSetFor", http.MethodGet, "/v1/projects/p/process", "/v1/projects/elsewhere/process?history=1",
			process("select", repo, "v1", "-p", "p"), ""},
		{"hubProcessDefaultState", http.MethodGet, "/v1/process-default", "/v1/nothing",
			process("default", "show"), "reading the hub's default process: " + R},
		{"hubProcessDefaultSet", http.MethodGet, "/v1/process-default/set", "/v1/nothing",
			func() error { return tasksCmd([]string{"on", "-p", "late"}) },
			"tasks are on, but the hub's default process was not applied: the default process aimem (tag v1): reading the default's kept set: " + R},
	} {
		a.give(tc.method, tc.path, redirectTo(http.StatusTemporaryRedirect, tc.to))
		if tc.helper == "keptSetFor" { // and not currentSelection's read
			match := a.match
			a.match = func(r *http.Request) bool { return match(r) && r.URL.RawQuery == "history=1" }
		}
		out, err := stdoutOf(t, tc.run)
		if a.hits != 1 || a.followed != 0 {
			t.Errorf("%s: %d requests and %d followed", tc.helper, a.hits, a.followed)
		}
		a = answers{}
		if got := fmt.Sprint(err); tc.err == "" && err != nil || tc.err != "" && got != tc.err {
			t.Errorf("%s: error %s\nwant %s\n%s", tc.helper, got, tc.err, out)
		}
		g.wantStored(tc.helper, "elsewhere", other)
	}
	if out, err := stdoutOf(t, func() error { return accessCmd([]string{"list"}) }); err != nil || strings.Contains(out, "late-worker") {
		t.Errorf("a redirected user-add: %v\n%s", err, out)
	}
}
