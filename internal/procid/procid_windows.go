package procid

import (
	"errors"
	"strconv"
	"strings"
	"unsafe"

	"golang.org/x/sys/windows"
)

// stillActive is STILL_ACTIVE, the exit code of a process that runs.
const stillActive = 259

// lookup opens the process. Windows answers an id with no process by
// ERROR_INVALID_PARAMETER; a process that exited while a handle to it is
// open still opens, so its exit code is read too. The start time is the
// creation time.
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
	buf := make([]uint16, windows.MAX_LONG_PATH)
	n := uint32(len(buf))
	if windows.QueryFullProcessImageName(h, 0, &buf[0], &n) != nil {
		return info{}, Unknown
	}
	exe := windows.UTF16ToString(buf[:n])
	ppid, ok := parentOf(uint32(pid))
	if !ok {
		return info{}, Unknown
	}
	return info{Process: Process{PID: pid, Start: strconv.FormatInt(c.Nanoseconds(), 10), Exe: exe[strings.LastIndexByte(exe, '\\')+1:]}, ppid: int64(ppid)}, Alive
}

func parentOf(pid uint32) (uint32, bool) {
	snap, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPPROCESS, 0)
	if err != nil {
		return 0, false
	}
	defer windows.CloseHandle(snap)
	var pe windows.ProcessEntry32
	pe.Size = uint32(unsafe.Sizeof(pe))
	for err = windows.Process32First(snap, &pe); err == nil; err = windows.Process32Next(snap, &pe) {
		if pe.ProcessID == pid {
			return pe.ParentProcessID, true
		}
	}
	return 0, false
}
