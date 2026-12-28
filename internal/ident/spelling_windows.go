package ident

import (
	"strings"

	"golang.org/x/sys/windows"
)

// spelled is the absolute path abs as the disk spells it: the drive letter
// in upper case, each name in its own letter case and in its long form,
// without the \\?\ prefix. Windows takes many spellings for one directory,
// and an id made from the path must not depend on the one that was typed.
//
// Links stay as they are, as on Linux: a path through a junction or a
// substituted drive is a path of its own. The case is asked for, never
// folded, because Windows can hold two directories that differ only in it.
//
// drive is false for a path without a drive letter (a share), which comes
// back as it is. So does each name that Windows does not report: one that
// does not exist, or one below a directory that may not be listed.
func spelled(abs string) (path string, drive bool) {
	const prefix = `\\?\`
	p := strings.TrimPrefix(abs, prefix)
	if len(p) < 3 || p[1] != ':' || p[2] != '\\' {
		return abs, false
	}
	out := strings.ToUpper(p[:1]) + `:\`
	for i, name := range strings.Split(strings.Trim(p[3:], `\`), `\`) {
		if i > 0 {
			out += `\`
		}
		out += diskName(prefix+out, name)
	}
	return out, true
}

// diskName is the name of the entry of dir that name names, as the disk
// spells it, or name when there is no answer.
func diskName(dir, name string) string {
	if name == "" || strings.ContainsAny(name, `*?<>"`) { // FindFirstFile's wildcards
		return name
	}
	u, err := windows.UTF16PtrFromString(dir + name)
	if err != nil {
		return name
	}
	var d windows.Win32finddata
	h, err := windows.FindFirstFile(u, &d)
	if err != nil {
		return name
	}
	windows.FindClose(h)
	return windows.UTF16ToString(d.FileName[:])
}
