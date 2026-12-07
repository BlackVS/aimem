package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"testing"
	"time"
)

// TestWatchClientSeesTheClientEnd runs this test binary as a stand-in
// client (the parent) that starts a waiter-like child running
// watchClient. Killing the parent, as a killed client with no SessionEnd,
// makes the child see it gone and end.
func TestWatchClientSeesTheClientEnd(t *testing.T) {
	dir := t.TempDir()
	parent := exec.Command(os.Args[0], "-test.run=^TestWatchClientHelper$")
	parent.Env = append(os.Environ(), "AIMEM_TEST_WATCH=parent", "AIMEM_TEST_WATCH_DIR="+dir)
	if err := parent.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { parent.Process.Kill(); parent.Wait() })
	childPID := waitFile(t, filepath.Join(dir, "child"))
	waitFile(t, filepath.Join(dir, "watching"))
	if err := parent.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	parent.Wait()
	if got := waitFile(t, filepath.Join(dir, "gone")); got != "gone" {
		t.Fatalf("the child saw %q", got)
	}
	if pid, err := strconv.Atoi(childPID); err == nil {
		if p, err := os.FindProcess(pid); err == nil {
			p.Kill() // it has ended itself; this only cleans up a failure
		}
	}
}

// TestWatchClientHelper is the parent and the child of the test above; it
// does nothing in a plain test run.
func TestWatchClientHelper(t *testing.T) {
	dir := os.Getenv("AIMEM_TEST_WATCH_DIR")
	switch os.Getenv("AIMEM_TEST_WATCH") {
	case "parent":
		child := exec.Command(os.Args[0], "-test.run=^TestWatchClientHelper$")
		child.Env = append(os.Environ(), "AIMEM_TEST_WATCH=child")
		if err := child.Start(); err != nil {
			os.Exit(3)
		}
		os.WriteFile(filepath.Join(dir, "child"), []byte(strconv.Itoa(child.Process.Pid)), 0o600)
		time.Sleep(time.Minute)
		os.Exit(0)
	case "child":
		gone := watchClient()
		if gone == nil {
			os.WriteFile(filepath.Join(dir, "gone"), []byte("nil"), 0o600)
			os.Exit(0)
		}
		os.WriteFile(filepath.Join(dir, "watching"), []byte("yes"), 0o600)
		select {
		case <-gone:
			os.WriteFile(filepath.Join(dir, "gone"), []byte("gone"), 0o600)
		case <-time.After(time.Minute):
			os.WriteFile(filepath.Join(dir, "gone"), []byte("timeout"), 0o600)
		}
		os.Exit(0)
	}
}

func waitFile(t *testing.T, path string) string {
	t.Helper()
	// The deadline is read before each read of the file, so the read after
	// it has passed still counts: a pause of the test never ends it unread.
	deadline := time.Now().Add(20 * time.Second)
	for {
		expired := !time.Now().Before(deadline)
		if raw, err := os.ReadFile(path); err == nil && len(raw) > 0 {
			return string(raw)
		}
		if expired {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("no %s", filepath.Base(path))
	return ""
}
