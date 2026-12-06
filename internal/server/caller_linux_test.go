//go:build linux

package server

import (
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"syscall"
	"testing"

	"golang.org/x/sys/unix"
)

func TestParseStat(t *testing.T) {
	comm, ppid, tty, err := parseStat([]byte("4321 (a (b) c) S 99 4321 4321 34817 4321 4194560 0"))
	if err != nil || comm != "a (b) c" || ppid != 99 || tty != 34817 {
		t.Fatalf("got %q %d %d %v", comm, ppid, tty, err)
	}
	for _, bad := range []string{"", "12 (x S 1", "12 (x) S", "12 (x) S y 1 1 0"} {
		if _, _, _, err := parseStat([]byte(bad)); err == nil {
			t.Errorf("%q: no error", bad)
		}
	}
}

// TestReadOwnProcess: the reader names this process and reads its parent
// and the environment it was started with (/proc/<pid>/environ is the
// environment at exec, so a variable set later is not in it).
func TestReadOwnProcess(t *testing.T) {
	p, err := osProcs{}.read(os.Getpid(), true, -1)
	if err != nil {
		t.Fatal(err)
	}
	exe, _ := os.Executable()
	if p.ppid != os.Getppid() || p.uid != os.Getuid() || len(p.names) != 2 || p.names[1] != filepath.Base(exe) {
		t.Fatalf("read: ppid %d uid %d names %q, %d environment entries", p.ppid, p.uid, p.names, len(p.env))
	}
	if !containsEnv(p.env, "PATH="+os.Getenv("PATH")) {
		t.Fatalf("environment not read: %d entries", len(p.env))
	}
	q, err := osProcs{}.read(1, false, os.Getuid())
	if err != nil || (q.uid != os.Getuid() && q.names != nil) {
		t.Fatalf("another account's process: %+v %v", q, err)
	}
}

func containsEnv(env []string, kv string) bool {
	for _, e := range env {
		if e == kv {
			return true
		}
	}
	return false
}

// childStdin makes the child's terminal: with tty, a new pseudo-terminal
// as its controlling terminal; without, none (a new session, no stdin).
func childStdin(t *testing.T, cmd *exec.Cmd, tty bool) func() {
	t.Helper()
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if !tty {
		return func() {}
	}
	master, slave := openPTY(t)
	go io.Copy(io.Discard, master)
	cmd.Stdin = slave
	cmd.SysProcAttr.Setctty = true
	cmd.SysProcAttr.Ctty = 0
	return func() { master.Close(); slave.Close() }
}

// clientExe is the file name a copy of the test binary takes to stand in
// for a client's executable.
const clientExe = "claude"

// openPTY opens a pseudo-terminal pair without a dependency.
func openPTY(t *testing.T) (*os.File, *os.File) {
	t.Helper()
	master, err := os.OpenFile("/dev/ptmx", os.O_RDWR|syscall.O_NOCTTY, 0)
	if err != nil {
		skipOutsideCI(t, fmt.Sprintf("no pseudo-terminals: %v", err))
	}
	if err := unix.IoctlSetPointerInt(int(master.Fd()), unix.TIOCSPTLCK, 0); err != nil {
		t.Fatal(err)
	}
	n, err := unix.IoctlGetInt(int(master.Fd()), unix.TIOCGPTN)
	if err != nil {
		t.Fatal(err)
	}
	slave, err := os.OpenFile("/dev/pts/"+strconv.Itoa(n), os.O_RDWR|syscall.O_NOCTTY, 0)
	if err != nil {
		t.Fatal(err)
	}
	return master, slave
}
