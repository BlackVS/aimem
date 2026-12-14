package adapter

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"aimem/internal/ident"
)

// revHub is a hub that keeps every revision of every document, with the
// log and revision reads the automatic writers use.
type revHub struct {
	revs map[string][]HubDoc // name -> revisions, oldest first
	puts int
	logs int // reads of a document's log
}

func (f *revHub) cur(name string) (HubDoc, bool) {
	r := f.revs[name]
	if len(r) == 0 {
		return HubDoc{}, false
	}
	return r[len(r)-1], true
}

func (f *revHub) handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("PUT /v1/projects/{p}/docs/{name}", func(w http.ResponseWriter, r *http.Request) {
		f.puts++
		var body struct {
			Body      string `json:"body"`
			BaseRev   int64  `json:"base_rev"`
			UpdatedBy string `json:"updated_by"`
		}
		json.NewDecoder(r.Body).Decode(&body)
		name := r.PathValue("name")
		cur, _ := f.cur(name)
		if body.BaseRev != cur.Rev {
			w.WriteHeader(http.StatusConflict)
			json.NewEncoder(w).Encode(map[string]any{"error": "stale", "rev": cur.Rev, "updated_by": cur.UpdatedBy, "body": cur.Body})
			return
		}
		d := HubDoc{Name: name, Body: body.Body, Rev: cur.Rev + 1, UpdatedBy: body.UpdatedBy, Size: len(body.Body)}
		f.revs[name] = append(f.revs[name], d)
		json.NewEncoder(w).Encode(map[string]any{"rev": d.Rev})
	})
	mux.HandleFunc("GET /v1/projects/{p}/docs", func(w http.ResponseWriter, r *http.Request) {
		var list []HubDoc
		for name := range f.revs {
			d, _ := f.cur(name)
			list = append(list, d)
		}
		json.NewEncoder(w).Encode(map[string]any{"docs": list})
	})
	mux.HandleFunc("GET /v1/projects/{p}/docs/{name}", func(w http.ResponseWriter, r *http.Request) {
		name := r.PathValue("name")
		d, ok := f.cur(name)
		if rev := r.URL.Query().Get("rev"); rev != "" {
			var n int64
			fmt.Sscanf(rev, "%d", &n)
			ok = false
			for _, x := range f.revs[name] {
				if x.Rev == n {
					d, ok = x, true
				}
			}
		}
		if !ok {
			http.Error(w, `{"error":"no such document"}`, http.StatusNotFound)
			return
		}
		json.NewEncoder(w).Encode(d)
	})
	mux.HandleFunc("GET /v1/projects/{p}/docs/{name}/log", func(w http.ResponseWriter, r *http.Request) {
		f.logs++
		rs := f.revs[r.PathValue("name")]
		if len(rs) == 0 {
			http.Error(w, `{"error":"no such document"}`, http.StatusNotFound)
			return
		}
		var out []HubDoc
		for i := len(rs) - 1; i >= 0; i-- {
			d := rs[i]
			d.Body = ""
			out = append(out, d)
		}
		json.NewEncoder(w).Encode(map[string]any{"revisions": out})
	})
	return mux
}

// gateWorld is one machine with a hub and a git origin whose main branch
// commits docs/DESIGN.md; checkouts are clones of it with their own binding.
type gateWorld struct {
	t      *testing.T
	c      *Client
	hub    *revHub
	hubCfg *HubConfig
	origin string
	base   string
}

func newGateWorld(t *testing.T) *gateWorld {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not on PATH")
	}
	f := &revHub{revs: map[string][]HubDoc{}}
	srv := httptest.NewServer(f.handler())
	t.Cleanup(srv.Close)
	root := t.TempDir()
	if err := SaveHubs(root, map[string]*HubConfig{"home": {URL: srv.URL, Token: "t"}}, "home"); err != nil {
		t.Fatal(err)
	}
	w := &gateWorld{t: t, c: NewClient(root), hub: f, hubCfg: &HubConfig{URL: srv.URL, Token: "t"}, base: t.TempDir()}
	src := filepath.Join(w.base, "src")
	w.write(src, "docs/DESIGN.md", "v1\n")
	w.write(src, ".gitignore", ".aimem.json\n")
	w.git(src, "init", "-q", "-b", "main")
	w.git(src, "add", "-A")
	w.git(src, "commit", "-q", "-m", "one")
	w.git(src, "branch", "feat")
	w.origin = filepath.Join(w.base, "origin.git")
	w.git(w.base, "clone", "-q", "--bare", src, w.origin)
	return w
}

func (w *gateWorld) git(dir string, args ...string) string {
	w.t.Helper()
	cmd := exec.Command("git", append([]string{"-c", "user.name=t", "-c", "user.email=t@e", "-c", "core.autocrlf=false", "-C", dir}, args...)...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		w.t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func (w *gateWorld) write(dir, rel, body string) {
	w.t.Helper()
	p := filepath.Join(dir, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		w.t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		w.t.Fatal(err)
	}
}

func (w *gateWorld) read(dir string) string {
	w.t.Helper()
	b, err := os.ReadFile(filepath.Join(dir, "docs", "DESIGN.md"))
	if err != nil {
		return "<none>"
	}
	return string(b)
}

// clone makes a clone named name bound to project p with extra binding
// fields, and checks out ref ("" keeps main, "detached" detaches).
func (w *gateWorld) clone(name, p, extra, ref string) string {
	w.t.Helper()
	d := filepath.Join(w.base, name)
	w.git(w.base, "clone", "-q", w.origin, d)
	w.write(d, ".aimem.json", fmt.Sprintf(`{"project":%q,"hub":"home","docs":["docs/DESIGN.md"]%s}`, p, extra))
	switch ref {
	case "":
	case "detached":
		w.git(d, "checkout", "-q", "--detach")
	default:
		w.git(d, "checkout", "-q", ref)
	}
	return d
}

func (w *gateWorld) untrack(d string) {
	w.git(d, "rm", "-q", "--cached", "docs/DESIGN.md")
	w.write(d, ".git/info/exclude", "docs/DESIGN.md\n")
}

// seed publishes "v1" as rev 1 from a fresh clone on main.
func (w *gateWorld) seed(p string) {
	w.t.Helper()
	d := w.clone("seed-"+p, p, "", "")
	if res := w.c.PublishDocs(d, p, "home", "h/seed"); len(res) != 1 || res[0].Err != nil {
		w.t.Fatalf("seed: %+v", res)
	}
}

func (w *gateWorld) revCount() int { return len(w.hub.revs["DESIGN"]) }

// auto runs an automatic publish (a fresh client per run, as each
// checkpoint is) and returns its results.
func (w *gateWorld) auto(d, p string) []DocPushResult {
	w.c = NewClient(w.c.root)
	return w.c.PublishDocsAuto(d, p, "home", "h/auto")
}

// adoptThenEdit: the checkout's file equals rev 1 at its first automatic
// run, then it is edited and the next automatic run decides.
func (w *gateWorld) adoptThenEdit(d, p string) []DocPushResult {
	w.t.Helper()
	// A file equal to the hub's is adopted on any branch, without a word:
	// adopting writes nothing to the hub.
	if res := w.auto(d, p); len(res) != 0 {
		w.t.Fatalf("first run, file equal to the hub's: %+v", res)
	}
	if w.c.DocSyncRev(p, d, "DESIGN") != 1 {
		w.t.Fatalf("not adopted at rev 1: %d", w.c.DocSyncRev(p, d, "DESIGN"))
	}
	w.write(d, "docs/DESIGN.md", "draft\n")
	return w.auto(d, p)
}

func gateErr(res []DocPushResult) *DocGateError {
	for _, r := range res {
		var ge *DocGateError
		if errors.As(r.Err, &ge) {
			return ge
		}
	}
	return nil
}

// The publishing rows (comments 863 and 865, E1 and E2). Each replaces
// v0.22.0's PublishDocs, which read no branch and published every row.
func TestAutoPublishFollowsTheDocumentsBranch(t *testing.T) {
	cases := []struct {
		name, ref, extra string
		untracked        bool
		setup            func(w *gateWorld, d string)
		publish          bool
		want             string // in the gate's reason
	}{
		{name: "tracked on the documents branch", publish: true},
		{name: "tracked on another branch", ref: "feat", want: "has branch feat checked out, not the documents branch main"},
		{name: "untracked on the documents branch", untracked: true, publish: true},
		{name: "untracked on another branch", ref: "feat", untracked: true, publish: true},
		{name: "tracked, detached", ref: "detached", want: "no branch checked out (detached HEAD)"},
		{name: "tracked, no origin/HEAD", setup: func(w *gateWorld, d string) { w.git(d, "remote", "set-head", "origin", "-d") },
			want: "cannot be told"},
		{name: "tracked, no remote", setup: func(w *gateWorld, d string) { w.git(d, "remote", "remove", "origin") },
			want: "cannot be told"},
		{name: "tracked, no remote, docs_branch names main", extra: `,"docs_branch":"main"`,
			setup: func(w *gateWorld, d string) { w.git(d, "remote", "remove", "origin") }, publish: true},
		{name: "tracked on feat, docs_branch names feat", ref: "feat", extra: `,"docs_branch":"feat"`, publish: true},
		{name: "tracked on main, docs_branch names feat", extra: `,"docs_branch":"feat"`, want: "has branch main checked out, not the documents branch feat"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			w := newGateWorld(t)
			w.seed("p")
			d := w.clone("co", "p", tc.extra, tc.ref)
			if tc.untracked {
				w.untrack(d)
			}
			if tc.setup != nil {
				tc.setup(w, d)
			}
			res := w.adoptThenEdit(d, "p")
			ge := gateErr(res)
			if tc.publish {
				if ge != nil || w.revCount() != 2 {
					t.Fatalf("want published as rev 2; revisions %d, results %+v", w.revCount(), res)
				}
				return
			}
			if ge == nil || w.revCount() != 1 || !strings.Contains(ge.Reason, tc.want) {
				t.Fatalf("want left alone with %q; revisions %d, results %+v", tc.want, w.revCount(), res)
			}
			if !strings.Contains(ge.Error(), "`aimem docs push DESIGN` publishes it by hand") {
				t.Fatalf("the line names no hand command: %v", ge)
			}
			if res[0].Withheld {
				t.Fatalf("the first skip of this text is not said: %+v", res)
			}
			// Said once: the next run withholds it without a word or a
			// hub request, until the text changes.
			puts := w.hub.puts
			if res := w.auto(d, "p"); len(res) != 1 || !res[0].Withheld || gateErr(res) == nil || w.hub.puts != puts {
				t.Fatalf("the same text again: %+v", res)
			}
			w.write(d, "docs/DESIGN.md", "draft 2\n")
			if res := w.auto(d, "p"); len(res) != 1 || res[0].Withheld || gateErr(res) == nil {
				t.Fatalf("a new text is not said: %+v", res)
			}
			// The hand command is not gated: it answers as v0.22.0 does for
			// a never-synced text (the checkout's own copy, --force).
			if res := w.c.PublishDocs(d, "p", "home", "h/hand"); gateErr(res) != nil {
				t.Fatalf("hand publish gated: %+v", res)
			}
		})
	}
}

// A project directory outside any git checkout publishes as before.
func TestAutoPublishOutsideGitIsUnchanged(t *testing.T) {
	w := newGateWorld(t)
	w.seed("p")
	d := filepath.Join(w.base, "plain")
	w.write(d, ".aimem.json", `{"project":"p","hub":"home","docs":["docs/DESIGN.md"]}`)
	w.write(d, "docs/DESIGN.md", "v1\n")
	res := w.adoptThenEdit(d, "p")
	if gateErr(res) != nil || w.revCount() != 2 {
		t.Fatalf("outside git: revisions %d, %+v", w.revCount(), res)
	}
}

// "docs_auto": false stops every automatic publish; the hand push works.
func TestDocsAutoOffPublishesNothingAutomatically(t *testing.T) {
	w := newGateWorld(t)
	w.seed("p")
	d := w.clone("co", "p", `,"docs_auto":false`, "")
	w.write(d, "docs/DESIGN.md", "edited\n")
	if res := w.auto(d, "p"); res != nil || w.revCount() != 1 {
		t.Fatalf("docs_auto false published: %+v (revisions %d)", res, w.revCount())
	}
	// Nor does the sync update or create its files.
	other := w.clone("other", "p", "", "")
	w.c.DocSyncRecord("p", other, "DESIGN", 1, hashBody([]byte("v1\n")))
	w.write(other, "docs/DESIGN.md", "v2 from another checkout\n")
	if res := w.auto(other, "p"); len(res) != 1 || res[0].Err != nil || w.revCount() != 2 {
		t.Fatalf("the other checkout publishes: %+v", res)
	}
	w.c.DocSyncRecord("p", d, "DESIGN", 1, hashBody([]byte("v1\n")))
	w.write(d, "docs/DESIGN.md", "v1\n")
	w.c = NewClient(w.c.root)
	w.c.ReconcileDocsIn(w.hubCfg, "p", d)
	if got := w.read(d); got != "v1\n" {
		t.Fatalf("docs_auto false was fast-forwarded: %q", got)
	}
	os.Remove(filepath.Join(d, "docs", "DESIGN.md"))
	w.c.ReconcileDocsIn(w.hubCfg, "p", d)
	if got := w.read(d); got != "<none>" {
		t.Fatalf("docs_auto false had a file created: %q", got)
	}
	w.write(d, "docs/DESIGN.md", "edited\n")
	w.c.DocSyncRecord("p", d, "DESIGN", 2, hashBody([]byte("v2 from another checkout\n")))
	if res := w.c.PublishDocs(d, "p", "home", "h/hand"); len(res) != 1 || res[0].Err != nil || w.revCount() != 3 {
		t.Fatalf("hand push: %+v", res)
	}
}

// Without git the documents move as before, and the line says so once per
// session.
func TestAutoPublishWithoutGitIsUnchangedAndSaidOncePerSession(t *testing.T) {
	w := newGateWorld(t)
	w.seed("p")
	d := w.clone("co", "p", "", "feat")
	real := gitOut
	gitOut = func(string, ...string) (gitResult, error) { return gitResult{}, errNoGit }
	t.Cleanup(func() { gitOut = real })
	res := w.adoptThenEdit(d, "p")
	if gateErr(res) != nil || w.revCount() != 2 {
		t.Fatalf("without git: revisions %d, %+v", w.revCount(), res)
	}
	if lines := w.c.GateLines(); len(lines) != 1 || !strings.Contains(lines[0], "git cannot be run here") {
		t.Fatalf("the line for the run without git: %q", lines)
	}
	log := filepath.Join(w.c.root, "adapter.log")
	count := func() int { b, _ := os.ReadFile(log); return strings.Count(string(b), "git cannot be run here") }
	again := func(session string) {
		w.c.gateFor().couldNotTell(d, "docs/DESIGN.md", errNoGit)
		w.c.NoteGateLines("p", session)
	}
	again("s1")
	again("s1")
	if n := count(); n != 1 {
		t.Fatalf("said %d times in one session", n)
	}
	again("s2")
	if n := count(); n != 2 {
		t.Fatalf("a new session was not told: %d", n)
	}
}

// D1 of the architect's break-it: git runs but gives no answer the gate
// can read. ls-files means "not tracked" only by exit 1; any other answer,
// and a git that does not answer in time, is "git could not tell": the
// file moves as before (the no-git rule), and the line names what git
// answered. Each row with a real git, or a stand-in that sleeps.
func TestAutoGateWhenGitCannotTell(t *testing.T) {
	cases := []struct {
		name  string
		setup func(t *testing.T, w *gateWorld, d string)
		want  string // in the line
	}{
		{"a truncated index", func(t *testing.T, w *gateWorld, d string) {
			if err := os.WriteFile(filepath.Join(d, ".git", "index"), []byte("DIRC\x00\x00"), 0o644); err != nil {
				t.Fatal(err)
			}
		}, "git ls-files exited 128"},
		{"a repository git refuses for its owner", func(t *testing.T, w *gateWorld, d string) {
			empty := filepath.Join(t.TempDir(), "gitconfig")
			os.WriteFile(empty, nil, 0o644)
			t.Setenv("GIT_CONFIG_GLOBAL", empty)
			t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
			t.Setenv("GIT_TEST_ASSUME_DIFFERENT_OWNER", "1")
		}, "dubious ownership"},
		{"a git that does not answer in time", func(t *testing.T, w *gateWorld, d string) {
			self, err := os.Executable()
			if err != nil {
				t.Fatal(err)
			}
			bin := t.TempDir()
			name := "git"
			if runtime.GOOS == "windows" {
				name = "git.exe"
			}
			b, err := os.ReadFile(self)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(bin, name), b, 0o755); err != nil {
				t.Fatal(err)
			}
			t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
			t.Setenv("AIMEM_TEST_GIT_STANDIN", "sleep")
			old := gitTimeout
			gitTimeout = 500 * time.Millisecond
			t.Cleanup(func() { gitTimeout = old })
		}, "did not answer within"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			w := newGateWorld(t)
			w.seed("p")
			d := w.clone("co", "p", "", "feat")
			w.auto(d, "p") // adopts rev 1 while git still answers
			w.write(d, "docs/DESIGN.md", "draft\n")
			tc.setup(t, w, d)
			w.c = NewClient(w.c.root)
			res := w.c.PublishDocsAuto(d, "p", "home", "h/auto")
			if gateErr(res) != nil || w.revCount() != 2 {
				t.Fatalf("not moved as before: revisions %d, %+v", w.revCount(), res)
			}
			lines := w.c.GateLines()
			if len(lines) != 1 || !strings.Contains(lines[0], "git could not tell whether docs/DESIGN.md") || !strings.Contains(lines[0], tc.want) {
				t.Fatalf("the line does not say what git answered (%q): %q", tc.want, lines)
			}
			w.c.NoteGateLines("p", "s1")
			w.c.gateFor().lines = lines
			w.c.NoteGateLines("p", "s1")
			b, _ := os.ReadFile(filepath.Join(w.c.root, "adapter.log"))
			if n := strings.Count(string(b), "git could not tell"); n != 1 {
				t.Fatalf("said %d times in one session", n)
			}
		})
	}
}

// symbolic-ref with -q exits 1 for a ref that is not symbolic; any other
// code is git failing to tell, never a detached HEAD.
func TestBranchOfReadsOnlyOneAsNotSymbolic(t *testing.T) {
	real := gitOut
	t.Cleanup(func() { gitOut = real })
	answers := map[string]gitResult{}
	gitOut = func(dir string, args ...string) (gitResult, error) { return answers[args[len(args)-1]], nil }
	answers["HEAD"] = gitResult{Code: 1}
	answers["refs/remotes/origin/HEAD"] = gitResult{Code: 0, Out: "origin/main"}
	if st := branchOf("top", ""); st.err != nil || st.branch != "" || st.docs != "main" {
		t.Fatalf("detached: %+v", st)
	}
	answers["HEAD"] = gitResult{Code: 128, Stderr: "fatal: not a git repository"}
	if st := branchOf("top", ""); st.err == nil || !strings.Contains(st.err.Error(), "exited 128: fatal: not a git repository") {
		t.Fatalf("an error read as a branch state: %+v", st)
	}
	answers["HEAD"] = gitResult{Code: 0, Out: "feat"}
	answers["refs/remotes/origin/HEAD"] = gitResult{Code: 129}
	if st := branchOf("top", ""); st.err == nil {
		t.Fatalf("an error read as no origin/HEAD: %+v", st)
	}
}

// One run can serve two bindings under one git checkout (a nested binding
// of another project): each is gated by its own "docs_branch".
func TestAutoGateCacheKeysTheDocumentsBranch(t *testing.T) {
	w := newGateWorld(t)
	d := w.clone("co", "p", "", "feat")
	sub := filepath.Join(d, "sub")
	w.write(sub, ".aimem.json", `{"project":"q","hub":"home","docs":["../docs/DESIGN.md"],"docs_branch":"feat"}`)
	if why := w.c.autoGate(d, "docs/DESIGN.md"); why == "" {
		t.Fatal("the outer binding on feat is not gated")
	}
	if why := w.c.autoGate(sub, "../docs/DESIGN.md"); why != "" {
		t.Fatalf("the binding whose documents branch is feat is gated: %s", why)
	}
}

// The receiving rows (comment 865, E3). Each replaces v0.22.0's
// ReconcileDocsIn, which fast-forwarded every unchanged file whatever the
// branch.
func TestSyncReceivesOnlyOnTheDocumentsBranch(t *testing.T) {
	cases := []struct {
		name, ref string
		untracked bool
		edit      string // an unpublished edit before the hub moves
		want      string // the file after the sync
	}{
		{name: "main, tracked", want: "v2 from main\n"},
		{name: "feat, tracked", ref: "feat", want: "v1\n"},
		{name: "detached, tracked", ref: "detached", want: "v1\n"},
		{name: "feat, untracked", ref: "feat", untracked: true, want: "v2 from main\n"},
		{name: "feat, tracked, with a draft", ref: "feat", edit: "a draft on feat\n", want: "a draft on feat\n"},
		{name: "main, tracked, with a draft", edit: "a draft on main\n", want: "a draft on main\n"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			w := newGateWorld(t)
			w.seed("p")
			y := w.clone("y", "p", "", tc.ref)
			if tc.untracked {
				w.untrack(y)
			}
			// Y records rev 1 (its file equals it); the hand pull records
			// it on any branch.
			w.c.DocSyncRecord("p", y, "DESIGN", 1, hashBody([]byte("v1\n")))
			if tc.edit != "" {
				w.write(y, "docs/DESIGN.md", tc.edit)
			}
			x := w.clone("x", "p", "", "")
			w.c.DocSyncRecord("p", x, "DESIGN", 1, hashBody([]byte("v1\n")))
			w.write(x, "docs/DESIGN.md", "v2 from main\n")
			if res := w.auto(x, "p"); len(res) != 1 || res[0].Err != nil || w.revCount() != 2 {
				t.Fatalf("x on main publishes: %+v", res)
			}
			w.c = NewClient(w.c.root)
			w.c.ReconcileDocsIn(w.hubCfg, "p", y)
			if got := w.read(y); got != tc.want {
				t.Fatalf("Y's file %q; want %q", got, tc.want)
			}
			log, _ := os.ReadFile(filepath.Join(w.c.root, "adapter.log"))
			gated := tc.ref != "" && !tc.untracked
			if said := strings.Contains(string(log), "not updated from the hub's rev 2"); said != gated {
				t.Fatalf("line said %v, want %v:\n%s", said, gated, log)
			}
			if gated && !strings.Contains(string(log), "`aimem docs pull DESIGN` takes it by hand") {
				t.Fatalf("the line names no hand pull:\n%s", log)
			}
			// Each hub revision is said once: the next sync is silent.
			w.c = NewClient(w.c.root)
			w.c.ReconcileDocsIn(w.hubCfg, "p", y)
			again, _ := os.ReadFile(filepath.Join(w.c.root, "adapter.log"))
			if n := strings.Count(string(again), "not updated from the hub's rev 2"); gated && n != 1 {
				t.Fatalf("said %d times:\n%s", n, again)
			}
			if got := w.read(y); got != tc.want {
				t.Fatalf("Y's file after a second sync %q; want %q", got, tc.want)
			}
		})
	}
}

// An automatic writer does not publish a text equal to an older revision
// the hub kept (outcome b): said once, then silent, and a new text or the
// hand push publishes.
func TestAutoPublishDoesNotRepeatAnOlderRevision(t *testing.T) {
	w := newGateWorld(t)
	w.seed("p")
	d := w.clone("co", "p", "", "")
	w.auto(d, "p") // adopts rev 1
	w.write(d, "docs/DESIGN.md", "v2\n")
	if res := w.auto(d, "p"); len(res) != 1 || res[0].Rev != 2 {
		t.Fatalf("v2: %+v", res)
	}
	w.write(d, "docs/DESIGN.md", "v1\n")
	res := w.auto(d, "p")
	var re *RepeatError
	if len(res) != 1 || !errors.As(res[0].Err, &re) || re.Rev != 1 || re.Newest != 2 || w.revCount() != 2 {
		t.Fatalf("repeat of rev 1: %+v (revisions %d)", res, w.revCount())
	}
	puts := w.hub.puts
	if res := w.auto(d, "p"); len(res) != 1 || !res[0].Withheld || w.hub.puts != puts {
		t.Fatalf("second run not withheld without a request: %+v", res)
	}
	w.write(d, "docs/DESIGN.md", "v3\n")
	if res := w.auto(d, "p"); len(res) != 1 || res[0].Rev != 3 {
		t.Fatalf("a new text: %+v", res)
	}
	// The newest revision's own text is adopted, never written again.
	w.write(d, "docs/DESIGN.md", "v3\n")
	if res := w.auto(d, "p"); len(res) != 0 || w.revCount() != 3 {
		t.Fatalf("v3 again: %+v", res)
	}
	w.write(d, "docs/DESIGN.md", "v2\n")
	if res := w.c.PublishDocs(d, "p", "home", "h/hand"); len(res) != 1 || res[0].Rev != 4 {
		t.Fatalf("hand push of an older text: %+v", res)
	}
}

// Writer names the checkout and the session.
func TestWriterNamesCheckoutAndSession(t *testing.T) {
	dir := t.TempDir()
	got := Writer("host", "claude-code", dir, "0123456789abcdef")
	want := "host/claude-code @" + checkoutKey(dir)[:8] + " s:01234567"
	if got != want {
		t.Fatalf("%q; want %q", got, want)
	}
	if got := Writer("host", "sync", "", ""); got != "host/sync" {
		t.Fatalf("%q", got)
	}
}

// The commands name the current checkout "." (`aimem docs sync` run in
// it): the gate holds there as it does for an absolute directory.
func TestAutoPublishGatesARelativeCheckoutDir(t *testing.T) {
	w := newGateWorld(t)
	w.seed("p")
	d := w.clone("co", "p", "", "feat")
	t.Chdir(d)
	if res := w.auto(".", "p"); len(res) != 0 {
		t.Fatalf("adoption: %+v", res)
	}
	w.write(d, "docs/DESIGN.md", "draft\n")
	if res := w.auto(".", "p"); gateErr(res) == nil || w.revCount() != 1 {
		t.Fatalf("the draft on feat from \".\": revisions %d, %+v", w.revCount(), res)
	}
	w.c = NewClient(w.c.root)
	w.c.ReconcileDocsIn(w.hubCfg, "p", ".")
	if got := w.read(d); got != "draft\n" {
		t.Fatalf("the sync from \".\" wrote %q", got)
	}
}

// D2 of the architect's break-it: a checkout on a feature branch that
// never synced the tracked document hears of each newer hub revision once,
// and the skip writes nothing into its record, so a later return to the
// documents branch is received as v0.22.0 receives it.
func TestSyncSaysEachRevisionOnceToANeverSyncedCheckout(t *testing.T) {
	w := newGateWorld(t)
	w.seed("p")
	y := w.clone("y", "p", "", "feat")
	x := w.clone("x", "p", "", "")
	w.c.DocSyncRecord("p", x, "DESIGN", 1, hashBody([]byte("v1\n")))
	w.write(x, "docs/DESIGN.md", "v2 from main\n")
	if res := w.auto(x, "p"); len(res) != 1 || res[0].Rev != 2 {
		t.Fatalf("x publishes: %+v", res)
	}
	log := filepath.Join(w.c.root, "adapter.log")
	said := func() int {
		b, _ := os.ReadFile(log)
		return strings.Count(string(b), "not updated from the hub's rev")
	}
	for i := 0; i < 3; i++ {
		w.c = NewClient(w.c.root)
		w.c.ReconcileDocsIn(w.hubCfg, "p", y)
	}
	if n := said(); n != 1 {
		t.Fatalf("rev 2 said %d times", n)
	}
	if st := w.c.DocSyncOf("p", y, "DESIGN"); st.Known {
		t.Fatalf("the skip wrote a record entry: %+v", st)
	}
	if got := w.read(y); got != "v1\n" {
		t.Fatalf("Y's file on feat: %q", got)
	}
	// A newer revision is said again, once.
	w.write(x, "docs/DESIGN.md", "v3 from main\n")
	w.auto(x, "p")
	for i := 0; i < 2; i++ {
		w.c = NewClient(w.c.root)
		w.c.ReconcileDocsIn(w.hubCfg, "p", y)
	}
	if n := said(); n != 2 {
		t.Fatalf("rev 3 not said once: %d lines", n)
	}
	// Back on the documents branch: received as before (adopted at the
	// revision the file equals, then fast-forwarded).
	w.git(y, "checkout", "-q", "main")
	for i := 0; i < 2; i++ {
		w.c = NewClient(w.c.root)
		w.c.PublishDocsAuto(y, "p", "home", "h/auto")
		w.c.ReconcileDocsIn(w.hubCfg, "p", y)
	}
	if got := w.read(y); got != "v3 from main\n" || w.revCount() != 3 {
		t.Fatalf("on main: file %q, revisions %d", got, w.revCount())
	}
}

// R1 of the architect's break-it: on a filesystem that ignores case the
// binding may name the tracked file in another case; it is still tracked.
func TestAutoGateMatchesTheCaseTheFilesystemIgnores(t *testing.T) {
	w := newGateWorld(t)
	w.seed("p")
	d := w.clone("co", "p", "", "feat")
	// Unset (git config exits 1) on a filesystem that tells case apart.
	if r, err := gitOut(d, "config", "--bool", "core.ignorecase"); err != nil || r.Out != "true" {
		t.Skip("this filesystem tells case apart: docs/design.md is another file than docs/DESIGN.md")
	}
	w.write(d, ".aimem.json", `{"project":"p","hub":"home","docs":["docs/design.md"]}`)
	if why := w.c.autoGate(d, "docs/design.md"); !strings.Contains(why, "has branch feat checked out") {
		t.Fatalf("the file in another case reads as untracked: %q", why)
	}
}

// A new document written on a feature branch, which the hub has never
// held: held, said once, and later runs ask the hub nothing for that text.
func TestNewDocumentOnAFeatureBranchIsSaidOnce(t *testing.T) {
	w := newGateWorld(t)
	d := w.clone("co", "p", "", "feat")
	w.write(d, "docs/DESIGN.md", "a new design on feat\n")
	res := w.auto(d, "p")
	if ge := gateErr(res); ge == nil || res[0].Withheld || w.revCount() != 0 {
		t.Fatalf("first run: %+v (revisions %d)", res, w.revCount())
	}
	logs := w.hub.logs
	for i := 0; i < 3; i++ {
		if res := w.auto(d, "p"); gateErr(res) == nil || !res[0].Withheld {
			t.Fatalf("run %d not withheld: %+v", i+2, res)
		}
	}
	if w.hub.logs != logs || w.revCount() != 0 {
		t.Fatalf("later runs asked the hub %d time(s); revisions %d", w.hub.logs-logs, w.revCount())
	}
	w.write(d, "docs/DESIGN.md", "a second draft\n")
	if res := w.auto(d, "p"); gateErr(res) == nil || res[0].Withheld {
		t.Fatalf("a new text is not said: %+v", res)
	}
	// On the documents branch it is published as a new document.
	w.git(d, "checkout", "-q", "main")
	w.write(d, "docs/DESIGN.md", "the design, merged\n")
	if res := w.auto(d, "p"); len(res) != 1 || res[0].Err != nil || w.revCount() != 1 {
		t.Fatalf("on main: %+v", res)
	}
}

// The owner's decision (task comment 868): the handoff, the bound
// document named SESSION-STATE however its file is bound, moves on any
// branch whether git tracks it or not. A committed handoff on a feature
// branch is published by a checkpoint and fast-forwarded by the sync; a
// handoff declared at another path is the same; "docs_auto": false still
// holds it.
func TestHandoffIsExemptFromTheBranchGate(t *testing.T) {
	for _, tc := range []struct{ name, rel, bind string }{
		{"the default docs/SESSION-STATE.md", "docs/SESSION-STATE.md", `["docs/DESIGN.md"]`},
		{"a declared notes/SESSION-STATE.md", "notes/SESSION-STATE.md", `["notes/SESSION-STATE.md"]`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newGateWorld(t)
			cfg := func(extra string) string {
				return `{"project":"p","hub":"home","docs":` + tc.bind + extra + `}`
			}
			// The handoff committed on main, and on the hub at rev 1.
			x := w.clone("x", "p", "", "")
			w.write(x, ".aimem.json", cfg(""))
			w.write(x, tc.rel, "handoff 1\n")
			w.git(x, "add", tc.rel)
			w.git(x, "commit", "-q", "-m", "handoff")
			w.git(x, "push", "-q", "origin", "main")
			if res := w.c.PublishDocs(x, "p", "home", "h/x"); len(res) == 0 || res[len(res)-1].Err != nil {
				t.Fatalf("seed: %+v", res)
			}
			revs := func() int { return len(w.hub.revs[ident.HandoffName]) }
			// A checkout on a feature branch, where git tracks the handoff.
			f := w.clone("f", "p", "", "")
			w.write(f, ".aimem.json", cfg(""))
			w.git(f, "checkout", "-q", "-b", "feat2")
			if w.git(f, "ls-files", tc.rel) != tc.rel {
				t.Fatalf("%s is not tracked on feat2", tc.rel)
			}
			w.auto(f, "p") // adopts rev 1
			w.write(f, tc.rel, "handoff from feat2\n")
			for _, r := range w.auto(f, "p") {
				if r.Name == ident.HandoffName && (r.Err != nil || r.Rev != 2) {
					t.Fatalf("the checkpoint on feat2 did not publish the handoff: %+v", r)
				}
			}
			if revs() != 2 {
				t.Fatalf("handoff revisions %d, want 2", revs())
			}
			// x on main publishes rev 3; the sync fast-forwards f on feat2.
			w.c.DocSyncRecord("p", x, ident.HandoffName, 2, hashBody([]byte("handoff from feat2\n")))
			w.write(x, tc.rel, "handoff 3 from main\n")
			w.auto(x, "p")
			w.c = NewClient(w.c.root)
			w.c.ReconcileDocsIn(w.hubCfg, "p", f)
			if b, _ := os.ReadFile(filepath.Join(f, filepath.FromSlash(tc.rel))); string(b) != "handoff 3 from main\n" {
				t.Fatalf("the sync did not fast-forward the handoff on feat2: %q", b)
			}
			// "docs_auto": false holds it in both directions.
			w.write(f, ".aimem.json", cfg(`,"docs_auto":false`))
			w.write(f, tc.rel, "held by docs_auto\n")
			if res := w.auto(f, "p"); len(res) != 0 || revs() != 3 {
				t.Fatalf("docs_auto false published the handoff: %+v (revisions %d)", res, revs())
			}
			w.c.DocSyncRecord("p", x, ident.HandoffName, 3, hashBody([]byte("handoff 3 from main\n")))
			w.write(x, tc.rel, "handoff 4 from main\n")
			w.auto(x, "p")
			w.c = NewClient(w.c.root)
			w.c.ReconcileDocsIn(w.hubCfg, "p", f)
			if b, _ := os.ReadFile(filepath.Join(f, filepath.FromSlash(tc.rel))); string(b) != "held by docs_auto\n" {
				t.Fatalf("docs_auto false let the sync write the handoff: %q", b)
			}
		})
	}
}

// One client serves a whole periodic sync: its receive phase, then its
// publish phase. A checkout switched to a feature branch between the two
// is published by what it has checked out then, not by the branch the
// receive phase read (external review, return 1, B1).
func TestBranchSwitchBetweenSyncPhasesIsReadAfresh(t *testing.T) {
	w := newGateWorld(t)
	w.seed("p")
	a := w.clone("a", "p", "", "")
	w.c.DocSyncRecord("p", a, "DESIGN", 1, hashBody([]byte("v1\n")))
	w.c = NewClient(w.c.root)
	w.c.ReconcileDocsIn(w.hubCfg, "p", a) // reads main
	w.git(a, "checkout", "-q", "feat")
	w.write(a, "docs/DESIGN.md", "a committed draft on feat\n")
	w.git(a, "commit", "-q", "-am", "draft")
	res := w.c.PublishDocsAuto(a, "p", "home", "h/sync")
	if gateErr(res) == nil || w.revCount() != 1 {
		t.Fatalf("the draft on feat was published by the branch the receive phase read: %+v (revisions %d)", res, w.revCount())
	}
}

// The repeat check reads every kept revision of the text's size, not the
// adoption lookup's newest three (external review, return 1, B2).
func TestAutoPublishDoesNotRepeatARevisionPastTheThird(t *testing.T) {
	w := newGateWorld(t)
	w.seed("p")
	d := w.clone("co", "p", "", "")
	w.auto(d, "p") // adopts rev 1
	for i, body := range []string{"v2\n", "v3\n", "v4\n"} {
		w.write(d, "docs/DESIGN.md", body)
		if res := w.auto(d, "p"); len(res) != 1 || res[0].Rev != int64(i+2) {
			t.Fatalf("%q: %+v", body, res)
		}
	}
	w.write(d, "docs/DESIGN.md", "v1\n")
	res := w.auto(d, "p")
	var re *RepeatError
	if len(res) != 1 || !errors.As(res[0].Err, &re) || re.Rev != 1 || w.revCount() != 4 {
		t.Fatalf("v1, kept as rev 1 behind three of its size: %+v (revisions %d)", res, w.revCount())
	}
}

// The repeat marker is true only of the text it was computed for (external
// review, return 2). A hand push that conflicts on a new text, then a
// clean hand sync, leaves that new text to the next automatic run, which
// publishes it.
func TestRepeatMarkerDoesNotOutliveItsText(t *testing.T) {
	w := newGateWorld(t)
	w.seed("p")
	d := w.clone("co", "p", "", "")
	w.auto(d, "p") // adopts rev 1, "v1"
	w.write(d, "docs/DESIGN.md", "a\nm\nb\n")
	if res := w.auto(d, "p"); len(res) != 1 || res[0].Rev != 2 {
		t.Fatalf("rev 2: %+v", res)
	}
	w.write(d, "docs/DESIGN.md", "v1\n")
	if res := w.auto(d, "p"); len(res) != 1 || !errors.As(res[0].Err, new(*RepeatError)) {
		t.Fatalf("the held repeat: %+v", res)
	}
	// Another session publishes rev 3.
	x := w.clone("x", "p", "", "")
	w.c.DocSyncRecord("p", x, "DESIGN", 2, hashBody([]byte("a\nm\nb\n")))
	w.write(x, "docs/DESIGN.md", "A\nm\nb\n")
	if res := w.c.PublishDocs(x, "p", "home", "h/x"); len(res) != 1 || res[0].Rev != 3 {
		t.Fatalf("rev 3: %+v", res)
	}
	// A new text here; the hand push conflicts on its stale base.
	w.write(d, "docs/DESIGN.md", "A\nm\nB\n")
	w.c = NewClient(w.c.root)
	if res := w.c.PublishDocs(d, "p", "home", "h/hand"); len(res) != 1 || !errors.As(res[0].Err, new(*DocConflictError)) {
		t.Fatalf("the hand push: %+v", res)
	}
	// A clean hand sync merges it onto rev 3.
	w.c = NewClient(w.c.root)
	w.c.ReconcileDocsByHand(w.hubCfg, "p", d)
	if got := w.read(d); got != "A\nm\nB\n" {
		t.Fatalf("the merge: %q", got)
	}
	if res := w.auto(d, "p"); len(res) != 1 || res[0].Err != nil || res[0].Rev != 4 {
		t.Fatalf("the merged new text is not published: %+v (revisions %d)", res, w.revCount())
	}
}

// Every writer of the unpublished text clears the marker when the text
// changes, the own-copy path included; the same text keeps it.
func TestNoteUnpublishedClearsTheRepeatMarker(t *testing.T) {
	st := docState{Rev: 2, Seen: "h1", Repeat: 1}
	st.noteUnpublished("h1")
	if st.Repeat != 1 {
		t.Fatalf("the same text lost its marker: %+v", st)
	}
	st.noteUnpublished("h2")
	if st.Repeat != 0 || st.Seen != "h2" {
		t.Fatalf("a new text kept the marker: %+v", st)
	}

	// The own-copy path (a checkout's own copy waiting for a person's
	// choice) with a marker set: no command makes that state today, so the
	// record is written directly.
	w := newGateWorld(t)
	w.seed("p")
	d := w.clone("co", "p", "", "")
	w.write(d, "docs/DESIGN.md", "own copy 1\n")
	if err := w.c.updateRecord("p", d, checkoutHub(w.c.root, d), func(rec *docRecord) bool {
		rec.Docs["DESIGN"] = docState{Own: true, Seen: hashBody([]byte("own copy 1\n")), Repeat: 1}
		return true
	}); err != nil {
		t.Fatal(err)
	}
	w.write(d, "docs/DESIGN.md", "own copy 2\n")
	w.auto(d, "p")
	if st := loadRecord(w.c.root, "p", d, checkoutHub(w.c.root, d)).Docs["DESIGN"]; st.Repeat != 0 || st.Seen != hashBody([]byte("own copy 2\n")) {
		t.Fatalf("the own-copy path kept the marker: %+v", st)
	}
}
