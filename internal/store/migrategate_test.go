package store

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

// olderStore leaves proj-a one schema behind this binary's (step 29 undone,
// as TestSchema29AddsTaskSize does) and returns its root and path.
func olderStore(t *testing.T) (string, string) {
	t.Helper()
	r, db := taskDB(t)
	if _, err := db.sql.Exec(`ALTER TABLE tasks DROP COLUMN size; UPDATE meta SET value='28' WHERE key='schema_version'`); err != nil {
		t.Fatal(err)
	}
	root, path := r.Root(), db.path
	r.Close()
	return root, path
}

// MigrateGate is asked before an older store is migrated, with the store's
// path and both schemas; its refusal leaves the store at its schema, and
// without it the store migrates as before.
func TestMigrateGateRefusesOlderStore(t *testing.T) {
	root, path := olderStore(t)
	refusal := errors.New("refused")
	var asked []any
	MigrateGate = func(p string, from, to int) error {
		asked = append(asked, p, from, to)
		return refusal
	}
	t.Cleanup(func() { MigrateGate = nil })
	pending, err := PendingMigrations(root)
	if err != nil || len(pending) != 1 || pending[path] != 28 {
		t.Fatalf("pending %v %v", pending, err)
	}
	r, err := NewRegistry(root)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.Open("proj-a"); !errors.Is(err, refusal) {
		t.Fatalf("open: %v", err)
	}
	r.Close()
	if len(asked) != 3 || asked[0] != path || asked[1] != 28 || asked[2] != currentSchema {
		t.Fatalf("asked %v", asked)
	}
	if v, err := readSchema(path); err != nil || v != 28 {
		t.Fatalf("schema after refusal %d %v", v, err)
	}

	// A new store and a store at this schema never ask the gate.
	asked = nil
	r, _ = NewRegistry(root)
	if _, err := r.Open("proj-new"); err != nil {
		t.Fatal(err)
	}
	r.Close()
	r, _ = NewRegistry(root)
	if _, err := r.Open("proj-new"); err != nil || asked != nil {
		t.Fatalf("current store: %v, asked %v", err, asked)
	}
	r.Close()

	MigrateGate = nil
	r, _ = NewRegistry(root)
	defer r.Close()
	db, err := r.Open("proj-a")
	if err != nil {
		t.Fatal(err)
	}
	if v, _ := db.GetMeta("schema_version"); v != "29" {
		t.Fatalf("schema %s", v)
	}
	if pending, err := PendingMigrations(root); err != nil || len(pending) != 0 {
		t.Fatalf("pending after migration %v %v", pending, err)
	}
}

// PendingMigrations reads every store without writing beside it, and an
// empty root has none.
func TestPendingMigrationsWritesNothing(t *testing.T) {
	if p, err := PendingMigrations(t.TempDir()); err != nil || len(p) != 0 {
		t.Fatalf("empty root: %v %v", p, err)
	}
	root, path := olderStore(t)
	for _, aux := range []string{"-wal", "-shm"} {
		os.Remove(path + aux)
	}
	before, _ := os.ReadDir(filepath.Dir(path))
	if _, err := PendingMigrations(root); err != nil {
		t.Fatal(err)
	}
	after, _ := os.ReadDir(filepath.Dir(path))
	if len(after) != len(before) {
		t.Fatalf("files beside the store: %d -> %d", len(before), len(after))
	}
}
