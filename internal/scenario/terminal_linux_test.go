//go:build scenario

package scenario

import (
	"io"
	"os"
	"os/exec"
	"strconv"
	"syscall"

	"golang.org/x/sys/unix"
)

// onTerminal gives cmd a session and a controlling terminal of its own, as
// a command in a person's terminal has. A CI job has no terminal, and there
// the suite stands in for the person. It is for the suite's own services
// only. cmd's standard input stays empty; done ends the terminal, after cmd.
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
