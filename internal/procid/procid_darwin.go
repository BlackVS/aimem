package procid

import (
	"strconv"

	"golang.org/x/sys/unix"
)

// sZomb is SZOMB of <sys/proc.h>: a process that exited and was not yet
// reaped.
const sZomb = 5

// lookup reads kern.proc.pid.PID. The kernel answers an id with no process
// by an empty list.
func lookup(pid int64) (info, State) {
	list, err := unix.SysctlKinfoProcSlice("kern.proc.pid", int(pid))
	if err != nil || len(list) > 1 {
		return info{}, Unknown
	}
	if len(list) == 0 {
		return info{}, Gone
	}
	k := list[0]
	if int64(k.Proc.P_pid) != pid {
		return info{}, Unknown
	}
	if k.Proc.P_stat == sZomb {
		return info{}, Gone
	}
	t := k.Proc.P_starttime
	start := strconv.FormatInt(int64(t.Sec), 10) + "." + strconv.FormatInt(int64(t.Usec), 10)
	return info{Process: Process{PID: pid, Start: start, Exe: unix.ByteSliceToString(k.Proc.P_comm[:])}, ppid: int64(k.Eproc.Ppid)}, Alive
}
