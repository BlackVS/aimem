package msgstore

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The walk of task 01a24462 (part O1 of feature 2): a session's name is
// the nearest binding from the directory its MCP server or hook runs in up
// to the top of the checkout, and nothing above that top is read. Each test
// is a row of the table in the pull request's description.

// checkoutTree makes a checkout (a directory holding .git) with the given
// subdirectories and returns its canonical top. The path is canonical only
// once it exists: before, Canonical keeps a temp directory's 8.3 spelling
// on a Windows runner, and the walk compares the long one.
func checkoutTree(t *testing.T, subs ...string) string {
	t.Helper()
	repo := filepath.Join(t.TempDir(), "repo")
	for _, d := range append([]string{".git"}, subs...) {
		if err := os.MkdirAll(filepath.Join(repo, d), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	top, err := Canonical(repo)
	if err != nil {
		t.Fatal(err)
	}
	return top
}

func bind(t *testing.T, root, dir, name string) {
	t.Helper()
	if _, _, err := SaveBinding(root, dir, name, ""); err != nil {
		t.Fatal(err)
	}
}

// resolved is the name Resolve gives in dir with no AIMEM_NAME, and the
// directory it was bound at; "" with ErrNoName.
func resolved(t *testing.T, root, dir string) (string, string) {
	t.Helper()
	id, err := Resolve(root, dir, "", "", env(nil))
	if errors.Is(err, ErrNoName) {
		return "", ""
	}
	if err != nil {
		t.Fatalf("Resolve(%s): %v", dir, err)
	}
	return id.Name, id.BoundAt
}

// P1 to P4: the bound directory itself, a subdirectory, no binding up to
// the top, and two bindings on the way up (the nearest wins).
func TestFindBindingPositions(t *testing.T) {
	root := t.TempDir()
	top := checkoutTree(t, filepath.Join("a", "b"), "c")
	ab, a := filepath.Join(top, "a", "b"), filepath.Join(top, "a")
	if n, _ := resolved(t, root, ab); n != "" { // P3
		t.Fatalf("no binding: %q", n)
	}
	bind(t, root, top, "far")
	for _, d := range []string{top, a, ab, filepath.Join(top, "c")} { // P1, P2
		if n, at := resolved(t, root, d); n != "far" || at != top {
			t.Fatalf("in %s: %q bound at %q", d, n, at)
		}
	}
	bind(t, root, a, "near") // P4
	for d, want := range map[string]string{ab: "near", a: "near", top: "far", filepath.Join(top, "c"): "far"} {
		if n, _ := resolved(t, root, d); n != want {
			t.Fatalf("in %s: %q, want %q", d, n, want)
		}
	}
	// AIMEM_NAME still comes first, and the key file is the default one
	// unless the nearest binding binds the same name with its own.
	id, err := Resolve(root, ab, "", "", env(map[string]string{NameEnv: "other"}))
	if err != nil || id.Name != "other" || id.Source != NameEnv {
		t.Fatalf("AIMEM_NAME: %+v %v", id, err)
	}
	if _, _, err := SaveBinding(root, a, "near", filepath.Join(root, "near-own.key")); err != nil {
		t.Fatal(err)
	}
	if id, err := Resolve(root, ab, "", "", env(nil)); err != nil || id.KeyFile != filepath.Join(root, "near-own.key") {
		t.Fatalf("the binding's key file: %+v %v", id, err)
	}
}

// Older state on the way up: a binding above the checkout's top (made for
// a parent folder or another checkout) is never read; a nested checkout
// stops the walk at its own top; outside any checkout only the directory
// itself is read, as before.
func TestFindBindingNeverLeavesTheCheckout(t *testing.T) {
	root := t.TempDir()
	top := checkoutTree(t, "sub", filepath.Join("nested", ".git"), filepath.Join("nested", "x"))
	bind(t, root, filepath.Dir(top), "outer")
	if n, _ := resolved(t, root, filepath.Join(top, "sub")); n != "" {
		t.Fatalf("a binding above the top was read: %q", n)
	}
	bind(t, root, top, "repo")
	if n, _ := resolved(t, root, filepath.Join(top, "nested", "x")); n != "" {
		t.Fatalf("a nested checkout took the outer one's name: %q", n)
	}
	plain, err := Canonical(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	inner := filepath.Join(plain, "inner")
	if err := os.Mkdir(inner, 0o700); err != nil {
		t.Fatal(err)
	}
	bind(t, root, plain, "plain")
	if n, _ := resolved(t, root, inner); n != "" {
		t.Fatalf("outside a checkout the parent's binding was read: %q", n)
	}
	if n, _ := resolved(t, root, plain); n != "plain" {
		t.Fatalf("outside a checkout, the directory's own: %q", n)
	}
	// A filesystem root (a drive root on Windows) ends the walk too.
	vol := filepath.VolumeName(plain) + string(filepath.Separator)
	if _, err := FindBinding(root, vol); err != nil {
		t.Fatalf("at %s: %v", vol, err)
	}
}

// An unreadable binding met before a readable one refuses, with the file
// left as it was; a readable one nearer than it wins.
func TestFindBindingUnreadableOnTheWay(t *testing.T) {
	root := t.TempDir()
	top := checkoutTree(t, filepath.Join("a", "b"))
	a, ab := filepath.Join(top, "a"), filepath.Join(top, "a", "b")
	bind(t, root, top, "far")
	bad := BindingPath(root, a)
	if err := os.MkdirAll(filepath.Dir(bad), 0o700); err != nil {
		t.Fatal(err)
	}
	for _, body := range []string{"not json", `{"version":1,"checkout":"/elsewhere","name":"x","key_file":""}`} {
		if err := os.WriteFile(bad, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		_, err := Resolve(root, ab, "", "", env(nil))
		if err == nil || !strings.Contains(err.Error(), "is unreadable") || errors.Is(err, ErrNoName) {
			t.Fatalf("an unreadable binding on the way (%s): %v", body, err)
		}
		if got, _ := os.ReadFile(bad); !bytes.Equal(got, []byte(body)) {
			t.Fatal("the unreadable binding was changed")
		}
		if n, _ := resolved(t, root, top); n != "far" { // above it, unaffected
			t.Fatalf("at the top: %q", n)
		}
	}
	bind(t, root, ab, "near")
	if n, _ := resolved(t, root, ab); n != "near" {
		t.Fatalf("a readable nearer binding: %q", n)
	}
}

// A checkout entered through a symbolic link finds the binding made for
// its real path, as an exact lookup always did; the walk itself runs on
// the real path and never through a link.
func TestFindBindingThroughALink(t *testing.T) {
	root := t.TempDir()
	top := checkoutTree(t, "sub")
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(top, link); err != nil {
		t.Skipf("no symbolic links here: %v", err)
	}
	bind(t, root, top, "real")
	if n, at := resolved(t, root, filepath.Join(link, "sub")); n != "real" || at != top {
		t.Fatalf("through the link: %q at %q", n, at)
	}
	// A binding made for the link's own directory is above the real top.
	bind(t, root, filepath.Dir(link), "linkparent")
	os.Remove(BindingPath(root, top))
	if n, _ := resolved(t, root, filepath.Join(link, "sub")); n != "" {
		t.Fatalf("the walk went up through the link: %q", n)
	}
}

// A start directory that does not exist has no real path, so only its own
// binding is read: through a link (external round 1 of #443) the
// directories above it may lie in another checkout, and without one the
// rule is the same.
func TestFindBindingFromAMissingDirectory(t *testing.T) {
	root := t.TempDir()
	top := checkoutTree(t, "sub")
	bind(t, root, top, "repo")
	if n, _ := resolved(t, root, filepath.Join(top, "sub", "gone")); n != "" {
		t.Fatalf("a missing directory in the checkout went up: %q", n)
	}
	missing := filepath.Join(top, "gone")
	bind(t, root, missing, "own") // its own binding is still read
	if n, _ := resolved(t, root, missing); n != "own" {
		t.Fatalf("a missing directory's own binding: %q", n)
	}
	outside, err := Canonical(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(top, "link")
	if err := os.Symlink(outside, link); err != nil {
		t.Skipf("no symbolic links here: %v", err)
	}
	if n, _ := resolved(t, root, filepath.Join(link, "missing")); n != "" {
		t.Fatalf("a missing directory through a link took the checkout's name: %q", n)
	}
	if n, _ := resolved(t, root, link); n != "" { // the link's real place is outside any checkout
		t.Fatalf("the link's own directory: %q", n)
	}
}
