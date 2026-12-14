package main

// The external review's third return: the hub a request went to is the one
// its answer is recorded for, the conflict-marker flag belongs to the file,
// and session start reads the handoff in the effective binding order.

import (
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"aimem/internal/adapter"
)

// onPut runs fn once, inside the hub, before it answers the first write of
// a document: the request is open while fn runs.
func (w *docWorld) onPut(fn func()) {
	var once atomic.Bool
	f := func(r *http.Request) {
		if r.Method == http.MethodPut && strings.Contains(r.URL.Path, "/docs/") && once.CompareAndSwap(false, true) {
			fn()
		}
	}
	w.hook.Store(&f)
	w.t.Cleanup(func() { w.hook.Store(nil) })
}

// twoHubs is a doc world whose machine knows its own hub as "h" (the
// default) and a second world's hub as "h2", where the second hub already
// holds SESSION-STATE at rev 1 with other text.
func twoHubs(t *testing.T) (w, other *docWorld) {
	w, other = newDocWorld(t), newDocWorld(t)
	o := other.checkout("O", false, "", map[string]string{handoff: "the other hub's\n"})
	other.publish(o)
	t.Setenv("AIMEM_STATE_DIR", w.root)
	if err := adapter.SaveHubs(w.root, map[string]*adapter.HubConfig{"h": w.hub, "h2": other.hub}, "h"); err != nil {
		t.Fatal(err)
	}
	return w, other
}

func bindTo(t *testing.T, dir, hub string) {
	t.Helper()
	cfg := `{"project":"projD"}`
	if hub != "" {
		cfg = `{"project":"projD","hub":"` + hub + `"}`
	}
	if err := os.WriteFile(filepath.Join(dir, ".aimem.json"), []byte(cfg), 0o644); err != nil {
		t.Fatal(err)
	}
}

// A named push whose request is open while the checkout is rebound records
// nothing: the first hub's revision 1 never becomes a base on the second
// hub, so a later edit is not published over the second hub's revision 1.
func TestDocRebindDuringAPushRecordsNothing(t *testing.T) {
	w, other := twoHubs(t)
	b := w.checkout("B", false, "", map[string]string{handoff: "mine\n"})
	w.onPut(func() { bindTo(t, b, "h2") })
	t.Chdir(b)
	_, errOut, err := captureOut(t, func() error { return docsCmd([]string{"push", "SESSION-STATE"}) })
	if err != nil || !strings.Contains(errOut, "not recorded or written there") {
		t.Fatalf("the push: %v\n%s", err, errOut)
	}
	if got := w.hubDoc("SESSION-STATE"); got.Rev != 1 || got.Body != "mine\n" {
		t.Fatalf("the first hub: %+v", got)
	}
	if st := w.c.DocSyncOf(docProject, b, "SESSION-STATE"); st.Known || st.Synced() {
		t.Fatalf("the first hub's answer was recorded: %+v", st)
	}
	w.write(b, handoff, "mine, edited\n")
	if res := w.c.PublishDocs(b, docProject, "h2", "test"); len(res) != 1 || res[0].Err == nil {
		t.Fatalf("the checkpoint on the second hub: %+v", res)
	}
	if got := other.hubDoc("SESSION-STATE"); got.Rev != 1 || got.Body != "the other hub's\n" {
		t.Fatalf("the second hub's text was replaced: %+v", got)
	}
	// Bound back, the first hub has no record of this checkout's push: the
	// file differs from its revision 1, which is looked up, not overwritten.
	bindTo(t, b, "")
	w.c.PublishDocs(b, docProject, "h", "test")
	if got := w.hubDoc("SESSION-STATE"); got.Rev != 1 {
		t.Fatalf("the first hub, bound back: %+v", got)
	}
}

// A checkpoint whose request is open while the checkout is rebound
// publishes to the hub it checked, and records nothing of it; a checkpoint
// that chose its hub before a rebind publishes nothing.
func TestDocRebindDuringACheckpointRecordsNothing(t *testing.T) {
	w, other := twoHubs(t)
	b := w.checkout("B", false, "", map[string]string{handoff: "mine\n"})
	w.onPut(func() { bindTo(t, b, "h2") })
	res := w.c.PublishDocs(b, docProject, "h", "test")
	if len(res) != 1 || res[0].Err != nil || res[0].Rev != 1 {
		t.Fatalf("the checkpoint: %+v", res)
	}
	if st := w.c.DocSyncOf(docProject, b, "SESSION-STATE"); st.Synced() {
		t.Fatalf("recorded under the new binding: %+v", st)
	}
	bindTo(t, b, "")
	if st := w.c.DocSyncOf(docProject, b, "SESSION-STATE"); st.Synced() {
		t.Fatalf("recorded although the binding had moved at the write: %+v", st)
	}
	bindTo(t, b, "h2")
	w.write(b, handoff, "mine, edited\n")
	res = w.c.PublishDocs(b, docProject, "h", "test")
	if len(res) != 1 || res[0].Err == nil || !strings.Contains(res[0].Err.Error(), `now binds hub "h2"`) {
		t.Fatalf("the checkpoint chosen before the rebind: %+v", res)
	}
	if got := w.hubDoc("SESSION-STATE"); got.Rev != 1 || got.Body != "mine\n" {
		t.Fatalf("the first hub: %+v", got)
	}
	if got := other.hubDoc("SESSION-STATE"); got.Rev != 1 {
		t.Fatalf("the second hub: %+v", got)
	}
}

// The sync's fast-forward writes nothing into a checkout rebound while its
// read of the hub is open.
func TestDocRebindDuringTheSyncWritesNothing(t *testing.T) {
	w, _ := twoHubs(t)
	a := w.checkout("A", false, "", map[string]string{handoff: "x\n"})
	w.publish(a)
	b := w.checkout("B", false, "", map[string]string{handoff: "x\n"})
	w.publish(b)
	w.write(a, handoff, "x 2\n")
	w.publish(a)
	w.onGetCurrent(func() { bindTo(t, b, "h2") })
	w.c.ReconcileDocsIn(w.hub, docProject, b)
	if got := w.read(b, handoff); got != "x\n" {
		t.Fatalf("the first hub's text was written after the rebind: %q", got)
	}
	bindTo(t, b, "")
	if st := w.c.DocSyncOf(docProject, b, "SESSION-STATE"); st.Rev != 1 {
		t.Fatalf("the first hub's entry: %+v", st)
	}
}

// A file `docs merge` left with conflict markers keeps its flag across a
// rebind: it is published to no hub, and not created on a hub that lacks
// the document.
func TestDocMarkersSurviveARebind(t *testing.T) {
	w := newDocWorld(t)
	empty := newDocWorld(t)
	t.Setenv("AIMEM_STATE_DIR", w.root)
	adapter.SaveHubs(w.root, map[string]*adapter.HubConfig{"h": w.hub, "h2": empty.hub}, "h")
	a := w.checkout("A", false, "", map[string]string{handoff: "one\n"})
	w.publish(a)
	b := w.checkout("B", false, "", map[string]string{handoff: "one\n"})
	w.publish(b)
	w.write(a, handoff, "one from A\n")
	w.publish(a)
	w.write(b, handoff, "one from B\n")
	t.Chdir(b)
	if _, _, err := captureOut(t, func() error { return docsCmd([]string{"merge", "SESSION-STATE"}) }); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(w.read(b, handoff), "<<<<<<< local (") {
		t.Fatalf("no conflict written:\n%s", w.read(b, handoff))
	}
	bindTo(t, b, "h2")
	if st := w.c.DocSyncOf(docProject, b, "SESSION-STATE"); !st.Markers {
		t.Fatalf("the flag was lost in the rebind: %+v", st)
	}
	res := w.c.PublishDocs(b, docProject, "h2", "test")
	if len(res) != 1 || res[0].Err == nil || !strings.Contains(res[0].Err.Error(), "conflict markers") {
		t.Fatalf("the checkpoint on the second hub: %+v", res)
	}
	if _, err := empty.c.GetHubDoc(empty.hub, docProject, "SESSION-STATE", 0); err == nil {
		t.Fatal("the file with conflict markers was created on the second hub")
	}
	if n := docsLocalNotice(); !strings.Contains(n, "still holds the conflict markers") {
		t.Fatalf("session start:\n%s", n)
	}
	// Bound back, the first hub's checkpoint refuses it too.
	bindTo(t, b, "")
	if res := w.publish(b); len(res) != 1 || res[0].Err == nil {
		t.Fatalf("the checkpoint bound back: %+v", res)
	}
}

// Session start reads and creates the handoff at the declared file when
// the default file is absent: it never creates the default file over a
// declared one.
func TestDocSessionStartUsesTheDeclaredHandoff(t *testing.T) {
	w := newDocWorld(t)
	cfg := `{"project":"projD","docs":["notes/SESSION-STATE.md"]}`
	a := w.checkout("A", false, cfg, map[string]string{"notes/SESSION-STATE.md": "from A\n"})
	w.publish(a)
	b := w.checkout("B", false, cfg, map[string]string{"notes/SESSION-STATE.md": "B's own work\n"})
	t.Chdir(b)
	n := hubHandoffNotice()
	if _, err := os.Stat(filepath.Join(b, filepath.FromSlash(handoff))); err == nil {
		t.Fatalf("session start created the default handoff over the declared one:\n%s", n)
	}
	if got := w.read(b, "notes/SESSION-STATE.md"); got != "B's own work\n" {
		t.Fatalf("the declared file: %q", got)
	}
	if !strings.Contains(n, "notes/SESSION-STATE.md was never synced") {
		t.Fatalf("session start:\n%s", n)
	}
	c := w.checkout("C", false, cfg, nil)
	t.Chdir(c)
	n = hubHandoffNotice()
	if got := w.read(c, "notes/SESSION-STATE.md"); got != "from A\n" || !strings.Contains(n, "it now holds the hub's handoff") {
		t.Fatalf("a checkout without the declared file: %q\n%s", got, n)
	}
	if _, err := os.Stat(filepath.Join(c, filepath.FromSlash(handoff))); err == nil {
		t.Fatal("session start created the default handoff")
	}
}

// The binding notices run when the only binding is the absent default
// handoff.
func TestDocBindingNoticeWithOnlyTheAbsentDefault(t *testing.T) {
	w := newDocWorld(t)
	b := w.checkout("B", false, `{"project":"projD","hub":"nohub"}`, nil)
	t.Chdir(b)
	if n := docsLocalNotice(); !strings.Contains(n, `binds hub "nohub", which is not configured`) {
		t.Fatalf("session start:\n%s", n)
	}
}

// A rebind right after a docs command chose its hub, before it reads the
// record: the command reads and records for the hub it chose, so the first
// hub's answer is not recorded for the second.
func TestDocRebindAfterTheCommandsHubChoice(t *testing.T) {
	w, other := twoHubs(t)
	b := w.checkout("B", false, "", map[string]string{handoff: "mine\n"})
	docsHubChosen = func(string) { bindTo(t, b, "h2") }
	t.Cleanup(func() { docsHubChosen = func(string) {} })
	t.Chdir(b)
	_, errOut, err := captureOut(t, func() error { return docsCmd([]string{"push", "SESSION-STATE"}) })
	if err != nil || !strings.Contains(errOut, "not recorded or written there") {
		t.Fatalf("the push: %v\n%s", err, errOut)
	}
	if st := w.c.DocSyncOf(docProject, b, "SESSION-STATE"); st.Known {
		t.Fatalf("the first hub's answer was recorded for the second: %+v", st)
	}
	if got := other.hubDoc("SESSION-STATE"); got.Rev != 1 {
		t.Fatalf("the second hub: %+v", got)
	}
}
