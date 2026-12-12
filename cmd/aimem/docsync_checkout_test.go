package main

import (
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"aimem/internal/adapter"
	"aimem/internal/server"
	"aimem/internal/store"
)

// docWorld is one machine (a state directory) against one real hub, with
// any number of checkouts of project projD.
type docWorld struct {
	t        *testing.T
	root     string
	base     string
	hub      *adapter.HubConfig
	c        *adapter.Client
	requests atomic.Int32 // document requests the hub received
	hold     atomic.Bool  // the hub holds every document request unanswered
	// holdPut holds the next document PUT: the handler sends on putArrived,
	// then waits for putRelease before the hub answers it.
	holdPut    atomic.Bool
	putArrived chan struct{}
	putRelease chan struct{}
	// hook, when set, runs in the hub before it answers a document request,
	// as a person or another command acting while that request is open.
	hook atomic.Pointer[func(r *http.Request)]
}

const docProject = "projD"

func newDocWorld(t *testing.T) *docWorld {
	t.Helper()
	t.Setenv("AIMEM_EMBED_MODEL", "")
	hubRoot := t.TempDir()
	reg, err := store.NewRegistry(hubRoot)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := reg.Open(docProject); err != nil {
		t.Fatal(err)
	}
	srv := server.New(reg, slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelError})))
	w := &docWorld{t: t, root: t.TempDir(), base: t.TempDir(), putArrived: make(chan struct{}), putRelease: make(chan struct{})}
	const token = "doc-test-token"
	h := srv.TCPHandler(token, nil)
	hs := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "/docs") {
			w.requests.Add(1)
			if w.hold.Load() { // a hub that never answers: the client gives up first
				<-r.Context().Done()
				return
			}
			if f := w.hook.Load(); f != nil {
				(*f)(r)
			}
			if r.Method == http.MethodPut && w.holdPut.CompareAndSwap(true, false) {
				w.putArrived <- struct{}{}
				<-w.putRelease
			}
		}
		h.ServeHTTP(rw, r)
	}))
	t.Cleanup(func() { hs.Close(); srv.Close(); reg.Close() })
	t.Setenv("AIMEM_STATE_DIR", w.root)
	t.Setenv("HOME", t.TempDir())
	t.Setenv("USERPROFILE", os.Getenv("HOME"))
	w.hub = &adapter.HubConfig{URL: hs.URL, Token: token}
	if err := adapter.SaveHubs(w.root, map[string]*adapter.HubConfig{"h": w.hub}, "h"); err != nil {
		t.Fatal(err)
	}
	w.c = adapter.NewClient(w.root)
	return w
}

// checkout makes a checkout of projD named name (a separate git checkout
// unless nested is set) with the given files.
func (w *docWorld) checkout(name string, nested bool, cfg string, files map[string]string) string {
	w.t.Helper()
	dir := filepath.Join(w.base, filepath.FromSlash(name))
	if err := os.MkdirAll(dir, 0o755); err != nil {
		w.t.Fatal(err)
	}
	if !nested {
		os.Mkdir(filepath.Join(dir, ".git"), 0o755)
	}
	if cfg == "" {
		cfg = `{"project":"projD"}`
	}
	os.WriteFile(filepath.Join(dir, ".aimem.json"), []byte(cfg), 0o644)
	for rel, body := range files {
		w.write(dir, rel, body)
	}
	return dir
}

func (w *docWorld) write(dir, rel, body string) {
	w.t.Helper()
	p := filepath.Join(dir, filepath.FromSlash(rel))
	os.MkdirAll(filepath.Dir(p), 0o755)
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		w.t.Fatal(err)
	}
}

func (w *docWorld) read(dir, rel string) string {
	b, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(rel)))
	if err != nil {
		return "<" + err.Error() + ">"
	}
	return string(b)
}

func (w *docWorld) publish(dir string) []adapter.DocPushResult {
	return w.c.PublishDocs(dir, docProject, "", "test")
}

func (w *docWorld) hubDoc(name string) adapter.HubDoc {
	w.t.Helper()
	d, err := w.c.GetHubDoc(w.hub, docProject, name, 0)
	if err != nil {
		w.t.Fatal(err)
	}
	return d
}

const handoff = "docs/SESSION-STATE.md"

// Three checkouts of one project on one machine, each against its own
// record: a stale clone adopts the hub's older revision instead of
// publishing over the newer one, a checkout with its own edit is refused
// (never accepted over another's work), and the sync fast-forwards the
// unchanged one and leaves the diverged one a preview outside its files.
func TestDocCheckoutsNeverPublishOverEachOther(t *testing.T) {
	w := newDocWorld(t)
	v1 := "# State\n\nfirst — café\n"
	a := w.checkout("A", false, "", map[string]string{handoff: v1})
	if res := w.publish(a); len(res) != 1 || res[0].Err != nil || res[0].Rev != 1 {
		t.Fatalf("A's first publish: %+v", res)
	}
	b := w.checkout("B", false, "", map[string]string{handoff: v1})
	if res := w.publish(b); len(res) != 0 {
		t.Fatalf("B's text equals rev 1, so nothing is published: %+v", res)
	}
	if st := w.c.DocSyncOf(docProject, b, "SESSION-STATE"); st.Rev != 1 || st.Own {
		t.Fatalf("B was not adopted at rev 1: %+v", st)
	}
	v2 := "# State\n\nsecond, from A\n"
	w.write(a, handoff, v2)
	if res := w.publish(a); len(res) != 1 || res[0].Rev != 2 {
		t.Fatalf("A's second publish: %+v", res)
	}
	// C is a clone of A's first commit: its text is the hub's OLDER rev 1.
	c := w.checkout("C", false, "", map[string]string{handoff: v1})
	if res := w.publish(c); len(res) != 0 {
		t.Fatalf("C published its stale text: %+v", res)
	}
	if got := w.hubDoc("SESSION-STATE"); got.Rev != 2 || got.Body != v2 {
		t.Fatalf("the hub lost A's rev 2: rev %d %q", got.Rev, got.Body)
	}
	// B edits on top of rev 1: refused, counted, never published over rev 2.
	w.write(b, handoff, "# State\n\nB's own line\n")
	res := w.publish(b)
	if len(res) != 1 || !errors.As(res[0].Err, new(*adapter.DocConflictError)) {
		t.Fatalf("B's edit on a stale base was not refused: %+v", res)
	}
	if got := w.hubDoc("SESSION-STATE"); got.Rev != 2 {
		t.Fatalf("B's edit reached the hub: rev %d", got.Rev)
	}
	if st := w.c.DocSyncOf(docProject, b, "SESSION-STATE"); st.Since == "" || st.Updates != 1 {
		t.Fatalf("B's unpublished text is not counted: %+v", st)
	}

	dirs := w.c.ReconcileDocs(w.hub, "h", docProject)
	if len(dirs) != 3 {
		t.Fatalf("the sync reconciled %d checkouts, want 3: %v", len(dirs), dirs)
	}
	if got := w.read(c, handoff); got != v2 {
		t.Fatalf("C was not fast-forwarded: %q", got)
	}
	if got := w.read(b, handoff); got != "# State\n\nB's own line\n" {
		t.Fatalf("B's own text was touched: %q", got)
	}
	st := w.c.DocSyncOf(docProject, b, "SESSION-STATE")
	if st.Preview == "" || strings.HasPrefix(st.Preview, b) {
		t.Fatalf("B's preview is missing or inside the checkout: %q", st.Preview)
	}
	if _, err := os.Stat(filepath.Join(b, filepath.FromSlash(handoff)) + ".merge"); err == nil {
		t.Fatal("a preview was written inside the checkout")
	}
	if got := w.c.DocSyncOf(docProject, c, "SESSION-STATE"); got.Preview != "" || got.Rev != 2 {
		t.Fatalf("C's record after the fast-forward: %+v", got)
	}

	// Compact in B says what has not reached the hub.
	t.Chdir(b)
	out, _, err := captureOut(t, func() error { return handoffCmd([]string{"compact", "--dry-run"}) })
	if err != nil || !strings.Contains(out, "has not reached the hub since") || !strings.Contains(out, "1 local updates") ||
		!strings.Contains(out, "The hub holds rev 2") || !strings.Contains(out, "docs merge SESSION-STATE") {
		t.Fatalf("compact does not print the unpublished line (err %v):\n%s", err, out)
	}
	// A hub that does not answer: compact still works, says so, and its one
	// read ends at its bound. The bound is zero here, so nothing waits on
	// real time; the held hub only proves the answer never came from it.
	w.hold.Store(true)
	wait := compactHubWait
	compactHubWait = 0
	out, _, err = captureOut(t, func() error { return handoffCmd([]string{"compact", "--dry-run"}) })
	compactHubWait = wait
	w.hold.Store(false)
	if err != nil || !strings.Contains(out, "has not reached the hub since") || !strings.Contains(out, "The hub did not answer within 0s") ||
		strings.Contains(out, "The hub holds rev") {
		t.Fatalf("compact with a hub that does not answer (err %v):\n%s", err, out)
	}
	// So does session start, with the preview it must resolve.
	if n := docsLocalNotice(); !strings.Contains(n, "ATTENTION") || !strings.Contains(n, st.Preview) {
		t.Fatalf("session start does not name B's preview:\n%s", n)
	}
	// A completed merge removes the preview.
	if _, _, err := captureOut(t, func() error { return docsCmd([]string{"merge", "SESSION-STATE"}) }); err != nil {
		t.Fatal(err)
	}
	st = w.c.DocSyncOf(docProject, b, "SESSION-STATE")
	if st.Preview != "" || !st.Markers {
		t.Fatalf("the merge left the preview, or did not record its markers: %+v", st)
	}
	// The markers hold B's side of the conflict: the sync must not
	// fast-forward them away when the hub moves on, and the session is told.
	marked := w.read(b, handoff)
	w.write(a, handoff, "# State\n\nthird, from A\n")
	w.publish(a)
	w.c.ReconcileDocs(w.hub, "h", docProject)
	if got := w.read(b, handoff); got != marked {
		t.Fatalf("the sync replaced the conflict markers: %q", got)
	}
	if n := docsLocalNotice(); !strings.Contains(n, "still holds the conflict markers `aimem docs merge SESSION-STATE` wrote (first: ") {
		t.Fatalf("session start does not name the unresolved markers:\n%s", n)
	}
}

// A never-synced copy equal to none of the hub's revisions is not
// published, costs no hub request while it waits, is counted, is explained
// in full once, and a forced pull saves its text before replacing it.
func TestDocOwnCopyWaitsForAChoice(t *testing.T) {
	w := newDocWorld(t)
	a := w.checkout("A", false, "", map[string]string{handoff: "hub text\n"})
	w.publish(a)
	d := w.checkout("D", false, "", map[string]string{handoff: "mine\n"})
	res := w.publish(d)
	if len(res) != 1 || !errors.As(res[0].Err, new(*adapter.OwnCopyError)) {
		t.Fatalf("D's own copy: %+v", res)
	}
	if got := w.hubDoc("SESSION-STATE"); got.Rev != 1 || got.Body != "hub text\n" {
		t.Fatalf("the own copy reached the hub: %+v", got)
	}
	before := w.requests.Load()
	w.publish(d)
	w.write(d, handoff, "mine, again\n")
	if res := w.publish(d); len(res) != 1 || !res[0].Withheld || !errors.As(res[0].Err, new(*adapter.OwnCopyWaitingError)) {
		t.Fatalf("a waiting own copy is not reported as withheld: %+v", res)
	}
	if n := w.requests.Load() - before; n != 0 {
		t.Fatalf("a waiting own copy cost %d hub request(s)", n)
	}
	if st := w.c.DocSyncOf(docProject, d, "SESSION-STATE"); !st.Own || st.Updates != 2 {
		t.Fatalf("the own copy is not counted: %+v", st)
	}

	t.Chdir(d)
	first := docsLocalNotice()
	if !strings.Contains(first, "never synced with the hub") || !strings.Contains(first, "docs pull SESSION-STATE --force") {
		t.Fatalf("the first notice does not explain the choice:\n%s", first)
	}
	again := docsLocalNotice()
	if !strings.Contains(again, "has not reached the hub since") || strings.Contains(again, "equals none of the revisions") {
		t.Fatalf("the later notice is not the one line:\n%s", again)
	}
	if n := hubHandoffNotice(); n != "" {
		t.Fatalf("the hub notice repeats the own copy: %q", n)
	}

	out, _, err := captureOut(t, func() error { return docsCmd([]string{"pull", "SESSION-STATE", "--force"}) })
	if err != nil {
		t.Fatal(err)
	}
	i := strings.Index(out, "saved at ")
	if i < 0 {
		t.Fatalf("the forced pull does not print where the text went:\n%s", out)
	}
	saved := strings.TrimSpace(strings.SplitN(out[i+len("saved at "):], "\n", 2)[0])
	if b, err := os.ReadFile(saved); err != nil || string(b) != "mine, again\n" {
		t.Fatalf("the saved text: %q (%v)", b, err)
	}
	if got := w.read(d, handoff); got != "hub text\n" {
		t.Fatalf("the pull did not write the hub's text: %q", got)
	}
	if st := w.c.DocSyncOf(docProject, d, "SESSION-STATE"); st.Own || st.Rev != 1 || st.Since != "" {
		t.Fatalf("the pull did not settle the record: %+v", st)
	}
}

// A bound file the checkout synced and then lost is neither re-created by
// the sync nor published as a deletion; session start says how to go on.
// A declared document a checkout never had is created from the hub's text.
func TestDocRemovedAndNewDeclaredDocuments(t *testing.T) {
	w := newDocWorld(t)
	cfg := `{"project":"projD","docs":["docs/RUNBOOK.md"]}`
	a := w.checkout("A", false, cfg, map[string]string{"docs/RUNBOOK.md": "steps\n"})
	w.publish(a)
	os.Remove(filepath.Join(a, "docs", "RUNBOOK.md"))
	w.c.ReconcileDocs(w.hub, "h", docProject)
	w.publish(a)
	if got := w.read(a, "docs/RUNBOOK.md"); !strings.HasPrefix(got, "<") {
		t.Fatalf("the removed file was re-created: %q", got)
	}
	if got := w.hubDoc("RUNBOOK"); got.Rev != 1 || got.Deleted {
		t.Fatalf("the removal reached the hub: %+v", got)
	}
	t.Chdir(a)
	if n := docsLocalNotice(); !strings.Contains(n, "docs/RUNBOOK.md was removed from this checkout (synced at rev 1)") {
		t.Fatalf("session start does not report the removal:\n%s", n)
	}

	e := w.checkout("E", false, cfg, nil)
	t.Chdir(e)
	docsLocalNotice() // session start registers the checkout for the sync
	w.c.ReconcileDocs(w.hub, "h", docProject)
	if got := w.read(e, "docs/RUNBOOK.md"); got != "steps\n" {
		t.Fatalf("the new checkout did not get the declared document: %q", got)
	}
	if st := w.c.DocSyncOf(docProject, e, "RUNBOOK"); st.Rev != 1 {
		t.Fatalf("the created document is not recorded: %+v", st)
	}
}

// A recorded checkout that is missing keeps its record and is skipped by the
// sync, with nothing written at its path; back, it finds its base again. One
// that exists but no longer binds the project loses its record.
func TestDocMissingCheckoutKeepsItsRecord(t *testing.T) {
	w := newDocWorld(t)
	a := w.checkout("A", false, "", map[string]string{handoff: "x\n"})
	w.publish(a)
	f := w.checkout("F", false, "", map[string]string{handoff: "x\n"})
	w.publish(f)
	if len(w.c.DocDirs(docProject)) != 2 {
		t.Fatalf("checkouts: %v", w.c.DocDirs(docProject))
	}
	moved := f + "-moved"
	if err := os.Rename(f, moved); err != nil {
		t.Fatal(err)
	}
	w.write(a, handoff, "y\n")
	w.publish(a)
	dirs := w.c.ReconcileDocs(w.hub, "h", docProject)
	if len(dirs) != 1 {
		t.Fatalf("the sync still walks the vanished checkout: %v", dirs)
	}
	if _, err := os.Stat(f); err == nil {
		t.Fatal("the sync wrote at the vanished path")
	}
	if got := w.read(moved, handoff); got != "x\n" {
		t.Fatalf("the moved checkout was touched before it was seen again: %q", got)
	}
	// Back: its record and base are still there, and the sync fast-forwards it.
	if err := os.Rename(moved, f); err != nil {
		t.Fatal(err)
	}
	if st := w.c.DocSyncOf(docProject, f, "SESSION-STATE"); st.Rev != 1 {
		t.Fatalf("the missing checkout's record was not kept: %+v", st)
	}
	if dirs := w.c.ReconcileDocs(w.hub, "h", docProject); len(dirs) != 2 {
		t.Fatalf("the returned checkout is not walked: %v", dirs)
	}
	if got := w.read(f, handoff); got != "y\n" {
		t.Fatalf("the returned checkout was not fast-forwarded: %q", got)
	}
	// A directory that exists and no longer binds the project loses its record.
	w.write(f, ".aimem.json", `{"project":"other"}`)
	if dirs := w.c.ReconcileDocs(w.hub, "h", docProject); len(dirs) != 1 {
		t.Fatalf("the sync still walks a checkout of another project: %v", dirs)
	}
	if st := w.c.DocSyncOf(docProject, f, "SESSION-STATE"); st.Known {
		t.Fatalf("the record of a directory that no longer binds the project stayed: %+v", st)
	}
}

// Session start creates the handoff of a checkout that never had one from
// the hub's, in its one request; it does not re-create one the checkout
// synced and removed; and with the hub down nothing is created or recorded.
func TestDocHandoffAtSessionStart(t *testing.T) {
	w := newDocWorld(t)
	a := w.checkout("A", false, "", map[string]string{handoff: "the hub's handoff\n"})
	w.publish(a)

	g := w.checkout("G", false, "", nil)
	t.Chdir(g)
	before := w.requests.Load()
	n := hubHandoffNotice()
	if got := w.read(g, handoff); got != "the hub's handoff\n" || !strings.Contains(n, "now holds the hub's handoff (rev 1") {
		t.Fatalf("the handoff was not created from the hub's: %q\n%s", got, n)
	}
	if r := w.requests.Load() - before; r != 1 {
		t.Fatalf("session start made %d hub requests, want 1", r)
	}
	os.Remove(filepath.Join(g, filepath.FromSlash(handoff)))
	if n := hubHandoffNotice(); n != "" {
		t.Fatalf("a removed handoff got a hub notice: %q", n)
	}
	if got := w.read(g, handoff); !strings.HasPrefix(got, "<") {
		t.Fatalf("the removed handoff was re-created: %q", got)
	}

	down := httptest.NewServer(http.NotFoundHandler())
	down.Close()
	if err := adapter.SaveHubs(w.root, map[string]*adapter.HubConfig{"h": {URL: down.URL, Token: "t"}}, "h"); err != nil {
		t.Fatal(err)
	}
	hDir := w.checkout("H", false, "", nil)
	t.Chdir(hDir)
	if n := hubHandoffNotice(); n != "" {
		t.Fatalf("a down hub gave a notice: %q", n)
	}
	if got := w.read(hDir, handoff); !strings.HasPrefix(got, "<") {
		t.Fatalf("a handoff was created with the hub down: %q", got)
	}
	if st := w.c.DocSyncOf(docProject, hDir, "SESSION-STATE"); st.Known {
		t.Fatalf("the hub being down was recorded: %+v", st)
	}
}

// A directory inside a checkout that binds the same document of the same
// project is refused on both sides; a linked worktree (its own .git)
// inside the checkout is a checkout of its own.
func TestDocNestedBindingIsRefused(t *testing.T) {
	w := newDocWorld(t)
	a := w.checkout("A", false, "", map[string]string{handoff: "outer\n"})
	if res := w.publish(a); len(res) != 1 || res[0].Err != nil {
		t.Fatalf("A: %+v", res)
	}
	wt := w.checkout("A/.work/wt", false, "", map[string]string{handoff: "outer\n"})
	if res := w.publish(wt); len(res) != 0 {
		t.Fatalf("a worktree inside the checkout was treated as nested: %+v", res)
	}
	sub := w.checkout("A/sub", true, "", map[string]string{handoff: "nested\n"})
	res := w.publish(sub)
	if len(res) != 1 || res[0].Err == nil || !strings.Contains(res[0].Err.Error(), "remove one binding") {
		t.Fatalf("the nested binding published: %+v", res)
	}
	w.write(a, handoff, "outer, edited\n")
	res = w.publish(a)
	if len(res) != 1 || res[0].Err == nil || !strings.Contains(res[0].Err.Error(), "sub") {
		t.Fatalf("the outer binding does not name the nested one: %+v", res)
	}
	if got := w.hubDoc("SESSION-STATE"); got.Rev != 1 {
		t.Fatalf("a nested binding reached the hub: rev %d", got.Rev)
	}
}

// The project's record from before 0.22 becomes the record of the checkout
// it named; other checkouts start unsynced.
func TestDocLegacyRecordMigrates(t *testing.T) {
	w := newDocWorld(t)
	a := w.checkout("A", false, "", map[string]string{handoff: "x\n"})
	b := w.checkout("B", false, "", map[string]string{handoff: "x\n"})
	os.MkdirAll(filepath.Join(w.root, "docsync"), 0o700)
	os.WriteFile(filepath.Join(w.root, "docsync", docProject+".json"), []byte(`{"SESSION-STATE":{"rev":7,"hash":"h7"}}`), 0o600)
	os.WriteFile(filepath.Join(w.root, "docsync", docProject+".dir"), []byte(a+"\n"), 0o600)
	if st := w.c.DocSyncOf(docProject, a, "SESSION-STATE"); st.Rev != 7 || st.Hash != "h7" {
		t.Fatalf("A did not inherit the old record: %+v", st)
	}
	if st := w.c.DocSyncOf(docProject, b, "SESSION-STATE"); st.Known {
		t.Fatalf("B inherited the old record: %+v", st)
	}
	for _, f := range []string{".json", ".dir"} {
		if _, err := os.Stat(filepath.Join(w.root, "docsync", docProject+f)); err == nil {
			t.Fatalf("the old %s file stayed", f)
		}
	}
}

// A preview an older version left inside the checkout is removed by the
// next sync only when its header says it is one.
func TestDocLegacyPreviewRemoved(t *testing.T) {
	w := newDocWorld(t)
	cfg := `{"project":"projD","docs":["docs/RUNBOOK.md","docs/NOTES.md"]}`
	a := w.checkout("A", false, cfg, map[string]string{
		"docs/RUNBOOK.md":       "r\n",
		"docs/NOTES.md":         "n\n",
		"docs/RUNBOOK.md.merge": "aimem merge preview: base rev 0 + local docs/RUNBOOK.md vs hub rev 1\n",
		"docs/NOTES.md.merge":   "a person's own file\n",
	})
	w.publish(a)
	w.c.ReconcileDocs(w.hub, "h", docProject)
	if got := w.read(a, "docs/RUNBOOK.md.merge"); !strings.HasPrefix(got, "<") {
		t.Fatal("the old preview stayed")
	}
	if got := w.read(a, "docs/NOTES.md.merge"); got != "a person's own file\n" {
		t.Fatalf("a file that is not a preview was removed: %q", got)
	}
}

// `aimem docs push` without a name lists and pushes nothing; with --all a
// failed document makes the command fail.
func TestDocsPushWithoutAName(t *testing.T) {
	w := newDocWorld(t)
	a := w.checkout("A", false, "", map[string]string{handoff: "one\n"})
	t.Chdir(a)
	out, _, err := captureOut(t, func() error { return docsCmd([]string{"push"}) })
	var ec *exitCodeError
	if !errors.As(err, &ec) || ec.code != 2 || !strings.Contains(out, "never synced here") {
		t.Fatalf("push without a name: %v\n%s", err, out)
	}
	if r := w.requests.Load(); r != 0 {
		t.Fatalf("the listing asked the hub %d time(s)", r)
	}
	if _, _, err := captureOut(t, func() error { return docsCmd([]string{"push", "--all"}) }); err != nil {
		t.Fatal(err)
	}
	b := w.checkout("B", false, "", map[string]string{handoff: "two\n"})
	t.Chdir(b)
	if _, _, err := captureOut(t, func() error { return docsCmd([]string{"push", "--all"}) }); err == nil {
		t.Fatal("push --all succeeded with a document not published")
	}
	if _, _, err := captureOut(t, func() error { return docsCmd([]string{"bogus"}) }); err == nil || !strings.Contains(err.Error(), "merge") {
		t.Fatalf("the unknown-subcommand error does not list merge: %v", err)
	}
}
