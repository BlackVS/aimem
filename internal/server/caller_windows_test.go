//go:build windows

package server

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// childStdin: Windows has no controlling terminal the guard reads.
func childStdin(*testing.T, *exec.Cmd, bool) func() { return func() {} }

// clientExe is the file name a copy of the test binary takes to stand in
// for a client's executable.
const clientExe = "claude.exe"

// TestReadOwnProcessWindows: the snapshot names this process, its parent
// and its start time; a process that is not there reads as exited.
func TestReadOwnProcessWindows(t *testing.T) {
	p, err := osProcs{}.read(os.Getpid(), true, -1)
	exe, _ := os.Executable()
	if err != nil || p.ppid != os.Getppid() || len(p.names) != 1 || p.names[0] != filepath.Base(exe) || p.start == 0 {
		t.Fatalf("read %+v %v", p, err)
	}
	if _, err := (osProcs{}).read(0x7ffffff0, false, -1); err != errExited {
		t.Fatalf("a missing process: %v", err)
	}
}
