package wiring

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// The hook's guard runs the waiter only when the aimem on PATH has it: an
// older aimem ends the unknown command `waiter` with code 2 and its usage
// text, which as the hook's exit would wake the session.
func TestWaiterGuard(t *testing.T) {
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("no sh on PATH")
	}
	run := func(path string) int {
		t.Helper()
		cmd := exec.Command(sh, "-c", guardedWaiterCommand)
		cmd.Env = append(os.Environ(), "PATH="+path)
		err := cmd.Run()
		var ee *exec.ExitError
		switch {
		case err == nil:
			return 0
		case errors.As(err, &ee):
			return ee.ExitCode()
		}
		t.Fatal(err)
		return -1
	}
	for _, c := range []struct {
		name, script string
		want         int
	}{
		{"an aimem without the waiter", "echo usage >&2\nexit 2\n", 0},
		{"an aimem with the waiter, no wake", "[ \"$2\" = --supported ] && exit 0\nexit 0\n", 0},
		{"an aimem with the waiter, a wake", "[ \"$2\" = --supported ] && exit 0\necho woke >&2\nexit 2\n", 2},
	} {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "aimem"), []byte("#!/bin/sh\n"+c.script), 0o755); err != nil {
			t.Fatal(err)
		}
		if got := run(dir + string(os.PathListSeparator) + os.Getenv("PATH")); got != c.want {
			t.Errorf("%s: exit %d, want %d", c.name, got, c.want)
		}
	}
	if got := run(t.TempDir()); got != 0 {
		t.Errorf("no aimem: exit %d, want 0", got)
	}
}
