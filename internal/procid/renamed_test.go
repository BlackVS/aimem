package procid_test

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"aimem/internal/procid"
	"aimem/internal/procid/procidtest"
)

func TestMain(m *testing.M) {
	if procidtest.Main() {
		return
	}
	os.Exit(m.Run())
}

// A client that updates itself renames the file of its running program
// (Claude Code on Windows: claude.exe.old.<milliseconds>.<number>). A hook
// goes on finding the same client, whatever becomes of the file.
func TestClientWhoseFileIsRenamed(t *testing.T) {
	c := procidtest.Start(t, "claude")
	first := filepath.Base(c.File)
	steps := []struct {
		name string
		do   func()
	}{
		{"as started", func() {}},
		{"renamed as by the update", func() { c.Rename(first + ".old.1798085260303.37340") }},
		{"a new file in its place", func() {
			if err := os.WriteFile(filepath.Join(filepath.Dir(c.File), first), []byte("new"), 0o700); err != nil {
				t.Fatal(err)
			}
		}},
		{"renamed again, to an unrelated name", func() { c.Rename("zz.tmp") }},
	}
	if runtime.GOOS != "windows" { // Windows does not delete a running program's file
		steps = append(steps, struct {
			name string
			do   func()
		}{"deleted", func() {
			if err := os.Remove(c.File); err != nil {
				t.Fatal(err)
			}
		}})
	}
	for _, s := range steps {
		s.do()
		seen := c.Look()
		if seen.Client.PID != c.Process.PID || seen.Client.Start != c.Process.Start || seen.Host != "claude" {
			t.Errorf("%s: a hook sees %+v, want process %+v", s.name, seen, c.Process)
		}
		if !procid.SameClaude(seen.Client, c.Process, procid.Check) {
			t.Errorf("%s: %+v is not the client %+v", s.name, seen.Client, c.Process)
		}
	}
}

// Host reads the same name: a hook knows that it runs under Codex also
// after Codex's file was renamed.
func TestHostWhoseFileIsRenamed(t *testing.T) {
	c := procidtest.Start(t, "codex")
	c.Rename(filepath.Base(c.File) + ".old")
	if seen := c.Look(); seen.Host != "codex" || seen.Client != (procid.Process{}) {
		t.Fatalf("a hook sees %+v", seen)
	}
}

// The name is the one the program was started with: a process started from
// a file of another name is no client, before and after a rename to
// `claude`.
func TestAnotherProgramRenamedToClaude(t *testing.T) {
	c := procidtest.Start(t, "claude2")
	for range 2 {
		if seen := c.Look(); seen.Client != (procid.Process{}) || seen.Host != "claude2" {
			t.Fatalf("a hook sees %+v", seen)
		}
		c.Rename("claude" + filepath.Ext(c.File))
	}
}
