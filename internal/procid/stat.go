package procid

import (
	"strconv"
	"strings"
)

// parseStat reads the fields of a stat line after the command, which is in
// parentheses and may hold spaces and parentheses itself.
func parseStat(pid int64, s string, boot func() (string, bool)) (info, State) {
	open, end := strings.IndexByte(s, '('), strings.LastIndexByte(s, ')')
	if open < 0 || end < open {
		return info{}, Unknown
	}
	f := strings.Fields(s[end+1:])
	// f[0] is field 3 (the state), f[1] field 4 (the parent), f[19] field
	// 22 (the start time).
	if len(f) < 20 {
		return info{}, Unknown
	}
	if f[0] == "Z" || f[0] == "X" {
		return info{}, Gone
	}
	ppid, err1 := strconv.ParseInt(f[1], 10, 64)
	_, err2 := strconv.ParseUint(f[19], 10, 64)
	id, ok := boot()
	if err1 != nil || err2 != nil || !ok {
		return info{}, Unknown
	}
	return info{Process: Process{PID: pid, Start: id + ":" + f[19], Exe: s[open+1 : end]}, ppid: ppid}, Alive
}
