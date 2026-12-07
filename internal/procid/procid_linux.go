package procid

import (
	"errors"
	"io/fs"
	"os"
	"strconv"
	"strings"
)

// lookup reads /proc/PID/stat. The start time is the boot's id and the
// process's start in clock ticks since that boot, so a process from before
// a restart is never the same process.
func lookup(pid int64) (info, State) {
	raw, err := os.ReadFile("/proc/" + strconv.FormatInt(pid, 10) + "/stat")
	if errors.Is(err, fs.ErrNotExist) {
		return info{}, Gone
	}
	if err != nil {
		return info{}, Unknown
	}
	return parseStat(pid, string(raw), bootID)
}

func bootID() (string, bool) {
	b, err := os.ReadFile("/proc/sys/kernel/random/boot_id")
	if err != nil {
		return "", false
	}
	id := strings.TrimSpace(string(b))
	return id, id != ""
}
