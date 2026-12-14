//go:build linux

package server

import (
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"syscall"
)

// runUserDir is where logind makes each account's runtime directory. A
// package variable, never an environment variable, so that only a test of
// this package can point the clients elsewhere.
var runUserDir = "/run/user"

// getuid is os.Getuid; a test sets another uid to see another account's
// directory refused.
var getuid = os.Getuid

// accountRuntimeSocket is the socket the account's systemd user unit
// listens on, $XDG_RUNTIME_DIR/aimem.sock as the unit sees it, for a client
// started without that variable: "" unless /run/user/<uid> is a directory
// and aimem.sock in it a socket, both owned by this account. A symbolic
// link at either place counts as not found.
func accountRuntimeSocket() string {
	uid := getuid()
	dir := filepath.Join(runUserDir, strconv.Itoa(uid))
	if !ownedEntry(dir, uid, fs.ModeDir) {
		return ""
	}
	sock := filepath.Join(dir, "aimem.sock")
	if !ownedEntry(sock, uid, fs.ModeSocket) {
		return ""
	}
	return sock
}

// ownedEntry reports whether p itself (not a link's target) is of the
// given type and owned by uid.
func ownedEntry(p string, uid int, kind fs.FileMode) bool {
	fi, err := os.Lstat(p)
	if err != nil || fi.Mode().Type() != kind {
		return false
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	return ok && int(st.Uid) == uid
}
