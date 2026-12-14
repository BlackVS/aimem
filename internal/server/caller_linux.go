//go:build linux

package server

import (
	"bytes"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"

	"golang.org/x/sys/unix"
)

// procRoot is /proc; a test of this package points it at a fixture.
var procRoot = "/proc"

type osProcs struct{}

// ancestorsOnly is false: Linux gives all three signs.
const ancestorsOnly = false

// peerPID is SO_PEERCRED's pid: the process that connected, as the
// service's pid namespace sees it (0 when it cannot see it).
func (osProcs) peerPID(c net.Conn) (int, error) {
	uc, ok := c.(*net.UnixConn)
	if !ok {
		return 0, errNoPeer
	}
	rc, err := uc.SyscallConn()
	if err != nil {
		return 0, err
	}
	var cred *unix.Ucred
	var cerr error
	if err := rc.Control(func(fd uintptr) {
		cred, cerr = unix.GetsockoptUcred(int(fd), unix.SOL_SOCKET, unix.SO_PEERCRED)
	}); err != nil {
		return 0, err
	}
	if cerr != nil {
		return 0, cerr
	}
	return int(cred.Pid), nil
}

// read takes the owner from /proc/<pid>, ppid, comm and the controlling
// terminal (tty_nr) from /proc/<pid>/stat, the executable from
// /proc/<pid>/exe and the environment from /proc/<pid>/environ. comm is
// readable for every process; the executable's link may not be (a process
// that is not dumpable), and then comm alone names it.
func (osProcs) read(pid int, env bool, uid int) (proc, error) {
	dir := filepath.Join(procRoot, strconv.Itoa(pid))
	fi, err := os.Stat(dir)
	if err != nil {
		return proc{}, err
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return proc{}, errors.New("no owner")
	}
	p := proc{uid: int(st.Uid)}
	b, err := os.ReadFile(filepath.Join(dir, "stat"))
	if err != nil {
		return proc{}, err
	}
	comm, ppid, tty, err := parseStat(b)
	if err != nil {
		return proc{}, err
	}
	p.ppid, p.tty = ppid, tty != 0
	if uid >= 0 && p.uid != uid {
		return p, nil
	}
	p.names = []string{comm}
	if exe, err := os.Readlink(filepath.Join(dir, "exe")); err == nil {
		p.names = append(p.names, filepath.Base(strings.TrimSuffix(exe, " (deleted)")))
	}
	if env {
		b, err := os.ReadFile(filepath.Join(dir, "environ"))
		if err != nil {
			return proc{}, err
		}
		for _, kv := range bytes.Split(b, []byte{0}) {
			if len(kv) > 0 {
				p.env = append(p.env, string(kv))
			}
		}
	}
	return p, nil
}

// parseStat reads comm, ppid and tty_nr from /proc/<pid>/stat. comm is in
// parentheses and may hold spaces and parentheses itself, so the fields
// after it are counted from the last ')'.
func parseStat(b []byte) (comm string, ppid, tty int, err error) {
	s := string(b)
	i, j := strings.IndexByte(s, '('), strings.LastIndexByte(s, ')')
	if i < 0 || j < i {
		return "", 0, 0, errors.New("unreadable stat")
	}
	f := strings.Fields(s[j+1:])
	if len(f) < 5 {
		return "", 0, 0, errors.New("short stat")
	}
	if ppid, err = strconv.Atoi(f[1]); err != nil {
		return "", 0, 0, fmt.Errorf("stat ppid: %w", err)
	}
	if tty, err = strconv.Atoi(f[4]); err != nil {
		return "", 0, 0, fmt.Errorf("stat tty_nr: %w", err)
	}
	return s[i+1 : j], ppid, tty, nil
}
