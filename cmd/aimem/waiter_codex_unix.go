//go:build !windows

package main

import (
	"errors"
	"os"
	"path/filepath"
	"syscall"
)

// observedCodex are the app server versions the waiter was observed on, on
// Linux (waiter_codex.go, codexWord).
var observedCodex = []string{"0.174.0"}

// showNoWaiter: on Linux and macOS `aimem names list` does not say why a
// Codex session has no waiter (noWaiterReason).
const showNoWaiter = false

// codexWakeNote: `aimem names wake on` adds nothing here.
const codexWakeNote = ""

// checkCodexSocket checks the control socket as Codex itself does
// (unix_socket.rs, rust-v0.172.0), and as the lab saw it on app server
// 0.174.0: the socket, through its link, is a socket of this user that no
// one else may use, in a directory of this user that no one else may
// write.
func checkCodexSocket(path string) error {
	fi, err := os.Stat(path)
	if err != nil {
		return errors.New("no Codex control socket at " + path)
	}
	if fi.Mode().Type() != os.ModeSocket || fi.Mode().Perm()&0o077 != 0 || !mine(fi) {
		return errors.New("the Codex control socket at " + path + " is not this user's alone")
	}
	di, err := os.Stat(filepath.Dir(path))
	if err != nil || !di.IsDir() || di.Mode().Perm()&0o022 != 0 || !mine(di) {
		return errors.New("the Codex control socket's directory " + filepath.Dir(path) + " is not this user's alone")
	}
	return nil
}

func mine(fi os.FileInfo) bool {
	st, ok := fi.Sys().(*syscall.Stat_t)
	return ok && int(st.Uid) == os.Getuid()
}
