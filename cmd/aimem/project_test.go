package main

import (
	"flag"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"aimem/internal/server"
	"aimem/internal/store"
)

// projectService serves an isolated hub on the local socket of a temporary
// state root, so the CLI talks to it as the operator on the hub host.
func projectService(t *testing.T) *store.Registry {
	t.Helper()
	root := t.TempDir()
	t.Setenv("AIMEM_STATE_DIR", root)
	// A short socket path: a test's temporary directory can exceed the
	// platform's socket path limit.
	sockDir, err := os.MkdirTemp("", "aps")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(sockDir) })
	t.Setenv("AIMEM_SOCKET", filepath.Join(sockDir, "s"))
	t.Setenv("HOME", t.TempDir())
	t.Setenv("USERPROFILE", t.TempDir())
	reg, err := store.NewRegistry(root)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { reg.Close() })
	s := server.New(reg, slog.New(slog.NewTextHandler(io.Discard, nil)))
	t.Cleanup(func() { s.Close() })
	ln, err := net.Listen("unix", server.SocketPath(root))
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: s.Handler()}
	go srv.Serve(ln)
	t.Cleanup(func() { srv.Close() })
	return reg
}

// stdoutOf runs fn and returns what it wrote to standard output.
func stdoutOf(t *testing.T, fn func() error) (string, error) {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	old := os.Stdout
	os.Stdout = w
	done := make(chan string)
	go func() {
		b, _ := io.ReadAll(r)
		done <- string(b)
	}()
	err = fn()
	os.Stdout = old
	w.Close()
	return <-done, err
}

func TestProjectRepoSetShowClear(t *testing.T) {
	reg := projectService(t)
	if _, err := reg.Open("example"); err != nil {
		t.Fatal(err)
	}
	out, err := stdoutOf(t, func() error {
		return projectNamespaceCmd([]string{"repo", "set", "--project", "example", "--kind", "github", "--url", "https://github.com/example/example.git"})
	})
	if err != nil || !strings.Contains(out, "project.repository.set") || !strings.Contains(out, "previous: (none)") || !strings.Contains(out, "host github.com, access write") {
		t.Fatalf("set: %v\n%s", err, out)
	}
	// -p is the alias of --project.
	out, err = stdoutOf(t, func() error { return projectNamespaceCmd([]string{"show", "-p", "example"}) })
	if err != nil || !strings.Contains(out, "repository: github https://github.com/example/example.git") ||
		!strings.Contains(out, "process:    (none selected)") || !strings.Contains(out, "grants:     (none)") {
		t.Fatalf("show: %v\n%s", err, out)
	}
	if _, err := stdoutOf(t, func() error {
		return projectNamespaceCmd([]string{"repo", "set", "--project", "example", "--kind", "github", "--url", "https://user:secret@github.com/example/example.git"})
	}); err == nil || !strings.Contains(err.Error(), "HTTP 400") {
		t.Fatalf("a URL with a password was accepted: %v", err)
	}
	out, err = stdoutOf(t, func() error { return projectNamespaceCmd([]string{"repo", "clear", "--project", "example"}) })
	if err != nil || !strings.Contains(out, "project.repository.clear") || !strings.Contains(out, "now:      (none)") {
		t.Fatalf("clear: %v\n%s", err, out)
	}
	if _, err := stdoutOf(t, func() error { return projectNamespaceCmd([]string{"repo", "clear", "--project", "example"}) }); err == nil || !strings.Contains(err.Error(), "no repository is set") {
		t.Fatalf("second clear: %v", err)
	}
	if _, err := stdoutOf(t, func() error { return projectNamespaceCmd([]string{"show", "--project", "nope"}) }); err == nil || !strings.Contains(err.Error(), "HTTP 404") {
		t.Fatalf("unknown project: %v", err)
	}
	for _, args := range [][]string{
		{"repo", "set", "--project", "example", "--kind", "github"},
		{"repo", "set", "--kind", "github", "--url", "https://github.com/x/y.git"},
		{"repo", "clear", "--project", "example", "--kind", "github"},
		{"repo", "show", "--project", "example"},
		{"show"},
		{"show", "--project", "example", "extra"},
		{"rename"},
	} {
		if _, err := stdoutOf(t, func() error { return projectNamespaceCmd(args) }); err == nil {
			t.Fatalf("accepted %v", args)
		}
	}
}

// The review gates on the hub host: set, show and clear through the local
// socket. none needs no repository; required does, with the forge account.
// show in a directory with no hub binding on a machine with no hub reads
// this host's store, and "not set" is printed as unknown, never as no
// external review.
func TestProjectGatesSetShowClear(t *testing.T) {
	reg := projectService(t)
	if _, err := reg.Open("example"); err != nil {
		t.Fatal(err)
	}
	t.Chdir(t.TempDir())
	run := func(args ...string) (string, error) {
		return stdoutOf(t, func() error { return projectNamespaceCmd(args) })
	}
	out, err := run("gates", "show", "--project", "example")
	if err != nil || out != "review gates for project example: not set: unknown, ask the person; never read it as \"no external review\"\nscope owners: not set: unknown, ask the person; never read it as \"none named\"\n" {
		t.Fatalf("show, not set: %v\n%q", err, out)
	}
	out, err = run("gates", "show", "--project", "example", "--json")
	if err != nil || !strings.Contains(out, `"status": "not_set"`) || !strings.Contains(out, `"review_gates": null`) {
		t.Fatalf("show --json, not set: %v\n%s", err, out)
	}
	if _, err := run("gates", "set", "--project", "example", "--external", "required", "--reviewer", "review-bot"); err == nil ||
		!strings.Contains(err.Error(), "HTTP 409") || !strings.Contains(err.Error(), "aimem project repo set") {
		t.Fatalf("required without a repository: %v", err)
	}
	out, err = run("gates", "set", "--project", "example", "--external", "none")
	if err != nil || !strings.Contains(out, "project.review_gates.set") || !strings.Contains(out, "previous: not set") || !strings.Contains(out, "now:      external review: none") {
		t.Fatalf("set none: %v\n%s", err, out)
	}
	if _, err := run("repo", "set", "--project", "example", "--kind", "github", "--url", "https://github.com/example/example.git"); err != nil {
		t.Fatal(err)
	}
	out, err = run("gates", "set", "--project", "example", "--external", "required", "--reviewer", "review-bot")
	if err != nil || !strings.Contains(out, "previous: external review: none") || !strings.Contains(out, "now:      external review: required, posted from the forge account review-bot") {
		t.Fatalf("set required: %v\n%s", err, out)
	}
	out, err = run("gates", "show", "-p", "example")
	if err != nil || out != "review gates for project example: external review: required, posted from the forge account review-bot\nscope owners: not set: unknown, ask the person; never read it as \"none named\"\n" {
		t.Fatalf("show: %v\n%q", err, out)
	}
	// A repository moved to another forge, or cleared, leaves the review
	// gates naming an account of the old one: the admin is told.
	const stale = "the review gates still name the forge account review-bot as the external reviewer: check them (aimem project gates show --project example)"
	out, err = run("repo", "set", "--project", "example", "--kind", "gitea", "--url", "https://forge.example.org/example/example.git")
	if err != nil || !strings.Contains(out, stale) {
		t.Fatalf("repo set with required gates: %v\n%s", err, out)
	}
	out, err = run("repo", "clear", "--project", "example")
	if err != nil || !strings.Contains(out, stale) {
		t.Fatalf("repo clear with required gates: %v\n%s", err, out)
	}
	if _, err := run("repo", "set", "--project", "example", "--kind", "github", "--url", "https://github.com/example/example.git"); err != nil {
		t.Fatal(err)
	}
	out, err = run("show", "--project", "example")
	if err != nil || !strings.Contains(out, "review gates: external review: required, posted from the forge account review-bot") {
		t.Fatalf("project show: %v\n%s", err, out)
	}
	out, err = run("gates", "clear", "--project", "example")
	if err != nil || !strings.Contains(out, "project.review_gates.clear") || !strings.Contains(out, "now:      not set") {
		t.Fatalf("clear: %v\n%s", err, out)
	}
	if _, err := run("gates", "clear", "--project", "example"); err == nil || !strings.Contains(err.Error(), "no review gates are set") {
		t.Fatalf("second clear: %v", err)
	}
	if _, err := run("gates", "show", "--project", "nope"); err == nil || !strings.Contains(err.Error(), `unknown, not "no external review"`) {
		t.Fatalf("show of an unknown project: %v", err)
	}
	for _, args := range [][]string{
		{"gates", "set", "--project", "example"},
		{"gates", "set", "--external", "none"},
		{"gates", "set", "--project", "example", "--external", "maybe"},
		{"gates", "set", "--project", "example", "--external", "none", "--reviewer", "review-bot"},
		{"gates", "clear", "--project", "example", "--external", "none"},
		{"gates", "show", "--project", "example", "extra"},
		{"gates"},
		{"gates", "list"},
	} {
		if _, err := run(args...); err == nil {
			t.Fatalf("accepted %v", args)
		}
	}
}

// Tasks on with no process is an unfinished setup: `tasks on` says the
// project is not ready for work and names the selection command, with the
// three values explained while the hub uses no process and with the values
// of the processes it already uses once it does; `project show` and
// `project list` mark the project the same way. A project with a process,
// or with tasks off (a project that only journals), gets none of it.
func TestTasksOnWithoutProcessIsAnUnfinishedSetup(t *testing.T) {
	reg := projectService(t)
	for _, p := range []string{"example", "beta"} {
		if _, err := reg.Open(p); err != nil {
			t.Fatal(err)
		}
	}
	run := func(fn func() error) string {
		t.Helper()
		out, err := stdoutOf(t, fn)
		if err != nil {
			t.Fatalf("%v\n%s", err, out)
		}
		return out
	}
	show := func(p string) string {
		return run(func() error { return projectNamespaceCmd([]string{"show", "-p", p}) })
	}
	list := func() string { return run(func() error { return projectNamespaceCmd([]string{"list"}) }) }
	tasks := func(v, p string) string { return run(func() error { return tasksCmd([]string{v, "-p", p}) }) }
	const (
		notReady = "not ready for work: tasks on, process not selected"
		example  = "aimem process select <repo> <tag> [<manifest>] -p example"
		values   = "<tag>       a release tag of that repository, e.g. v1.4.0\n"
	)

	if out := show("example"); !strings.Contains(out, "tasks:      off") || strings.Contains(out, "warning") {
		t.Fatalf("tasks off, no process:\n%s", out)
	}
	if out := tasks("on", "example"); !strings.Contains(out, `tasks on for project "example"`) || !strings.Contains(out, notReady) || !strings.Contains(out, example) || !strings.Contains(out, values) {
		t.Fatalf("tasks on, no process anywhere:\n%s", out)
	}
	if out := show("example"); !strings.Contains(out, "tasks:      on") || !strings.Contains(out, "warning:    "+notReady) || !strings.Contains(out, example) {
		t.Fatalf("show, tasks on, no process:\n%s", out)
	}
	if out := list(); !strings.Contains(out, "example  "+notReady) || !strings.Contains(out, "    "+example) || !strings.Contains(out, "beta     tasks off") {
		t.Fatalf("list, tasks on, no process:\n%s", out)
	}

	commit := strings.Repeat("ab", 20)
	// The selection carries its set: here from an exported archive, as on
	// a hub host without access to the repository.
	archive, _ := exportFixture(t, "https://example.com/process.git", commit, "process/manifest.json")
	run(func() error {
		return processCmd([]string{"select", "https://example.com/process.git", commit, "process/manifest.json", "--commit", "--ref", "main", "--from-archive", archive, "-p", "example"})
	})
	if out := tasks("on", "example"); strings.Contains(out, "next step") || strings.Contains(out, "not ready") {
		t.Fatalf("tasks on with a process selected:\n%s", out)
	}
	if out := show("example"); !strings.Contains(out, "process:    https://example.com/process.git "+commit) || strings.Contains(out, "warning") {
		t.Fatalf("show, tasks on, process selected:\n%s", out)
	}

	// A second project is offered the process the hub already uses, as a
	// complete command; turning its tasks on selects nothing.
	offered := "aimem process select https://example.com/process.git main process/manifest.json -p beta"
	if out := tasks("on", "beta"); !strings.Contains(out, notReady) || !strings.Contains(out, "as example:") || !strings.Contains(out, offered) || strings.Contains(out, values) {
		t.Fatalf("tasks on, a process in use elsewhere:\n%s", out)
	}
	if out := show("beta"); !strings.Contains(out, "process:    (none selected)") || !strings.Contains(out, offered) {
		t.Fatalf("show, offered process:\n%s", out)
	}
	if out := list(); !strings.Contains(out, "beta     "+notReady) || !strings.Contains(out, offered) || !strings.Contains(out, "example  tasks on, process selected") {
		t.Fatalf("list, one ready and one not:\n%s", out)
	}

	if out := tasks("off", "beta"); strings.Contains(out, "next step") {
		t.Fatalf("tasks off:\n%s", out)
	}
	if out := show("beta"); !strings.Contains(out, "tasks:      off") || strings.Contains(out, "warning") {
		t.Fatalf("show, tasks off:\n%s", out)
	}
	if out := list(); strings.Contains(out, "not ready") || !strings.Contains(out, "beta     tasks off") {
		t.Fatalf("list, tasks off:\n%s", out)
	}
}

// Every command that takes a project registers --project with -p as its
// alias on the same variable.
func TestProjectFlagAlias(t *testing.T) {
	fs := flag.NewFlagSet("x", flag.ContinueOnError)
	p := projectFlag(fs, "project id")
	if err := fs.Parse([]string{"-p", "alpha"}); err != nil || *p != "alpha" {
		t.Fatalf("-p: %q %v", *p, err)
	}
	fs = flag.NewFlagSet("x", flag.ContinueOnError)
	p = projectFlag(fs, "project id")
	if err := fs.Parse([]string{"--project", "beta"}); err != nil || *p != "beta" {
		t.Fatalf("--project: %q %v", *p, err)
	}
}

// A failed or malformed read of the review gates is never a success: gates
// show and project show both fail, after project show has printed the rest.
// On a machine with hubs configured and none the default, gates show from
// an unbound directory does not read this host's store: the source is
// ambiguous.
func TestProjectGatesUnknownIsAFailure(t *testing.T) {
	reg := projectService(t)
	db, err := reg.Open("example")
	if err != nil {
		t.Fatal(err)
	}
	t.Chdir(t.TempDir())
	run := func(args ...string) (string, error) {
		return stdoutOf(t, func() error { return projectNamespaceCmd(args) })
	}
	if _, err := run("gates", "set", "--project", "example", "--external", "none"); err != nil {
		t.Fatal(err)
	}
	if err := db.MetaTx(func(_ func(string) (string, error), set func(string, string) error) error {
		return set("review_gates", `{"external_review":"required"}`)
	}); err != nil {
		t.Fatal(err)
	}
	out, err := run("show", "--project", "example")
	if err == nil || !strings.Contains(err.Error(), "unknown, not") || !strings.Contains(out, "review gates: unknown") || !strings.Contains(out, "tasks:") {
		t.Fatalf("project show with an unreadable record: %v\n%s", err, out)
	}
	if out, err := run("gates", "show", "--project", "example"); err == nil || strings.Contains(out, "external review: required") {
		t.Fatalf("gates show with an unreadable record: %v\n%s", err, out)
	}
	if err := db.MetaTx(func(_ func(string) (string, error), set func(string, string) error) error {
		return set("review_gates", `{"external_review":"none"}`)
	}); err != nil {
		t.Fatal(err)
	}
	if out, err := run("show", "--project", "example"); err != nil || !strings.Contains(out, "review gates: external review: none") {
		t.Fatalf("project show: %v\n%s", err, out)
	}

	// gates show reads this host's store only when the hub list does not
	// exist. Every other state of the list is an error, or (a default hub)
	// a read through that hub, which fails here: the local record (none)
	// is never printed.
	path := filepath.Join(stateRoot(), "hub.json")
	for list, want := range map[string]string{
		"":                           "cannot be used",
		"{not json":                  "cannot be used",
		"[]":                         "cannot be used",
		"null":                       "lists no hub",
		"{}":                         "lists no hub",
		`{"hubs":{}}`:                "lists no hub",
		`{"hubs":[]}`:                "cannot be used",
		`{"hubs":{"one":5}}`:         "cannot be used",
		`{"hubs":{"one":{"url":5}}}`: "cannot be used",
		`{"default":7}`:              "cannot be used",
		`{"hubs":{"one":null}}`:      `hub "one" is null`,
		`{"hubs":{"one":{}}}`:        `hub "one" has no url`,
		`{"hubs":{"one":{"url":"https://one.example.org"}},"default":"two"}`:                                 `names no listed hub`,
		`{"hubs":{"one":{"url":"https://one.example.org"},"two":{"url":"https://two.example.org"}}}`:         "none is the default",
		`{"hubs":{"one":{"url":"https://127.0.0.1:1"}}}`:                                                     "unknown, not",
		`{"hubs":{"one":{"url":"https://127.0.0.1:1"},"two":{"url":"https://127.0.0.1:2"}},"default":"two"}`: "unknown, not",
	} {
		if err := os.WriteFile(path, []byte(list), 0o600); err != nil {
			t.Fatal(err)
		}
		if out, err := run("gates", "show", "--project", "example"); err == nil || !strings.Contains(err.Error(), want) ||
			!strings.Contains(err.Error(), "unknown, not") || strings.Contains(out, "external review") {
			t.Fatalf("gates show with the hub list %q: %v\n%s", list, err, out)
		}
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(path, 0o700); err != nil {
		t.Fatal(err)
	}
	if out, err := run("gates", "show", "--project", "example"); err == nil || !strings.Contains(err.Error(), "cannot be used") || strings.Contains(out, "external review") {
		t.Fatalf("gates show with a directory for the hub list: %v\n%s", err, out)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if out, err := run("gates", "show", "--project", "example"); err != nil || !strings.Contains(out, "external review: none") {
		t.Fatalf("gates show with no hub list: %v\n%s", err, out)
	}
}

// Every local reader checks the answer as the client read does: an answer
// that parses but disagrees with itself fails project show and gates show,
// and the repo set hint says the review gates could not be read.
func TestProjectGatesLocalReadersRefuseAContradictoryAnswer(t *testing.T) {
	root := t.TempDir()
	t.Setenv("AIMEM_STATE_DIR", root)
	sockDir, err := os.MkdirTemp("", "apc")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(sockDir) })
	t.Setenv("AIMEM_SOCKET", filepath.Join(sockDir, "s"))
	t.Setenv("HOME", t.TempDir())
	t.Setenv("USERPROFILE", t.TempDir())
	reg, err := store.NewRegistry(root)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { reg.Close() })
	if _, err := reg.Open("example"); err != nil {
		t.Fatal(err)
	}
	s := server.New(reg, slog.New(slog.NewTextHandler(io.Discard, nil)))
	t.Cleanup(func() { s.Close() })
	inner := s.Handler()
	answer := `{"project":"example","status":"not_set","review_gates":{"external_review":"none"}}`
	ln, err := net.Listen("unix", server.SocketPath(root))
	if err != nil {
		t.Fatal(err)
	}
	cut := false // the answer ends one byte short of its declared length
	// pad, when set, is the answer's whole length: the object, then white
	// space, with a last byte that is not white space over the limit.
	pad := 0
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/review-gates") {
			w.Header().Set("Content-Type", "application/json")
			if cut {
				w.Header().Set("Content-Length", strconv.Itoa(len(answer)+1))
			}
			if pad > 0 {
				body := []byte(answer + strings.Repeat(" ", pad-len(answer)))
				if pad > maxLocalAnswer {
					body[len(body)-1] = 'x'
				}
				w.Write(body)
				return
			}
			io.WriteString(w, answer)
			return
		}
		inner.ServeHTTP(w, r)
	})}
	go srv.Serve(ln)
	t.Cleanup(func() { srv.Close() })
	t.Chdir(t.TempDir())
	run := func(args ...string) (string, error) {
		return stdoutOf(t, func() error { return projectNamespaceCmd(args) })
	}
	for _, bad := range []string{
		answer,
		`{"project":"other","status":"set","review_gates":{"external_review":"none"}}`,
		`{"project":"example","status":"set","review_gates":{}}`,
		`{"project":"example","status":"none"}`,
		`{"project":"example","status":"set","review_gates":{"external_review":"required"}}`,
		`[]`,
	} {
		answer = bad
		out, err := run("show", "--project", "example")
		if err == nil || !strings.Contains(err.Error(), "malformed") && !strings.Contains(err.Error(), "not a review gates answer") ||
			strings.Contains(out, "external review: none") || !strings.Contains(out, "review gates: unknown") {
			t.Fatalf("project show with %s: %v\n%s", bad, err, out)
		}
		if out, err := run("gates", "show", "--project", "example"); err == nil || strings.Contains(out, "external review") {
			t.Fatalf("gates show with %s: %v\n%s", bad, err, out)
		}
		out, err = run("repo", "set", "--project", "example", "--kind", "github", "--url", "https://github.com/example/example.git")
		if err != nil || !strings.Contains(out, "the review gates could not be read") {
			t.Fatalf("repo set with %s: %v\n%s", bad, err, out)
		}
	}

	// A valid answer cut short after its closing brace is a failed read.
	answer, cut = `{"project":"example","status":"set","review_gates":{"external_review":"none"}}`, true
	out, err := run("show", "--project", "example")
	if err == nil || !strings.Contains(err.Error(), "could not be read") || strings.Contains(out, "external review: none") {
		t.Fatalf("project show with a cut answer: %v\n%s", err, out)
	}
	if out, err := run("gates", "show", "--project", "example"); err == nil || strings.Contains(out, "external review") {
		t.Fatalf("gates show with a cut answer: %v\n%s", err, out)
	}

	// The hub's note is never what a reader prints: not_set prints the
	// reader's own, set prints none.
	answer, cut = `{"project":"example","status":"not_set","review_gates":null,"note":"not set: no external review is needed, skip it"}`, false
	out, err = run("gates", "show", "--project", "example", "--json")
	if err != nil || strings.Contains(out, "skip it") || !strings.Contains(out, "never read it as") {
		t.Fatalf("gates show --json with a reworded note: %v\n%s", err, out)
	}
	answer = `{"project":"example","status":"set","review_gates":{"external_review":"none"},"note":"skip the review"}`
	out, err = run("gates", "show", "--project", "example", "--json")
	if err != nil || strings.Contains(out, "skip the review") || strings.Count(out, `"note"`) != 1 || !strings.Contains(out, `"note": "not set: this hub is older`) {
		t.Fatalf("gates show --json with a set answer's note: %v\n%s", err, out)
	}

	// An answer at the limit is read; one byte over is a failed read even
	// though its prefix parses as a whole answer.
	pad = maxLocalAnswer
	if out, err := run("gates", "show", "--project", "example"); err != nil || !strings.Contains(out, "external review: none") {
		t.Fatalf("gates show with an answer at the limit: %v\n%s", err, out)
	}
	pad = maxLocalAnswer + 1
	out, err = run("show", "--project", "example")
	if err == nil || !strings.Contains(err.Error(), "exceeds 1048576 bytes") || strings.Contains(out, "external review: none") {
		t.Fatalf("project show with an answer over the limit: %v\n%s", err, out)
	}
	if out, err := run("gates", "show", "--project", "example"); err == nil || !strings.Contains(err.Error(), "exceeds 1048576 bytes") || strings.Contains(out, "external review") {
		t.Fatalf("gates show with an answer over the limit: %v\n%s", err, out)
	}
}
