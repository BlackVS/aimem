//go:build linux

package server

import (
	"net"
	"os"
	"path/filepath"
	"strconv"
	"testing"
)

// listenAt makes a live socket at p for the test's life.
func listenAt(t *testing.T, p string) {
	t.Helper()
	l, err := net.Listen("unix", p)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
}

// The rows of the client's socket table, with /run/user as a temporary
// directory. The listener's path (socketPath) is the same in every row.
func TestClientSocketPath(t *testing.T) {
	base := t.TempDir()
	root := filepath.Join(base, "state")
	run := filepath.Join(base, "run")
	uid := os.Getuid()
	acct := filepath.Join(run, strconv.Itoa(uid))
	for _, d := range []string{root, acct} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	saved := runUserDir
	runUserDir = run
	t.Cleanup(func() { runUserDir = saved; getuid = os.Getuid })
	unset := func() {
		t.Setenv("AIMEM_SOCKET", "")
		t.Setenv("AIMEM_STATE_DIR", "")
		t.Setenv("XDG_RUNTIME_DIR", "")
	}
	atRoot := filepath.Join(root, "aimem.sock")
	unitSock := filepath.Join(acct, "aimem.sock")
	check := func(row, want string) {
		t.Helper()
		if got := clientSocketPath(root); got != want {
			t.Errorf("%s: client = %s, want %s", row, got, want)
		}
	}

	unset()
	check("unset, no runtime socket", atRoot)

	listenAt(t, unitSock)
	check("unset, the unit's socket in the runtime directory", unitSock)
	if got := socketPath(root); got != atRoot {
		t.Errorf("the listener moved: %s", got)
	}

	t.Setenv("XDG_RUNTIME_DIR", "/elsewhere")
	check("XDG_RUNTIME_DIR set", "/elsewhere/aimem.sock")
	t.Setenv("XDG_RUNTIME_DIR", "")
	t.Setenv("AIMEM_STATE_DIR", root)
	check("AIMEM_STATE_DIR set", atRoot)
	t.Setenv("AIMEM_STATE_DIR", "")
	t.Setenv("AIMEM_SOCKET", "/x/aimem.sock")
	check("AIMEM_SOCKET set", "/x/aimem.sock")
	unset()

	// The directory and socket of uid+1 exist but are owned by this
	// account, so to uid+1 they belong to another.
	acct2 := filepath.Join(run, strconv.Itoa(uid+1))
	if err := os.MkdirAll(acct2, 0o700); err != nil {
		t.Fatal(err)
	}
	listenAt(t, filepath.Join(acct2, "aimem.sock"))
	getuid = func() int { return uid + 1 }
	check("another account's runtime directory", atRoot)
	getuid = os.Getuid

	// A file at the root, live or left by a crash, wins: as before.
	if err := os.WriteFile(atRoot, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	check("a dead file at the root and the unit's socket", atRoot)
	os.Remove(atRoot)

	// An error other than absence at the root (here ENOTDIR: the state
	// root is a file) keeps the root, as before.
	fileRoot := filepath.Join(base, "rootfile")
	if err := os.WriteFile(fileRoot, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if got, want := clientSocketPath(fileRoot), filepath.Join(fileRoot, "aimem.sock"); got != want {
		t.Errorf("a lookup error at the root: client = %s, want %s", got, want)
	}

	// A symbolic link at the socket's place is not found.
	os.Remove(unitSock)
	other := filepath.Join(base, "o.sock")
	listenAt(t, other)
	if err := os.Symlink(other, unitSock); err != nil {
		t.Fatal(err)
	}
	check("a link at the socket's place", atRoot)
	os.Remove(unitSock)

	// A regular file there is no socket.
	if err := os.WriteFile(unitSock, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	check("a file that is no socket", atRoot)
	os.Remove(unitSock)

	// A symbolic link at the directory's place is not found.
	real := filepath.Join(base, "realrun")
	if err := os.MkdirAll(real, 0o700); err != nil {
		t.Fatal(err)
	}
	listenAt(t, filepath.Join(real, "aimem.sock"))
	if err := os.Remove(acct); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(real, acct); err != nil {
		t.Fatal(err)
	}
	check("a link at the directory's place", atRoot)
	os.Remove(acct)
	check("no runtime directory", atRoot)
}
