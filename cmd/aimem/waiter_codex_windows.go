package main

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"unsafe"

	"golang.org/x/sys/windows"
)

// observedCodex are the app server versions the waiter was observed on, on
// Windows (waiter_codex.go, codexWord).
var observedCodex = []string{"0.180.0"}

// showNoWaiter: `aimem names list` says why a Codex session here has no
// waiter (noWaiterReason).
const showNoWaiter = true

// codexWakeNote is what `aimem names wake on` adds for a name of Codex: a
// name does not say whether its session is the terminal's or the desktop
// app's, so the line is true for both.
const codexWakeNote = "Codex on Windows: a message wakes a terminal session on Codex's shared app server; in the desktop app it is delivered at the session's next turn"

// fileAllAccess is FILE_ALL_ACCESS, "full control" of a file or directory.
const fileAllAccess = 0x1F01FF

// checkCodexSocket checks the control socket's directory as Codex itself
// does (windows_private.rs, rust-v0.180.0): a socket's mode bits say
// nothing on Windows, so what keeps another account from answering there is
// the directory, which only this account may write. Links above the
// directory are followed; the directory itself must be none. Stricter than
// Codex, it refuses a share, where another machine says who the owner is.
func checkCodexSocket(path string) error {
	dir := filepath.Dir(path)
	name, err := windows.UTF16PtrFromString(dir)
	if err != nil {
		return errors.New("no Codex control socket at " + path)
	}
	h, err := windows.CreateFile(name, windows.READ_CONTROL|windows.FILE_READ_ATTRIBUTES,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE, nil, windows.OPEN_EXISTING,
		windows.FILE_FLAG_BACKUP_SEMANTICS|windows.FILE_FLAG_OPEN_REPARSE_POINT, 0)
	if errors.Is(err, windows.ERROR_FILE_NOT_FOUND) || errors.Is(err, windows.ERROR_PATH_NOT_FOUND) {
		return errors.New("no Codex control socket at " + path)
	}
	notMine := errors.New("the Codex control socket's directory " + dir + " is not this user's alone")
	if err != nil {
		return notMine
	}
	defer windows.CloseHandle(h)
	if final, err := finalPath(h); err != nil {
		return notMine
	} else if onShare(final) {
		return errors.New("the Codex control socket's directory " + dir + " is on a share")
	}
	var info windows.ByHandleFileInformation
	if windows.GetFileInformationByHandle(h, &info) != nil ||
		info.FileAttributes&windows.FILE_ATTRIBUTE_DIRECTORY == 0 ||
		info.FileAttributes&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 {
		return notMine
	}
	sd, err := windows.GetSecurityInfo(h, windows.SE_FILE_OBJECT, windows.OWNER_SECURITY_INFORMATION|windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		return notMine
	}
	me, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil || !onlyMine(sd, me.User.Sid) {
		return notMine
	}
	// Lstat: a link in the socket's place is not followed.
	fi, err := os.Lstat(path)
	if err != nil {
		return errors.New("no Codex control socket at " + path)
	}
	if fi.Mode().Type() != os.ModeSocket {
		return errors.New("what is at " + path + " is not a socket")
	}
	return nil
}

// onlyMine reports a directory's security descriptor in the one form Codex
// makes and accepts: owned by me, inheriting nothing, with a single entry
// that gives me full control, here and in what is created below.
func onlyMine(sd *windows.SECURITY_DESCRIPTOR, me *windows.SID) bool {
	owner, _, err := sd.Owner()
	if err != nil || owner == nil || !owner.Equals(me) {
		return false
	}
	control, _, err := sd.Control()
	if err != nil || control&windows.SE_DACL_PROTECTED == 0 {
		return false
	}
	dacl, _, err := sd.DACL()
	if err != nil || dacl == nil || dacl.AceCount != 1 {
		return false
	}
	var ace *windows.ACCESS_ALLOWED_ACE
	if windows.GetAce(dacl, 0, &ace) != nil {
		return false
	}
	return ace.Header.AceType == windows.ACCESS_ALLOWED_ACE_TYPE &&
		ace.Header.AceFlags == windows.OBJECT_INHERIT_ACE|windows.CONTAINER_INHERIT_ACE &&
		ace.Mask == fileAllAccess &&
		(*windows.SID)(unsafe.Pointer(&ace.SidStart)).Equals(me)
}

// finalPath is where an opened directory really is, with links and mapped
// drives resolved; tests replace it.
var finalPath = func(h windows.Handle) (string, error) {
	buf := make([]uint16, windows.MAX_LONG_PATH)
	n, err := windows.GetFinalPathNameByHandle(h, &buf[0], uint32(len(buf)), 0)
	if err != nil {
		return "", err
	}
	if n == 0 || int(n) >= len(buf) {
		return "", errors.New("no final path")
	}
	return windows.UTF16ToString(buf[:n]), nil
}

// onShare reports a final path on another machine's share.
func onShare(final string) bool {
	const unc = `\\?\UNC\`
	return len(final) >= len(unc) && strings.EqualFold(final[:len(unc)], unc)
}
