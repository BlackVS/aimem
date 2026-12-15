package store

import (
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

// ErrMigrateRefused marks a migration that MigrateGate refused. A caller
// that must not run with part of its stores unopened (serve) stops on it.
var ErrMigrateRefused = errors.New("migration refused")

// MigrateGate, when set, is asked before an existing store is moved from an
// older schema to this binary's. A non-nil answer is returned instead of the
// migration, and the store is left as it was. The binary sets it for a build
// that is not a release; nothing else does, so a new store, a store at this
// binary's schema and every release behave as without it.
var MigrateGate func(path string, from, to int) error

// CurrentSchema is the project schema this binary writes.
const CurrentSchema = currentSchema

// PendingMigrations lists the project stores under root whose schema is older
// than this binary's, each with that schema. It opens every database
// read-only, so it creates and migrates nothing; a store it cannot read is
// returned as an error rather than skipped.
func PendingMigrations(root string) (map[string]int, error) {
	entries, err := os.ReadDir(filepath.Join(root, "projects"))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	pending := map[string]int{}
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		path := filepath.Join(root, "projects", e.Name(), "journal.db")
		if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
			continue
		}
		v, err := readSchema(path)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", path, err)
		}
		if v > 0 && v < currentSchema {
			pending[path] = v
		}
	}
	return pending, nil
}

// readSchema reads a store's schema without writing beside it. A read-only
// open of a WAL database leaves -wal and -shm files behind when none were
// there; with no -wal file the database file alone is the whole store, so
// it is read as immutable instead. A store some process has open has its
// -wal file, and the read-only open then adds nothing.
func readSchema(path string) (int, error) {
	mode := "mode=ro"
	if _, err := os.Stat(path + "-wal"); errors.Is(err, os.ErrNotExist) {
		mode = "mode=ro&immutable=1"
	}
	sdb, err := sql.Open("sqlite", "file:"+filepath.ToSlash(path)+"?"+mode+"&_pragma=busy_timeout(5000)")
	if err != nil {
		return 0, err
	}
	defer sdb.Close()
	var tables int
	if err := sdb.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name='meta'`).Scan(&tables); err != nil || tables == 0 {
		return 0, err
	}
	var v int
	err = sdb.QueryRow(`SELECT value FROM meta WHERE key='schema_version'`).Scan(&v)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	return v, err
}
