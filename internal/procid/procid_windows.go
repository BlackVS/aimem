package procid

import (
	"errors"
	"strconv"
	"unsafe"

	"golang.org/x/sys/windows"
)

// stillActive is STILL_ACTIVE, the exit code of a process that runs.
const stillActive = 259

// lookup opens the process. Windows answers an id with no process by
// ERROR_INVALID_PARAMETER; a process that exited while a handle to it is
// open still opens, so its exit code is read too. The start time is the
// creation time. The program's name is the one it was started with, as on
// Linux and macOS: the image's path (QueryFullProcessImageName) follows a
// rename of the file, and Claude Code's update renames the file of a
// running client.
func lookup(pid int64) (info, State) {
	if pid > 0xFFFFFFFF {
		return info{}, Unknown
	}
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, uint32(pid))
	if errors.Is(err, windows.ERROR_INVALID_PARAMETER) {
		return info{}, Gone
	}
	if err != nil {
		return info{}, Unknown
	}
	defer windows.CloseHandle(h)
	var code uint32
	if windows.GetExitCodeProcess(h, &code) != nil {
		return info{}, Unknown
	}
	if code != stillActive {
		return info{}, Gone
	}
	var c, x, k, u windows.Filetime
	if windows.GetProcessTimes(h, &c, &x, &k, &u) != nil {
		return info{}, Unknown
	}
	ppid, exe, ok := snapshotEntry(uint32(pid))
	if !ok {
		return info{}, Unknown
	}
	return info{Process: Process{PID: pid, Start: strconv.FormatInt(c.Nanoseconds(), 10), Exe: exe}, ppid: int64(ppid)}, Alive
}

// snapshotEntry gives the parent and the program's name of a process from
// the system's snapshot.
func snapshotEntry(pid uint32) (ppid uint32, exe string, ok bool) {
	snap, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPPROCESS, 0)
	if err != nil {
		return 0, "", false
	}
	defer windows.CloseHandle(snap)
	var pe windows.ProcessEntry32
	pe.Size = uint32(unsafe.Sizeof(pe))
	for err = windows.Process32First(snap, &pe); err == nil; err = windows.Process32Next(snap, &pe) {
		if pe.ProcessID == pid {
			return pe.ParentProcessID, windows.UTF16ToString(pe.ExeFile[:]), true
		}
	}
	return 0, "", false
}
