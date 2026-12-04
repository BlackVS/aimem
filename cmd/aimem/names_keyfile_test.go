package main

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"aimem/internal/msgstore"
)

// The guard on key files (task 01a24062): no names command, run once with
// any accepted arguments, leaves another name without its working key. Each
// cell of the table in the pull request's description runs the real
// command against a real local service, then checks the other name's key
// file byte for byte and that it still claims.

// guarded is a name whose key file a command must not touch.
type guarded struct {
	name, path string
	bytes      []byte
}

// protect registers name with its key in path and records the file.
func (w *namesWorld) protect(name, path string) guarded {
	w.t.Helper()
	w.ok("register", name, "--client", "claude-code", "--role", "test "+name, "--key-file", path)
	b, err := os.ReadFile(path)
	if err != nil {
		w.t.Fatal(err)
	}
	return guarded{name, path, b}
}

// intact checks the guarded file byte for byte and claims with it.
func (w *namesWorld) intact(g guarded) {
	w.t.Helper()
	if b, err := os.ReadFile(g.path); err != nil || !bytes.Equal(b, g.bytes) {
		w.t.Fatalf("the key file of %s changed: %v", g.name, err)
	}
	w.ok("claim", g.name, "--session", "s-check-"+g.name, "--key-file", g.path, "--take-over")
}

// unchanged checks a file that is no name's key is left as it was.
func unchanged(t *testing.T, path string, want []byte) {
	t.Helper()
	if b, err := os.ReadFile(path); err != nil || !bytes.Equal(b, want) {
		t.Fatalf("%s changed: %v", path, err)
	}
}

// claims checks that name's current key is in path.
func (w *namesWorld) claims(name, path string) {
	w.t.Helper()
	w.ok("claim", name, "--session", "s-claims-"+name, "--key-file", path, "--take-over")
}

func writePrivateFile(t *testing.T, path, text string) []byte {
	t.Helper()
	tmp, err := msgstore.WriteKeyTemp(path, text)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(tmp, path); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(path)
	return b
}

// Row 4, from the third external return of pull request 439: a reissue
// into a file that holds another name's current key is refused by the
// service, naming the other name, for a file of its own and for its
// default file.
func TestReissueIntoAnotherNamesKeyFile(t *testing.T) {
	for _, own := range []bool{true, false} {
		w := newNamesWorld(t)
		path := filepath.Join(w.checkout, "a-own.key")
		if !own {
			path = msgstore.DefaultKeyFile(w.root, "a")
		}
		a := w.protect("a", path)
		w.ok("register", "b", "--client", "claude-code", "--role", "test b", "--key-file", filepath.Join(w.checkout, "b.key"))
		want := "the key file holds the current key of local:a"
		if !own {
			want = "is the default key file of the name a" // K2 is met first
		}
		w.refused(want, "reissue-key", "b", "--key-file", path)
		w.intact(a)
		w.claims("b", filepath.Join(w.checkout, "b.key"))
		if left, _ := filepath.Glob(path + ".*.tmp"); len(left) != 0 {
			t.Fatalf("temp files left: %v", left)
		}
	}
}

// Rows 5 and 6, from the second and third external returns of pull
// request 439: a registration onto another name's default path, used or
// not, is refused; so is the reissue that would follow it.
func TestRegisterOntoAnotherNamesDefaultPath(t *testing.T) {
	w := newNamesWorld(t)
	bDefault := msgstore.DefaultKeyFile(w.root, "b")
	// unused: b is not registered, or keeps its key elsewhere
	w.refused("is the default key file of the name b", "register", "a", "--client", "claude-code", "--role", "a", "--key-file", bDefault)
	if fileExists(bDefault) {
		t.Fatal("the refused registration wrote the file")
	}
	b := w.protect("b", filepath.Join(w.checkout, "b-own.key"))
	w.refused("is the default key file of the name b", "register", "a", "--client", "claude-code", "--role", "a", "--key-file", bDefault)
	// used: c holds its default file
	c := w.protect("c", msgstore.DefaultKeyFile(w.root, "c"))
	w.refused("is the default key file of the name c", "register", "a", "--client", "claude-code", "--role", "a", "--key-file", c.path)
	w.refused("is the default key file of the name c", "reissue-key", "b", "--key-file", c.path)
	w.refused("is the default key file of the name b", "reissue-key", "c", "--key-file", bDefault) // row 6 for a reissue
	if fileExists(bDefault) {
		t.Fatal("the refused reissue wrote b's unused default file")
	}
	w.intact(b)
	w.intact(c)
	// a name's own default stays its own
	w.ok("register", "a", "--client", "claude-code", "--role", "a")
	w.claims("a", msgstore.DefaultKeyFile(w.root, "a"))
}

// Rows 1 to 3 for reissue-key: an absent path, the name's own current
// key, and its revoked or stale key are written, and the new key claims.
func TestReissueWritesItsOwnFiles(t *testing.T) {
	w := newNamesWorld(t)
	a := w.protect("a", msgstore.DefaultKeyFile(w.root, "a"))
	own := filepath.Join(w.checkout, "b.key")
	w.ok("register", "b", "--client", "claude-code", "--role", "b", "--key-file", own)

	fresh := filepath.Join(w.checkout, "fresh", "b.key") // row 1
	w.ok("reissue-key", "b", "--key-file", fresh)
	w.claims("b", fresh)
	w.ok("reissue-key", "b", "--key-file", fresh) // row 2: its own current key
	w.claims("b", fresh)
	w.ok("revoke-key", "b") // row 3: its revoked key
	w.ok("reissue-key", "b", "--key-file", fresh)
	w.claims("b", fresh)
	// row 3: a stale key of its own (own still holds the first key)
	w.ok("reissue-key", "b", "--key-file", own)
	w.claims("b", own)
	w.intact(a)
}

// Rows 7 to 10b for reissue-key: a path that holds anything but a name
// key, or that cannot be read as one, is refused before a key is made, and
// the file and the name's key stay as they were.
func TestReissueRefusesWhatIsNotANameKey(t *testing.T) {
	w := newNamesWorld(t)
	a := w.protect("a", msgstore.DefaultKeyFile(w.root, "a"))
	bKey := filepath.Join(w.checkout, "b.key")
	w.ok("register", "b", "--client", "claude-code", "--role", "b", "--key-file", bKey)
	gen := func() string { return w.ok("show", "b") }
	before := gen()

	other := filepath.Join(w.checkout, "notes.txt") // row 7
	ob := writePrivateFile(t, other, "some-other-programs-secret")
	w.refused("holds no name key", "reissue-key", "b", "--key-file", other)
	unchanged(t, other, ob)
	empty := filepath.Join(w.checkout, "empty.key")
	writePrivateFile(t, empty, "")
	w.refused("does not hold one name key", "reissue-key", "b", "--key-file", empty)

	dir := filepath.Join(w.checkout, "adir") // row 8
	os.Mkdir(dir, 0o700)
	w.refused("is a directory", "reissue-key", "b", "--key-file", dir)

	if runtime.GOOS != "windows" { // row 9: other accounts can read it
		open := filepath.Join(w.checkout, "open.key")
		writePrivateFile(t, open, "aimem-name-key-x")
		os.Chmod(open, 0o644)
		w.refused("whose key it holds cannot be told", "reissue-key", "b", "--key-file", open)
	}

	link := filepath.Join(w.checkout, "link.key") // row 10b
	if err := os.Symlink(bKey, link); err == nil {
		w.refused("is a symbolic link", "reissue-key", "b", "--key-file", link)
		if fi, err := os.Lstat(link); err != nil || fi.Mode()&os.ModeSymlink == 0 {
			t.Fatal("the link was replaced")
		}
	} else {
		t.Logf("no symbolic link here (%v): row 10b not run", err)
	}

	// row 10a: a relative spelling of another name's file is the same file
	w.refused("is the default key file of the name a", "reissue-key", "b", "--key-file",
		mustRel(t, w.checkout, a.path))

	if gen() != before {
		t.Fatalf("a refused reissue changed the name:\n%s\n%s", before, gen())
	}
	w.claims("b", bKey)
	w.intact(a)
}

func mustRel(t *testing.T, base, target string) string {
	t.Helper()
	r, err := filepath.Rel(base, target)
	if err != nil {
		t.Skip(err)
	}
	return r
}

// Row 10c: on Windows another case of another name's default file is that
// file.
func TestKeyFileCaseOnWindows(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("case-insensitive paths are Windows'")
	}
	w := newNamesWorld(t)
	a := w.protect("a", msgstore.DefaultKeyFile(w.root, "a"))
	upper := filepath.Join(msgstore.KeysDir(w.root), "A.KEY")
	w.refused("is the default key file of the name a", "register", "b", "--client", "claude-code", "--role", "b", "--key-file", upper)
	w.ok("register", "b", "--client", "claude-code", "--role", "b")
	w.refused("is the default key file of the name a", "reissue-key", "b", "--key-file", upper)
	w.intact(a)
	// the name's own default in another case stays its own
	w.ok("reissue-key", "a", "--key-file", upper)
}

// bind gets K2 only: another name's default path is refused; any other
// path is accepted (bind writes nothing and reads no file), and the claim
// and the reissue that would follow from it are refused, with nothing lost.
func TestBindRefusesOnlyAnotherNamesDefaultPath(t *testing.T) {
	w := newNamesWorld(t)
	a := w.protect("a", filepath.Join(w.checkout, "a-own.key"))
	w.ok("register", "b", "--client", "claude-code", "--role", "b")
	w.refused("is the default key file of the name c", "bind", "b", "--key-file", msgstore.DefaultKeyFile(w.root, "c"))
	d := w.protect("d", msgstore.DefaultKeyFile(w.root, "d")) // row 5: used
	w.refused("is the default key file of the name d", "bind", "b", "--key-file", d.path)
	w.intact(d)
	w.ok("bind", "b", "--key-file", a.path) // row 4: accepted
	w.refused("the key does not match", "claim", "--session", "s-x")
	w.refused("the key file holds the current key of local:a", "reissue-key", "b")
	w.intact(a)
}

// K4: a plain reissue in a checkout bound to the name with a key file of
// its own writes that file and says so; the default file, when it holds
// the name's earlier key, is named in the output and keeps that key.
func TestReissueInABoundCheckoutWritesTheBindingsFile(t *testing.T) {
	w := newNamesWorld(t)
	w.ok("register", "b", "--client", "claude-code", "--role", "b")
	def := msgstore.DefaultKeyFile(w.root, "b")
	own := filepath.Join(w.checkout, "b-own.key")
	w.ok("reissue-key", "b", "--key-file", own)
	writePrivateFile(t, def, w.key("b")) // the default also holds the current key
	defBefore, _ := os.ReadFile(def)
	w.ok("bind", "b", "--key-file", own)
	out := w.ok("reissue-key", "b")
	for _, want := range []string{"key file: " + own, "This checkout is bound to local:b with that key file, so the reissue wrote it.",
		"The default key file " + def + " still holds an earlier key, which no longer works."} {
		if !strings.Contains(out, want) {
			t.Fatalf("missing %q:\n%s", want, out)
		}
	}
	w.ok("claim", "--session", "s-bound") // from the binding's file
	unchanged(t, def, defBefore)
	w.refused("the key does not match", "claim", "b", "--session", "s-def", "--key-file", def, "--take-over")
	// outside a bound checkout, the default file as before
	w.checkout = t.TempDir()
	out = w.ok("reissue-key", "b")
	if !strings.Contains(out, "key file: "+def) || strings.Contains(out, "bound") {
		t.Fatalf("outside the checkout:\n%s", out)
	}
}

// K3, fault 3 of the task: a registration that wins the key file's lock
// before a reissue into the same absent path is seen by the reissue, which
// is then refused.
func TestReissueAfterARegistrationIntoTheSamePath(t *testing.T) {
	w := newNamesWorld(t)
	w.ok("register", "b", "--client", "claude-code", "--role", "b", "--key-file", filepath.Join(w.checkout, "b.key"))
	path := filepath.Join(w.checkout, "shared.key")
	paused, resume := make(chan struct{}), make(chan struct{})
	var once sync.Once
	beforeKeyRename = func() { once.Do(func() { close(paused); <-resume }) }
	t.Cleanup(func() { beforeKeyRename = func() {} })
	regDone := make(chan error, 1)
	go func() {
		_, err := w.run("register", "a", "--client", "claude-code", "--role", "a", "--key-file", path)
		regDone <- err
	}()
	<-paused // the registration holds the lock; the file is still absent
	reDone := make(chan error, 1)
	go func() { _, err := w.run("reissue-key", "b", "--key-file", path); reDone <- err }()
	time.Sleep(200 * time.Millisecond) // the reissue waits on the lock
	close(resume)
	if err := <-regDone; err != nil {
		t.Fatal(err)
	}
	if err := <-reDone; err == nil || !strings.Contains(err.Error(), "the key file holds the current key of local:a") {
		t.Fatalf("the reissue after the registration: %v", err)
	}
	w.claims("a", path)
}

// A service older than the check refuses the field, so nothing changes and
// the command says why; the key file stays and no temp file is left.
func TestReissueAgainstAnOlderService(t *testing.T) {
	w := newNamesWorld(t)
	own := filepath.Join(w.checkout, "b.key")
	w.ok("register", "b", "--client", "claude-code", "--role", "b", "--key-file", own)
	before, _ := os.ReadFile(own)
	old := func(method, path string, body any) (int, []byte, error) {
		if method == "PUT" && strings.HasSuffix(path, "/key") {
			return 400, []byte(`{"error":"the request body is not valid: json: unknown field \"replaces\"","code":"invalid"}`), nil
		}
		return namesSocket(method, path, body)
	}
	var out bytes.Buffer
	err := runNames([]string{"reissue-key", "b", "--key-file", own}, namesEnv{call: old, root: w.root, dir: w.checkout, getenv: func(string) string { return "" }, out: &out})
	if err == nil || !strings.Contains(err.Error(), "older than this aimem") {
		t.Fatalf("against an older service: %v", err)
	}
	unchanged(t, own, before)
	if left, _ := filepath.Glob(own + ".*.tmp"); len(left) != 0 {
		t.Fatalf("temp files left: %v", left)
	}
	w.claims("b", own)
}

// An older client omits the field; the service accepts its reissue as
// before.
func TestAnOlderClientsReissue(t *testing.T) {
	w := newNamesWorld(t)
	w.agent("b")
	code, data, err := namesSocket("PUT", namePath("b", "/key"), map[string]string{"key_digest": msgstore.Digest(msgstore.KeyPrefix + "older")})
	if err != nil || code != 200 {
		t.Fatalf("%d %s %v", code, data, err)
	}
	if errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
}

// register's cells for a path that exists (rows 2 to 4 and 7 to 10b): it
// writes only where no file is, so each is refused as existing and the
// file, a name key or not, stays byte for byte.
func TestRegisterOntoAnExistingPath(t *testing.T) {
	w := newNamesWorld(t)
	a := w.protect("a", filepath.Join(w.checkout, "a.key"))
	w.ok("register", "b", "--client", "claude-code", "--role", "b", "--key-file", filepath.Join(w.checkout, "b.key"))
	stale := filepath.Join(w.checkout, "b-stale.key")
	w.ok("reissue-key", "b", "--key-file", stale)
	w.ok("reissue-key", "b", "--key-file", filepath.Join(w.checkout, "b.key")) // stale now holds b's earlier key
	other := filepath.Join(w.checkout, "notes.txt")
	writePrivateFile(t, other, "some-other-programs-secret")
	dir := filepath.Join(w.checkout, "adir")
	os.Mkdir(dir, 0o700)
	paths := []string{filepath.Join(w.checkout, "b.key"), stale, a.path, other}
	if link := filepath.Join(w.checkout, "link.key"); os.Symlink(a.path, link) == nil {
		paths = append(paths, link)
	}
	for _, p := range paths {
		before, _ := os.ReadFile(p)
		w.refused("already exists", "register", "c", "--client", "claude-code", "--role", "c", "--key-file", p)
		unchanged(t, p, before)
	}
	w.refused("already exists", "register", "c", "--client", "claude-code", "--role", "c", "--key-file", dir)
	w.claims("b", filepath.Join(w.checkout, "b.key"))
	w.intact(a)
	if out := w.ok("list"); strings.Contains(out, "local:c ") || strings.Contains(out, "\nc ") {
		t.Fatalf("a refused registration registered c:\n%s", out)
	}
}

// bind's accepted cells (rows 1 to 4 and 7 to 9): it writes and reads no
// key file, so every such path is bound and every file stays as it was.
func TestBindAcceptsWithoutTouchingTheFile(t *testing.T) {
	w := newNamesWorld(t)
	a := w.protect("a", filepath.Join(w.checkout, "a.key"))
	w.ok("register", "b", "--client", "claude-code", "--role", "b", "--key-file", filepath.Join(w.checkout, "b.key"))
	other := filepath.Join(w.checkout, "notes.txt")
	writePrivateFile(t, other, "some-other-programs-secret")
	dir := filepath.Join(w.checkout, "adir")
	os.Mkdir(dir, 0o700)
	for _, p := range []string{filepath.Join(w.checkout, "absent.key"), filepath.Join(w.checkout, "b.key"), a.path, other, dir} {
		before := snapshot(p)
		w.ok("bind", "b", "--key-file", p)
		if after := snapshot(p); after != before {
			t.Fatalf("bind changed %s: %q -> %q", p, before, after)
		}
	}
	w.ok("bind", "b", "--key-file", filepath.Join(w.checkout, "b.key"))
	w.ok("claim", "--session", "s-b")
	w.intact(a)
}

// snapshot is what a path holds, for comparing before and after: absent,
// a directory, or a file's bytes.
func snapshot(p string) string {
	fi, err := os.Lstat(p)
	switch {
	case err != nil:
		return "absent"
	case fi.IsDir():
		return "dir"
	}
	b, _ := os.ReadFile(p)
	return "file:" + string(b)
}

// A file in the keys directory whose stem is no valid name is nobody's
// default file, so K2 does not refuse it.
func TestKeyFileNotANameInTheKeysDirectory(t *testing.T) {
	w := newNamesWorld(t)
	p := filepath.Join(msgstore.KeysDir(w.root), "-spare.key")
	w.ok("register", "b", "--client", "claude-code", "--role", "b", "--key-file", p)
	w.claims("b", p)
}

// Row 10e: a spelling K2 does not recognise (here a symbolic link to the
// keys directory; on a case-insensitive macOS volume, another case) lets a
// registration write another name's unused default file. K1 still guards
// it: that name's later plain reissue finds another name's current key in
// its default file and is refused, naming it, and nothing is lost.
func TestASpellingK2DoesNotRecogniseIsCaughtByK1(t *testing.T) {
	w := newNamesWorld(t)
	w.ok("register", "b", "--client", "claude-code", "--role", "b", "--key-file", filepath.Join(w.checkout, "b-own.key"))
	link := filepath.Join(t.TempDir(), "keys")
	if err := os.MkdirAll(msgstore.KeysDir(w.root), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(msgstore.KeysDir(w.root), link); err != nil {
		t.Skipf("no symbolic link here (%v)", err)
	}
	a := w.protect("a", filepath.Join(link, "b.key")) // K2 sees another directory
	w.refused("the key file holds the current key of local:a", "reissue-key", "b")
	w.intact(a)
	w.claims("b", filepath.Join(w.checkout, "b-own.key"))
}
