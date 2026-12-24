package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"aimem/internal/ident"
)

// spellingsShown bounds the projects otherSpellingLine names.
const spellingsShown = 3

// otherSpellingLine names the projects this machine's store holds for dir
// under an id that an earlier release made from another spelling of its
// path, and how to choose one. It is "" when there is none, and once the
// directory pins its project. It reads the names of the local stores only
// and asks no hub; a store that cannot be read holds none.
func otherSpellingLine(dir string) string {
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
	line := fmt.Sprintf("aimem: this directory is project %s. This machine also holds data of it under %s%s: an earlier aimem made another id from another spelling of the path. Nothing was moved.",
		id, strings.Join(others, ", "), more)
	pins := ident.CheckProjectName(id) == nil
	if pins {
		line += fmt.Sprintf(" To choose, pin a project in this directory: `aimem wire . -p %s` keeps this one and ends this notice.", id)
	}
	for _, o := range others {
		line += fmt.Sprintf(" `aimem recall -p %s -q TEXT` searches %s", o, o)
		if pins {
			line += fmt.Sprintf(", `aimem wire . -p %s` goes back to it", o)
		}
		line += "."
	}
	return line
}

// otherSpellingNotice is otherSpellingLine for a session's start.
func otherSpellingNotice() string {
	if line := otherSpellingLine("."); line != "" {
		return "\n\n" + line
	}
	return ""
}
