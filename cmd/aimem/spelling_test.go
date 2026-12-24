package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"aimem/internal/store"
)

// An upgraded machine whose store holds a directory under the id of
// another spelling of its path: `aimem project-id` and the session's start
// name it until a person pins the project, and nothing is moved.
func TestProjectOfAnotherSpelling(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("one directory has several spellings on Windows only")
	}
	for name, c := range map[string]struct {
		base string
		pins bool // the id is one a project may be pinned to
	}{"a name that can be pinned": {"Proj", true}, "a name that cannot": {"_Proj", false}} {
		t.Run(name, func(t *testing.T) {
			top, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			dir, state := filepath.Join(top, "Team", c.base), filepath.Join(top, "state")
			if err := os.MkdirAll(dir, 0o700); err != nil {
				t.Fatal(err)
			}
			typed := strings.ToLower(dir)
			sum := sha256.Sum256([]byte("path:" + typed))
			earlier := strings.ToLower(c.base) + "-" + hex.EncodeToString(sum[:6])
			aimem := func(args ...string) (string, string) {
				t.Helper()
				out, errOut, err := runAimemEnv(t, typed, state, "", nil, args...)
				if err != nil {
					t.Fatalf("aimem %v: %v %s", args, err, errOut)
				}
				return out, errOut
			}
			atStart := func() string {
				t.Helper()
				out, _ := aimem("session-start")
				var v struct {
					HookSpecificOutput struct{ AdditionalContext string }
				}
				if err := json.Unmarshal([]byte(out), &v); err != nil {
					t.Fatalf("%v: %s", err, out)
				}
				return v.HookSpecificOutput.AdditionalContext
			}

			// No data under another id, and an empty directory of one: no line.
			if err := os.MkdirAll(filepath.Join(state, "projects", earlier), 0o700); err != nil {
				t.Fatal(err)
			}
			id, line := aimem("project-id")
			id = strings.TrimSpace(id)
			if id == earlier || line != "" || strings.Contains(atStart(), "another spelling") {
				t.Fatalf("id %s, line %q", id, line)
			}

			reg, err := store.NewRegistry(state)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := reg.Open(earlier); err != nil {
				t.Fatal(err)
			}
			reg.Close()
			want := "aimem: this directory is project " + id + ". This machine also holds data of it under " + earlier +
				": an earlier aimem made another id from another spelling of the path. Nothing was moved."
			if c.pins {
				want += " To choose, pin a project in this directory: `aimem wire . -p " + id + "` keeps this one and ends this notice." +
					" `aimem recall -p " + earlier + " -q TEXT` searches " + earlier + ", `aimem wire . -p " + earlier + "` goes back to it."
			} else {
				want += " `aimem recall -p " + earlier + " -q TEXT` searches " + earlier + "."
			}
			if out, line := aimem("project-id"); out != id+"\n" || line != want+"\n" {
				t.Fatalf("project-id: %q\n%s\nwant\n%s", out, line, want)
			}
			if got := atStart(); !strings.Contains(got, want) {
				t.Fatalf("session start:\n%s\nwant\n%s", got, want)
			}
			if !c.pins {
				return
			}
			for _, pin := range []string{id, earlier} {
				aimem("wire", ".", "-p", pin)
				if out, line := aimem("project-id"); out != pin+"\n" || line != "" {
					t.Errorf("pinned to %s: %q %q", pin, out, line)
				}
				if got := atStart(); strings.Contains(got, "another spelling") {
					t.Errorf("pinned to %s, the start still says:\n%s", pin, got)
				}
			}
			if !fileExists(filepath.Join(state, "projects", earlier, "journal.db")) {
				t.Error("the other project's store is gone")
			}
		})
	}
}

// Several other projects: up to three are named, each with its own
// commands. A store that is not there or cannot be read says nothing and
// fails nothing.
func TestSeveralOtherSpellings(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("one directory has several spellings on Windows only")
	}
	top, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(top, "Team", "Proj")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	idOf := func(path string) string {
		sum := sha256.Sum256([]byte("path:" + path))
		return filepath.Base(path) + "-" + hex.EncodeToString(sum[:6])
	}
	var ids []string
	for _, path := range []string{filepath.Join(top, "team", "Proj"), filepath.Join(top, "Team", "proj"), filepath.Join(top, "team", "proj"), strings.ToLower(dir)} {
		ids = append(ids, idOf(path))
	}
	for n := range len(ids) + 1 {
		state := t.TempDir()
		for _, id := range ids[:n] {
			if err := os.MkdirAll(filepath.Join(state, "projects", id), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(state, "projects", id, "journal.db"), nil, 0o600); err != nil {
				t.Fatal(err)
			}
		}
		out, line, err := runAimemEnv(t, dir, state, "", nil, "project-id")
		if err != nil || out != idOf(dir)+"\n" {
			t.Fatalf("%d: %v %q", n, err, out)
		}
		named := 0
		for _, id := range ids[:n] {
			search, back := strings.Contains(line, "`aimem recall -p "+id+" -q TEXT` searches "+id), strings.Contains(line, "`aimem wire . -p "+id+"` goes back to it")
			if search != back {
				t.Errorf("%d: %s has one command of two: %s", n, id, line)
			}
			if search {
				named++
			}
		}
		if named != min(n, 3) || strings.Contains(line, " (and 1 more)") != (n == 4) || (line == "") != (n == 0) {
			t.Errorf("%d other projects, %d named: %s", n, named, line)
		}
	}
	state := t.TempDir()
	if err := os.WriteFile(filepath.Join(state, "projects"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	for _, command := range []string{"project-id", "session-start"} {
		if out, errOut, err := runAimemEnv(t, dir, state, "", nil, command); err != nil || errOut != "" || strings.Contains(out, "another spelling") {
			t.Errorf("%s with a store that cannot be read: %v %q %s", command, err, errOut, out)
		}
	}
}
