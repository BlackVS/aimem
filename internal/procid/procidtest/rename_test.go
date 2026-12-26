package procidtest

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"
)

func heldFile(t *testing.T) (from, to string, holder *os.File) {
	t.Helper()
	if runtime.GOOS != "windows" {
		t.Skip("an open file stops a rename on Windows only")
	}
	from = filepath.Join(t.TempDir(), "codex.exe")
	if err := os.WriteFile(from, []byte("x"), 0o700); err != nil {
		t.Fatal(err)
	}
	holder, err := os.Open(from)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { holder.Close() })
	return from, from + ".old", holder
}

// The file is held at the first two tries, and the rename succeeds once the
// holder lets go. Another process can hold it longer, so more tries are fine.
func TestRenameWaitsForTheHolder(t *testing.T) {
	from, to, holder := heldFile(t)
	waits := 0
	err := rename(from, to, retryUntil(t), func() {
		if waits++; waits == 2 {
			holder.Close()
		}
	})
	if err != nil || waits < 2 {
		t.Fatalf("%v after %d waits", err, waits)
	}
	if _, err := os.Stat(to); err != nil {
		t.Fatal(err)
	}
}

// A file that stays held fails with the rename's own error at the end.
func TestRenameGivesUpAtTheEnd(t *testing.T) {
	from, to, _ := heldFile(t)
	waits := 0
	err := rename(from, to, time.Now(), func() { waits++ })
	var link *os.LinkError
	if !errors.As(err, &link) || waits != 0 {
		t.Fatalf("%v after %d waits", err, waits)
	}
}

// Another error is not tried again.
func TestRenameTriesNoOtherErrorAgain(t *testing.T) {
	from := filepath.Join(t.TempDir(), "missing")
	err := rename(from, from+".old", time.Time{}, func() { t.Fatal("tried again") })
	if !errors.Is(err, fs.ErrNotExist) {
		t.Fatal(err)
	}
}
