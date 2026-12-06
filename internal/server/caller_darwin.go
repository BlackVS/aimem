//go:build darwin

package server

import (
	"bytes"
	"encoding/binary"
	"errors"
	"net"
	"path/filepath"

	"golang.org/x/sys/unix"
)

type osProcs struct{}

// ancestorsOnly is false: macOS gives all three signs.
const ancestorsOnly = false

// peerPID is LOCAL_PEERPID: the process that connected.
func (osProcs) peerPID(c net.Conn) (int, error) {
	uc, ok := c.(*net.UnixConn)
	if !ok {
		return 0, errNoPeer
	}
	rc, err := uc.SyscallConn()
	if err != nil {
		return 0, err
	}
	var pid int
	var perr error
	if err := rc.Control(func(fd uintptr) {
		pid, perr = unix.GetsockoptInt(int(fd), unix.SOL_LOCAL, unix.LOCAL_PEERPID)
	}); err != nil {
		return 0, err
	}
	return pid, perr
}

// nodev is the kinfo_proc terminal of a process without one.
const nodev = -1

// read takes the owner, ppid, controlling terminal and comm from
// kern.proc.pid, and the executable's path and the environment from
// kern.procargs2.
func (osProcs) read(pid int, env bool, uid int) (proc, error) {
	kp, err := unix.SysctlKinfoProc("kern.proc.pid", pid)
	if err != nil {
		return proc{}, err
	}
	if int(kp.Proc.P_pid) != pid {
		return proc{}, errors.New("no such process")
	}
	p := proc{ppid: int(kp.Eproc.Ppid), uid: int(kp.Eproc.Ucred.Uid), tty: kp.Eproc.Tdev != nodev}
	if uid >= 0 && p.uid != uid {
		return p, nil
	}
	p.names = []string{unix.ByteSliceToString(kp.Proc.P_comm[:])}
	args, err := unix.SysctlRaw("kern.procargs2", pid)
	if err != nil {
		return proc{}, err
	}
	exe, envs, err := parseProcargs(args)
	if err != nil {
		return proc{}, err
	}
	p.names = append(p.names, filepath.Base(exe))
	if env {
		p.env = envs
	}
	return p, nil
}

// parseProcargs reads kern.procargs2: argc as a 32-bit integer, the
// executable's path, NUL padding, argc arguments, then the environment up
// to an empty string.
func parseProcargs(b []byte) (exe string, env []string, err error) {
	if len(b) < 4 {
		return "", nil, errors.New("short procargs")
	}
	argc := int(binary.LittleEndian.Uint32(b))
	rest := b[4:]
	i := bytes.IndexByte(rest, 0)
	if i < 0 {
		return "", nil, errors.New("unreadable procargs")
	}
	exe, rest = string(rest[:i]), rest[i:]
	for len(rest) > 0 && rest[0] == 0 {
		rest = rest[1:]
	}
	parts := bytes.Split(rest, []byte{0})
	if len(parts) < argc {
		return "", nil, errors.New("short procargs")
	}
	for _, kv := range parts[argc:] {
		if len(kv) == 0 {
			break
		}
		env = append(env, string(kv))
	}
	return exe, env, nil
}
