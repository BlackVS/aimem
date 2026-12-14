//go:build windows

package server

import (
	"errors"
	"net"
	"unsafe"

	"golang.org/x/sys/windows"
)

// ancestorsOnly: Windows gives the calling process and its ancestors, but
// no documented way to read another process's environment or whether it
// has a console, so the guard rests on the ancestor sign alone here (the
// owner's decision of 2026-12-06). The stated limit: a scheduler's task and
// ssh without a terminal are carried out on Windows.
const ancestorsOnly = true

// sioAfUnixGetPeerPid is SIO_AF_UNIX_GETPEERPID, _WSAIOR(IOC_VENDOR, 256)
// in afunix.h; golang.org/x/sys does not define it.
const sioAfUnixGetPeerPid = 0x58000100

type osProcs struct{}

// peerPID asks the AF_UNIX socket for the process that connected.
func (osProcs) peerPID(c net.Conn) (int, error) {
	uc, ok := c.(*net.UnixConn)
	if !ok {
		return 0, errNoPeer
	}
	rc, err := uc.SyscallConn()
	if err != nil {
		return 0, err
	}
	var pid uint32
	var ierr error
	if err := rc.Control(func(fd uintptr) {
		var n uint32
		ierr = windows.WSAIoctl(windows.Handle(fd), sioAfUnixGetPeerPid, nil, 0, (*byte)(unsafe.Pointer(&pid)), uint32(unsafe.Sizeof(pid)), &n, nil, 0)
	}); err != nil {
		return 0, err
	}
	return int(pid), ierr
}

// read finds the process in a snapshot of all processes, which names every
// process whatever its account, and takes its parent and executable name
// from there. A process missing from the snapshot has exited: for an
// ancestor that ends the walk (Windows does not reparent a process whose
// parent exited). Its start time, where the process can be opened, lets
// the walk stop at a "parent" that started after its child (a reused id).
func (osProcs) read(pid int, _ bool, _ int) (proc, error) {
	snap, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPPROCESS, 0)
	if err != nil {
		return proc{}, err
	}
	defer windows.CloseHandle(snap)
	var pe windows.ProcessEntry32
	pe.Size = uint32(unsafe.Sizeof(pe))
	for err = windows.Process32First(snap, &pe); err == nil; err = windows.Process32Next(snap, &pe) {
		if int(pe.ProcessID) != pid {
			continue
		}
		p := proc{ppid: int(pe.ParentProcessID), tty: true, names: []string{windows.UTF16ToString(pe.ExeFile[:])}}
		if h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, uint32(pid)); err == nil {
			var created, exited, kernel, user windows.Filetime
			if windows.GetProcessTimes(h, &created, &exited, &kernel, &user) == nil {
				p.start = created.Nanoseconds()
			}
			windows.CloseHandle(h)
		}
		return p, nil
	}
	// Only the end of the list shows that the process is not there; any
	// other error is a process the service could not read.
	if errors.Is(err, windows.ERROR_NO_MORE_FILES) {
		return proc{}, errExited
	}
	return proc{}, err
}
