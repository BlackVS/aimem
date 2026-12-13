package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"aimem/internal/adapter"
)

// The cases of the architect's break-it pass on the per-checkout records.

// resolveFirstConflict replaces the first conflict block of text with line.
func resolveFirstConflict(t *testing.T, text, line string) string {
	t.Helper()
	i := strings.Index(text, "<<<<<<< ")
	j := strings.Index(text, ">>>>>>> ")
	if i < 0 || j < i {
		t.Fatalf("no conflict block in %q", text)
	}
	k := j + strings.Index(text[j:], "\n") + 1
	return text[:i] + line + "\n" + text[k:]
}

// A file `docs merge` left with conflict markers stays unresolved while any
// of its labels remain: with one of two conflicts resolved it is neither
// published by the checkpoint nor merged or fast-forwarded by the sync, the
// session is told which line remains, `docs push NAME` refuses, and once
// every label is gone the flag clears and the text publishes (after the
// sync's clean merge when the hub moved on elsewhere).
func TestDocMarkersStayUnresolvedUntilAllAreGone(t *testing.T) {
	for _, ahead := range []bool{false, true} {
		name := "hub unchanged"
		if ahead {
			name = "hub ahead elsewhere"
		}
		t.Run(name, func(t *testing.T) {
			w := newDocWorld(t)
			v1 := "L1\nL2\nL3\nL4\nL5\n"
			a := w.checkout("A", false, "", map[string]string{handoff: v1})
			w.publish(a)
			b := w.checkout("B", false, "", map[string]string{handoff: v1})
			w.publish(b) // adopted at rev 1
			w.write(a, handoff, "L1\nL2 from A\nL3\nL4 from A\nL5\n")
			w.publish(a) // rev 2
			w.write(b, handoff, "L1\nL2 from B\nL3\nL4 from B\nL5\n")
			w.publish(b) // refused: diverged
			t.Chdir(b)
			out, _, err := captureOut(t, func() error { return docsCmd([]string{"merge", "SESSION-STATE"}) })
			if err != nil || !strings.Contains(out, "2 conflict(s)") {
				t.Fatalf("docs merge (err %v): %s", err, out)
			}
			w.write(b, handoff, resolveFirstConflict(t, w.read(b, handoff), "L2 from both"))
			partial := w.read(b, handoff)
			if ahead {
				w.write(a, handoff, "L1\nL2 from A\nL3\nL4 from A\nL5 from A\n")
				w.publish(a) // rev 3
			}
			hubRev := w.hubDoc("SESSION-STATE").Rev

			res := w.publish(b)
			if len(res) != 1 || !errors.As(res[0].Err, new(*adapter.MarkersError)) {
				t.Fatalf("the checkpoint did not refuse the marker text: %+v", res)
			}
			w.c.ReconcileDocs(w.hub, "h", docProject)
			if hd := w.hubDoc("SESSION-STATE"); hd.Rev != hubRev || strings.Contains(hd.Body, "<<<<<<<") {
				t.Fatalf("the hub got the markers: rev %d %q", hd.Rev, hd.Body)
			}
			if got := w.read(a, handoff); strings.Contains(got, "<<<<<<<") {
				t.Fatalf("the other checkout got the markers: %q", got)
			}
			if got := w.read(b, handoff); got != partial {
				t.Fatalf("the sync changed the unresolved file: %q", got)
			}
			if n := docsLocalNotice(); !strings.Contains(n, `(first: "<<<<<<< local (docs/SESSION-STATE.md)")`) {
				t.Fatalf("session start does not name the remaining marker line:\n%s", n)
			}
			if _, _, err := captureOut(t, func() error { return docsCmd([]string{"push", "SESSION-STATE"}) }); !errors.As(err, new(*adapter.MarkersError)) {
				t.Fatalf("docs push published the marker text: %v", err)
			}

			w.write(b, handoff, "L1\nL2 from both\nL3\nL4 from both\nL5\n")
			res = w.publish(b)
			if ahead {
				if len(res) != 1 || !errors.As(res[0].Err, new(*adapter.DocConflictError)) {
					t.Fatalf("the resolved text against a newer hub: %+v", res)
				}
				w.c.ReconcileDocs(w.hub, "h", docProject) // a clean merge with the hub's L5
				res = w.publish(b)
			}
			if len(res) != 1 || res[0].Err != nil || res[0].Rev != hubRev+1 {
				t.Fatalf("the resolved text was not published: %+v", res)
			}
			want := "L1\nL2 from both\nL3\nL4 from both\nL5\n"
			if ahead {
				want = "L1\nL2 from both\nL3\nL4 from both\nL5 from A\n"
			}
			if hd := w.hubDoc("SESSION-STATE"); hd.Body != want {
				t.Fatalf("the hub holds %q, want %q", hd.Body, want)
			}
			if st := w.c.DocSyncOf(docProject, b, "SESSION-STATE"); st.Markers {
				t.Fatalf("the markers flag stayed after the text was resolved: %+v", st)
			}
		})
	}
}

// A document that quotes the labels, and was never merged by `docs merge`,
// is not scanned for them.
func TestDocQuotingMarkersIsNotRefused(t *testing.T) {
	w := newDocWorld(t)
	body := "# How a conflict looks\n\n<<<<<<< local (docs/SESSION-STATE.md)\nmine\n=======\ntheirs\n>>>>>>> hub rev 3 by x\n"
	a := w.checkout("A", false, "", map[string]string{handoff: body})
	if res := w.publish(a); len(res) != 1 || res[0].Err != nil || res[0].Rev != 1 {
		t.Fatalf("a document quoting conflict labels was refused: %+v", res)
	}
}

// A checkpoint that loaded the record before a `docs merge` and saves after
// it (its PUT held by the hub) leaves the merge's markers and base as the
// merge recorded them, and the next sync leaves the marker file alone.
func TestDocRecordSaveKeepsAMergeMadeMeanwhile(t *testing.T) {
	w := newDocWorld(t)
	v1 := "L1\nL2\nL3\nL4\nL5\n"
	a := w.checkout("A", false, "", map[string]string{handoff: v1})
	w.publish(a)
	b := w.checkout("B", false, "", map[string]string{handoff: v1})
	w.publish(b)
	w.write(a, handoff, "L1\nL2 from A\nL3\nL4\nL5\n")
	w.publish(a) // rev 2
	w.write(b, handoff, "L1\nL2 from B\nL3\nL4\nL5\n")

	w.holdPut.Store(true)
	done := make(chan []adapter.DocPushResult)
	go func() { done <- w.publish(b) }()
	<-w.putArrived // the checkpoint has its record loaded and waits on the hub
	t.Chdir(b)
	out, _, err := captureOut(t, func() error { return docsCmd([]string{"merge", "SESSION-STATE"}) })
	if err != nil || !strings.Contains(out, "1 conflict(s)") {
		t.Fatalf("docs merge (err %v): %s", err, out)
	}
	close(w.putRelease)
	if res := <-done; len(res) != 1 || !errors.As(res[0].Err, new(*adapter.DocConflictError)) {
		t.Fatalf("the held checkpoint: %+v", res)
	}
	if st := w.c.DocSyncOf(docProject, b, "SESSION-STATE"); !st.Markers || st.Rev != 2 {
		t.Fatalf("the checkpoint's save undid the merge's record: %+v", st)
	}
	marked := w.read(b, handoff)
	w.write(a, handoff, "L1\nL2 from A\nL3\nL4 from A\nL5\n")
	w.publish(a) // rev 3, elsewhere in the file
	w.c.ReconcileDocs(w.hub, "h", docProject)
	if got := w.read(b, handoff); got != marked {
		t.Fatalf("the sync changed the marker file: %q", got)
	}
	if hd := w.hubDoc("SESSION-STATE"); strings.Contains(hd.Body, "<<<<<<<") {
		t.Fatalf("the hub got the markers: %q", hd.Body)
	}
}

// recordFiles lists the checkout records of docProject.
func (w *docWorld) recordFiles() map[string]string {
	w.t.Helper()
	m, _ := filepath.Glob(filepath.Join(w.root, "docsync", docProject, "*.json"))
	out := map[string]string{}
	for _, p := range m {
		var rec struct {
			Dir string `json:"dir"`
		}
		raw, _ := os.ReadFile(p)
		json.Unmarshal(raw, &rec)
		out[filepath.Base(p)] = rec.Dir
	}
	return out
}

// A Windows junction is another spelling of a checkout that Go does not
// resolve: the checkout's own spelling takes the junction's record over,
// and of two records of one directory the sync keeps the synced one.
func TestDocJunctionSpellingKeepsOneRecord(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("junctions are Windows'; elsewhere a link resolves to the same record key")
	}
	w := newDocWorld(t)
	b := w.checkout("B", false, "", map[string]string{handoff: "x\n"})
	j := filepath.Join(w.base, "J")
	if out, err := exec.Command("cmd", "/c", "mklink", "/J", j, b).CombinedOutput(); err != nil {
		t.Skipf("no junction here: %v %s", err, out)
	}
	if res := w.publish(j); len(res) != 1 || res[0].Rev != 1 {
		t.Fatalf("publish through the junction: %+v", res)
	}
	recs := w.recordFiles()
	if len(recs) != 1 {
		t.Fatalf("records: %v", recs)
	}
	for _, dir := range recs {
		if !strings.HasSuffix(dir, `\J`) {
			t.Fatalf("the junction's record names %s, so this Go resolves junctions and the case is moot", dir)
		}
	}
	if st := w.c.DocSyncOf(docProject, b, "SESSION-STATE"); st.Rev != 1 {
		t.Fatalf("the checkout's own spelling did not take the record over: %+v", st)
	}
	recs = w.recordFiles()
	if len(recs) != 1 {
		t.Fatalf("one checkout, records: %v", recs)
	}
	// A second record of the same directory, never synced: the sync drops it.
	// Its file name is the junction spelling's key, as the client writes it:
	// the path with its links evaluated (which expands an 8.3 name but leaves
	// the junction), case folded, hashed.
	jkey := filepath.Clean(j)
	if real, err := filepath.EvalSymlinks(jkey); err == nil {
		jkey = real
	}
	sum := sha256.Sum256([]byte(strings.ToLower(jkey)))
	os.WriteFile(filepath.Join(w.root, "docsync", docProject, hex.EncodeToString(sum[:8])+".json"),
		[]byte(`{"dir":`+strings.ReplaceAll(`"`+j+`"`, `\`, `\\`)+`,"docs":{}}`), 0o600)
	if dirs := w.c.ReconcileDocs(w.hub, "h", docProject); len(dirs) != 1 {
		t.Fatalf("the sync walked one directory twice: %v", dirs)
	}
	if recs = w.recordFiles(); len(recs) != 1 {
		t.Fatalf("the second record of the directory stayed: %v", recs)
	}
	if st := w.c.DocSyncOf(docProject, b, "SESSION-STATE"); st.Rev != 1 {
		t.Fatalf("the synced record was the one dropped: %+v", st)
	}
}
