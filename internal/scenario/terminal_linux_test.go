//go:build scenario

package scenario

import (
	"io"
	"os"
	"os/exec"
	"strconv"
	"syscall"
	"testing"

	"golang.org/x/sys/unix"
)

// onTerminal gives cmd a session and a controlling terminal of its own, as
// a command in a person's terminal has. A CI job has no terminal, and there
// the suite stands in for the person. It is for the suite's own services
// only. The terminal is none of cmd's standard streams: its input stays
// empty and its output is captured as before. done ends the terminal, after
// cmd.
func onTerminal(cmd *exec.Cmd) (done func(), err error) {
	master, err := os.OpenFile("/dev/ptmx", os.O_RDWR|syscall.O_NOCTTY, 0)
	if err != nil {
		return nil, err
	}
	if err := unix.IoctlSetPointerInt(int(master.Fd()), unix.TIOCSPTLCK, 0); err != nil {
		master.Close()
		return nil, err
	}
	n, err := unix.IoctlGetInt(int(master.Fd()), unix.TIOCGPTN)
	if err != nil {
		master.Close()
		return nil, err
	}
	slave, err := os.OpenFile("/dev/pts/"+strconv.Itoa(n), os.O_RDWR|syscall.O_NOCTTY, 0)
	if err != nil {
		master.Close()
		return nil, err
	}
	go io.Copy(io.Discard, master)
	cmd.ExtraFiles = []*os.File{slave} // the command's descriptor 3
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true, Setctty: true, Ctty: 3}
	return func() { master.Close(); slave.Close() }, nil
}

// TestTerminalIsOnlyTheControllingOne: a command gets a controlling terminal
// from onTerminal and no terminal as a standard stream, so nothing that aimem
// decides by its input or output changes, nor a line ending of the output.
func TestTerminalIsOnlyTheControllingOne(t *testing.T) {
	const script = `for i in 0 1 2; do if [ -t $i ]; then echo "stream $i is a terminal"; fi; done; if (: </dev/tty) 2>/dev/null; then echo controlling; fi`
	cmd := exec.Command("sh", "-c", script)
	done, err := onTerminal(cmd)
	if err != nil {
		t.Fatal(err)
	}
	defer done()
	if out, err := cmd.CombinedOutput(); err != nil || string(out) != "controlling\n" {
		t.Errorf("with the helper: %q %v", out, err)
	}
	cmd = exec.Command("sh", "-c", script)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if out, err := cmd.CombinedOutput(); err != nil || len(out) != 0 {
		t.Errorf("without it: %q %v", out, err)
	}
}
