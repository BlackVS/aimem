package main

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"

	"aimem/internal/ident"
)

// spellingsShown bounds the projects otherSpellingLine names.
const spellingsShown = 3

// otherSpellingLine names the projects this machine's store holds for dir
// under an id that an earlier release made from another spelling of its
// path, and how to choose one. It is "" when there is none, and once the
// directory pins its project. It reads the names of the local stores only
// and asks no hub; a store that cannot be read holds none. The pin commands
// act on the current directory, so the line names the one to pin where that
// is another.
func otherSpellingLine(dir string) string {
	if runtime.GOOS != "windows" {
		return "" // a path has one spelling there
	}
	projects := filepath.Join(stateRoot(), "projects")
	entries, _ := os.ReadDir(projects)
	var ids []string
	for _, e := range entries {
		if fileExists(filepath.Join(projects, e.Name(), "journal.db")) {
			ids = append(ids, e.Name())
		}
	}
	others := ident.OtherSpellings(dir, ids)
	if len(others) == 0 {
		return ""
	}
	id, err := ident.ProjectID(dir)
	if err != nil {
		return ""
	}
	more := ""
	if n := len(others) - spellingsShown; n > 0 {
		others, more = others[:spellingsShown], fmt.Sprintf(" (and %d more)", n)
	}
	what, where, there := "this directory", "this directory", ""
	if pin, here := governing(dir); !here {
		what, where, there = "the directory "+pin, "that directory, not in the current one", " there"
	}
	line := fmt.Sprintf("aimem: %s is project %s. This machine also holds data of it under %s%s: an earlier aimem made another id from another spelling of the path. Nothing was moved.",
		what, id, strings.Join(others, ", "), more)
	pins := func(id string) bool { return ident.CheckProjectName(id) == nil }
	switch {
	case pins(id):
		line += fmt.Sprintf(" To choose, pin a project in %s: `aimem wire . -p %s`%s keeps this one and ends this notice.", where, id, there)
	case slices.ContainsFunc(others, pins):
		line += fmt.Sprintf(" To choose, pin a project in %s.", where)
	}
	for _, o := range others {
		line += fmt.Sprintf(" `aimem recall -p %s -q TEXT` searches %s", o, o)
		if pins(o) {
			line += fmt.Sprintf(", `aimem wire . -p %s`%s goes back to it", o, there)
		}
		line += "."
	}
	return line
}

// governing is the directory whose .aimem.json pins the project of dir, and
// whether it is the current one.
func governing(dir string) (path string, here bool) {
	path = ident.ProjectDir(dir)
	if abs, err := filepath.Abs(path); err == nil {
		path = abs
	}
	pin, err := os.Stat(path)
	if err != nil {
		return path, false
	}
	cwd, err := os.Stat(".")
	return path, err == nil && os.SameFile(pin, cwd)
}

// otherSpellingNotice is otherSpellingLine for a session's start.
func otherSpellingNotice() string {
	if line := otherSpellingLine("."); line != "" {
		return "\n\n" + line
	}
	return ""
}
