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
	"strings"
	"testing"
)

// revHub is a hub that keeps every revision of every document, with the
// log and revision reads the automatic writers use.
type revHub struct {
	revs map[string][]HubDoc // name -> revisions, oldest first
	puts int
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
	gitOut = func(string, ...string) (string, int, error) { return "", -1, errNoGit }
	t.Cleanup(func() { gitOut = real })
	res := w.adoptThenEdit(d, "p")
	if gateErr(res) != nil || w.revCount() != 2 {
		t.Fatalf("without git: revisions %d, %+v", w.revCount(), res)
	}
	if w.c.noGitLine() == "" {
		t.Fatal("no line for the run without git")
	}
	log := filepath.Join(w.c.root, "adapter.log")
	count := func() int { b, _ := os.ReadFile(log); return strings.Count(string(b), "git cannot be run here") }
	w.c.noteNoGitOnce("p", "s1")
	w.c.noteNoGitOnce("p", "s1")
	if n := count(); n != 1 {
		t.Fatalf("said %d times in one session", n)
	}
	w.c.noteNoGitOnce("p", "s2")
	if n := count(); n != 2 {
		t.Fatalf("a new session was not told: %d", n)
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
