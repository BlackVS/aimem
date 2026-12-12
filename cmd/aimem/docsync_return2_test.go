package main

// The external review's second return: which hub a checkout's documents
// belong to, and which file a docs command acts on.

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"aimem/internal/adapter"
)

// `docs merge` on a file that already matches the hub records only while
// the entry is the one it read: a merge recorded meanwhile keeps its
// markers flag.
func TestDocsMergeAlreadyEqualKeepsAMergeRecordedMeanwhile(t *testing.T) {
	w := newDocWorld(t)
	a := w.checkout("A", false, "", map[string]string{handoff: "x\n"})
	w.publish(a)
	b := w.checkout("B", false, "", map[string]string{handoff: "x\n"})
	w.onGetCurrent(func() {
		w.c.DocSyncRecordMarkers(docProject, b, "SESSION-STATE", w.c.DocSyncOf(docProject, b, "SESSION-STATE"), 1, "another merge")
	})
	t.Chdir(b)
	if _, _, err := captureOut(t, func() error { return docsCmd([]string{"merge", "SESSION-STATE"}) }); err != nil {
		t.Fatal(err)
	}
	if st := w.c.DocSyncOf(docProject, b, "SESSION-STATE"); !st.Markers || st.Hash != "another merge" {
		t.Fatalf("the merge overwrote an entry recorded during its request: %+v", st)
	}
}

// A checkout whose .aimem.json does not parse chooses no hub: the
// checkpoint publishes nothing and says why, the sync skips it, and the
// docs commands refuse.
func TestDocUnreadableBindingChoosesNoHub(t *testing.T) {
	w := newDocWorld(t)
	b := w.checkout("B", false, "", map[string]string{handoff: "x\n"})
	w.publish(b)
	os.WriteFile(filepath.Join(b, ".aimem.json"), []byte(`{"project":"projD",`), 0o644)
	w.write(b, handoff, "edited\n")
	res := w.c.PublishDocs(b, docProject, "", "test")
	var be *adapter.BindingError
	if len(res) != 1 || !errors.As(res[0].Err, &be) {
		t.Fatalf("the checkpoint with an unreadable binding: %+v", res)
	}
	if dirs := w.c.ReconcileDocs(w.hub, "h", docProject); len(dirs) != 0 {
		t.Fatalf("the sync walked %v", dirs)
	}
	os.WriteFile(filepath.Join(b, ".aimem.json"), []byte(`{"project":"projD"}`), 0o644)
	if st := w.c.DocSyncOf(docProject, b, "SESSION-STATE"); st.Rev != 1 {
		t.Fatalf("the sync dropped the record of a checkout whose binding could not be read: %+v", st)
	}
	os.WriteFile(filepath.Join(b, ".aimem.json"), []byte(`{"project":"projD",`), 0o644)
	if got := w.hubDoc("SESSION-STATE"); got.Rev != 1 || got.Body != "x\n" {
		t.Fatalf("the edit reached the default hub: %+v", got)
	}
	t.Chdir(b)
	if _, _, err := captureOut(t, func() error { return docsCmd([]string{"push", "SESSION-STATE"}) }); err == nil {
		t.Fatal("docs push with an unreadable binding succeeded")
	}
	if n := docsLocalNotice(); !strings.Contains(n, "cannot be read") || !strings.Contains(n, "go to no hub") {
		t.Fatalf("session start:\n%s", n)
	}
	// A binding that names a hub this machine has not configured goes to
	// no hub either, and says which.
	os.WriteFile(filepath.Join(b, ".aimem.json"), []byte(`{"project":"projD","hub":"nohub"}`), 0o644)
	if res := w.c.PublishDocs(b, docProject, "nohub", "test"); len(res) != 0 {
		t.Fatalf("the checkpoint with an unconfigured hub: %+v", res)
	}
	if n := docsLocalNotice(); !strings.Contains(n, `binds hub "nohub", which is not configured`) {
		t.Fatalf("session start:\n%s", n)
	}
	if _, _, err := captureOut(t, func() error { return docsCmd([]string{"list"}) }); err == nil || !strings.Contains(err.Error(), `"nohub"`) {
		t.Fatalf("docs list: %v", err)
	}
	if got := w.hubDoc("SESSION-STATE"); got.Rev != 1 {
		t.Fatalf("an edit reached the default hub: %+v", got)
	}
}

// A checkout rebound to another hub does not carry its old hub's revision:
// the document reads as never synced there, so an edit is not published
// over the new hub's text of the same revision number.
func TestDocRebindReadsAsNeverSynced(t *testing.T) {
	w := newDocWorld(t)
	other := newDocWorld(t)
	o := other.checkout("O", false, "", map[string]string{handoff: "the other hub's\n"})
	other.publish(o)
	t.Setenv("AIMEM_STATE_DIR", w.root)
	if err := adapter.SaveHubs(w.root, map[string]*adapter.HubConfig{"h": w.hub, "h2": other.hub}, "h"); err != nil {
		t.Fatal(err)
	}
	b := w.checkout("B", false, "", map[string]string{handoff: "x\n"})
	w.publish(b)
	os.WriteFile(filepath.Join(b, ".aimem.json"), []byte(`{"project":"projD","hub":"h2"}`), 0o644)
	if st := w.c.DocSyncOf(docProject, b, "SESSION-STATE"); st.Synced() {
		t.Fatalf("after the rebind the old hub's entry reads as synced: %+v", st)
	}
	// Bound back before anything was written, the first hub's entry is there.
	os.WriteFile(filepath.Join(b, ".aimem.json"), []byte(`{"project":"projD"}`), 0o644)
	if st := w.c.DocSyncOf(docProject, b, "SESSION-STATE"); st.Rev != 1 {
		t.Fatalf("bound back, the first hub's entry is lost: %+v", st)
	}
	os.WriteFile(filepath.Join(b, ".aimem.json"), []byte(`{"project":"projD","hub":"h2"}`), 0o644)
	w.write(b, handoff, "x edited\n")
	res := w.c.PublishDocs(b, docProject, "h2", "test")
	if len(res) != 1 || res[0].Err == nil {
		t.Fatalf("the edit after the rebind: %+v", res)
	}
	if got := other.hubDoc("SESSION-STATE"); got.Rev != 1 || got.Body != "the other hub's\n" {
		t.Fatalf("the new hub's text was replaced: %+v", got)
	}
}

// With no default handoff file and a declared file of the same document
// name, the commands act on the declared file, as the checkpoint does.
func TestDocsCommandsUseTheDeclaredFileOfADocument(t *testing.T) {
	w := newDocWorld(t)
	cfg := `{"project":"projD","docs":["notes/SESSION-STATE.md"]}`
	a := w.checkout("A", false, cfg, map[string]string{"notes/SESSION-STATE.md": "notes\n"})
	if res := w.publish(a); len(res) != 1 || res[0].Err != nil {
		t.Fatalf("the checkpoint: %+v", res)
	}
	t.Chdir(a)
	out, _, err := captureOut(t, func() error { return docsCmd([]string{"list"}) })
	if err != nil || strings.Contains(out, "removed here") || !strings.Contains(out, "notes/SESSION-STATE.md") {
		t.Fatalf("the list: %v\n%s", err, out)
	}
	w.write(a, "notes/SESSION-STATE.md", "notes 2\n")
	if _, _, err := captureOut(t, func() error { return docsCmd([]string{"push", "SESSION-STATE"}) }); err != nil {
		t.Fatal(err)
	}
	if got := w.hubDoc("SESSION-STATE"); got.Body != "notes 2\n" {
		t.Fatalf("push NAME published another file: %+v", got)
	}
	if _, err := os.Stat(filepath.Join(a, filepath.FromSlash(handoff))); err == nil {
		t.Fatal("a command created the default handoff")
	}
}

// A bound file that cannot be read is a failed document, never "unchanged"
// or "removed here".
func TestDocUnreadableFileIsAFailure(t *testing.T) {
	w := newDocWorld(t)
	a := w.checkout("A", false, "", map[string]string{handoff: "x\n"})
	w.publish(a)
	p := filepath.Join(a, filepath.FromSlash(handoff))
	os.Remove(p)
	os.Mkdir(p, 0o755) // reads fail with an error other than "no such file"
	if res := w.publish(a); len(res) != 1 || res[0].Err == nil {
		t.Fatalf("the checkpoint: %+v", res)
	}
	t.Chdir(a)
	out, errOut, err := captureOut(t, func() error { return docsCmd([]string{"push", "--all"}) })
	if err == nil || strings.Contains(out, "unchanged") {
		t.Fatalf("push --all: %v\n%s%s", err, out, errOut)
	}
	out, _, _ = captureOut(t, func() error { return docsCmd([]string{"list"}) })
	if strings.Contains(out, "removed here") || !strings.Contains(out, "cannot be read") {
		t.Fatalf("the list:\n%s", out)
	}
}

// A checkout bound to another hub than the one this machine's sync
// reconciles the project with is told so, at session start and by list.
func TestDocOtherSyncHubIsSaid(t *testing.T) {
	w := newDocWorld(t)
	other := newDocWorld(t)
	t.Setenv("AIMEM_STATE_DIR", w.root)
	adapter.SaveHubs(w.root, map[string]*adapter.HubConfig{"h": w.hub, "h2": other.hub}, "h")
	b := w.checkout("B", false, `{"project":"projD","hub":"h2"}`, map[string]string{handoff: "x\n"})
	w.c.PublishDocs(b, docProject, "h2", "test")
	t.Chdir(b)
	if n := docsLocalNotice(); strings.Contains(n, "sync reconciles") {
		t.Fatalf("a notice before any sync:\n%s", n)
	}
	w.c.DocNoteSyncHub(docProject, "h")
	if n := docsLocalNotice(); !strings.Contains(n, `binds hub "h2", but this machine's sync reconciles project projD with hub "h"`) {
		t.Fatalf("session start:\n%s", n)
	}
	out, _, _ := captureOut(t, func() error { return docsCmd([]string{"list"}) })
	if !strings.Contains(out, "does not reconcile this checkout's shared documents") {
		t.Fatalf("the list:\n%s", out)
	}
}
