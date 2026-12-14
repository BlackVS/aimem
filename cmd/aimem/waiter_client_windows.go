//go:build windows

package main

import (
	"os"
	"strings"
	"unsafe"

	"golang.org/x/sys/windows"
)

// shells are the programs between the client and the waiter on Windows:
// Claude Code runs a hook's command through Git Bash, whose exec of a
// Windows program leaves a bash process waiting for it.
var shells = map[string]bool{"bash.exe": true, "sh.exe": true, "dash.exe": true, "cmd.exe": true}

// watchClient returns a channel closed when the client that ran the hook
// is gone: the nearest ancestor that is not a shell. Windows does not end
// a process whose parent ended, so the waiter watches the client itself.
// It returns nil (never closed) when the client cannot be found.
func watchClient() <-chan struct{} {
	pid, ok := clientPID()
	if !ok {
		return nil
	}
	h, err := windows.OpenProcess(windows.SYNCHRONIZE|windows.PROCESS_QUERY_LIMITED_INFORMATION, false, pid)
	if err != nil {
		return nil
	}
	// A process id is reused only after its process ended: a "client" that
	// started after this process is another program.
	if !startedBefore(h, windows.CurrentProcess()) {
		windows.CloseHandle(h)
		return nil
	}
	gone := make(chan struct{})
	go func() {
		defer quietOnPanic()
		windows.WaitForSingleObject(h, windows.INFINITE)
		windows.CloseHandle(h)
		close(gone)
	}()
	return gone
}

// clientPID walks up from the parent past the shells.
func clientPID() (uint32, bool) {
	snap, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPPROCESS, 0)
	if err != nil {
		return 0, false
	}
	defer windows.CloseHandle(snap)
	parent := map[uint32]uint32{}
	exe := map[uint32]string{}
	var pe windows.ProcessEntry32
	pe.Size = uint32(unsafe.Sizeof(pe))
	for err = windows.Process32First(snap, &pe); err == nil; err = windows.Process32Next(snap, &pe) {
		parent[pe.ProcessID] = pe.ParentProcessID
		exe[pe.ProcessID] = strings.ToLower(windows.UTF16ToString(pe.ExeFile[:]))
	}
	pid := uint32(os.Getppid())
	for range 8 {
		name, ok := exe[pid]
		if !ok {
			return 0, false // exited already
		}
		if !shells[name] {
			return pid, true
		}
		pid = parent[pid]
	}
	return 0, false
}

func startedBefore(a, b windows.Handle) bool {
	var ca, cb, x, k, u windows.Filetime
	if windows.GetProcessTimes(a, &ca, &x, &k, &u) != nil || windows.GetProcessTimes(b, &cb, &x, &k, &u) != nil {
		return false
	}
	return ca.Nanoseconds() <= cb.Nanoseconds()
}
