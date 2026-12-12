package adapter

import (
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// The record of a recorded checkout that is missing is kept, with the time
// it was first found missing, until DocAbsentKeep has passed on the
// records' clock.
func TestDocRecordOfAMissingCheckoutIsKeptForDocAbsentKeep(t *testing.T) {
	root, dir := t.TempDir(), t.TempDir()
	now := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	docNow = func() time.Time { return now }
	t.Cleanup(func() { docNow = time.Now })
	d := normDirKeepCase(dir)
	saveRecord(root, "p", docRecord{Dir: d, Docs: map[string]docState{"D": {Rev: 3, Hash: "h"}}})
	if err := os.RemoveAll(dir); err != nil {
		t.Fatal(err)
	}
	c := NewClient(root)
	kept := func() (docRecord, bool) {
		return readRecordFile(recordPath(root, "p", d))
	}

	if dirs := c.docDirs("p", true); len(dirs) != 0 {
		t.Fatalf("the missing checkout was walked: %v", dirs)
	}
	rec, ok := kept()
	if !ok || rec.Absent != now.Format(time.RFC3339) || rec.Docs["D"].Rev != 3 {
		t.Fatalf("first found missing: %+v %v", rec, ok)
	}
	start := now
	now = start.Add(29 * 24 * time.Hour)
	c.docDirs("p", true)
	if rec, ok := kept(); !ok || rec.Docs["D"].Rev != 3 {
		t.Fatalf("dropped after 29 days missing: %+v %v", rec, ok)
	}
	now = start.Add(30*24*time.Hour + time.Minute)
	c.docDirs("p", true)
	if _, ok := kept(); ok {
		t.Fatal("kept after 30 days missing")
	}
}

// A writer that loaded the record before another writer changed one of
// its documents writes back only its own change.
func TestDocRecordSaveWritesBackOnlyItsOwnChanges(t *testing.T) {
	root, dir := t.TempDir(), t.TempDir()
	saveRecord(root, "p", docRecord{Dir: normDirKeepCase(dir), Docs: map[string]docState{
		"A": {Rev: 1, Hash: "a1"}, "B": {Rev: 1, Hash: "b1"}}})
	slow := loadRecord(root, "p", dir) // a checkpoint, about to wait on the hub
	other := loadRecord(root, "p", dir)
	other.Docs["A"] = docState{Rev: 2, Hash: "a2", Markers: true}
	saveRecord(root, "p", other)
	st := slow.Docs["A"]
	st.noteUnpublished("x")
	slow.Docs["A"] = st
	slow.Docs["B"] = docState{Rev: 5, Hash: "b5"}
	saveRecord(root, "p", slow)
	got := loadRecord(root, "p", dir)
	if got.Docs["A"] != (docState{Rev: 2, Hash: "a2", Markers: true}) {
		t.Fatalf("the other writer's change was undone: %+v", got.Docs["A"])
	}
	if got.Docs["B"] != (docState{Rev: 5, Hash: "b5"}) {
		t.Fatalf("this writer's own change was lost: %+v", got.Docs["B"])
	}
}

// A document name only builds a file name under the state directory when
// it matches the hub's pattern, whatever a hub or a command line gives.
func TestDocNamesNeverLeaveTheDocsyncDirectory(t *testing.T) {
	root := t.TempDir()
	c := NewClient(root)
	for _, n := range []string{"../x", `..\x`, "C:x", "a/b", "..", ".", "", "x y", "SESSION-STATE/../x"} {
		if p := previewPath(root, "p", t.TempDir(), n); p != "" {
			t.Errorf("preview path for %q: %s", n, p)
		}
		if p, err := c.DocSaveReplaced("p", n, []byte("t")); err == nil {
			t.Errorf("saved %q at %s", n, p)
		}
	}
	p, err := c.DocSaveReplaced("p", "SESSION-STATE", []byte("t"))
	if err != nil || filepath.Dir(p) != filepath.Join(root, "docsync", "p", "saved") {
		t.Fatalf("a valid name: %s %v", p, err)
	}
	filepath.WalkDir(root, func(path string, e fs.DirEntry, err error) error {
		if err == nil && !e.IsDir() && !strings.HasPrefix(path, filepath.Join(root, "docsync", "p")) {
			t.Errorf("a file outside the project's docsync directory: %s", path)
		}
		return nil
	})
}

// A legacy record whose replacement could not be written stays, with its
// base, for the next run.
func TestDocLegacyRecordKeptWhenTheNewOneFails(t *testing.T) {
	root, dir := t.TempDir(), t.TempDir()
	os.MkdirAll(filepath.Join(root, "docsync"), 0o700)
	os.WriteFile(legacyPath(root, "p"), []byte(`{"D":{"rev":7,"hash":"h7"}}`), 0o600)
	os.WriteFile(legacyDirPath(root, "p"), []byte(dir+"\n"), 0o600)
	blocker := recordPath(root, "p", dir) + ".tmp"
	os.MkdirAll(blocker, 0o700) // the new record's write fails
	migrateLegacy(root, "p", func(string) bool { return true })
	if _, err := os.Stat(legacyPath(root, "p")); err != nil {
		t.Fatal("the legacy record was removed although its replacement was not written")
	}
	os.Remove(blocker)
	migrateLegacy(root, "p", func(string) bool { return true })
	if got := loadRecord(root, "p", dir).Docs["D"]; got.Rev != 7 || got.Hash != "h7" {
		t.Fatalf("the retried migration: %+v", got)
	}
	if _, err := os.Stat(legacyPath(root, "p")); err == nil {
		t.Fatal("the legacy record stayed after the migration")
	}
}
