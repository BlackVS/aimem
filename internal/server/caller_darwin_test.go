//go:build darwin

package server

import (
	"encoding/binary"
	"os"
	"path/filepath"
	"testing"
)

func TestParseProcargs(t *testing.T) {
	b := binary.LittleEndian.AppendUint32(nil, 2)
	b = append(b, "/usr/local/bin/claude\x00\x00\x00\x00claude\x00--x\x00CLAUDECODE=1\x00HOME=/h\x00\x00junk"...)
	exe, env, err := parseProcargs(b)
	if err != nil || exe != "/usr/local/bin/claude" || len(env) != 2 || env[0] != "CLAUDECODE=1" || env[1] != "HOME=/h" {
		t.Fatalf("%q %q %v", exe, env, err)
	}
	for _, bad := range [][]byte{nil, {1, 0, 0}, binary.LittleEndian.AppendUint32(nil, 9)} {
		if _, _, err := parseProcargs(bad); err == nil {
			t.Errorf("%q: no error", bad)
		}
	}
}

// TestReadOwnProcessDarwin: the reader names this process and reads its
// parent and environment.
func TestReadOwnProcessDarwin(t *testing.T) {
	p, err := osProcs{}.read(os.Getpid(), true, -1)
	if err != nil {
		t.Fatal(err)
	}
	exe, _ := os.Executable()
	if p.ppid != os.Getppid() || p.uid != os.Getuid() || len(p.names) != 2 || p.names[1] != filepath.Base(exe) || len(p.env) == 0 {
		t.Fatalf("read: ppid %d uid %d names %q, %d environment entries", p.ppid, p.uid, p.names, len(p.env))
	}
}
