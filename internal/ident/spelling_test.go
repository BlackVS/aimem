package ident

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

// asTyped is the id releases up to 0.32.0 made from a path, whose last name
// needs no change for the id.
func asTyped(path string) string {
	sum := sha256.Sum256([]byte("path:" + path))
	return filepath.Base(path) + "-" + hex.EncodeToString(sum[:6])
}

func idOf(t *testing.T, dir string) string {
	t.Helper()
	id, err := ProjectID(dir)
	if err != nil {
		t.Fatal(err)
	}
	return id
}

// tempDir is a temporary directory by its path as the disk spells it: a
// runner's TMP is a short name.
func tempDir(t *testing.T) string {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return dir
}

// Linux and macOS keep every id: a path is hashed as it is given, in its
// letter case and through a link.
func TestPathIDIsTheGivenPathElsewhere(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("on Windows the disk's spelling counts")
	}
	top := tempDir(t)
	mixed := mkdir(t, top, "Mixed", "Proj")
	link := filepath.Join(top, "link")
	if err := os.Symlink(filepath.Join(top, "Mixed"), link); err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{mixed, filepath.Join(link, "Proj"), filepath.Join(top, "mixed", "proj"), filepath.Join(top, "gone", "Proj")} {
		if got := idOf(t, dir); got != asTyped(dir) {
			t.Errorf("%s: %s, want %s", dir, got, asTyped(dir))
		}
	}
	if got := OtherSpellings(mixed, []string{asTyped(filepath.Join(top, "mixed", "Proj"))}); got != nil {
		t.Errorf("another directory's id is named: %v", got)
	}
}
