package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"unicode"

	"aimem/internal/store"
)

// recordsRig is a hub with the user pilot-worker, whose user-scoped token
// lets every onboard run go without --output. The working directory works
// with no hub.
type recordsRig struct {
	t       *testing.T
	reg     *store.Registry
	notices *bytes.Buffer
}

func newRecordsRig(t *testing.T) *recordsRig {
	t.Helper()
	g := &recordsRig{t: t, reg: projectService(t), notices: captureNotices(t)}
	t.Chdir(t.TempDir())
	for _, args := range [][]string{
		{"user-add", "--user-name", "pilot-worker"},
		{"token-issue-user", "--user-name", "pilot-worker", "--label", "all", "--expires", "+90d", "--output", filepath.Join(t.TempDir(), "user.token")},
	} {
		if out, err := stdoutOf(t, func() error { return accessCmd(args) }); err != nil {
			t.Fatalf("%q: %v\n%s", args, err, out)
		}
	}
	return g
}

func (g *recordsRig) run(args ...string) (string, error) {
	g.t.Helper()
	return stdoutOf(g.t, func() error { return projectNamespaceCmd(args) })
}

func (g *recordsRig) must(args ...string) string {
	g.t.Helper()
	out, err := g.run(args...)
	if err != nil {
		g.t.Fatalf("%q: %v\n%s", args, err, out)
	}
	return out
}

func (g *recordsRig) onboard(p string, args ...string) (string, error) {
	g.t.Helper()
	return g.run(append([]string{"onboard", p, "--user", "pilot-worker"}, args...)...)
}

// stored is the three records of p as the store holds them, with the
// number of their history entries: "repository | gates | owners". A
// project that the hub does not know is "no project".
func (g *recordsRig) stored(p string) string {
	g.t.Helper()
	db, err := g.reg.OpenExisting(p)
	if err != nil {
		return "no project"
	}
	var parts []string
	for _, k := range []string{"repository", "review_gates", "review_scope_owners"} {
		v, err := db.GetMeta(k)
		if err != nil {
			g.t.Fatal(err)
		}
		h, err := db.GetMeta(k + "_history")
		if err != nil {
			g.t.Fatal(err)
		}
		var entries []json.RawMessage
		if h != "" {
			if err := json.Unmarshal([]byte(h), &entries); err != nil {
				g.t.Fatal(err)
			}
		}
		text := "-"
		if v != "" {
			var f struct {
				Kind, URL, Access string
				External          string `json:"external_review"`
				Reviewer          string `json:"external_reviewer"`
				Accounts          []string
			}
			if err := json.Unmarshal([]byte(v), &f); err != nil {
				text = "damaged"
			} else {
				switch k {
				case "repository":
					text = f.Kind + " " + f.URL + " " + f.Access
				case "review_gates":
					text = strings.TrimSpace(f.External + " " + f.Reviewer)
				default:
					text = "[" + strings.Join(f.Accounts, " ") + "]"
				}
			}
		}
		parts = append(parts, fmt.Sprintf("%s #%d", text, len(entries)))
	}
	return strings.Join(parts, " | ")
}

func (g *recordsRig) wantStored(what, p, want string) {
	g.t.Helper()
	if got := g.stored(p); got != want {
		g.t.Errorf("%s: stored %q, want %q", what, got, want)
	}
}

func (g *recordsRig) set(p, key, value string) {
	g.t.Helper()
	db, err := g.reg.Open(p)
	if err != nil {
		g.t.Fatal(err)
	}
	if err := db.SetMeta(key, value); err != nil {
		g.t.Fatal(err)
	}
}

// standIn puts h between the commands and the service: next is the real
// service.
func standIn(t *testing.T, h func(next http.Handler, w http.ResponseWriter, r *http.Request)) {
	t.Helper()
	sock := os.Getenv("AIMEM_SOCKET")
	next := &httputil.ReverseProxy{
		Rewrite: func(r *httputil.ProxyRequest) {
			r.SetURL(&url.URL{Scheme: "http", Host: "aimem"})
			if r.Out.Body == nil {
				return
			}
			// The body goes on from memory, so in one write with the headers,
			// as the commands send it. On Windows the service's read of a body
			// that comes in a write of its own is aborted now and then
			// (wsarecv). It is read here because the proxy wraps the body it
			// is given.
			body, err := io.ReadAll(r.Out.Body)
			if err != nil {
				t.Errorf("the stand-in did not read the body of %s %s: %v", r.In.Method, r.In.URL.Path, err)
			}
			r.Out.Body = io.NopCloser(bytes.NewReader(body))
		},
		Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, "unix", sock)
		}},
	}
	dir, err := os.MkdirTemp("", "asi")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	ln, err := net.Listen("unix", filepath.Join(dir, "s"))
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { h(next, w, r) })}
	go srv.Serve(ln)
	t.Cleanup(func() { srv.Close() })
	t.Setenv("AIMEM_SOCKET", filepath.Join(dir, "s"))
}

const (
	repoA    = "https://forge.example.org/team/a.git"
	repoB    = "https://forge.example.org/team/b.git"
	lineRepo = "  repository: already recorded, gitea " + repoA + " (host forge.example.org, access write)\n"
	lineGate = "  review gates: already recorded, external review: required, posted from the forge account review-bot\n"
	lineOwn  = "  scope owners: already recorded, ann, bob\n"
)

var (
	optRepo  = []string{"--repo-kind", "gitea", "--repo-url", repoA}
	optGates = []string{"--external", "required", "--reviewer", "review-bot"}
	optOwn   = []string{"--scope-owner", "ann", "--scope-owner", "bob"}
)

func opts(parts ...[]string) []string { return slices.Concat(parts...) }

// notKnown is the end of the error of a write whose answer did not come
// whole.
func notKnown(p string) string {
	return "\nit is not known whether the value was recorded, nor whether it replaced one that another command recorded meanwhile" +
		"\nto see what is recorded now, with who set it and when: aimem project show --project " + p +
		"\nthe steps printed above are done; when this is settled, run the same command again to do the rest"
}

// A recorded value, or the text of a failed answer, can hold control
// characters: each line that repeats one writes it as an escape. The hub
// takes them in the scp form of a repository URL.
func TestOnboardPrintsNoControlCharacter(t *testing.T) {
	g := newRecordsRig(t)
	const (
		raw   = "\x1b[2J\u009b1m\u2028\rx"
		shown = `\x1b[2J\u009b1m\u2028\rx`
		rec   = "git@forge.example.org:team/a\x1b[2J\u009b\u2028.git"
		recS  = `gitea git@forge.example.org:team/a\x1b[2J\u009b\u2028.git (host forge.example.org, access write)`
		named = "git@forge.example.org:team/b\x1b[2J.git"
	)
	var before func()
	var method, path, answer string
	pass := 0 // requests let through before the answer
	standIn(t, func(next http.Handler, w http.ResponseWriter, r *http.Request) {
		if f := before; f != nil && r.Method == http.MethodPut && strings.HasSuffix(r.URL.Path, "/repository") {
			before = nil
			f()
		}
		if path != "" && r.Method == method && strings.HasSuffix(r.URL.Path, path) {
			if pass--; pass < 0 {
				w.WriteHeader(http.StatusInternalServerError)
				io.WriteString(w, answer)
				return
			}
		}
		next.ServeHTTP(w, r)
	})
	quoted := func(v string) string {
		b, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	repo := func(u string) string { return `{"kind":"gitea","url":` + quoted(u) + `,"access":"write"}` }
	failed := `{"error":` + quoted(raw) + `}`
	url := func(u string) []string { return []string{"--repo-kind", "gitea", "--repo-url", u} }
	for i, tc := range []struct {
		name                 string
		set                  [2]string // a record of the project before the run
		other                string    // the repository another command records in between
		method, path, answer string    // what the hub answers
		args                 []string
		out, err             string // a part of the output, and of the error
	}{
		{name: "recorded", args: url(rec), out: "  repository: recorded, " + recS + "\n"},
		{name: "already recorded", set: [2]string{"repository", repo(rec)}, out: "  repository: already recorded, " + recS + "\n"},
		{name: "refused, both values", set: [2]string{"repository", repo(rec)}, args: url(named),
			err: "\n  its repository is " + recS + `, and this run names gitea git@forge.example.org:team/b\x1b[2J.git; to change it: aimem project repo set --project p2 --kind gitea --url 'git@forge.example.org:team/b\x1b[2J.git'`},
		{name: "replaced", other: repo(rec), args: optRepo, out: "  repository: REPLACED\n    previous: " + recS + "\n    now:      gitea " + repoA + " (host forge.example.org, access write)\n",
			err: "this run replaced its value"},
		{name: "a reviewer", set: [2]string{"review_gates", `{"external_review":"required","external_reviewer":` + quoted(raw) + `}`}, out: "  review gates and scope owners: unknown (project p4's review gates "},
		{name: "a scope owner", set: [2]string{"review_scope_owners", `{"accounts":[` + quoted(raw) + `]}`}, out: "  review gates and scope owners: unknown (project p5's review gates "},
		{name: "the repository's reason", method: "GET", path: "/repository", answer: failed, out: "  repository: unknown (HTTP 500: " + shown + ")\n"},
		{name: "the repository's reason, refused", method: "GET", path: "/repository", answer: failed, args: optRepo, err: "the project's repository could not be read: HTTP 500: " + shown},
		{name: "a reason that is no JSON", method: "GET", path: "/repository", answer: "a\nb\x9bc" + raw, out: `  repository: unknown (HTTP 500: a\nb` + "\ufffd" + "c" + shown + ")\n"},
		{name: "the gates' reason", method: "GET", path: "/review-gates", answer: failed, out: "could not be read from this host's store: HTTP 500: " + shown + "; unknown, "},
		{name: "the gates' reason, refused", method: "GET", path: "/review-gates", answer: failed, args: opts(optRepo, optGates), err: "could not be read from this host's store: HTTP 500: " + shown + "; unknown, "},
		{name: "the repository's write", method: "PUT", path: "/repository", answer: failed, args: optRepo, err: "recording the repository: HTTP 500: " + shown + "\nit is not known "},
		{name: "the gates' write", method: "PUT", path: "/review-gates", answer: failed, args: opts(optRepo, optOwn), err: "recording the scope owners: HTTP 500: " + shown + "\nit is not known "},
		{name: "the hint's reason", method: "GET", path: "/v1/projects", answer: failed, args: optRepo, out: "the hub's other projects could not be read (HTTP 500: " + shown + ")\n"},
		{name: "the hint's accounts", args: optRepo, out: "    projects whose records could not be read, and are left out here: 1\n"},
	} {
		p := fmt.Sprintf("p%d", i)
		if tc.name == "the hint's accounts" { // another project's reviewer
			g.set("other", "repository", repo(repoB))
			g.set("other", "review_gates", `{"external_review":"required","external_reviewer":`+quoted(raw)+`}`)
			for n := range i { // the rows above left damaged records of their own
				g.set(fmt.Sprintf("p%d", n), "repository", "")
			}
		}
		if tc.set[0] != "" {
			g.set(p, tc.set[0], tc.set[1])
		}
		if tc.other != "" {
			before = func() {
				db, err := g.reg.OpenExisting(p)
				if err == nil {
					err = db.SetMeta("repository", tc.other)
				}
				if err != nil {
					t.Error(err)
				}
			}
		}
		method, path, answer, pass = tc.method, tc.path, tc.answer, 0
		if tc.path == "/v1/projects" {
			pass = 1 // the step that turns tasks on reads the list too
		}
		out, err := g.onboard(p, tc.args...)
		method, path, answer = "", "", ""
		text := ""
		if err != nil {
			text = err.Error()
		}
		if (err != nil) != (tc.err != "") || !strings.Contains(out, tc.out) || !strings.Contains(text, tc.err) {
			t.Errorf("%s: %q\n%q", tc.name, text, out)
		}
		if i := strings.IndexFunc(out+text, func(r rune) bool { return r != '\n' && (unicode.IsControl(r) || r == '\u2028') }); i >= 0 {
			t.Errorf("%s: a control character is printed: %q", tc.name, (out + text)[i:])
		}
	}
	// The warning names the machine's default hub, which is any text.
	if err := os.WriteFile(filepath.Join(stateRoot(), "hub.json"), []byte(`{"hubs":{`+quoted(raw)+`:{"url":"https://one.example"}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	g.must("gates", "set", "--project", "p0", "--external", "none")
	if got, want := g.notices.String(), "warning: this directory works with the hub "+shown+", and this command writes this machine's own store; run it on the hub host\n"; got != want {
		t.Errorf("the warning: %q, want %q", got, want)
	}
}

// One command records everything, in one step for the gates and the
// owners; a second run of it reports each record and writes nothing.
func TestOnboardRecords(t *testing.T) {
	g := newRecordsRig(t)
	all := opts(optRepo, optGates, optOwn)
	out, err := g.onboard("fresh", all...)
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	const recorded = "  repository: recorded, gitea " + repoA + " (host forge.example.org, access write)\n" +
		"  review gates: recorded, external review: required, posted from the forge account review-bot\n" +
		"  scope owners: recorded, ann, bob\n"
	if !strings.Contains(out, recorded) || !strings.Contains(out, "already has one that can write") || strings.Index(out, "  token: ") > strings.Index(out, "  repository: ") || strings.Index(out, "readiness:") < strings.Index(out, "  scope owners: ") {
		t.Fatalf("first run:\n%s", out)
	}
	const want = "gitea " + repoA + " write #1 | required review-bot #1 | [ann bob] #1"
	g.wantStored("first run", "fresh", want)
	for what, args := range map[string][]string{"the same command": all, "no option": nil} {
		out, err := g.onboard("fresh", args...)
		if err != nil || !strings.Contains(out, lineRepo+lineGate+lineOwn) || strings.Contains(out, "other projects") {
			t.Errorf("%s: %v\n%s", what, err, out)
		}
		g.wantStored(what, "fresh", want)
	}
	if g.notices.Len() != 0 {
		t.Errorf("notices: %s", g.notices)
	}
}

// Without the new options the command does what it did, and says that
// nothing is recorded.
func TestOnboardRecordsNotNamed(t *testing.T) {
	g := newRecordsRig(t)
	out, err := g.onboard("fresh")
	const want = "  repository: not set (--repo-kind and --repo-url record it)\n" +
		"  review gates: not set: unknown, ask the person; never read it as \"no external review\"\n" +
		"  scope owners: not set: unknown, ask the person; never read it as \"none named\"\n"
	if err != nil || !strings.Contains(out, want) {
		t.Fatalf("%v\n%s", err, out)
	}
	g.wantStored("plain run", "fresh", "- #0 | - #0 | - #0")
	// A cleared record is absent, and "none" needs no repository.
	g.must("gates", "set", "--project", "fresh", "--external", "none", "--no-scope-owners")
	g.must("gates", "clear", "--project", "fresh")
	if out, err := g.onboard("fresh", "--external", "none"); err != nil || !strings.Contains(out, "  review gates: recorded, external review: none\n  scope owners: already recorded, none named\n") {
		t.Fatalf("%v\n%s", err, out)
	}
	g.wantStored("after a clear", "fresh", "- #0 | none #3 | [] #1")
}

// Every value is checked before the first change: a project that the hub
// does not know is not created.
func TestOnboardRecordsRefusedValues(t *testing.T) {
	g := newRecordsRig(t)
	many := []string{}
	for i := range 17 {
		many = append(many, "--scope-owner", fmt.Sprintf("a%d", i))
	}
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"--repo-kind", "", "--repo-url", repoA}, "--repo-kind is empty"},
		{[]string{"--repo-kind", "gitea", "--repo-url", ""}, "--repo-url is empty"},
		{[]string{"--repo-kind", "", "--repo-url", ""}, "--repo-kind is empty"},
		{[]string{"--external", ""}, "--external is empty"},
		{[]string{"--external", "required", "--reviewer", ""}, "--reviewer is empty"},
		{[]string{"--external", "none", "--reviewer", ""}, "--reviewer is empty"},
		{[]string{"--scope-owner", ""}, "scope owner 1 is empty"},
		{[]string{"--repo-kind", "gitea"}, "--repo-kind and --repo-url go together"},
		{[]string{"--repo-url", repoA}, "--repo-kind and --repo-url go together"},
		{[]string{"--reviewer", "review-bot"}, "--reviewer goes with --external required"},
		{[]string{"--external", "required"}, "needs external_reviewer"},
		{[]string{"--external", "none", "--reviewer", "review-bot"}, "takes no external_reviewer"},
		{[]string{"--external", "None"}, "must be one of required, none"},
		{opts(optRepo, []string{"--external", "required", "--reviewer", "@review-bot"}), "external_reviewer must be a forge account name"},
		{[]string{"--repo-kind", "Gitea", "--repo-url", repoA}, "kind must be one of"},
		{[]string{"--repo-kind", "gitea", "--repo-url", "https://user:pw@forge.example.org/a"}, "must not carry a user name or password"},
		{[]string{"--repo-kind", "gitea", "--repo-url", "https://forge.example.org/\xff.git"}, "must be valid UTF-8"},
		{opts(optRepo, []string{"--scope-owner", "ann", "--scope-owner", "Ann"}), "scope owner 2 names Ann a second time"},
		{opts(optRepo, []string{"--scope-owner", "ann,bob"}), "has a comma or a space"},
		{opts(optRepo, many), "at most 16 scope owners"},
		{optGates, "need the project's repository"},
		{optOwn, "need the project's repository"},
	} {
		if out, err := g.onboard("fresh", tc.args...); err == nil || !strings.Contains(err.Error(), tc.want) || out != "" {
			t.Errorf("%q: %v (want %q)\n%s", tc.args, err, tc.want, out)
		}
		g.wantStored(fmt.Sprintf("%q", tc.args), "fresh", "no project")
	}
	if _, err := g.onboard("fresh", opts(optRepo, many[:32])...); err != nil {
		t.Errorf("16 owners: %v", err)
	}
}

// The same command line twice is equal, for each spelling of an address
// that the hub accepts; another spelling is another value.
func TestOnboardRepositorySpellings(t *testing.T) {
	g := newRecordsRig(t)
	for i, u := range []string{
		"HTTPS://forge.example.org/team/a.git", "https://Forge.Example.ORG/team/a.git", "https://forge.example.org/team/a/",
		"https://forge.example.org:8443/team/a.git", "git@Forge.example.org:team/a.git", "ssh://git@forge.example.org:2222/team/a.git",
		"https://forge.example.org/team/a&b<c>.git", "https://forge.example.org/team/%C3%A9.git", "https://forge.example.org/team/é.git",
	} {
		p := fmt.Sprintf("p%d", i)
		for n := range 2 {
			if out, err := g.onboard(p, "--repo-kind", "gitea", "--repo-url", u); err != nil || strings.Contains(out, "already recorded") != (n == 1) {
				t.Errorf("%s, run %d: %v\n%s", u, n+1, err, out)
			}
			g.wantStored(u, p, "gitea "+u+" write #1 | - #0 | - #0")
		}
	}
	g.must("repo", "set", "--project", "p0", "--kind", "gitea", "--url", repoA)
	for _, o := range [][]string{
		{"--repo-kind", "gitea", "--repo-url", "https://forge.example.org/team/a"},
		{"--repo-kind", "gitea", "--repo-url", repoA + "/"},
		{"--repo-kind", "gitea", "--repo-url", "https://Forge.example.org/team/a.git"},
		{"--repo-kind", "gitea", "--repo-url", "git@forge.example.org:team/a.git"},
		{"--repo-kind", "gitlab", "--repo-url", repoA},
	} {
		_, err := g.onboard("p0", o...)
		want := "nothing changed: project p0 records other values, and onboard never replaces a record:\n  its repository is gitea " + repoA +
			" (host forge.example.org, access write), and this run names " + o[1] + " " + o[3] + "; to change it: aimem project repo set --project p0 --kind " + o[1] + " --url " + shellArg(o[3], false)
		if err == nil || err.Error() != want {
			t.Errorf("%q: %v", o, err)
		}
	}
}

// The recorded access is shown and not changed.
func TestOnboardKeepsTheAccess(t *testing.T) {
	g := newRecordsRig(t)
	if _, err := g.reg.Open("fresh"); err != nil {
		t.Fatal(err)
	}
	g.must("repo", "set", "--project", "fresh", "--kind", "gitea", "--url", repoA, "--access", "read")
	if out, err := g.onboard("fresh", optRepo...); err != nil || !strings.Contains(out, "  repository: already recorded, gitea "+repoA+" (host forge.example.org, access read)\n") {
		t.Fatalf("%v\n%s", err, out)
	}
	g.wantStored("a recorded read", "fresh", "gitea "+repoA+" read #1 | - #0 | - #0")
}

// Accounts are compared without letter case and order; the hub refuses two
// owners that differ only in case, so no list has both.
func TestOnboardAccountSpellings(t *testing.T) {
	g := newRecordsRig(t)
	if out, err := g.onboard("fresh", opts(optRepo, optGates, optOwn)...); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	const want = "gitea " + repoA + " write #1 | required review-bot #1 | [ann bob] #1"
	if out, err := g.onboard("fresh", "--external", "required", "--reviewer", "Review-BOT", "--scope-owner", "BOB", "--scope-owner", "Ann"); err != nil || !strings.Contains(out, lineGate+lineOwn) {
		t.Errorf("%v\n%s", err, out)
	}
	g.wantStored("another case and order", "fresh", want)
	if _, err := g.run("gates", "set", "--project", "fresh", "--scope-owner", "ann", "--scope-owner", "ANN"); err == nil || !strings.Contains(err.Error(), "a second time") {
		t.Errorf("the hub took two spellings of one owner: %v", err)
	}
	g.wantStored("two spellings", "fresh", want)
}

// Each state of the gates with each state of the owners, for every choice
// of the two options: what is written, and that the other record and its
// history stay.
func TestOnboardGatesWithOwners(t *testing.T) {
	g := newRecordsRig(t)
	gates := map[string]string{"absent": "- #0", "equal": "required review-bot #1", "different": "none #1", "another reviewer": "required other-bot #1"}
	owners := map[string]string{"absent": "- #0", "equal": "[ann bob] #1", "none named": "[] #1", "one fewer": "[ann] #1", "one more": "[ann bob cat] #1", "another": "[ann cat] #1"}
	setGates := map[string][]string{"equal": optGates, "different": {"--external", "none"}, "another reviewer": {"--external", "required", "--reviewer", "other-bot"}}
	setOwners := map[string][]string{"equal": optOwn, "none named": {"--no-scope-owners"}, "one fewer": {"--scope-owner", "ann"},
		"one more": opts(optOwn, []string{"--scope-owner", "cat"}), "another": {"--scope-owner", "ann", "--scope-owner", "cat"}}
	n := 0
	for gs, gStored := range gates {
		for os, oStored := range owners {
			for _, given := range []string{"both", "gates", "owners", "neither"} {
				n++
				p, what := fmt.Sprintf("p%d", n), fmt.Sprintf("gates %s, owners %s, given %s", gs, os, given)
				if _, err := g.reg.Open(p); err != nil {
					t.Fatal(err)
				}
				g.must("repo", "set", "--project", p, "--kind", "gitea", "--url", repoA)
				if a := setGates[gs]; a != nil {
					g.must(append([]string{"gates", "set", "--project", p}, a...)...)
				}
				if a := setOwners[os]; a != nil {
					g.must(append([]string{"gates", "set", "--project", p}, a...)...)
				}
				const repo = "gitea " + repoA + " write #1 | "
				g.wantStored(what+", before", p, repo+gStored+" | "+oStored)
				var args []string
				wantG, wantO, refused := gStored, oStored, false
				if given == "both" || given == "gates" {
					args = append(args, optGates...)
					refused = gs == "different" || gs == "another reviewer"
					wantG = gates["equal"]
				}
				if given == "both" || given == "owners" {
					args = append(args, optOwn...)
					refused = refused || os != "absent" && os != "equal"
					wantO = owners["equal"]
				}
				out, err := g.onboard(p, args...)
				if refused {
					wantG, wantO = gStored, oStored
					if err == nil || !strings.HasPrefix(err.Error(), "nothing changed: project "+p+" records other values") || !strings.Contains(err.Error(), "aimem project gates set --project "+p+" --") || out != "" {
						t.Errorf("%s: %v\n%s", what, err, out)
					}
				} else if err != nil || strings.Count(out, "\n  review gates: ") != 1 || strings.Count(out, "\n  scope owners: ") != 1 {
					t.Errorf("%s: %v\n%s", what, err, out)
				}
				g.wantStored(what, p, repo+wantG+" | "+wantO)
			}
		}
	}
	if n != 4*6*4 {
		t.Fatalf("%d cells", n)
	}
}

// A different record refuses the run whole, names every difference with
// the command that changes it, and leaves an absent record absent.
func TestOnboardDifferentRecords(t *testing.T) {
	g := newRecordsRig(t)
	if _, err := g.reg.Open("fresh"); err != nil {
		t.Fatal(err)
	}
	g.must("repo", "set", "--project", "fresh", "--kind", "gitea", "--url", repoB)
	out, err := g.onboard("fresh", opts(optRepo, optGates, optOwn)...)
	if err == nil || out != "" {
		t.Errorf("%v\n%s", err, out)
	}
	g.wantStored("an absent record beside a different one", "fresh", "gitea "+repoB+" write #1 | - #0 | - #0")
	if db, err := g.reg.OpenExisting("fresh"); err != nil {
		t.Fatal(err)
	} else if on, _ := db.GetMeta(store.TasksMetaKey); on == "on" {
		t.Error("a refused run turned tasks on")
	}
	g.must("gates", "set", "--project", "fresh", "--external", "none", "--scope-owner", "zoe")
	_, err = g.onboard("fresh", opts(optRepo, []string{"--external", "required", "--reviewer", "review[bot]"}, optOwn)...)
	const want = "nothing changed: project fresh records other values, and onboard never replaces a record:\n" +
		"  its repository is gitea " + repoB + " (host forge.example.org, access write), and this run names gitea " + repoA + "; to change it: aimem project repo set --project fresh --kind gitea --url " + repoA + "\n" +
		`  its review gates are "external review: none", and this run names "external review: required, posted from the forge account review[bot]"; to change them: aimem project gates set --project fresh --external required --reviewer 'review[bot]'` + "\n" +
		`  its scope owners are "zoe", and this run names "ann, bob"; to replace the list: aimem project gates set --project fresh --scope-owner ann --scope-owner bob`
	if err == nil || err.Error() != want {
		t.Errorf("got  %v\nwant %s", err, want)
	}
}

// A record that cannot be read refuses the options that need it, before
// any change. A run that names none of them does its steps, says unknown,
// and succeeds.
func TestOnboardUnreadableRecords(t *testing.T) {
	g := newRecordsRig(t)
	for i, tc := range []struct {
		key, value string
		refused    [][]string
		allowed    []string
		unknown    string
	}{
		{"repository", "{", [][]string{optRepo, optGates, optOwn}, []string{"--external", "none"}, "  repository: unknown (HTTP 500: stored repository is unreadable"},
		{"review_gates", `{"external_review":"maybe"}`, [][]string{optGates, optOwn, {"--external", "none"}}, optRepo, "  review gates and scope owners: unknown (project "},
		{"review_scope_owners", `{"accounts":["ann"],"Accounts":[]}`, [][]string{optGates, optOwn, {"--external", "none"}}, optRepo, "  review gates and scope owners: unknown (project "},
	} {
		p := fmt.Sprintf("p%d", i)
		g.set(p, tc.key, tc.value)
		before := g.stored(p)
		for _, o := range tc.refused {
			if out, err := g.onboard(p, o...); err == nil || !strings.HasPrefix(err.Error(), "nothing changed: ") || !strings.Contains(err.Error(), "could not be read") || out != "" {
				t.Errorf("%s, %q: %v\n%s", tc.key, o, err, out)
			}
			g.wantStored(tc.key, p, before)
		}
		for _, o := range [][]string{nil, tc.allowed} {
			out, err := g.onboard(p, o...)
			if err != nil || !strings.Contains(out, "\n"+tc.unknown) || !strings.Contains(out, "\nreadiness: ") {
				t.Errorf("%s, %q: %v\n%s", tc.key, o, err, out)
			}
		}
		if g.stored(p) == before {
			t.Errorf("%s: the allowed option %q wrote nothing", tc.key, tc.allowed)
		}
	}
}

// A new repository leaves the accounts recorded for an earlier one, and
// says so for those that the run does not name.
func TestOnboardAccountsOfAnEarlierRepository(t *testing.T) {
	g := newRecordsRig(t)
	const gates, owners = "  the review gates still name the forge account review-bot as the external reviewer", "  the scope owners are still ann, bob"
	for i, tc := range []struct {
		args          []string
		gates, owners bool
	}{
		{nil, true, true}, {optGates, false, true}, {optOwn, true, false}, {opts(optGates, optOwn), false, false},
	} {
		p := fmt.Sprintf("p%d", i)
		if out, err := g.onboard(p, opts([]string{"--repo-kind", "gitea", "--repo-url", repoB}, optGates, optOwn)...); err != nil {
			t.Fatalf("%v\n%s", err, out)
		}
		g.must("repo", "clear", "--project", p)
		if len(tc.args) > 0 { // equal, and still in need of a repository
			if _, err := g.onboard(p, tc.args...); err == nil || !strings.Contains(err.Error(), "need the project's repository") {
				t.Errorf("%q without a repository: %v", tc.args, err)
			}
		}
		out, err := g.onboard(p, opts(optRepo, tc.args)...)
		if err != nil || strings.Contains(out, gates) != tc.gates || strings.Contains(out, owners) != tc.owners {
			t.Errorf("%q: %v\n%s", tc.args, err, out)
		}
		g.wantStored(fmt.Sprintf("%q", tc.args), p, "gitea "+repoA+" write #3 | required review-bot #1 | [ann bob] #1")
	}
}

// The hint names the reviewers that other projects on the same host
// record, and only where the project has a repository and no gates.
func TestOnboardReviewerHint(t *testing.T) {
	g := newRecordsRig(t)
	var asked []string // the projects whose gates are read
	standIn(t, func(next http.Handler, w http.ResponseWriter, r *http.Request) {
		if p, ok := strings.CutSuffix(strings.TrimPrefix(r.URL.Path, "/v1/projects/"), "/review-gates"); ok && r.Method == http.MethodGet {
			asked = append(asked, p)
		}
		next.ServeHTTP(w, r)
	})
	const how = "    --external required --reviewer ACCOUNT, or --external none, records them\n"
	if out, err := g.onboard("fresh", optRepo...); err != nil || !strings.Contains(out, how+"  scope owners: ") {
		t.Fatalf("no other project: %v\n%s", err, out)
	}
	add := func(p, repo string, gates ...string) {
		t.Helper()
		if out, err := g.onboard(p, append([]string{"--repo-kind", "gitea", "--repo-url", repo}, gates...)...); err != nil {
			t.Fatalf("%v\n%s", err, out)
		}
	}
	rev := func(a string) []string { return []string{"--external", "required", "--reviewer", a} }
	add("o1", "git@FORGE.example.org:x/y.git", rev("review-b")...)
	add("o2", repoB, rev("Review-A")...)
	add("o3", repoB, rev("review-a")...)
	add("o4", repoB, "--external", "none")
	add("o5", "https://other.example.org/x/y", rev("review-elsewhere")...)
	add("o6", "https://forge.example.org:8443/x/y", rev("review-port")...)
	add("o7", repoB, rev("review-lost")...)
	g.set("o7", "review_gates", "{")
	g.set("o8", "repository", "{")
	const names = "    this hub's other projects on forge.example.org name as their external reviewer: "
	asked = nil
	if out, err := g.onboard("fresh"); err != nil || !strings.Contains(out, how+names+"Review-A, review-b\n    projects whose records could not be read, and are left out here: 2\n  scope owners: ") {
		t.Errorf("%v\n%s", err, out)
	}
	// Of the others, only the gates of those on the same host are read.
	slices.Sort(asked)
	if want := []string{"fresh", "o1", "o2", "o3", "o4", "o7"}; !slices.Equal(asked, want) {
		t.Errorf("the gates of %q were read, want %q", asked, want)
	}
	if _, err := g.reg.Open("group-other"); err != nil { // no project: not read, and not counted as unread
		t.Fatal(err)
	}
	for i, more := range []string{5: "", 6: " and 1 more", 7: " and 2 more"} {
		add(fmt.Sprintf("r%d", i), repoB, rev(fmt.Sprintf("z%d", i))...)
		if i < 5 {
			continue
		}
		if out, err := g.onboard("fresh"); err != nil || !strings.Contains(out, names+"Review-A, review-b, z0, z1, z2, z3, z4, z5"+more+"\n    projects whose records could not be read, and are left out here: 2\n") {
			t.Errorf("%d accounts: %v\n%s", i+3, err, out)
		}
	}
	g.wantStored("the hint", "fresh", "gitea "+repoA+" write #1 | - #0 | - #0")
	for p, args := range map[string][]string{"bare": nil, "fresh": {"--external", "none"}} {
		if out, err := g.onboard(p, args...); err != nil || strings.Contains(out, "other projects") {
			t.Errorf("%s: %v\n%s", p, err, out)
		}
	}
}

// A run killed as a process at each of its writes, before the hub does it
// or after: the client cleans nothing up. Before the token step no file is
// at --output, and the same command completes the run.
func TestOnboardKilled(t *testing.T) {
	g := newRecordsRig(t)
	repo, _ := defaultRig(t)
	if out, err := stdoutOf(t, func() error { return processCmd([]string{"default", "set", repo, "v1"}) }); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	// The hub stops at the write, says so, and gives no answer until the
	// client is dead.
	type stop struct {
		step          string
		after         bool
		reached, dead chan struct{}
	}
	var at atomic.Pointer[stop]
	standIn(t, func(next http.Handler, w http.ResponseWriter, r *http.Request) {
		s := at.Load()
		if s == nil || r.Method == http.MethodGet || !strings.Contains(r.URL.Path, s.step) {
			next.ServeHTTP(w, r)
			return
		}
		if s.after {
			next.ServeHTTP(httptest.NewRecorder(), r)
		}
		close(s.reached)
		<-s.dead
		panic(http.ErrAbortHandler)
	})
	dir := t.TempDir()
	for i, step := range []string{"/meta/", "/process", "/access/user/", "/access/tokens", "/repository", "/review-gates"} {
		for _, after := range []bool{false, true} {
			p, user := fmt.Sprintf("p%d%v", i, after), fmt.Sprintf("w%d%v", i, after)
			what := fmt.Sprintf("%s, after %v", step, after)
			if out, err := stdoutOf(t, func() error { return accessCmd([]string{"user-add", "--user-name", user}) }); err != nil {
				t.Fatalf("%v\n%s", err, out)
			}
			file := filepath.Join(dir, p)
			args := append([]string{"onboard", p, "--user", user, "--output", file}, opts(optRepo, optGates, optOwn)...)
			child := exec.Command(os.Args[0], "-test.run=^TestHelperMain$")
			child.Env = append(childEnv(t, stateRoot(), os.Getenv("AIMEM_SOCKET"), "v9.9.9"), "AIMEM_TEST_ARGS="+strings.Join(append([]string{"project"}, args...), "\x1f"))
			var text bytes.Buffer
			child.Stdout, child.Stderr = &text, &text
			s := &stop{step, after, make(chan struct{}), make(chan struct{})}
			at.Store(s)
			if err := child.Start(); err != nil {
				t.Fatal(err)
			}
			ended := make(chan error, 1)
			go func() { ended <- child.Wait() }()
			select {
			case <-s.reached:
				if err := child.Process.Kill(); err != nil {
					t.Error(err)
				}
				<-ended
			case err := <-ended:
				t.Fatalf("%s: the command ended by itself: %v\n%s", what, err, &text)
			}
			at.Store(nil)
			close(s.dead)
			size := int64(-1)
			if fi, err := os.Stat(file); err == nil {
				size = fi.Size()
			}
			state := g.stored(p)
			out, err := g.run(args...)
			if step == "/access/tokens" {
				if size != 0 {
					t.Errorf("%s: the file has %d bytes", what, size)
				}
				if !after { // no token: refused before any change, and another path does it
					if err == nil || !strings.Contains(err.Error(), "already exists and is never overwritten; choose a new path; nothing was issued") || out != "" {
						t.Errorf("%s, second run: %v\n%s", what, err, out)
					}
					g.wantStored(what+", second run", p, state)
				} else if err != nil || !strings.Contains(out, "  token: none issued; ") || !strings.Contains(out, "; --new-token with a new --output issues another\n") {
					t.Errorf("%s, second run: %v\n%s", what, err, out)
				}
				file += ".new"
				args[5] = file
				if after {
					args = append(args, "--new-token")
				}
				out, err = g.run(args...)
			} else if (size > 0) != (i > 3) || (size < 0) != (i < 3) {
				t.Errorf("%s: the file has %d bytes", what, size)
			}
			if err != nil || !strings.Contains(out, "\nreadiness: ready for work\n") {
				t.Errorf("%s, at last: %v\n%s", what, err, out)
			}
			g.wantStored(what, p, "gitea "+repoA+" write #1 | required review-bot #1 | [ann bob] #1")
			if secret, err := os.ReadFile(file); err != nil || len(secret) < 20 {
				t.Errorf("%s: the secret: %v, %d bytes", what, err, len(secret))
			}
		}
	}
}

// The check that onboard makes early is the one that the other commands make
// when they create the file: no destination, no directory, a taken path.
func TestSecretOutputChecks(t *testing.T) {
	dir := t.TempDir()
	taken, free := filepath.Join(dir, "taken"), filepath.Join(dir, "free")
	if err := os.WriteFile(taken, []byte("mine"), 0o600); err != nil {
		t.Fatal(err)
	}
	reserve := func(flag, path string) error {
		_, err := reserveSecretOutput(flag, path)
		return err
	}
	file := func(flag, path string) error {
		_, err := reserveSecretFile(flag, path)
		return err
	}
	for _, tc := range []struct {
		path, want string
		by         []func(flag, path string) error
	}{
		{"", "--output is required: a new file only you can read, or - for a pipe", []func(string, string) error{checkSecretOutput, reserve}},
		{filepath.Join(dir, "none", "x"), "--output " + filepath.Join(dir, "none", "x") + ": its directory does not exist; nothing was issued", []func(string, string) error{checkSecretOutput, reserve, file}},
		{taken, "--output " + taken + " already exists and is never overwritten; choose a new path; nothing was issued", []func(string, string) error{checkSecretOutput, reserve, file}},
	} {
		for i, f := range tc.by {
			if err := f("--output", tc.path); err == nil || err.Error() != tc.want {
				t.Errorf("%q, %d: %v", tc.path, i, err)
			}
		}
	}
	if err := checkSecretOutput("--output", free); err != nil {
		t.Error(err)
	}
	if _, err := os.Lstat(free); err == nil {
		t.Error("the check created the file")
	}
}

// The file is created at the token step: a path that appears after the
// check is refused there, and another --output does the rest.
func TestOnboardOutputTakenMeanwhile(t *testing.T) {
	g := newRecordsRig(t)
	if out, err := stdoutOf(t, func() error { return accessCmd([]string{"user-add", "--user-name", "new-worker"}) }); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	file := filepath.Join(t.TempDir(), "token")
	take := true
	standIn(t, func(next http.Handler, w http.ResponseWriter, r *http.Request) {
		if take && strings.Contains(r.URL.Path, "/access/user/") {
			take = false
			if err := os.WriteFile(file, []byte("mine"), 0o600); err != nil {
				t.Error(err)
			}
		}
		next.ServeHTTP(w, r)
	})
	args := append([]string{"onboard", "fresh", "--user", "new-worker", "--output", filepath.Join(file, "none", "token")}, optRepo...)
	if out, err := g.run(args...); err == nil || !strings.Contains(err.Error(), "its directory does not exist; nothing was issued") || out != "" {
		t.Errorf("no directory: %v\n%s", err, out)
	}
	g.wantStored("no directory", "fresh", "no project")
	args[5] = file
	out, err := g.run(args...)
	if err == nil || !strings.HasSuffix(err.Error(), "choose a new path; nothing was issued\nthe steps printed above are done; run the same command again with another --output to do the rest") || !strings.Contains(out, "  grant: granted user new-worker\n") {
		t.Errorf("%v\n%s", err, out)
	}
	if b, err := os.ReadFile(file); err != nil || string(b) != "mine" {
		t.Errorf("the file that was there: %q, %v", b, err)
	}
	if st := readOnboardState(t, "fresh", "new-worker"); st.projectWriters != 0 {
		t.Errorf("a token was issued: %+v", st)
	}
	args[5] = file + ".new"
	if out, err := g.run(args...); err != nil || !strings.Contains(out, "  token: issued ") {
		t.Errorf("another --output: %v\n%s", err, out)
	}
	g.wantStored("another --output", "fresh", "gitea "+repoA+" write #1 | - #0 | - #0")
}

// An answer of the records' routes counts only when it is complete. An
// incomplete read is "could not be read" and never "not set".
func TestOnboardIncompleteReads(t *testing.T) {
	g := newRecordsRig(t)
	var route, answer string
	standIn(t, func(next http.Handler, w http.ResponseWriter, r *http.Request) {
		if route != "" && r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, route) {
			io.WriteString(w, answer)
			return
		}
		next.ServeHTTP(w, r)
	})
	const record = `{"kind":"gitea","url":"` + repoB + `","access":"write"}`
	g.set("p", "repository", record)
	g.set("p", "review_gates", `{"external_review":"none"}`)
	for _, tc := range []struct {
		route string
		args  []string
		line  string
		whole string // control: a complete answer that says "not set"
		bad   []string
	}{
		{"/repository", optRepo, "  repository: unknown (", `{"project":"p","repository":null}`, []string{
			"", "null", "[]", "{}", `{"project":"p"`, `{"project":"p"}`, `{"repository":null}`, `{"project":"q","repository":null}`, `{"project":"P","repository":null}`,
			`{"project":null,"repository":null}`, `{"project":"p","Repository":null}`, `{"project":"p","repository":` + record + `,"repository":null}`,
			`{"project":"p","repository":` + record + `,"Repository":null}`, `{"project":"p","repository":"none"}`, `{"project":"p","repository":{"kind":"gitea","url":"x","access":"write","host":5}}`, `{"project":"p","repository":{}}`,
			`{"project":"p","repository":{"url":"x","access":"write"}}`, `{"project":"p","repository":{"kind":"gitea","access":"write"}}`, `{"project":"p","repository":{"kind":"gitea","url":"x"}}`,
		}},
		{"/review-gates", []string{"--external", "required", "--reviewer", "review-bot"}, "  review gates and scope owners: unknown (", `{"project":"p","status":"not_set","review_gates":null}`, []string{
			"", "null", "{}", `{"project":"p"}`, `{"project":"p","status":"not_set"}`, `{"status":"not_set","review_gates":null}`, `{"project":"q","status":"not_set","review_gates":null}`,
			`{"project":"p","status":"not_set","Review_Gates":null}`, `{"project":"p","status":"set","review_gates":null}`,
			`{"project":"p","status":"not_set","review_gates":{"external_review":"none"},"review_gates":null}`, `{"project":"p","status":"not_set","review_gates":null,"scope_owners":{}}`,
		}},
	} {
		before := g.stored("p")
		for _, body := range tc.bad {
			route, answer = tc.route, body
			if out, err := g.onboard("p", tc.args...); err == nil || !strings.HasPrefix(err.Error(), "nothing changed: ") || out != "" {
				t.Errorf("%s %s: %v\n%s", tc.route, body, err, out)
			}
			out, err := g.onboard("p")
			if err != nil || !strings.Contains(out, tc.line) || !strings.Contains(out, "\nreadiness: ") {
				t.Errorf("%s %s, no option: %v\n%s", tc.route, body, err, out)
			}
			g.wantStored(tc.route+" "+body, "p", before)
		}
		answer = tc.whole
		if out, err := g.onboard("p"); err != nil || strings.Contains(out, "unknown (") {
			t.Errorf("%s, the control: %v\n%s", tc.route, err, out)
		}
		route = ""
	}
}

// A write whose answer does not name the value now and the value before
// ends the run with one text, and the second run calls nothing known about
// the first. A refusal of the hub is not such an end.
func TestOnboardIncompleteWrites(t *testing.T) {
	g := newRecordsRig(t)
	var route, answer string
	var before func()
	status := http.StatusOK
	standIn(t, func(next http.Handler, w http.ResponseWriter, r *http.Request) {
		if route == "" || r.Method != http.MethodPut || !strings.HasSuffix(r.URL.Path, route) {
			next.ServeHTTP(w, r)
			return
		}
		if before != nil {
			before()
		}
		if status/100 != 4 { // the hub writes; its answer is the one of the row
			next.ServeHTTP(httptest.NewRecorder(), r)
		}
		w.WriteHeader(status)
		io.WriteString(w, strings.ReplaceAll(answer, "PROJECT", strings.Split(r.URL.Path, "/")[3]))
	})
	const (
		repo    = `"repository":{"kind":"gitea","url":"` + repoA + `","access":"write"}`
		gates   = `"review_gates":{"external_review":"required","external_reviewer":"review-bot"}`
		owners  = `"scope_owners":{"now":{"accounts":["ann","bob"]},"previous":null}`
		project = `"project":"PROJECT"`
		prev    = `"previous":null`
	)
	n := 0
	for _, tc := range []struct {
		route, what string
		args        []string
		whole       string
		bad         []string
	}{
		{"/repository", "the repository", optRepo, project + "," + repo + "," + prev, []string{
			project, project + "," + repo, project + "," + prev, project + `,"repository":null,` + prev, repo + "," + prev, `"project":"q",` + repo + "," + prev,
			project + "," + repo + `,"previous":{"kind":"gitea","url":"x","access":"write","host":5}`, project + "," + repo + `,"previous":{}`, project + "," + repo + `,"previous":{"kind":"gitea","url":"x"}`, project + "," + repo + `,"previous":{"kind":"gitea","access":"write"}`,
			project + "," + repo + `,"previous":{"url":"x","access":"write"}`, project + "," + repo + `,"Previous":null`, project + "," + repo + "," + prev + "," + prev, project + "," + repo + `,"previous":"none"`,
			project + "," + strings.Replace(repo, "gitea", "gitlab", 1) + "," + prev, project + "," + strings.Replace(repo, repoA, repoB, 1) + "," + prev, project + "," + strings.Replace(repo, "write", "read", 1) + "," + prev,
		}},
		{"/review-gates", "the review gates", opts(optRepo, optGates), project + "," + gates + "," + prev, []string{
			project + "," + gates, project + "," + prev, gates + "," + prev, project + `,"review_gates":null,` + prev, project + "," + gates + "," + prev + "," + prev,
			project + "," + strings.Replace(gates, "review-bot", "other-bot", 1) + "," + prev, project + `,"review_gates":{"external_review":"none","external_reviewer":"review-bot"},` + prev,
		}},
		{"/review-gates", "the scope owners", opts(optRepo, optOwn), project + "," + owners, []string{
			project + `,"scope_owners":{"now":{"accounts":["ann","bob"]},"previous":{}}`, project + `,"scope_owners":{"now":{"accounts":["ann","bob"]},"previous":{"accounts":null}}`,
			project, owners, project + `,"scope_owners":null`, project + `,"scope_owners":{"previous":null}`, project + `,"scope_owners":{"now":{"accounts":["ann","bob"]}}`,
			project + `,"scope_owners":{"now":{"accounts":["ann"]},"previous":null}`, project + "," + owners + "," + owners,
		}},
		{"/review-gates", "the review gates and the scope owners", opts(optRepo, optGates, optOwn), project + "," + gates + "," + prev + "," + owners, []string{
			project + "," + gates + "," + prev, project + "," + owners, project + "," + gates + "," + owners,
		}},
	} {
		check := func(code int, body string) {
			t.Helper()
			p := fmt.Sprintf("p%d", n)
			n++
			what := fmt.Sprintf("%s, %d %s", tc.what, code, body)
			route, status, answer = tc.route, code, body
			out, err := g.onboard(p, tc.args...)
			route = ""
			if err == nil || !strings.HasPrefix(err.Error(), "recording "+tc.what+": ") || !strings.HasSuffix(err.Error(), notKnown(p)) || strings.Contains(out, "readiness") {
				t.Errorf("%s: %v\n%s", what, err, out)
			}
			landed := g.stored(p)
			out, err = g.onboard(p, tc.args...)
			if err != nil || strings.Contains(out, ": recorded, ") || !strings.Contains(out, ": already recorded, ") {
				t.Errorf("%s, second run: %v\n%s", what, err, out)
			}
			g.wantStored(what, p, landed)
		}
		for _, body := range tc.bad {
			check(http.StatusOK, "{"+body+"}")
		}
		for _, body := range []string{"", "null", "[]", "{" + tc.whole} {
			check(http.StatusOK, body)
		}
		for _, code := range []int{http.StatusFound, http.StatusInternalServerError, http.StatusBadGateway} {
			check(code, `{"error":"no"}`)
		}

		p := fmt.Sprintf("p%d", n)
		n++
		route, status, answer = tc.route, http.StatusOK, "{"+tc.whole+"}"
		if out, err := g.onboard(p, tc.args...); err != nil {
			t.Errorf("%s, the control: %v\n%s", tc.what, err, out)
		}
		p = fmt.Sprintf("p%d", n)
		n++
		status, answer = http.StatusConflict, `{"error":"no"}`
		_, err := g.onboard(p, tc.args...)
		route = ""
		if want := "recording " + tc.what + ": HTTP 409: no\nthe steps printed above are done; when this is settled, run the same command again to do the rest"; err == nil || err.Error() != want {
			t.Errorf("%s, refused by the hub: %v", tc.what, err)
		}
	}

	// Another command's value replaced, and this run's answer lost.
	route, status, answer = "/review-gates", http.StatusBadGateway, ""
	before = func() {
		g.set("last", "review_gates", `{"external_review":"required","external_reviewer":"other-bot"}`)
	}
	_, err := g.onboard("last", "--external", "none")
	route = ""
	if err == nil || !strings.HasSuffix(err.Error(), notKnown("last")) {
		t.Errorf("a replaced value and a lost answer: %v", err)
	}
	g.wantStored("a replaced value and a lost answer", "last", "- #0 | none #1 | - #0")
	if out := g.must("show", "--project", "last"); !strings.Contains(out, "review gates: external review: none\n  set 20") {
		t.Errorf("the command that the error names:\n%s", out)
	}
}

// A request cut at each of the writes, before the hub does it or
// with its answer lost: a second run completes it, and each record has one
// history entry.
func TestOnboardInterrupted(t *testing.T) {
	g := newRecordsRig(t)
	repo, _ := defaultRig(t)
	if out, err := stdoutOf(t, func() error { return accessCmd([]string{"user-add", "--user-name", "new-worker"}) }); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	var stop string
	var done bool // the hub does the request, and its answer is lost
	standIn(t, func(next http.Handler, w http.ResponseWriter, r *http.Request) {
		if stop == "" || r.Method == http.MethodGet || !strings.Contains(r.URL.Path, stop) {
			next.ServeHTTP(w, r)
			return
		}
		if done {
			next.ServeHTTP(httptest.NewRecorder(), r)
		}
		panic(http.ErrAbortHandler)
	})
	lines := []string{"  tasks: ", "  process: ", "  grant: ", "  token: ", "  repository: ", "  review gates: ", "  scope owners: "}
	for i, step := range []struct {
		path string
		done int // the lines that the first run has printed
		left string
	}{
		{"/meta/", 0, "no project"},
		{"/process", 1, "- #0 | - #0 | - #0"},
		{"/access/user/", 2, "- #0 | - #0 | - #0"},
		{"/access/tokens", 3, "- #0 | - #0 | - #0"},
		{"/repository", 4, "- #0 | - #0 | - #0"},
		{"/review-gates", 5, "gitea " + repoA + " write #1 | - #0 | - #0"},
	} {
		for _, lost := range []bool{false, true} {
			p := fmt.Sprintf("p%d%v", i, lost)
			what := fmt.Sprintf("%s, done %v", step.path, lost)
			file := filepath.Join(t.TempDir(), "token")
			args := append([]string{"onboard", p, "--user", "new-worker", "--process", repo, "v1", "--output", file}, opts(optRepo, optGates, optOwn)...)
			stop, done = step.path, lost
			out, err := g.run(args...)
			stop = ""
			if err == nil {
				t.Errorf("%s: the first run succeeded\n%s", what, out)
				continue
			}
			for n, l := range lines {
				if strings.Contains(out, l) != (n < step.done) {
					t.Errorf("%s: line %q\n%s", what, l, out)
				}
			}
			if again := strings.HasSuffix(err.Error(), "\nthe steps printed above are done; when this is settled, run the same command again to do the rest"); again != (step.done >= 4) {
				t.Errorf("%s: %v", what, err)
			}
			if unknown := strings.HasSuffix(err.Error(), notKnown(p)); unknown != (step.done >= 4) {
				t.Errorf("%s: %v", what, err)
			}
			if !lost {
				g.wantStored(what, p, step.left)
			}
			out, err = g.run(args...)
			if err != nil || !strings.Contains(out, "\nreadiness: ready for work\n") {
				t.Errorf("%s, second run: %v\n%s", what, err, out)
			}
			g.wantStored(what+", second run", p, "gitea "+repoA+" write #1 | required review-bot #1 | [ann bob] #1")
			// The secret of a token whose answer was lost is lost with it;
			// the second run says how to get another.
			_, statErr := os.Stat(file)
			if gone := statErr != nil; gone != (step.path == "/access/tokens" && lost) {
				t.Errorf("%s: secret file: %v", what, statErr)
			} else if gone && !strings.Contains(out, "--new-token with a new --output issues another") {
				t.Errorf("%s:\n%s", what, out)
			}
			if st := readOnboardState(t, p, "new-worker"); st.projectWriters != 1 || !st.direct || st.tasks != "on" || st.ref != "v1" {
				t.Errorf("%s: %+v", what, st)
			}
		}
	}
	// With --new-token the way on leaves it out: its file is there.
	file := filepath.Join(t.TempDir(), "token")
	args := append([]string{"onboard", "p00", "--user", "new-worker", "--new-token", "--output", file}, optRepo...)
	stop, done = "/repository", false
	_, err := g.run(args...)
	stop = ""
	if err == nil || !strings.HasSuffix(err.Error(), "run the same command again without --new-token to do the rest") {
		t.Errorf("--new-token: %v", err)
	}
	if _, err := g.run(args...); err == nil || !strings.Contains(err.Error(), "already exists and is never overwritten") {
		t.Errorf("--new-token again: %v", err)
	}
	g.wantStored("--new-token again", "p00", "- #0 | - #0 | - #0")
	if out, err := g.run(slices.DeleteFunc(args, func(a string) bool { return a == "--new-token" })...); err != nil || !strings.Contains(out, "  token: none issued") {
		t.Errorf("without --new-token: %v\n%s", err, out)
	}
	g.wantStored("without --new-token", "p00", "gitea "+repoA+" write #1 | - #0 | - #0")
}

// Another command writes a record between this run's check and its write:
// the run says what it replaced and fails, and an equal value is no fault.
func TestOnboardOvertaken(t *testing.T) {
	g := newRecordsRig(t)
	var before func()
	var route string
	standIn(t, func(next http.Handler, w http.ResponseWriter, r *http.Request) {
		if f := before; f != nil && r.Method == http.MethodPut && strings.HasSuffix(r.URL.Path, route) {
			before = nil
			f()
		}
		next.ServeHTTP(w, r)
	})
	direct := func(p, path, body string) {
		db, err := g.reg.OpenExisting(p)
		if err != nil {
			t.Error(err)
			return
		}
		if err := db.SetMeta(path, body); err != nil {
			t.Error(err)
		}
	}
	for i, tc := range []struct {
		route, key, other string
		replaced          string
		stored            string
	}{
		{"/repository", "repository", `{"kind":"gitea","url":"` + repoB + `","access":"write"}`,
			"  repository: REPLACED\n    previous: gitea " + repoB + " (host forge.example.org, access write)\n    now:      gitea " + repoA + " (host forge.example.org, access write)\n",
			"gitea " + repoA + " write #1 | - #0 | - #0"},
		{"/repository", "repository", `{"kind":"gitea","url":"` + repoA + `","access":"read"}`,
			"  repository: REPLACED\n    previous: gitea " + repoA + " (host forge.example.org, access read)\n    now:      gitea " + repoA + " (host forge.example.org, access write)\n",
			"gitea " + repoA + " write #1 | - #0 | - #0"},
		{"/review-gates", "review_gates", `{"external_review":"none"}`,
			"  review gates: REPLACED\n    previous: external review: none\n    now:      external review: required, posted from the forge account review-bot\n  scope owners: recorded, ann, bob\n",
			"gitea " + repoA + " write #1 | required review-bot #1 | [ann bob] #1"},
		{"/review-gates", "review_gates", `{"external_review":"required","external_reviewer":"other-bot"}`,
			"  review gates: REPLACED\n    previous: external review: required, posted from the forge account other-bot\n    now:      external review: required, posted from the forge account review-bot\n  scope owners: recorded, ann, bob\n",
			"gitea " + repoA + " write #1 | required review-bot #1 | [ann bob] #1"},
		{"/review-gates", "review_scope_owners", `{"accounts":["ann"]}`,
			"  review gates: recorded, external review: required, posted from the forge account review-bot\n  scope owners: REPLACED\n    previous: ann\n    now:      ann, bob\n",
			"gitea " + repoA + " write #1 | required review-bot #1 | [ann bob] #1"},
		{"/repository", "repository", `{"kind":"gitea","url":"` + repoA + `","access":"write"}`, "", "gitea " + repoA + " write #1 | required review-bot #1 | [ann bob] #1"},
		{"/review-gates", "review_gates", `{"external_review":"required","external_reviewer":"Review-Bot"}`, "", "gitea " + repoA + " write #1 | required review-bot #1 | [ann bob] #1"},
		{"/review-gates", "review_scope_owners", `{"accounts":["Bob","ann"]}`, "", "gitea " + repoA + " write #1 | required review-bot #1 | [ann bob] #1"},
	} {
		p := fmt.Sprintf("p%d", i)
		route, before = tc.route, func() { direct(p, tc.key, tc.other) }
		out, err := g.onboard(p, opts(optRepo, optGates, optOwn)...)
		if before != nil {
			t.Fatalf("%s %s: the other command did not write", tc.key, tc.other)
		}
		switch {
		case tc.replaced == "":
			if err != nil || strings.Contains(out, "REPLACED") {
				t.Errorf("%s %s: %v\n%s", tc.key, tc.other, err, out)
			}
		case err == nil || !strings.Contains(err.Error(), "this run replaced its value: decide which of the two is right") || !strings.HasSuffix(out, tc.replaced):
			t.Errorf("%s %s: %v\n%s", tc.key, tc.other, err, out)
		}
		g.wantStored(tc.key+" "+tc.other, p, tc.stored)
	}
}

// With the secret on standard output, every line of the records goes
// where the command's other lines go.
func TestOnboardRecordsBesideASecret(t *testing.T) {
	g := newRecordsRig(t)
	read := pipeSecretStdout(t)
	out, err := g.onboard("fresh", append([]string{"--new-token", "--output", "-"}, optRepo...)...)
	piped := read()
	if err != nil || out != "" || strings.Count(piped, "\n") != 1 || len(strings.TrimSpace(piped)) < 20 || strings.ContainsAny(strings.TrimSpace(piped), " :\n") {
		t.Fatalf("%v stdout %q, secret of %d bytes", err, out, len(piped))
	}
	for _, want := range []string{"  repository: recorded, ", "  review gates: not set", "    --external required", "  scope owners: not set", "readiness: "} {
		if !strings.Contains(g.notices.String(), want) {
			t.Errorf("standard error lacks %q:\n%s", want, g.notices)
		}
	}
	// A repeat that issues no token: standard output stays empty.
	read = pipeSecretStdout(t)
	g.notices.Reset()
	out, err = g.onboard("fresh", append([]string{"--output", "-"}, optRepo...)...)
	if piped := read(); err != nil || out != "" || piped != "" {
		t.Errorf("a repeat: %v stdout %q, %q", err, out, piped)
	}
	for _, want := range []string{"onboarding project ", "  tasks: already on\n", "  process: ", "  grant: ", "  token: none issued; ", "  repository: already recorded, ", "  scope owners: not set", "\nreadiness: "} {
		if !strings.Contains(g.notices.String(), want) {
			t.Errorf("a repeat: standard error lacks %q:\n%s", want, g.notices)
		}
	}
}

// A service older than the list, and one older than the review gates: a
// run without the new options does its steps and succeeds; one that names
// what the service lacks changes nothing.
func TestOnboardOnAnOlderService(t *testing.T) {
	g := newRecordsRig(t)
	noRoute := false
	standIn(t, func(next http.Handler, w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/review-gates") {
			next.ServeHTTP(w, r)
			return
		}
		if noRoute {
			http.NotFound(w, r)
			return
		}
		body, _ := io.ReadAll(r.Body)
		if strings.Contains(string(body), `"scope_owners"`) {
			w.WriteHeader(http.StatusBadRequest)
			io.WriteString(w, `{"error":"invalid JSON body: field \"scope_owners\": unknown field"}`)
			return
		}
		r.Body, r.ContentLength = io.NopCloser(bytes.NewReader(body)), int64(len(body))
		rec := httptest.NewRecorder()
		next.ServeHTTP(rec, r)
		var ans map[string]any
		json.Unmarshal(rec.Body.Bytes(), &ans)
		delete(ans, "scope_owners")
		w.WriteHeader(rec.Code)
		json.NewEncoder(w).Encode(ans)
	})
	if out, err := g.onboard("fresh"); err != nil || !strings.Contains(out, "  tasks: turned on\n") || !strings.Contains(out, "\nreadiness: ") {
		t.Fatalf("a new project: %v\n%s", err, out)
	}
	const unreported = "  scope owners: not set: this hub is older than the list and does not report it; ask the person, and never read it as \"none named\"\n"
	if out, err := g.onboard("fresh"); err != nil || !strings.Contains(out, unreported) {
		t.Errorf("no option: %v\n%s", err, out)
	}
	if out, err := g.onboard("fresh", opts(optRepo, optOwn)...); err == nil || !strings.HasPrefix(err.Error(), "nothing changed: the aimem service on this host is older than this command") || out != "" {
		t.Errorf("--scope-owner: %v\n%s", err, out)
	}
	g.wantStored("--scope-owner", "fresh", "- #0 | - #0 | - #0")
	if out, err := g.onboard("fresh", opts(optRepo, optGates)...); err != nil || !strings.Contains(out, "  review gates: recorded, ") || !strings.Contains(out, unreported) {
		t.Errorf("without --scope-owner: %v\n%s", err, out)
	}
	const all = "gitea " + repoA + " write #1 | required review-bot #1 | - #0"
	g.wantStored("without --scope-owner", "fresh", all)
	// For a project that the hub does not know there is no answer to
	// judge the service by: the list is refused at its write.
	if _, err := g.onboard("later", opts(optRepo, optOwn)...); err == nil || !strings.Contains(err.Error(), "older than this command") || !strings.Contains(err.Error(), "the steps printed above are done") {
		t.Errorf("a new project with --scope-owner: %v", err)
	}
	g.wantStored("a new project with --scope-owner", "later", "gitea "+repoA+" write #1 | - #0 | - #0")

	noRoute = true
	for _, p := range []string{"fresh", "newer"} {
		if out, err := g.onboard(p); err != nil || !strings.Contains(out, "  review gates and scope owners: unknown (") || !strings.Contains(out, "HTTP 404: 404 page not found") || !strings.Contains(out, "\nreadiness: ") {
			t.Errorf("no route, %s: %v\n%s", p, err, out)
		}
	}
	for _, o := range [][]string{optGates, optOwn} {
		if out, err := g.onboard("last", opts(optRepo, o)...); err == nil || !strings.HasPrefix(err.Error(), "nothing changed: ") || out != "" {
			t.Errorf("no route, %q: %v\n%s", o, err, out)
		}
		g.wantStored("no route", "last", "no project")
	}
}

// The four commands that write a project's record warn where the directory
// works with a hub, or that cannot be told, and write as they do without
// the warning.
func TestProjectRecordCommandsWarn(t *testing.T) {
	const (
		two     = `{"hubs":{"one":{"url":"https://one.example"},"two":{"url":"https://two.example"}}`
		warns   = "warning: this directory works with the hub %s, and this command writes this machine's own store; run it on the hub host\n"
		untold  = "warning: it cannot be told whether this directory works with a hub ("
		untold2 = "), and this command writes this machine's own store; if it does, run it on the hub host\n"
	)
	for _, tc := range []struct{ name, bind, list, want string }{
		{"nothing", "", "", ""},
		{"a binding without a hub", `{"project":"p"}`, "", ""},
		{"an empty list", "", `{}`, ""},
		{"several hubs, no default", "", two + `}`, ""},
		{"bound, no list", `{"hub":"bound"}`, "", fmt.Sprintf(warns, "bound")},
		{"bound, another default", `{"hub":"bound"}`, two + `,"default":"two"}`, fmt.Sprintf(warns, "bound")},
		{"bound, damaged list", `{"hub":"bound"}`, `{`, fmt.Sprintf(warns, "bound")},
		{"named default", "", two + `,"default":"two"}`, fmt.Sprintf(warns, "two")},
		{"the only hub", "", `{"hubs":{"one":{"url":"https://one.example"}}}`, fmt.Sprintf(warns, "one")},
		{"the old flat form", "", `{"url":"https://one.example"}`, fmt.Sprintf(warns, "default")},
		{"damaged binding", `{`, "", untold},
		{"malformed hub name", `{"hub":"a b"}`, two + `,"default":"two"}`, untold},
		{"damaged list", "", `{`, untold},
		{"a default that is not listed", "", two + `,"default":"three"}`, untold},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := newRecordsRig(t)
			if _, err := g.reg.Open("fresh"); err != nil {
				t.Fatal(err)
			}
			commands := [][]string{
				{"repo", "set", "--project", "fresh", "--kind", "gitea", "--url", repoA},
				{"gates", "set", "--project", "fresh", "--external", "none"},
				{"gates", "clear", "--project", "fresh"},
				{"repo", "clear", "--project", "fresh"},
			}
			var plain []string
			for _, c := range commands {
				plain = append(plain, g.must(c...))
			}
			if g.notices.Len() != 0 {
				t.Fatalf("the control warned: %s", g.notices)
			}
			for path, text := range map[string]string{".aimem.json": tc.bind, filepath.Join(stateRoot(), "hub.json"): tc.list} {
				if text != "" {
					if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
						t.Fatal(err)
					}
				}
			}
			warned := func(what string) {
				t.Helper()
				got := g.notices.String()
				g.notices.Reset()
				if tc.want == untold {
					if !strings.HasPrefix(got, untold) || !strings.HasSuffix(got, untold2) || strings.Count(got, "\n") != 1 {
						t.Errorf("%s: %q", what, got)
					}
				} else if got != tc.want {
					t.Errorf("%s: %q, want %q", what, got, tc.want)
				}
			}
			for i, c := range commands {
				if out := g.must(c...); out != plain[i] {
					t.Errorf("%q printed %q, and %q without the hub", c, out, plain[i])
				}
				warned(strings.Join(c, " "))
			}
			g.wantStored("the writes", "fresh", "- #4 | - #4 | - #0")
			// A read goes to the hub, not to this store, where one is bound
			// or that cannot be told; the error names the binding's file.
			if tc.want == untold && tc.bind != "" {
				if out, err := g.run("gates", "show", "--project", "fresh"); err == nil || !strings.Contains(err.Error(), ".aimem.json") || strings.Contains(err.Error(), "lists no hub") || out != "" {
					t.Errorf("gates show: %v\n%s", err, out)
				}
			}
			for _, c := range commands { // the hub refuses the write
				c = slices.Clone(c)
				c[3] = "unknown"
				if out, err := g.run(c...); err == nil || !strings.Contains(err.Error(), "unknown project") || out != "" {
					t.Errorf("%q: %v\n%s", c, err, out)
				}
				warned("a failed " + strings.Join(c, " "))
			}
			for _, c := range [][]string{
				{"repo", "set", "--project", "fresh"}, {"repo", "clear"}, {"repo", "clear", "--project", "fresh", "--kind", "gitea"},
				{"gates", "set", "--project", "fresh"}, {"gates", "clear", "--project", "fresh", "--external", "none"},
			} {
				if _, err := g.run(c...); err == nil {
					t.Errorf("%q was taken", c)
				}
				if g.notices.Len() != 0 {
					t.Errorf("%q, refused for its arguments, warned: %s", c, g.notices)
					g.notices.Reset()
				}
			}
		})
	}
}
