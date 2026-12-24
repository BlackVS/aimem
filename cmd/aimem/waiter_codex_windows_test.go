package main

import (
	"errors"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"

	"aimem/internal/codexapp/codexapptest"
)

func mySID(t *testing.T) *windows.SID {
	t.Helper()
	u, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		t.Fatal(err)
	}
	return u.User.Sid
}

// mkdirCodex makes a directory as Codex makes its own, the owner named: a
// directory that an elevated process makes may belong to Administrators.
func mkdirCodex(path string) error {
	u, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return err
	}
	me := u.User.Sid.String()
	sd, err := windows.SecurityDescriptorFromString("O:" + me + "D:P(A;OICI;FA;;;" + me + ")")
	if err != nil {
		return err
	}
	name, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return err
	}
	sa := windows.SecurityAttributes{SecurityDescriptor: sd}
	sa.Length = uint32(unsafe.Sizeof(sa))
	return windows.CreateDirectory(name, &sa)
}

// codexDir makes <a new home>/app-server-control as Codex makes it, with a
// listening control socket in it, and answers the socket's path.
func codexDir(t *testing.T) string {
	t.Helper()
	home, err := os.MkdirTemp("", "cxs") // short: a socket's path has a limit
	if err != nil {
		t.Fatal(err)
	}
	sock := codexSocket(home)
	if err := mkdirCodex(filepath.Dir(sock)); err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		setDACL(t, filepath.Dir(sock), "D:P(A;OICI;FA;;;"+mySID(t).String()+")")
		ln.Close()
		if err := os.RemoveAll(home); err != nil {
			t.Error(err)
		}
	})
	return sock
}

func setDACL(t *testing.T, path, sddl string) {
	t.Helper()
	sd, err := windows.SecurityDescriptorFromString(sddl)
	if err != nil {
		t.Fatalf("%s: %v", sddl, err)
	}
	dacl, _, err := sd.DACL()
	if err != nil {
		t.Fatal(err)
	}
	info := windows.SECURITY_INFORMATION(windows.DACL_SECURITY_INFORMATION | windows.UNPROTECTED_DACL_SECURITY_INFORMATION)
	if strings.HasPrefix(sddl, "D:P") {
		info = windows.DACL_SECURITY_INFORMATION | windows.PROTECTED_DACL_SECURITY_INFORMATION
	}
	if err := windows.SetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, info, nil, nil, dacl, nil); err != nil {
		t.Fatalf("%s: %v", sddl, err)
	}
}

// keepDACL answers a function that puts path's entries back through a handle
// opened now: a list that denies its own reading cannot be opened later.
func keepDACL(t *testing.T, path string) func() {
	t.Helper()
	p, err := windows.UTF16PtrFromString(path)
	if err != nil {
		t.Fatal(err)
	}
	h, err := windows.CreateFile(p, windows.READ_CONTROL|windows.WRITE_DAC, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE,
		nil, windows.OPEN_EXISTING, windows.FILE_FLAG_BACKUP_SEMANTICS, 0)
	if err != nil {
		t.Fatal(err)
	}
	sd, err := windows.GetSecurityInfo(h, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		t.Fatal(err)
	}
	dacl, _, err := sd.DACL()
	if err != nil {
		t.Fatal(err)
	}
	return func() {
		defer windows.CloseHandle(h)
		if err := windows.SetSecurityInfo(h, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION, nil, nil, dacl, nil); err != nil {
			t.Error(err)
		}
	}
}

func junction(t *testing.T, link, target string) {
	t.Helper()
	if out, err := exec.Command("cmd", "/c", "mklink", "/J", link, target).CombinedOutput(); err != nil {
		t.Fatalf("mklink: %v %s", err, out)
	}
	t.Cleanup(func() { os.Remove(link) }) // the link alone, never what it names
}

// makeMine gives what stands at path itself, a link not followed, the
// entries of a good directory, so that only its kind can refuse it.
func makeMine(t *testing.T, path string) {
	t.Helper()
	sd, err := windows.SecurityDescriptorFromString("D:P(A;OICI;FA;;;" + mySID(t).String() + ")")
	if err != nil {
		t.Fatal(err)
	}
	dacl, _, err := sd.DACL()
	if err != nil {
		t.Fatal(err)
	}
	p, err := windows.UTF16PtrFromString(path)
	if err != nil {
		t.Fatal(err)
	}
	h, err := windows.CreateFile(p, windows.READ_CONTROL|windows.WRITE_DAC, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE,
		nil, windows.OPEN_EXISTING, windows.FILE_FLAG_BACKUP_SEMANTICS|windows.FILE_FLAG_OPEN_REPARSE_POINT, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer windows.CloseHandle(h)
	if err := windows.SetSecurityInfo(h, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION, nil, nil, dacl, nil); err != nil {
		t.Fatal(err)
	}
	if got, err := windows.GetSecurityInfo(h, windows.SE_FILE_OBJECT, windows.OWNER_SECURITY_INFORMATION|windows.DACL_SECURITY_INFORMATION); err != nil || !onlyMine(got, mySID(t)) {
		t.Logf("%s: its own entries do not read as a good directory's here (%v)", filepath.Base(path), err)
	}
}

func wantRefused(t *testing.T, sock, text string) {
	t.Helper()
	err := checkCodexSocket(sock)
	if err == nil {
		t.Fatal("passed")
	}
	if !strings.Contains(err.Error(), text) || strings.Contains(err.Error(), "S-1-") {
		t.Fatalf("%q, want %q and no SID", err, text)
	}
}

// The directory as Codex makes it passes, in each spelling of its path.
func TestCheckCodexSocketOwn(t *testing.T) {
	sock := codexDir(t)
	short := sock
	if p, err := windows.UTF16PtrFromString(filepath.Dir(filepath.Dir(sock))); err == nil {
		buf := make([]uint16, 300)
		if n, err := windows.GetShortPathName(p, &buf[0], 300); err == nil && n > 0 && n < 300 {
			short = codexSocket(windows.UTF16ToString(buf[:n]))
		}
	}
	for _, p := range []string{sock, filepath.ToSlash(sock), `\\?\` + sock, strings.ToUpper(sock), short} {
		if err := checkCodexSocket(p); err != nil {
			t.Errorf("%s: %v", p, err)
		}
	}
}

// Every other list of entries is refused, on the real directory.
func TestCheckCodexSocketEntries(t *testing.T) {
	me := mySID(t).String()
	for name, sddl := range map[string]string{
		"no list at all":               "D:NO_ACCESS_CONTROL",
		"an empty list":                "D:P",
		"not protected":                "D:(A;OICI;FA;;;" + me + ")",
		"a second entry for SYSTEM":    "D:P(A;OICI;FA;;;" + me + ")(A;OICI;FA;;;SY)",
		"a second entry, read for all": "D:P(A;OICI;FA;;;" + me + ")(A;OICI;FR;;;WD)",
		"a second entry, a deny":       "D:P(D;OICI;FW;;;WD)(A;OICI;FA;;;" + me + ")",
		"the entry twice":              "D:P(A;OICI;FA;;;" + me + ")(A;OICI;FR;;;" + me + ")",
		"another account's entry":      "D:P(A;OICI;FA;;;WD)",
		"a deny entry alone":           "D:P(D;OICI;FW;;;" + me + ")",
		"inherit-only":                 "D:P(A;OICIIO;FA;;;" + me + ")",
		"not inherited by files":       "D:P(A;CI;FA;;;" + me + ")",
		"not inherited by directories": "D:P(A;OI;FA;;;" + me + ")",
		"inherited one level only":     "D:P(A;OICINP;FA;;;" + me + ")",
		"modify, not full control":     "D:P(A;OICI;0x1301bf;;;" + me + ")",
		"a list that may not be read":  "D:P(D;;RC;;;OW)(A;OICI;FA;;;" + me + ")",
	} {
		t.Run(name, func(t *testing.T) {
			sock := codexDir(t)
			undo := keepDACL(t, filepath.Dir(sock))
			defer undo()
			setDACL(t, filepath.Dir(sock), sddl)
			wantRefused(t, sock, "is not this user's alone")
		})
	}
}

// The forms a test cannot give a real directory without a privilege: an
// owner that is another account, and full control spelled as a generic
// right, which the system rewrites when it stores it.
func TestCodexDirectoryOnlyMine(t *testing.T) {
	me := mySID(t)
	entry := "D:P(A;OICI;FA;;;" + me.String() + ")"
	for sddl, want := range map[string]bool{
		"O:" + me.String() + entry:                                  true,
		"O:" + me.String() + "D:P(D;OICI;FA;;;" + me.String() + ")": false,
		"O:SY" + entry:     false,
		"O:BA" + entry:     false,
		"O:WD" + entry:     false,
		entry:              false, // no owner
		"O:" + me.String(): false, // no list
		"O:" + me.String() + "D:(A;OICI;FA;;;" + me.String() + ")":  false, // not protected
		"O:" + me.String() + "D:P(A;OICI;GA;;;" + me.String() + ")": false,
	} {
		sd, err := windows.SecurityDescriptorFromString(sddl)
		if err != nil {
			t.Fatalf("%s: %v", sddl, err)
		}
		if got := onlyMine(sd, me); got != want {
			t.Errorf("%s: %v, want %v", sddl, got, want)
		}
	}
}

// A real directory of Administrators, where the account may give one away.
func TestCheckCodexSocketOwner(t *testing.T) {
	sock := codexDir(t)
	admins, err := windows.CreateWellKnownSid(windows.WinBuiltinAdministratorsSid)
	if err != nil {
		t.Fatal(err)
	}
	if err := windows.SetNamedSecurityInfo(filepath.Dir(sock), windows.SE_FILE_OBJECT, windows.OWNER_SECURITY_INFORMATION, admins, nil, nil, nil); err != nil {
		t.Skipf("this account cannot give a directory to Administrators (%v); TestCodexDirectoryOnlyMine stands for it", err)
	}
	wantRefused(t, sock, "is not this user's alone")
}

// What stands in the place of the directory or of the socket.
func TestCheckCodexSocketPlaces(t *testing.T) {
	good := codexDir(t)
	base := t.TempDir()
	home := func(name string) string {
		h := filepath.Join(base, name)
		if err := os.Mkdir(h, 0o700); err != nil {
			t.Fatal(err)
		}
		return h
	}
	private := func(h string) string {
		s := codexSocket(h)
		if err := mkdirCodex(filepath.Dir(s)); err != nil {
			t.Fatal(err)
		}
		return s
	}

	wantRefused(t, codexSocket(filepath.Join(base, "nowhere")), "no Codex control socket")
	wantRefused(t, codexSocket(home("nodir")), "no Codex control socket")
	wantRefused(t, private(home("nosocket")), "no Codex control socket")
	wantRefused(t, codexSocket("bad\x00home"), "no Codex control socket")

	s := private(home("plainfile"))
	if err := os.WriteFile(s, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	wantRefused(t, s, "is not a socket")
	s = private(home("linkedsocket"))
	junction(t, s, filepath.Dir(good))
	wantRefused(t, s, "is not a socket")
	s = private(home("symsocket"))
	if os.Symlink(good, s) == nil {
		wantRefused(t, s, "is not a socket")
	} else {
		t.Log("a symbolic link to a socket was not made here (no right to)")
	}

	h := home("filedir")
	if err := os.WriteFile(filepath.Join(h, "app-server-control"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	makeMine(t, filepath.Join(h, "app-server-control"))
	wantRefused(t, codexSocket(h), "is not this user's alone")

	// The directory itself a link to a good one: refused.
	h = home("linkeddir")
	junction(t, filepath.Join(h, "app-server-control"), filepath.Dir(good))
	makeMine(t, filepath.Join(h, "app-server-control"))
	wantRefused(t, codexSocket(h), "is not this user's alone")
	if os.Symlink(filepath.Dir(good), filepath.Join(home("symdir"), "app-server-control")) == nil {
		wantRefused(t, codexSocket(filepath.Join(base, "symdir")), "is not this user's alone")
	} else {
		t.Log("a symbolic link was not made here (no right to); the junction stands for it")
	}

	// The Codex home a link: followed, and the directory behind it decides.
	link := filepath.Join(base, "homelink")
	junction(t, link, filepath.Dir(filepath.Dir(good)))
	if err := checkCodexSocket(codexSocket(link)); err != nil {
		t.Errorf("a linked home: %v", err)
	}
	setDACL(t, filepath.Dir(good), "D:P(A;OICI;FA;;;"+mySID(t).String()+")(A;OICI;FA;;;SY)")
	wantRefused(t, codexSocket(link), "is not this user's alone")
	gone := home("gone")
	junction(t, filepath.Join(base, "deadlink"), gone)
	if err := os.Remove(gone); err != nil {
		t.Fatal(err)
	}
	wantRefused(t, codexSocket(filepath.Join(base, "deadlink")), "no Codex control socket")
}

// A directory on a share is refused whatever its entries say, and so is one
// whose real place cannot be read.
func TestCheckCodexSocketShare(t *testing.T) {
	sock := codexDir(t)
	old := finalPath
	t.Cleanup(func() { finalPath = old })
	for final, share := range map[string]bool{
		`\\?\UNC\server\share\h\app-server-control`: true,
		`\\?\unc\server\share\h\app-server-control`: true,
		`\\?\C:\UNC\h\app-server-control`:           false,
		`\\?\C:\h\app-server-control`:               false,
	} {
		finalPath = func(windows.Handle) (string, error) { return final, nil }
		if share {
			wantRefused(t, sock, "is on a share")
		} else if err := checkCodexSocket(sock); err != nil {
			t.Errorf("%s: %v", final, err)
		}
	}
	finalPath = func(windows.Handle) (string, error) { return "", errors.New("x") }
	wantRefused(t, sock, "is not this user's alone")

	finalPath = old
	vol := filepath.VolumeName(sock)
	remote := `\\localhost\` + strings.TrimSuffix(vol, ":") + `$` + strings.TrimPrefix(sock, vol)
	if _, err := os.Stat(filepath.Dir(remote)); err != nil {
		t.Log("a real share was not tested: this account cannot open the drive's share")
		return
	}
	wantRefused(t, remote, "is on a share")
}

// The home is cut from the transcript's path in the spellings Windows has.
func TestCodexHomeWindows(t *testing.T) {
	env := func(k string) string { return map[string]string{"CODEX_HOME": `D:\ch`}[k] }
	for in, want := range map[string]string{
		`C:\Users\u\.codex\sessions\2026\12\24\r.jsonl`:  `C:\Users\u\.codex`,
		`C:/Users/u/.codex/sessions/2026/12/24/r.jsonl`:  `C:\Users\u\.codex`,
		`\\?\C:\Users\u\.codex\sessions\2026\r.jsonl`:    `\\?\C:\Users\u\.codex`,
		`C:\Users\LONGNA~1\.codex\sessions\2026\r.jsonl`: `C:\Users\LONGNA~1\.codex`,
		`C:\sessions\u\.codex\sessions\2026\r.jsonl`:     `C:\sessions\u\.codex`,
		`\\server\share\.codex\sessions\2026\r.jsonl`:    `\\server\share\.codex`,
		"": `D:\ch`,
	} {
		if got := codexHome(in, env); got != want {
			t.Errorf("%q: %q, want %q", in, got, want)
		}
	}
}

// The whole way with the real check: a waiter armed at a turn's end wakes
// the idle session with a turn on a real socket in a directory as Codex
// makes it.
func TestCodexWaiterWithTheRealCheck(t *testing.T) {
	c := newCodexWorld(t)
	home, err := os.MkdirTemp("", "cxr")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(home) })
	sock := codexSocket(home)
	if err := mkdirCodex(filepath.Dir(sock)); err != nil {
		t.Fatal(err)
	}
	c.home, c.fake = home, codexapptest.NewAt(t, sock)
	env := c.stop()
	env.checkSocket = checkCodexSocket
	ch := armedCodex(env)
	c.armedAt("S1", "")
	time.Sleep(testSettle)
	c.mail(true, "wake text")
	a := waitFor(t, ch)
	if !a.wake || a.target == nil {
		t.Fatalf("no wake: %+v", a)
	}
	codexWake(env, a.target)
	if !slices.Contains(c.fake.Methods(), "turn/start") {
		t.Fatal("no turn was started")
	}
}
