//go:build !windows

package main

import (
	"net"
	"os"
	"path/filepath"
	"testing"
)

// The socket check passes the user's own socket, through a link as Codex
// makes it, and refuses one others may use, one in a directory others may
// write, a file that is not a socket, and none.
func TestCheckCodexSocket(t *testing.T) {
	base, err := os.MkdirTemp("", "cxs")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(base) })
	dir := filepath.Join(base, "app-server-control")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	real := filepath.Join(dir, "real.sock")
	ln, err := net.Listen("unix", real)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	if err := os.Chmod(real, 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "app-server-control.sock")
	if err := os.Symlink(real, link); err != nil {
		t.Fatal(err)
	}
	if err := checkCodexSocket(link); err != nil {
		t.Fatalf("the user's own socket: %v", err)
	}
	if err := checkCodexSocket(filepath.Join(dir, "none.sock")); err == nil {
		t.Error("no socket passed")
	}
	plain := filepath.Join(dir, "plain")
	if err := os.WriteFile(plain, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := checkCodexSocket(plain); err == nil {
		t.Error("a plain file passed")
	}
	os.Chmod(real, 0o666)
	if err := checkCodexSocket(link); err == nil {
		t.Error("a socket others may use passed")
	}
	os.Chmod(real, 0o600)
	os.Chmod(dir, 0o777)
	if err := checkCodexSocket(link); err == nil {
		t.Error("a socket in a directory others may write passed")
	}
	os.Chmod(dir, 0o700)
}
