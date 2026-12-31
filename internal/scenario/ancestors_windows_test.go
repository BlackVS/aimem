//go:build scenario

package scenario

import (
	"os"
	"unsafe"

	"golang.org/x/sys/windows"
)

// ancestors are the executables' names of the processes above this one, as
// far as they still run.
func ancestors() []string {
	snap, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPPROCESS, 0)
	if err != nil {
		return nil
	}
	defer windows.CloseHandle(snap)
	type process struct {
		parent uint32
		name   string
	}
	all := map[uint32]process{}
	e := windows.ProcessEntry32{Size: uint32(unsafe.Sizeof(windows.ProcessEntry32{}))}
	for err := windows.Process32First(snap, &e); err == nil; err = windows.Process32Next(snap, &e) {
		all[e.ProcessID] = process{e.ParentProcessID, windows.UTF16ToString(e.ExeFile[:])}
	}
	var out []string
	for id := all[uint32(os.Getpid())].parent; len(out) < 64; {
		p, ok := all[id]
		if !ok || id == 0 {
			break
		}
		out, id = append(out, p.name), p.parent
	}
	return out
}
