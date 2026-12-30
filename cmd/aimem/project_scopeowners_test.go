package main

import (
	"encoding/json"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"aimem/internal/server"
)

const (
	ownersNotSet = `scope owners: not set: unknown, ask the person; never read it as "none named"`
	setExample   = "project.scope_owners.set for project \"example\"\n"
)

// ownersCLI is the command on a hub host whose project example exists.
func ownersCLI(t *testing.T) func(args ...string) (string, error) {
	t.Helper()
	reg := projectService(t)
	if _, err := reg.Open("example"); err != nil {
		t.Fatal(err)
	}
	t.Chdir(t.TempDir())
	return func(args ...string) (string, error) {
		return stdoutOf(t, func() error { return projectNamespaceCmd(args) })
	}
}

func githubRepo(t *testing.T, run func(args ...string) (string, error)) {
	t.Helper()
	if _, err := run("repo", "set", "--project", "example", "--kind", "github", "--url", "https://github.com/example/example.git"); err != nil {
		t.Fatal(err)
	}
}

// The scope owners on the hub host: every command with the text it prints,
// previous and new, in the order a person runs them.
func TestProjectScopeOwnersCommands(t *testing.T) {
	run := ownersCLI(t)
	if out, err := run("gates", "set", "--project", "example", "--scope-owner", "alice"); err == nil || out != "" ||
		err.Error() != "HTTP 409: naming scope owners needs the project's repository: they are accounts on its forge (aimem project repo set)" {
		t.Fatalf("without a repository: %v\n%s", err, out)
	}
	githubRepo(t, run)
	step := func(want string, args ...string) {
		t.Helper()
		out, err := run(append([]string{"gates"}, args...)...)
		if err != nil || out != want {
			t.Fatalf("gates %q: %v\n%s\nwant\n%s", args, err, out, want)
		}
	}
	step(setExample+"  previous: "+ownersNotSet+"\n  now:      scope owners: none named\n",
		"set", "--project", "example", "--no-scope-owners")
	step(setExample+"  previous: scope owners: none named\n  now:      scope owners: alice\n",
		"set", "--project", "example", "--scope-owner", "alice")
	step(setExample+"  previous: scope owners: alice\n  now:      scope owners: alice, architect-bot\n",
		"set", "--project", "example", "--scope-owner", "alice", "--scope-owner", "architect-bot")
	step(setExample+"  previous: scope owners: alice, architect-bot\n  now:      scope owners: alice, architect-bot\n",
		"set", "--project", "example", "--scope-owner", "alice", "--scope-owner", "architect-bot")
	step("review gates for project example: not set: unknown, ask the person; never read it as \"no external review\"\nscope owners: alice, architect-bot\n",
		"show", "--project", "example")
	step("project.review_gates.set for project \"example\"\n  previous: not set: unknown, ask the person; never read it as \"no external review\"\n  now:      external review: required, posted from the forge account review-bot\n"+
		setExample+"  previous: scope owners: alice, architect-bot\n  now:      scope owners: Bob\n",
		"set", "--project", "example", "--external", "required", "--reviewer", "review-bot", "--scope-owner", "Bob")
	step("project.review_gates.set for project \"example\"\n  previous: external review: required, posted from the forge account review-bot\n  now:      external review: none\n",
		"set", "--project", "example", "--external", "none")
	step("project.review_gates.clear for project \"example\"\n  previous: external review: none\n  now:      not set: unknown, ask the person; never read it as \"no external review\"\n"+
		"  not cleared: scope owners: Bob (aimem project gates clear --project example --scope-owners clears them)\n",
		"clear", "--project", "example")
	step(setExample+"  previous: scope owners: Bob\n  now:      scope owners: none named\n",
		"set", "--project", "example", "--no-scope-owners")
	step("project.scope_owners.clear for project \"example\"\n  previous: scope owners: none named\n  now:      "+ownersNotSet+"\n",
		"clear", "--project", "example", "--scope-owners")
	if out, err := run("gates", "clear", "--project", "example", "--scope-owners"); err == nil || err.Error() != "HTTP 404: no scope owners are set for this project" {
		t.Fatalf("clear with nothing set: %v\n%s", err, out)
	}
	// With no list, a clear of the external review has nothing to add.
	if _, err := run("gates", "set", "--project", "example", "--external", "none"); err != nil {
		t.Fatal(err)
	}
	step("project.review_gates.clear for project \"example\"\n  previous: external review: none\n  now:      not set: unknown, ask the person; never read it as \"no external review\"\n",
		"clear", "--project", "example")
}

// Every reader on the hub host prints the list: gates show in text and as
// JSON, project show, and the two repository commands that leave it naming
// the accounts of the old forge.
func TestProjectScopeOwnersReaders(t *testing.T) {
	run := ownersCLI(t)
	githubRepo(t, run)
	if _, err := run("gates", "set", "--project", "example", "--external", "none", "--scope-owner", "alice", "--scope-owner", "architect-bot"); err != nil {
		t.Fatal(err)
	}
	asJSON := func() (o struct {
		ScopeOwners struct {
			Status   string   `json:"status"`
			Accounts []string `json:"accounts"`
			SetBy    string   `json:"set_by"`
		} `json:"scope_owners"`
	}) {
		t.Helper()
		out, err := run("gates", "show", "--project", "example", "--json")
		if err != nil || json.Unmarshal([]byte(out), &o) != nil {
			t.Fatalf("gates show --json: %v\n%s", err, out)
		}
		return o
	}
	check := func(when string) {
		t.Helper()
		if out, err := run("gates", "show", "--project", "example"); err != nil || out != "review gates for project example: external review: none\nscope owners: alice, architect-bot\n" {
			t.Fatalf("%s, gates show: %v\n%s", when, err, out)
		}
		if o := asJSON().ScopeOwners; o.Status != "set" || strings.Join(o.Accounts, " ") != "alice architect-bot" || o.SetBy == "" {
			t.Fatalf("%s, gates show --json: %+v", when, o)
		}
		if out, err := run("show", "--project", "example"); err != nil || !strings.Contains(out, "\nscope owners: alice, architect-bot\n  set ") {
			t.Fatalf("%s, project show: %v\n%s", when, err, out)
		}
	}
	check("set")
	const still = "  the scope owners are still alice, architect-bot: check them (aimem project gates show --project example)\n"
	if out, err := run("repo", "set", "--project", "example", "--kind", "gitea", "--url", "https://forge.example.org/example/example.git"); err != nil || !strings.Contains(out, still) {
		t.Fatalf("repo set to another forge: %v\n%s", err, out)
	}
	check("another forge")
	if out, err := run("repo", "clear", "--project", "example"); err != nil || !strings.Contains(out, still) {
		t.Fatalf("repo clear: %v\n%s", err, out)
	}
	check("no repository")

	// None named and not set, in the same readers.
	if _, err := run("gates", "set", "--project", "example", "--no-scope-owners"); err != nil {
		t.Fatal(err)
	}
	if o := asJSON().ScopeOwners; o.Status != "set" || o.Accounts == nil || len(o.Accounts) != 0 {
		t.Fatalf("none named, --json: %+v", o)
	}
	if out, err := run("show", "--project", "example"); err != nil || !strings.Contains(out, "\nscope owners: none named\n  set ") {
		t.Fatalf("none named, project show: %v\n%s", err, out)
	}
	if out, err := run("repo", "set", "--project", "example", "--kind", "github", "--url", "https://github.com/example/example.git"); err != nil || strings.Contains(out, "scope owners") {
		t.Fatalf("none named, repo set: %v\n%s", err, out)
	}
	if _, err := run("gates", "clear", "--project", "example", "--scope-owners"); err != nil {
		t.Fatal(err)
	}
	if o := asJSON().ScopeOwners; o.Status != "not_set" || o.Accounts != nil {
		t.Fatalf("not set, --json: %+v", o)
	}
	if out, err := run("show", "--project", "example"); err != nil || !strings.Contains(out, "\n"+ownersNotSet+"\n") {
		t.Fatalf("not set, project show: %v\n%s", err, out)
	}
}

// What the command refuses, with its words, and that nothing is written.
func TestProjectScopeOwnersRefusals(t *testing.T) {
	run := ownersCLI(t)
	githubRepo(t, run)
	if _, err := run("gates", "set", "--project", "example", "--external", "none", "--scope-owner", "alice"); err != nil {
		t.Fatal(err)
	}
	before, err := run("gates", "show", "--project", "example", "--json")
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		want string
		args []string
	}{
		{"scope owner 1 is empty", []string{"set", "--scope-owner", ""}},
		{"scope owner 2 is empty", []string{"set", "--scope-owner", "bob", "--scope-owner", ""}},
		{"without the leading @", []string{"set", "--scope-owner", "@bob"}},
		{"give each account on its own (--scope-owner once for each)", []string{"set", "--scope-owner", "bob,carol"}},
		{"scope owner 2 names BOB a second time", []string{"set", "--scope-owner", "bob", "--scope-owner", "BOB"}},
		{"--scope-owner and --no-scope-owners exclude each other", []string{"set", "--scope-owner", "bob", "--no-scope-owners"}},
		{"--external is empty: give required or none", []string{"set", "--external", "", "--scope-owner", "bob"}},
		{"external_review required needs external_reviewer", []string{"set", "--external", "required", "--reviewer", "", "--scope-owner", "bob"}},
		{"usage: aimem project", []string{"set", "--reviewer", "review-bot", "--scope-owner", "bob"}},
		{"usage: aimem project", []string{"set"}},
		{"usage: aimem project", []string{"set", "--no-scope-owners=false"}},
		{"usage: aimem project", []string{"set", "--scope-owner", "bob", "carol"}},
		{"gates clear takes only --project and --scope-owners", []string{"clear", "--scope-owners", "--external", "none"}},
		{"gates clear takes only --project and --scope-owners", []string{"clear", "--reviewer", ""}},
		{"flag provided but not defined", []string{"clear", "--scope-owner", "alice"}},
	} {
		args := append([]string{"gates", c.args[0], "--project", "example"}, c.args[1:]...)
		if out, err := run(args...); err == nil || !strings.Contains(err.Error(), c.want) || strings.Contains(out, "for project") {
			t.Errorf("%q: %v\n%s\nwant %q", args, err, out, c.want)
		}
		if after, err := run("gates", "show", "--project", "example", "--json"); err != nil || after != before {
			t.Fatalf("%q wrote: %v\n%s", args, err, after)
		}
	}
}

// serviceAnswering is this host's service with h for its answers.
func serviceAnswering(t *testing.T, h http.HandlerFunc) {
	t.Helper()
	root := t.TempDir()
	t.Setenv("AIMEM_STATE_DIR", root)
	sockDir, err := os.MkdirTemp("", "aso")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(sockDir) })
	t.Setenv("AIMEM_SOCKET", filepath.Join(sockDir, "s"))
	t.Setenv("HOME", t.TempDir())
	t.Setenv("USERPROFILE", t.TempDir())
	ln, err := net.Listen("unix", server.SocketPath(root))
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: h}
	go srv.Serve(ln)
	t.Cleanup(func() { srv.Close() })
}

// A service older than the list refuses the whole request. The person reads
// that the service is old and that nothing was written, for a set, for a
// set of both parts and for a clear; a read from it says that it does not
// report the list.
func TestProjectScopeOwnersOnAnOlderService(t *testing.T) {
	// The answers of v0.34.0's routes.
	serviceAnswering(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Method == http.MethodGet {
			io.WriteString(w, `{"project":"example","review_gates":{"external_review":"none"},"status":"set"}`)
			return
		}
		var fields map[string]json.RawMessage
		json.NewDecoder(r.Body).Decode(&fields)
		for _, k := range []string{"scope_owners", "clear_scope_owners"} {
			if _, ok := fields[k]; ok {
				w.WriteHeader(http.StatusBadRequest)
				io.WriteString(w, `{"error":"invalid JSON body: field \"`+k+`\": unknown field"}`)
				return
			}
		}
		io.WriteString(w, `{"action":"project.review_gates.clear","previous":{"external_review":"none"},"project":"example","review_gates":null}`)
	})
	t.Chdir(t.TempDir())
	run := func(args ...string) (string, error) {
		return stdoutOf(t, func() error { return projectNamespaceCmd(args) })
	}
	for field, args := range map[string][]string{
		"scope_owners":       {"gates", "set", "--project", "example", "--external", "none", "--scope-owner", "alice"},
		"clear_scope_owners": {"gates", "clear", "--project", "example", "--scope-owners"},
	} {
		want := "nothing was written: the aimem service on this host is older than this command and does not keep scope owners; upgrade it, or restart it when the installed aimem is already newer (HTTP 400: invalid JSON body: field \"" + field + "\": unknown field)"
		if out, err := run(args...); err == nil || err.Error() != want || out != "" {
			t.Errorf("%q: %v\n%s", args, err, out)
		}
	}
	const older = `scope owners: not set: this hub is older than the list and does not report it; ask the person, and never read it as "none named"`
	if out, err := run("gates", "show", "--project", "example"); err != nil || out != "review gates for project example: external review: none\n"+older+"\n" {
		t.Errorf("gates show: %v\n%s", err, out)
	}
	if out, err := run("gates", "clear", "--project", "example"); err != nil || strings.Contains(out, "scope owners") {
		t.Errorf("a clear of the external review: %v\n%s", err, out)
	}
}

// A damaged list is unknown to every local reader, and the commands that
// only mention it say that they could not read it.
func TestProjectScopeOwnersDamaged(t *testing.T) {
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
	if err := db.SetMeta("review_scope_owners", `{"accounts":["@alice"]}`); err != nil {
		t.Fatal(err)
	}
	if out, err := run("gates", "show", "--project", "example"); err == nil || !strings.Contains(err.Error(), "stored scope owners are malformed") || out != "" {
		t.Errorf("gates show: %v\n%s", err, out)
	}
	if out, err := run("show", "--project", "example"); err == nil || !strings.Contains(out, "review gates: unknown (") || !strings.Contains(out, "\nscope owners: unknown (they are read with the review gates)\n") || !strings.Contains(out, "tasks:") {
		t.Errorf("project show: %v\n%s", err, out)
	}
	if out, err := run("gates", "clear", "--project", "example"); err != nil || !strings.Contains(out, "project.review_gates.clear") || !strings.Contains(out, "  the scope owners could not be read (") {
		t.Errorf("gates clear: %v\n%s", err, out)
	}
}

// A value that names a field twice is unknown to the command: stored on
// this host, and in a service's answer. The second value alone would read
// as "none named" and as "external review: none".
func TestProjectReviewGatesNamedTwice(t *testing.T) {
	stored := map[string][2]string{
		"scope owners": {"review_scope_owners", `{"accounts":["alice"],"Accounts":[]}`},
		"review gates": {"review_gates", `{"external_review":"required","external_reviewer":"review-bot","External_Review":"none","External_Reviewer":""}`},
	}
	reg := projectService(t)
	db, err := reg.Open("example")
	if err != nil {
		t.Fatal(err)
	}
	t.Chdir(t.TempDir())
	refused := func(name, want string) {
		t.Helper()
		for _, args := range [][]string{{"gates", "show", "--project", "example"}, {"gates", "show", "--project", "example", "--json"}, {"show", "--project", "example"}} {
			out, err := stdoutOf(t, func() error { return projectNamespaceCmd(args) })
			if err == nil || !strings.Contains(err.Error()+out, want) || strings.Contains(out, "none named") || strings.Contains(out, "external review: none") {
				t.Errorf("%s, %q: %v\n%s", name, args, err, out)
			}
		}
	}
	for name, v := range stored {
		if err := db.SetMeta(v[0], v[1]); err != nil {
			t.Fatal(err)
		}
		refused("stored "+name, "stored "+name+" are malformed: an object names a field twice")
		if err := db.SetMeta(v[0], ""); err != nil {
			t.Fatal(err)
		}
	}
	for name, answer := range map[string]string{
		"scope owners": `{"project":"example","status":"set","review_gates":{"external_review":"none"},"scope_owners":{"status":"set","accounts":["alice"],"Accounts":[]}}`,
		"review gates": `{"project":"example","status":"set","review_gates":` + stored["review gates"][1] + `}`,
	} {
		t.Run("answered "+name, func(t *testing.T) {
			serviceAnswering(t, func(w http.ResponseWriter, r *http.Request) {
				if strings.HasSuffix(r.URL.Path, "/review-gates") {
					io.WriteString(w, answer)
					return
				}
				http.NotFound(w, r)
			})
			for _, args := range [][]string{{"gates", "show", "--project", "example"}, {"gates", "show", "--project", "example", "--json"}} {
				out, err := stdoutOf(t, func() error { return projectNamespaceCmd(args) })
				if err == nil || out != "" || !strings.Contains(err.Error(), "the answer is malformed: an object names a field twice; unknown, not") {
					t.Errorf("%q: %v\n%s", args, err, out)
				}
			}
		})
	}
}
