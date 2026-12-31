//go:build scenario && !windows

package scenario

import (
	"os"
	"os/exec"
	"strconv"
	"strings"
)

// ancestors are the commands' names of the processes above this one, as far
// as they still run.
func ancestors() []string {
	var out []string
	for id := os.Getppid(); id > 0 && len(out) < 64; {
		b, err := exec.Command("ps", "-o", "ppid=,comm=", "-p", strconv.Itoa(id)).Output()
		parent, name, ok := strings.Cut(strings.TrimSpace(string(b)), " ")
		if err != nil || !ok {
			break
		}
		out = append(out, strings.TrimSpace(name))
		if id, err = strconv.Atoi(parent); err != nil {
			break
		}
	}
	return out
}
