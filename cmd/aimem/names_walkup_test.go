package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"aimem/internal/msgstore"
)

// The CLI rows of task 01a24462 (part O1 of feature 2): claim, status, the
// delivery hook and a plain reissue find the checkout's binding from the
// directory they run in up to the checkout's top; bind and unbind act on
// their own directory and say where the name still comes from. Each test
// is a row of the table in the pull request's description.

// gitTree makes w.checkout a checkout (it gets a .git directory) with the
// given subdirectories, and returns its canonical top.
func (w *namesWorld) gitTree(subs ...string) string {
	w.t.Helper()
	top, err := msgstore.Canonical(w.checkout)
	if err != nil {
		w.t.Fatal(err)
	}
	for _, d := range append([]string{".git"}, subs...) {
		if err := os.MkdirAll(filepath.Join(top, d), 0o700); err != nil {
			w.t.Fatal(err)
		}
	}
	w.checkout = top
	return top
}

func mustContain(t *testing.T, out string, want ...string) {
	t.Helper()
	for _, s := range want {
		if !strings.Contains(out, s) {
			t.Fatalf("missing %q:\n%s", s, out)
		}
	}
}

func above(dir string) string {
	return "The name binding is that of " + dir + ", above this directory."
}

// A plain reissue in a subdirectory of a checkout bound to the name with
// its own key file writes the binding's file (the state of #442's row 11
// stays closed); with the binding naming the default, the default file.
func TestPlainReissueInASubdirectory(t *testing.T) {
	w := newNamesWorld(t)
	top := w.gitTree("sub")
	own := filepath.Join(top, "b-own.key")
	w.ok("register", "b", "--client", "claude-code", "--role", "b", "--key-file", own)
	w.ok("bind", "b", "--key-file", own)
	w.ok("register", "c", "--client", "claude-code", "--role", "c")
	w.checkout = filepath.Join(top, "sub")
	out := w.ok("reissue-key", "b")
	mustContain(t, out, "key file: "+own, "This checkout is bound to local:b with that key file, so the reissue wrote it.", above(top))
	if fileExists(msgstore.DefaultKeyFile(w.root, "b")) {
		t.Fatal("the reissue wrote the default file")
	}
	w.ok("claim", "--session", "s-sub") // from the binding found above, with its file

	w.checkout = top
	w.ok("bind", "c") // the binding names the default file
	w.checkout = filepath.Join(top, "sub")
	out = w.ok("reissue-key", "c")
	if !strings.Contains(out, "key file: "+msgstore.DefaultKeyFile(w.root, "c")) || strings.Contains(out, "bound") {
		t.Fatalf("a binding naming the default:\n%s", out)
	}
	if out := w.ok("claim", "--session", "s-sub-c"); !strings.Contains(out, "holds local:c") {
		t.Fatalf("claim:\n%s", out)
	}
}

// P4 for a plain reissue: the nearest binding decides. Its name's own
// file is written; another name's reissue there writes that name's
// default file, as it did before, and the binding further up keeps its
// file as it was.
func TestPlainReissueUnderTwoBindings(t *testing.T) {
	w := newNamesWorld(t)
	top := w.gitTree(filepath.Join("sub", "x"))
	a := w.protect("a", filepath.Join(top, "a-own.key"))
	w.ok("bind", "a", "--key-file", a.path)
	bOwn := filepath.Join(top, "sub", "b-own.key")
	w.ok("register", "b", "--client", "claude-code", "--role", "b", "--key-file", bOwn)
	w.checkout = filepath.Join(top, "sub")
	w.ok("bind", "b", "--key-file", bOwn)
	w.checkout = filepath.Join(top, "sub", "x")
	mustContain(t, w.ok("reissue-key", "b"), "key file: "+bOwn, above(filepath.Join(top, "sub")))
	w.intact(a)
	w.claims("b", bOwn)
	out := w.ok("reissue-key", "a")
	if !strings.Contains(out, "key file: "+msgstore.DefaultKeyFile(w.root, "a")) || strings.Contains(out, "bound") {
		t.Fatalf("another name under the nearer binding:\n%s", out)
	}
	unchanged(t, a.path, a.bytes)
}

// An unreadable binding met on the way up refuses a plain reissue before
// a key is made (row 12's refusal).
func TestPlainReissuePastAnUnreadableBinding(t *testing.T) {
	w := newNamesWorld(t)
	top := w.gitTree(filepath.Join("sub", "x"))
	own := filepath.Join(top, "b-own.key")
	b := w.protect("b", own)
	w.ok("bind", "b", "--key-file", own)
	sub, err := msgstore.Canonical(filepath.Join(top, "sub"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(msgstore.BindingPath(w.root, sub), []byte("not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	w.checkout = filepath.Join(top, "sub", "x")
	w.refused("this checkout's name binding cannot be read", "reissue-key", "b")
	if fileExists(msgstore.DefaultKeyFile(w.root, "b")) {
		t.Fatal("the refused reissue wrote the default file")
	}
	w.intact(b)
}

// claim and status in a subdirectory name the directory the binding was
// found in; in the bound directory they say nothing more.
func TestClaimAndStatusNameTheBindingAbove(t *testing.T) {
	w := newNamesWorld(t)
	top := w.gitTree("sub")
	w.ok("register", "b", "--client", "claude-code", "--role", "b")
	w.ok("bind", "b")
	w.checkout = filepath.Join(top, "sub")
	mustContain(t, w.ok("claim", "--session", "s1"), "session s1 holds local:b", above(top))
	mustContain(t, w.ok("status", "--session", "s1"), "this session (s1) holds local:b", above(top))
	w.checkout = top
	if out := w.ok("status", "--session", "s1"); strings.Contains(out, "above this directory") {
		t.Fatalf("in the bound directory:\n%s", out)
	}
}

// unbind in a subdirectory changes nothing and says where the name comes
// from; bind there makes the nearer binding (P4), the way to give a
// subdirectory a name of its own, and unbinding it returns to the one above.
func TestBindAndUnbindInASubdirectory(t *testing.T) {
	w := newNamesWorld(t)
	top := w.gitTree("sub")
	w.ok("register", "b", "--client", "claude-code", "--role", "b")
	w.ok("register", "c", "--client", "claude-code", "--role", "c")
	w.ok("bind", "b")
	topBinding := msgstore.BindingPath(w.root, top)
	before, _ := os.ReadFile(topBinding)
	w.checkout = filepath.Join(top, "sub")
	sub, _ := msgstore.Canonical(w.checkout)
	mustContain(t, w.ok("unbind"), "This directory had no binding of its own, so nothing was changed: its name local:b comes from the binding of "+top+".")
	unchanged(t, topBinding, before)
	mustContain(t, w.ok("bind", "c"), "bound "+sub+" to local:c", "The binding of "+top+" (local:b) still holds above this directory; this directory and those below it now take this one.")
	mustContain(t, w.ok("claim", "--session", "s-c"), "holds local:c")
	mustContain(t, w.ok("unbind"), "Its name is now local:b, from the binding of "+top+".")
	unchanged(t, topBinding, before)
	mustContain(t, w.ok("claim", "--session", "s-b"), "holds local:b")
}

// The delivery hook in a subdirectory of a bound git checkout, with no
// project directory given: the first session claims the name found above
// and gets its messages; a second session there is told, with today's
// line, that another session holds it.
func TestDeliverHookInASubdirectoryOfACheckout(t *testing.T) {
	w, keyFile := keyWorld(t, false)
	top := w.gitTree("sub")
	w.checkout = filepath.Join(top, "sub")
	if ctx := w.start(sid1); ctx != "" {
		t.Fatalf("start in a subdirectory: %q", ctx)
	}
	w.send("a", map[string]any{"to": []string{"b"}, "subject": "hi", "text": "found above", "idempotency_key": "k1"})
	if ctx := w.prompt(sid1); !strings.Contains(ctx, "| found above") {
		t.Fatalf("prompt in a subdirectory:\n%s", ctx)
	}
	w.helpOnly(w.start(sid2), "the name local:b is held by another session", keyFile, sid1, sid2, top)
}

// A refused claim and a status that finds the session not holding the
// name, in a subdirectory, print the reason and then the directory the
// binding was found in, with the error; the exit is still an error.
func TestRefusalsNameTheBindingAbove(t *testing.T) {
	w := newNamesWorld(t)
	top := w.gitTree("sub")
	w.ok("register", "b", "--client", "claude-code", "--role", "b")
	w.ok("bind", "b")
	w.checkout = filepath.Join(top, "sub")
	w.ok("claim", "--session", "s-first")
	for _, args := range [][]string{{"claim", "--session", "s-second"}, {"status", "--session", "s-second"}} {
		_, err := w.run(args...)
		if err == nil {
			t.Fatalf("%v: not refused", args)
		}
		lines := strings.Split(err.Error(), "\n")
		if len(lines) != 2 || lines[1] != above(top) || strings.Contains(lines[0], "above") {
			t.Fatalf("%v: %q", args, err)
		}
	}
	mustContain(t, func() string { _, err := w.run("status", "--session", "s-second"); return err.Error() }(), "this session does not hold local:b")
	w.checkout = top // in the bound directory the refusal is as before
	if _, err := w.run("status", "--session", "s-second"); err == nil || strings.Contains(err.Error(), "\n") {
		t.Fatalf("in the bound directory: %v", err)
	}
}

// A missing start directory reads only its own binding: the hook's
// directory, bind --dir and unbind --dir, with a link on the way and
// without one.
func TestMissingDirectoryReadsOnlyItsOwnBinding(t *testing.T) {
	w, _ := keyWorld(t, false)
	top := w.gitTree("sub")
	outside, err := msgstore.Canonical(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	starts := []string{filepath.Join(top, "sub", "gone")}
	if os.Symlink(outside, filepath.Join(top, "link")) == nil {
		starts = append(starts, filepath.Join(top, "link", "missing"))
	} else {
		t.Log("no symbolic links here: the row with a link is not run")
	}
	for _, start := range starts {
		// the hook, with its input's cwd there: no name, nothing printed, no claim
		if out := w.hook("SessionStart", sid1, map[string]any{"source": "startup", "cwd": start}); out != "" {
			t.Fatalf("hook in %s: %q", start, out)
		}
		if _, err := w.run("status", "b", "--session", sid1); err == nil {
			t.Fatalf("the hook in %s claimed", start)
		}
		w.checkout = top
		out := w.ok("unbind", "--dir", start)
		if strings.Contains(out, "comes from") || strings.Contains(out, "Its name is now") {
			t.Fatalf("unbind --dir %s:\n%s", start, out)
		}
		out = w.ok("bind", "a", "--dir", start)
		if strings.Contains(out, "still holds above") {
			t.Fatalf("bind --dir %s:\n%s", start, out)
		}
		w.ok("unbind", "--dir", start)
	}
}

// A path is read lexically: made absolute and cleaned, then its links
// resolved, by the binding's writers and readers alike. So a spelling with
// ".." through a missing component names the cleaned directory, on every
// platform: unbind --dir removes that directory's own binding and names
// the one above, and the search from that spelling starts there (external
// review of #443, round 2: rejected, see the review guide).
func TestADotDotSpellingNamesTheCleanedDirectory(t *testing.T) {
	w := newNamesWorld(t)
	top := w.gitTree("sub")
	w.ok("register", "b", "--client", "claude-code", "--role", "b")
	w.ok("register", "c", "--client", "claude-code", "--role", "c")
	w.ok("bind", "b")
	sub := filepath.Join(top, "sub")
	w.ok("bind", "c", "--dir", sub)
	sep := string(filepath.Separator)
	spelled := top + sep + "missing" + sep + ".." + sep + "sub" // not filepath.Join, which cleans
	subBinding := msgstore.BindingPath(w.root, sub)
	mustContain(t, w.ok("unbind", "--dir", spelled), "this checkout has no name binding now ("+subBinding+")",
		"Its name is now local:b, from the binding of "+top+".")
	if fileExists(subBinding) {
		t.Fatal("the binding of sub was not removed")
	}
	w.checkout = spelled
	mustContain(t, w.ok("claim", "--session", "s-dotdot"), "session s-dotdot holds local:b", above(top))
}
