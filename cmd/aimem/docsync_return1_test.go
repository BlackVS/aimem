package main

// The external review's first return on the per-checkout records: each
// test is one of its findings, run against a real hub.

import (
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"aimem/internal/adapter"
)

// onGetCurrent runs fn once, inside the hub, before it answers the first
// read of a document's current revision (not a ?rev= read, not the log).
func (w *docWorld) onGetCurrent(fn func()) {
	var once atomic.Bool
	f := func(r *http.Request) {
		if r.Method == http.MethodGet && r.URL.RawQuery == "" && strings.HasSuffix(r.URL.Path, "/docs/SESSION-STATE") && once.CompareAndSwap(false, true) {
			fn()
		}
	}
	w.hook.Store(&f)
	w.t.Cleanup(func() { w.hook.Store(nil) })
}

// A pull never replaces a file `docs merge` left with conflict markers
// without saving it, although its hash is the recorded one.
func TestDocPullKeepsAnUnresolvedMergeFile(t *testing.T) {
	w := newDocWorld(t)
	a := w.checkout("A", false, "", map[string]string{handoff: "L1\nL2\n"})
	w.publish(a)
	b := w.checkout("B", false, "", map[string]string{handoff: "L1\nL2\n"})
	w.publish(b)
	w.write(a, handoff, "L1\nL2 from A\n")
	w.publish(a)
	w.write(b, handoff, "L1\nL2 from B\n")
	t.Chdir(b)
	if _, _, err := captureOut(t, func() error { return docsCmd([]string{"merge", "SESSION-STATE"}) }); err != nil {
		t.Fatal(err)
	}
	markers := w.read(b, handoff)
	if adapter.FirstMarkerLine([]byte(markers)) == "" {
		t.Fatalf("the merge wrote no markers: %q", markers)
	}
	if _, _, err := captureOut(t, func() error { return docsCmd([]string{"pull", "SESSION-STATE"}) }); err == nil || !strings.Contains(err.Error(), "conflict markers") {
		t.Fatalf("a plain pull of the marker file: %v", err)
	}
	if got := w.read(b, handoff); got != markers {
		t.Fatalf("a refused pull changed the file: %q", got)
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
	if got, err := os.ReadFile(saved); err != nil || string(got) != markers {
		t.Fatalf("the saved text: %q (%v)", got, err)
	}
	if got := w.read(b, handoff); got != "L1\nL2 from A\n" {
		t.Fatalf("the forced pull did not write the hub's text: %q", got)
	}
}

// The sync writes a bound file only while it still holds the text the sync
// decided on: an edit saved during its hub requests stays.
func TestDocSyncKeepsAnEditMadeDuringItsRequests(t *testing.T) {
	for _, tc := range []struct{ name, b string }{
		{"fast-forward after adoption", "one\n"},
		{"clean merge", "one\nb\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newDocWorld(t)
			a := w.checkout("A", false, "", map[string]string{handoff: "one\n"})
			w.publish(a)
			b := w.checkout("B", false, "", map[string]string{handoff: "one\n"})
			if tc.b != "one\n" {
				w.publish(b) // synced at rev 1, then edited
				w.write(b, handoff, tc.b)
			}
			w.write(a, handoff, "two\n")
			w.publish(a)
			w.onGetCurrent(func() { w.write(b, handoff, "saved meanwhile\n") })
			w.c.ReconcileDocsIn(w.hub, docProject, b)
			if got := w.read(b, handoff); got != "saved meanwhile\n" {
				t.Fatalf("the sync overwrote an edit made during its requests: %q", got)
			}
		})
	}
}

// Two recorded checkouts of one project bound to different hubs: a hub's
// sync reconciles and publishes only the checkout bound to it.
func TestDocSyncKeepsEachCheckoutOnItsOwnHub(t *testing.T) {
	w := newDocWorld(t)
	other := newDocWorld(t)
	t.Setenv("AIMEM_STATE_DIR", w.root)
	if err := adapter.SaveHubs(w.root, map[string]*adapter.HubConfig{"h": w.hub, "h2": other.hub}, "h"); err != nil {
		t.Fatal(err)
	}
	a := w.checkout("A", false, "", map[string]string{handoff: "x\n"})
	w.c.PublishDocs(a, docProject, "h", "test")
	b := w.checkout("B", false, `{"project":"projD","hub":"h2"}`, map[string]string{handoff: "x\n"})
	if res := w.c.PublishDocs(b, docProject, "h2", "test"); len(res) != 1 || res[0].Err != nil {
		t.Fatalf("B on its own hub: %+v", res)
	}
	w.write(b, handoff, "B's edit\n")

	// The periodic sync of hub h, as syncOneHTTP runs it.
	dirs := w.c.ReconcileDocs(w.hub, "h", docProject)
	for _, dir := range dirs {
		w.c.PublishDocs(dir, docProject, "h", "test/sync")
	}
	if len(dirs) != 1 || !sameDirs(dirs[0], a) {
		t.Fatalf("hub h's sync walked %v", dirs)
	}
	if got := w.hubDoc("SESSION-STATE"); got.Rev != 1 || got.Body != "x\n" {
		t.Fatalf("B's edit reached hub h: %+v", got)
	}
	if got := w.read(b, handoff); got != "B's edit\n" {
		t.Fatalf("hub h's sync touched B: %q", got)
	}
}

func sameDirs(a, b string) bool {
	fa, err1 := os.Stat(a)
	fb, err2 := os.Stat(b)
	return err1 == nil && err2 == nil && os.SameFile(fa, fb)
}

// Session start records its adoption only while the record entry is the
// one it read before its hub request: a merge recorded meanwhile wins.
func TestDocSessionStartKeepsAMergeRecordedMeanwhile(t *testing.T) {
	w := newDocWorld(t)
	a := w.checkout("A", false, "", map[string]string{handoff: "L1\nL2\n"})
	w.publish(a)
	g := w.checkout("G", false, "", map[string]string{handoff: "L1\nL2\n"})
	t.Chdir(g)
	const marked = "L1\n<<<<<<< local (docs/SESSION-STATE.md)\nmine\n=======\nL2\n>>>>>>> hub rev 1 by test\n"
	w.onGetCurrent(func() {
		// What `docs merge` leaves when it runs while the request is open.
		w.write(g, handoff, marked)
		w.c.DocSyncRecordMarkers(docProject, g, "SESSION-STATE", w.c.DocSyncOf(docProject, g, "SESSION-STATE"), 1, adapter.DocBodyHash([]byte(marked)))
	})
	hubHandoffNotice()
	if st := w.c.DocSyncOf(docProject, g, "SESSION-STATE"); !st.Markers {
		t.Fatalf("session start dropped the merge's markers flag: %+v", st)
	}
	res := w.publish(g)
	if len(res) != 1 || !errors.As(res[0].Err, new(*adapter.MarkersError)) {
		t.Fatalf("the checkpoint after session start: %+v", res)
	}
	if got := w.hubDoc("SESSION-STATE"); got.Rev != 1 {
		t.Fatalf("the markers reached the hub: %+v", got)
	}
}

// `docs push --all` fails while any document is not published, an own copy
// that waits included, on every run; a bare push always exits 2.
func TestDocsPushExitStatus(t *testing.T) {
	w := newDocWorld(t)
	a := w.checkout("A", false, "", map[string]string{handoff: "hub\n"})
	w.publish(a)
	t.Chdir(a)
	var ec *exitCodeError
	if out, _, err := captureOut(t, func() error { return docsCmd([]string{"push"}) }); !errors.As(err, &ec) || ec.code != 2 || !strings.Contains(out, "nothing to publish") {
		t.Fatalf("a bare push on a clean checkout: %v\n%s", err, out)
	}
	d := w.checkout("D", false, "", map[string]string{handoff: "mine\n"})
	t.Chdir(d)
	for i := 1; i <= 2; i++ {
		out, errOut, err := captureOut(t, func() error { return docsCmd([]string{"push", "--all"}) })
		if err == nil || strings.Contains(out, "unchanged") || !strings.Contains(errOut, "SESSION-STATE") {
			t.Fatalf("push --all #%d with an own copy: %v\n%s%s", i, err, out, errOut)
		}
	}
	if got := w.hubDoc("SESSION-STATE"); got.Body != "hub\n" {
		t.Fatalf("the own copy reached the hub: %+v", got)
	}
}

// `docs push NAME` refuses a nested binding of the same document, as the
// checkpoint does; --force publishes.
func TestDocsPushNameRefusesANestedBinding(t *testing.T) {
	w := newDocWorld(t)
	a := w.checkout("A", false, "", map[string]string{handoff: "outer\n"})
	w.publish(a)
	w.checkout("A/sub", true, "", map[string]string{handoff: "nested\n"})
	w.c.DocCheckout(docProject, filepath.Join(a, "sub"))
	w.write(a, handoff, "outer, edited\n")
	t.Chdir(a)
	if _, _, err := captureOut(t, func() error { return docsCmd([]string{"push", "SESSION-STATE"}) }); err == nil || !strings.Contains(err.Error(), "remove one binding") {
		t.Fatalf("push NAME with a nested binding: %v", err)
	}
	if got := w.hubDoc("SESSION-STATE"); got.Rev != 1 {
		t.Fatalf("the refused push reached the hub: %+v", got)
	}
	if _, _, err := captureOut(t, func() error { return docsCmd([]string{"push", "SESSION-STATE", "--force"}) }); err != nil {
		t.Fatal(err)
	}
	if got := w.hubDoc("SESSION-STATE"); got.Rev != 2 || got.Body != "outer, edited\n" {
		t.Fatalf("push --force: %+v", got)
	}
}

// `docs merge` removes a <file>.merge in the checkout only when its header
// says an older version wrote it.
func TestDocsMergeKeepsAPersonsMergeFile(t *testing.T) {
	for _, tc := range []struct {
		body string
		kept bool
	}{
		{"a person's notes\n", true},
		{"aimem merge preview: base rev 1 + local docs/SESSION-STATE.md vs hub rev 2\n", false},
	} {
		w := newDocWorld(t)
		a := w.checkout("A", false, "", map[string]string{handoff: "L1\nL2\nL3\n"})
		w.publish(a)
		b := w.checkout("B", false, "", map[string]string{handoff: "L1\nL2\nL3\n"})
		w.publish(b)
		w.write(a, handoff, "L1 from A\nL2\nL3\n")
		w.publish(a)
		w.write(b, handoff, "L1\nL2\nL3 from B\n")
		w.write(b, handoff+".merge", tc.body)
		t.Chdir(b)
		if _, _, err := captureOut(t, func() error { return docsCmd([]string{"merge", "SESSION-STATE"}) }); err != nil {
			t.Fatal(err)
		}
		got := w.read(b, handoff+".merge")
		if tc.kept && got != tc.body || !tc.kept && !strings.HasPrefix(got, "<") {
			t.Fatalf("after the merge, %q became %q", tc.body, got)
		}
	}
}

// `docs list` shows a removed default handoff as removed here, and a bound
// file the hub does not hold.
func TestDocsListShowsLocalStates(t *testing.T) {
	w := newDocWorld(t)
	cfg := `{"project":"projD","docs":["docs/NEW.md"]}`
	a := w.checkout("A", false, cfg, map[string]string{handoff: "h\n"})
	w.publish(a) // NEW.md does not exist yet
	os.Remove(filepath.Join(a, filepath.FromSlash(handoff)))
	w.write(a, "docs/NEW.md", "new\n")
	t.Chdir(a)
	out, _, err := captureOut(t, func() error { return docsCmd([]string{"list"}) })
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, handoff+" (removed here)") || !strings.Contains(out, "docs/NEW.md (never synced here) (not on the hub)") {
		t.Fatalf("the list:\n%s", out)
	}
}

// An own copy whose size equals the hub's costs no document read while
// neither its text nor the hub's revision changes.
func TestDocOwnCopyOfTheHubsSizeCostsNoRead(t *testing.T) {
	w := newDocWorld(t)
	a := w.checkout("A", false, "", map[string]string{handoff: "east\n"})
	w.publish(a)
	d := w.checkout("D", false, "", map[string]string{handoff: "west\n"})
	if res := w.publish(d); len(res) != 1 || !errors.As(res[0].Err, new(*adapter.OwnCopyError)) {
		t.Fatalf("D: %+v", res)
	}
	var reads atomic.Int32
	f := func(r *http.Request) {
		if r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/docs/SESSION-STATE") {
			reads.Add(1)
		}
	}
	w.hook.Store(&f)
	for i := 0; i < 3; i++ {
		w.c.ReconcileDocs(w.hub, "h", docProject)
	}
	if n := reads.Load(); n != 0 {
		t.Fatalf("an unchanged own copy cost %d document read(s)", n)
	}
	w.write(d, handoff, "east\n") // now the hub's text: compared again, and adopted
	w.c.ReconcileDocs(w.hub, "h", docProject)
	if st := w.c.DocSyncOf(docProject, d, "SESSION-STATE"); st.Own || st.Rev != 1 {
		t.Fatalf("the own copy equal to the hub's was not adopted: %+v", st)
	}
}

// Compact rewrites the handoff only while it still holds the text compact
// read: an edit saved during its hub request stays, and nothing is moved.
func TestHandoffCompactKeepsAnEditMadeDuringItsHubRead(t *testing.T) {
	w := newDocWorld(t)
	const above = "# State\n\n## Pick up here\nNext.\n\n"
	b := w.checkout("B", false, "", map[string]string{handoff: above + handoffMarker + "\n\n- history\n"})
	w.publish(b)
	a := w.checkout("A", false, "", map[string]string{handoff: above + handoffMarker + "\n\n- history\n"})
	w.publish(a)
	w.write(a, handoff, "# State from A\n")
	w.publish(a)
	// B's edit is refused as diverged, so compact names it and reads the hub.
	w.write(b, handoff, above+handoffMarker+"\n\n- history\n- more history\n")
	w.publish(b)
	t.Chdir(b)
	const edited = "# State, edited meanwhile\n"
	w.onGetCurrent(func() { w.write(b, handoff, edited) })
	_, _, err := captureOut(t, func() error { return handoffCmd([]string{"compact"}) })
	if err == nil || !strings.Contains(err.Error(), "changed while compact was running") {
		t.Fatalf("compact over an edit made meanwhile: %v", err)
	}
	if got := w.read(b, handoff); got != edited {
		t.Fatalf("compact overwrote the edit: %q", got)
	}
	if _, err := os.Stat(filepath.Join(b, "docs", "SESSION-STATE-ARCHIVE.md")); err == nil {
		t.Fatal("compact archived the history of a text it did not write back")
	}
}

// Cells of the command-by-state table that were wrong before this round:
// each command says what the state needs instead of advice that fails.
func TestDocsCommandAnswersByState(t *testing.T) {
	run := func(t *testing.T, args ...string) (string, error) {
		out, errOut, err := captureOut(t, func() error { return docsCmd(args) })
		if err != nil {
			out += errOut + err.Error()
		}
		return out, err
	}
	t.Run("markers unresolved", func(t *testing.T) {
		w := newDocWorld(t)
		b := w.checkout("B", false, "", map[string]string{handoff: "L1\nL2\n"})
		w.publish(b)
		a := w.checkout("A", false, "", map[string]string{handoff: "L1\nL2\n"})
		w.publish(a)
		w.write(a, handoff, "L1\nL2 from A\n")
		w.publish(a)
		w.write(b, handoff, "L1\nL2 from B\n")
		t.Chdir(b)
		run(t, "merge", "SESSION-STATE")
		if out, err := run(t, "merge", "SESSION-STATE"); err == nil || !strings.Contains(out, "resolve them all, then `aimem docs push") {
			t.Fatalf("a second merge over unresolved markers: %s", out)
		}
		if out, _ := run(t, "push"); !strings.Contains(out, "conflict markers unresolved") {
			t.Fatalf("a bare push does not list the marker file: %s", out)
		}
	})
	t.Run("no local file", func(t *testing.T) {
		w := newDocWorld(t)
		b := w.checkout("B", false, "", map[string]string{handoff: "x\n"})
		w.publish(b)
		os.Remove(filepath.Join(b, filepath.FromSlash(handoff)))
		t.Chdir(b)
		for _, args := range [][]string{{"push", "SESSION-STATE"}, {"merge", "SESSION-STATE"}, {"diff", "SESSION-STATE"}} {
			if out, err := run(t, args...); err == nil || !strings.Contains(out, "is not in this checkout: `aimem docs pull SESSION-STATE` restores it") {
				t.Fatalf("docs %v on a removed handoff: %s", args, out)
			}
		}
	})
	t.Run("retired on the hub", func(t *testing.T) {
		w := newDocWorld(t)
		b := w.checkout("B", false, "", map[string]string{handoff: "x\n"})
		w.publish(b)
		if err := w.c.DeleteHubDoc(w.hub, docProject, "SESSION-STATE", "other", 1); err != nil {
			t.Fatal(err)
		}
		t.Chdir(b)
		w.write(b, handoff, "x, edited\n")
		if out, err := run(t, "push", "SESSION-STATE"); err == nil || !strings.Contains(out, "`aimem docs push SESSION-STATE --force` publishes this file again") {
			t.Fatalf("push of a retired document: %s", out)
		}
		if out, err := run(t, "rm", "SESSION-STATE", "--force"); err != nil || !strings.Contains(out, "already retired") {
			t.Fatalf("rm of a retired document: %s", out)
		}
		if got := w.hubDoc("SESSION-STATE"); got.Rev != 2 {
			t.Fatalf("rm of a retired document wrote rev %d", got.Rev)
		}
	})
	t.Run("behind", func(t *testing.T) {
		w := newDocWorld(t)
		b := w.checkout("B", false, "", map[string]string{handoff: "x\n"})
		w.publish(b)
		a := w.checkout("A", false, "", map[string]string{handoff: "x\n"})
		w.publish(a)
		w.write(a, handoff, "y\n")
		w.publish(a)
		t.Chdir(b)
		if out, err := run(t, "merge", "SESSION-STATE"); err != nil || !strings.Contains(out, "no local changes since rev 1") {
			t.Fatalf("merge of an unchanged file behind the hub: %s", out)
		}
	})
}

// `docs push NAME` records its publish only while the record entry is the
// one it read: a merge recorded during its request keeps its markers.
func TestDocsPushRecordsOnlyWhatItRead(t *testing.T) {
	w := newDocWorld(t)
	b := w.checkout("B", false, "", map[string]string{handoff: "x\n"})
	w.publish(b)
	w.write(b, handoff, "x, edited\n")
	t.Chdir(b)
	const marked = "<<<<<<< local (docs/SESSION-STATE.md)\nmine\n=======\ntheirs\n>>>>>>> hub rev 1 by test\n"
	var once atomic.Bool
	f := func(r *http.Request) {
		if r.Method == http.MethodPut && once.CompareAndSwap(false, true) {
			w.write(b, handoff, marked)
			w.c.DocSyncRecordMarkers(docProject, b, "SESSION-STATE", w.c.DocSyncOf(docProject, b, "SESSION-STATE"), 1, adapter.DocBodyHash([]byte(marked)))
		}
	}
	w.hook.Store(&f)
	if _, _, err := captureOut(t, func() error { return docsCmd([]string{"push", "SESSION-STATE"}) }); err != nil {
		t.Fatal(err)
	}
	w.hook.Store(nil)
	if st := w.c.DocSyncOf(docProject, b, "SESSION-STATE"); !st.Markers {
		t.Fatalf("the push dropped the merge's markers flag: %+v", st)
	}
	if res := w.publish(b); len(res) != 1 || !errors.As(res[0].Err, new(*adapter.MarkersError)) {
		t.Fatalf("the checkpoint after the push: %+v", res)
	}
}
