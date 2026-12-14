package waitstate

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"sync/atomic"
	"testing"
	"time"

	"aimem/internal/filelock"
	"aimem/internal/privatefile"
)

func TestUpdateReadRemove(t *testing.T) {
	root := t.TempDir()
	if _, ok, err := Read(root, "S1"); ok || err != nil {
		t.Fatalf("before any write: %v %v", ok, err)
	}
	at := time.Now().UTC().Truncate(time.Millisecond)
	if err := Update(root, "S1", time.Second, func(s *State, ok bool) bool {
		if ok {
			t.Fatal("a first write found a file")
		}
		s.Turn, s.TurnAt = Idle, at
		return true
	}); err != nil {
		t.Fatal(err)
	}
	// fn returning false writes nothing.
	if err := Update(root, "S1", time.Second, func(s *State, ok bool) bool {
		s.Turn = Running
		return false
	}); err != nil {
		t.Fatal(err)
	}
	s, ok, err := Read(root, "S1")
	if err != nil || !ok || s.Turn != Idle || !s.TurnAt.Equal(at) || s.Token != "" {
		t.Fatalf("%+v %v %v", s, ok, err)
	}
	if err := Remove(root, "S1", time.Second); err != nil {
		t.Fatal(err)
	}
	if err := Remove(root, "S1", time.Second); err != nil {
		t.Fatalf("a second remove: %v", err)
	}
	if _, ok, _ := Read(root, "S1"); ok {
		t.Fatal("removed file still read")
	}
}

// The directory and every file are the current user's alone.
func TestOwnerOnly(t *testing.T) {
	root := t.TempDir()
	if err := Update(root, "S1", time.Second, func(s *State, _ bool) bool { s.Turn = Idle; return true }); err != nil {
		t.Fatal(err)
	}
	if err := privatefile.Check(Path(root, "S1")); err != nil {
		t.Fatalf("the state file: %v", err)
	}
	if runtime.GOOS != "windows" {
		fi, err := os.Stat(Dir(root))
		if err != nil || fi.Mode().Perm() != 0o700 {
			t.Fatalf("the directory: %v %v", fi.Mode(), err)
		}
	} else {
		// Protected (P), one entry: the current user, inherited by files
		// and directories created inside.
		if dacl, want := dirDACL(t, Dir(root)); dacl != want {
			t.Fatalf("the directory's DACL: %s, want %s", dacl, want)
		}
	}
}

// Session ids with characters a file name cannot hold, or "." and "..",
// each get their own file inside the directory.
func TestPathOfAnySession(t *testing.T) {
	root := t.TempDir()
	seen := map[string]bool{}
	for _, id := range []string{".", "..", "a:b", "A", "a"} {
		p := Path(root, id)
		if filepath.Dir(p) != Dir(root) || seen[p] {
			t.Fatalf("%q: %s", id, p)
		}
		seen[p] = true
	}
}

// A damaged file is an error to Read (the waiter ends quietly) and is
// replaced by the next Update.
func TestDamagedFile(t *testing.T) {
	root := t.TempDir()
	if err := Update(root, "S1", time.Second, func(s *State, _ bool) bool { s.Turn = Idle; return true }); err != nil {
		t.Fatal(err)
	}
	for _, bad := range [][]byte{[]byte("{"), make([]byte, maxFile+10)} {
		if err := os.WriteFile(Path(root, "S1"), bad, 0o600); err != nil {
			t.Fatal(err)
		}
		if _, _, err := Read(root, "S1"); !errors.Is(err, ErrDamaged) {
			t.Fatalf("damaged read: %v", err)
		}
		if err := Update(root, "S1", time.Second, func(s *State, ok bool) bool {
			if ok {
				t.Fatal("a damaged file counted as a state")
			}
			s.Turn = Running
			return true
		}); err != nil {
			t.Fatal(err)
		}
		if s, ok, err := Read(root, "S1"); err != nil || !ok || s.Turn != Running {
			t.Fatalf("after the repair: %+v %v %v", s, ok, err)
		}
	}
}

// hangGuard ends a test that hangs; nothing a test compares is as long.
const hangGuard = 2 * time.Minute

// The lock is waited for at most the given time.
func TestLockWait(t *testing.T) {
	root := t.TempDir()
	if err := Update(root, "S1", time.Second, func(*State, bool) bool { return false }); err != nil {
		t.Fatal(err)
	}
	lf, err := os.OpenFile(filepath.Join(Dir(root), ".lock"), os.O_RDWR, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer lf.Close()
	if ok, err := filelock.TryLock(lf); !ok || err != nil {
		t.Fatalf("lock: %v %v", ok, err)
	}
	// The wait ends while the lock is still held: an Update that waited on
	// would answer only after the guard.
	done := make(chan error, 1)
	go func() {
		done <- Update(root, "S1", 100*time.Millisecond, func(*State, bool) bool { t.Error("ran without the lock"); return false })
	}()
	select {
	case err = <-done:
	case <-time.After(hangGuard):
		t.Fatalf("the wait for the lock did not end within %s", hangGuard)
	}
	if !errors.Is(err, errBusy) {
		t.Fatal(err)
	}
	filelock.Unlock(lf)
}

// A read and a write in parallel never meet (Q1): on Windows an open
// during a rename fails or finds no file, and a rename fails while the file
// is open, unless both hold the directory's lock.
func TestReadDuringReplace(t *testing.T) {
	root := t.TempDir()
	if err := Update(root, "S1", time.Second, func(s *State, _ bool) bool { s.Turn = Idle; return true }); err != nil {
		t.Fatal(err)
	}
	// Both sides run until each has made 100 calls, so they overlap however
	// the machine schedules them, and each waits for the lock as long as
	// the other holds it: a side the machine paused holding the lock makes
	// the other wait, never fail. The guard ends a test that hangs.
	old := ReadWait
	ReadWait = hangGuard
	t.Cleanup(func() { ReadWait = old })
	guard := time.Now().Add(hangGuard)
	var nReads, nWrites atomic.Int32
	running := func() bool {
		return (nReads.Load() < 100 || nWrites.Load() < 100) && time.Now().Before(guard)
	}
	var readErrs, missing, writeErrs, reads, writes int
	var firstRead, firstWrite error
	done := make(chan struct{})
	go func() {
		defer close(done)
		for i := 0; running(); i++ {
			turn := map[bool]string{true: Idle, false: Running}[i%2 == 0]
			err := Update(root, "S1", hangGuard, func(s *State, _ bool) bool { s.Turn = turn; return true })
			writes++
			nWrites.Add(1)
			if err != nil {
				writeErrs++
				if firstWrite == nil {
					firstWrite = err
				}
			}
		}
	}()
	for running() {
		_, ok, err := Read(root, "S1")
		reads++
		nReads.Add(1)
		switch {
		case err != nil:
			readErrs++
			if firstRead == nil {
				firstRead = err
			}
		case !ok:
			missing++
		}
	}
	<-done
	t.Logf("reads %d, writes %d", reads, writes)
	if readErrs+missing+writeErrs != 0 || reads < 100 || writes < 100 {
		t.Fatalf("reads %d: %d errors (%v), %d missing; writes %d: %d errors (%v)", reads, readErrs, firstRead, missing, writes, writeErrs, firstWrite)
	}
}

// A temporary file left by a write killed before its rename is removed
// once as old as a stale state file; a fresh one, a live write's, stays.
func TestPruneTemporaryFiles(t *testing.T) {
	root := t.TempDir()
	if err := Update(root, "S1", time.Second, func(s *State, _ bool) bool { s.Turn = Idle; return true }); err != nil {
		t.Fatal(err)
	}
	old := filepath.Join(Dir(root), "a.json.old.tmp")
	fresh := filepath.Join(Dir(root), "a.json.fresh.tmp")
	for _, p := range []string{old, fresh} {
		if err := os.WriteFile(p, []byte("{"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	stale := time.Now().Add(-49 * time.Hour)
	if err := os.Chtimes(old, stale, stale); err != nil {
		t.Fatal(err)
	}
	if err := Prune(root, time.Now().Add(-48*time.Hour), time.Second); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(old); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("the old temporary file was kept")
	}
	if _, err := os.Stat(fresh); err != nil {
		t.Fatal("a fresh temporary file was removed")
	}
	if _, ok, _ := Read(root, "S1"); !ok {
		t.Fatal("a live session's file was removed")
	}
}

func TestPrune(t *testing.T) {
	root := t.TempDir()
	for _, id := range []string{"old", "new"} {
		if err := Update(root, id, time.Second, func(s *State, _ bool) bool { s.Turn = Idle; return true }); err != nil {
			t.Fatal(err)
		}
	}
	old := time.Now().Add(-49 * time.Hour)
	if err := os.Chtimes(Path(root, "old"), old, old); err != nil {
		t.Fatal(err)
	}
	if err := Prune(root, time.Now().Add(-48*time.Hour), time.Second); err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := Read(root, "old"); ok {
		t.Fatal("the stale file was kept")
	}
	if _, ok, _ := Read(root, "new"); !ok {
		t.Fatal("a fresh file was removed")
	}
	if _, err := os.Stat(filepath.Join(Dir(root), ".lock")); err != nil {
		t.Fatalf("the lock file: %v", err)
	}
}
