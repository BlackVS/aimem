package main

// The external review's fourth return: the bulk push carries the hub it
// chose and fails when its documents go nowhere, a conflicted merge makes
// its flag durable before the markers are written, and a pull answer older
// than the recorded revision is not installed.

import (
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"aimem/internal/adapter"
)

// A bulk push with the default hub, rebound right after its hub choice to
// a hub that lacks the document: nothing reaches either hub, and it fails.
func TestDocBulkPushCarriesTheChosenHub(t *testing.T) {
	w := newDocWorld(t)
	empty := newDocWorld(t)
	t.Setenv("AIMEM_STATE_DIR", w.root)
	if err := adapter.SaveHubs(w.root, map[string]*adapter.HubConfig{"h": w.hub, "h3": empty.hub}, "h"); err != nil {
		t.Fatal(err)
	}
	b := w.checkout("B", false, "", map[string]string{handoff: "mine\n"})
	docsHubChosen = func(string) { bindTo(t, b, "h3") }
	t.Cleanup(func() { docsHubChosen = func(string) {} })
	t.Chdir(b)
	out, errOut, err := captureOut(t, func() error { return docsCmd([]string{"push", "--all"}) })
	out += errOut
	if err == nil || !strings.Contains(out+err.Error(), `now binds hub "h3", not "h"`) {
		t.Fatalf("the bulk push: %v\n%s", err, out)
	}
	if _, err := empty.c.GetHubDoc(empty.hub, docProject, "SESSION-STATE", 0); err == nil {
		t.Fatal("the bulk push created the document on the hub bound after its choice")
	}
	if _, err := w.c.GetHubDoc(w.hub, docProject, "SESSION-STATE", 0); err == nil {
		t.Fatal("the bulk push published to the hub the checkout no longer binds")
	}
}

// A bulk push rebound to a hub this machine has not configured names it
// and fails, instead of reporting that nothing needed publishing.
func TestDocBulkPushToAnUnconfiguredHubFails(t *testing.T) {
	w := newDocWorld(t)
	t.Setenv("AIMEM_STATE_DIR", w.root)
	b := w.checkout("B", false, "", map[string]string{handoff: "mine\n"})
	docsHubChosen = func(string) { bindTo(t, b, "nohub") }
	t.Cleanup(func() { docsHubChosen = func(string) {} })
	t.Chdir(b)
	out, errOut, err := captureOut(t, func() error { return docsCmd([]string{"push", "--all"}) })
	out += errOut
	if err == nil || strings.Contains(out, "nothing to publish") || !strings.Contains(out+err.Error(), `"nohub", which is not configured`) {
		t.Fatalf("the bulk push: %v\n%s", err, out)
	}
}

// A conflicted merge whose flag cannot be recorded leaves the file as it
// was and fails: the markers are never in a file without the flag.
func TestDocConflictedMergeNeedsItsFlagFirst(t *testing.T) {
	w := newDocWorld(t)
	t.Setenv("AIMEM_STATE_DIR", w.root)
	a := w.checkout("A", false, "", map[string]string{handoff: "one\n"})
	w.publish(a)
	b := w.checkout("B", false, "", map[string]string{handoff: "one\n"})
	w.publish(b)
	w.write(a, handoff, "one from A\n")
	w.publish(a)
	w.write(b, handoff, "one from B\n")
	// The record of B cannot be written: a directory stands in its place.
	recs, _ := filepath.Glob(filepath.Join(w.root, "docsync", docProject, "*.json"))
	var rec string
	for _, p := range recs {
		if raw, err := os.ReadFile(p); err == nil && strings.Contains(string(raw), filepath.Base(b)) {
			rec = p
		}
	}
	if rec == "" {
		t.Fatalf("no record of B among %v", recs)
	}
	if err := os.Remove(rec); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(rec, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Chdir(b)
	_, _, err := captureOut(t, func() error { return docsCmd([]string{"merge", "SESSION-STATE"}) })
	if err == nil || !strings.Contains(err.Error(), "record could not be written") {
		t.Fatalf("the merge: %v", err)
	}
	if got := w.read(b, handoff); got != "one from B\n" {
		t.Fatalf("the file was changed without its flag:\n%s", got)
	}
}

// A pull whose answer left the hub before this checkout recorded a newer
// revision does not roll the file back.
func TestDocPullOlderAnswerIsNotInstalled(t *testing.T) {
	w := newDocWorld(t)
	t.Setenv("AIMEM_STATE_DIR", w.root)
	b := w.checkout("B", false, "", map[string]string{handoff: "one\n"})
	w.publish(b)
	w.write(b, handoff, "two\n")
	// While the pull's read is open, a push of B records rev 2 (only the
	// record moves here: the hub's answer is still rev 1).
	f := func(r *http.Request) {
		if r.Method == http.MethodGet && strings.Contains(r.URL.Path, "/docs/") {
			w.c.DocSyncRecord(docProject, b, "SESSION-STATE", 2, adapter.DocBodyHash([]byte("two\n")))
		}
	}
	w.hook.Store(&f)
	t.Cleanup(func() { w.hook.Store(nil) })
	t.Chdir(b)
	_, _, err := captureOut(t, func() error { return docsCmd([]string{"pull", "SESSION-STATE"}) })
	if err == nil || !strings.Contains(err.Error(), "older than rev 2") {
		t.Fatalf("the pull: %v", err)
	}
	if got := w.read(b, handoff); got != "two\n" {
		t.Fatalf("the file was rolled back:\n%s", got)
	}
	if st := w.c.DocSyncOf(docProject, b, "SESSION-STATE"); st.Rev != 2 {
		t.Fatalf("the record was rolled back: %+v", st)
	}
}

// A checkpoint whose payload chose the default hub (no name) compares that
// choice too: a checkout bound to another hub by then publishes nothing.
func TestDocCheckpointOfTheDefaultHubComparesItsChoice(t *testing.T) {
	w := newDocWorld(t)
	empty := newDocWorld(t)
	t.Setenv("AIMEM_STATE_DIR", w.root)
	if err := adapter.SaveHubs(w.root, map[string]*adapter.HubConfig{"h": w.hub, "h3": empty.hub}, "h"); err != nil {
		t.Fatal(err)
	}
	b := w.checkout("B", false, "", map[string]string{handoff: "mine\n"})
	bindTo(t, b, "h3")
	res := w.c.PublishDocs(b, docProject, "", "test")
	if len(res) != 1 || res[0].Err == nil || !strings.Contains(res[0].Err.Error(), `now binds hub "h3", not "h"`) {
		t.Fatalf("the checkpoint: %+v", res)
	}
	if _, err := empty.c.GetHubDoc(empty.hub, docProject, "SESSION-STATE", 0); err == nil {
		t.Fatal("the checkpoint of the default hub published to the hub bound after its choice")
	}
}

// A bulk push of a checkout bound to the default hub, while the machine's
// default moves to another hub after the command chose: the documents go to
// the hub it chose or nowhere, never to the new default.
func TestDocBulkPushCarriesTheChosenDefault(t *testing.T) {
	w := newDocWorld(t)
	empty := newDocWorld(t)
	t.Setenv("AIMEM_STATE_DIR", w.root)
	hubs := map[string]*adapter.HubConfig{"h": w.hub, "h3": empty.hub}
	if err := adapter.SaveHubs(w.root, hubs, "h"); err != nil {
		t.Fatal(err)
	}
	b := w.checkout("B", false, "", map[string]string{handoff: "mine\n"})
	docsHubChosen = func(string) { adapter.SaveHubs(w.root, hubs, "h3") }
	t.Cleanup(func() { docsHubChosen = func(string) {} })
	t.Chdir(b)
	out, errOut, err := captureOut(t, func() error { return docsCmd([]string{"push", "--all"}) })
	if err == nil || !strings.Contains(out+errOut, `now binds hub "h3", not "h"`) {
		t.Fatalf("the bulk push: %v\n%s%s", err, out, errOut)
	}
	if _, err := empty.c.GetHubDoc(empty.hub, docProject, "SESSION-STATE", 0); err == nil {
		t.Fatal("the bulk push published to the default chosen after it")
	}
}

// The bulk forms whose chosen hub is removed from this machine's hub list
// after their choice fail, instead of reporting that nothing needed
// publishing: for a checkout that names its hub (PublishDocs answers
// nothing, and the command says the hub is gone) and for one bound to the
// default hub (PublishDocs fails every document).
func TestDocBulkFormsFailWhenTheirHubWasRemoved(t *testing.T) {
	for _, tc := range []struct {
		name, bind, want string
	}{
		{"named hub", "h", `hub "h" is no longer configured on this machine`},
		{"default hub", "", "binds the default hub, and this machine has none"},
	} {
		for _, args := range [][]string{{"push", "--all"}, {"sync"}} {
			t.Run(tc.name+"/"+args[0], func(t *testing.T) {
				w := newDocWorld(t)
				x, y := newDocWorld(t), newDocWorld(t)
				t.Setenv("AIMEM_STATE_DIR", w.root)
				if err := adapter.SaveHubs(w.root, map[string]*adapter.HubConfig{"h": w.hub, "x": x.hub}, "h"); err != nil {
					t.Fatal(err)
				}
				b := w.checkout("B", false, "", map[string]string{handoff: "mine\n"})
				bindTo(t, b, tc.bind)
				docsHubChosen = func(string) { adapter.SaveHubs(w.root, map[string]*adapter.HubConfig{"x": x.hub, "y": y.hub}, "") }
				t.Cleanup(func() { docsHubChosen = func(string) {} })
				t.Chdir(b)
				out, errOut, err := captureOut(t, func() error { return docsCmd(args) })
				if err == nil || strings.Contains(out, "nothing to publish") || !strings.Contains(out+errOut+err.Error(), tc.want) {
					t.Fatalf("%v: %v\n%s%s", args, err, out, errOut)
				}
			})
		}
	}
}
