package msgstore

import (
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// version8 writes a messages database at the released schema 8 under
// root, by the released migrations 1 to 8 (which this change leaves as
// they were), with one name, its claim held, its waking setting and its
// history: the rows the rebuild of version 9 must keep.
func version8(t *testing.T, root, file string) string {
	t.Helper()
	dir := Dir(root)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, file)
	uri, err := fileURI(path)
	if err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", uri+"?_pragma=foreign_keys(ON)")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	tx, err := db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	for i, m := range []func(*sql.Tx) error{migrate1, migrate2, migrate3, migrate4, migrate5, migrate6, migrate7, migrate8} {
		if err := m(tx); err != nil {
			t.Fatalf("migration %d: %v", i+1, err)
		}
	}
	for _, q := range []string{
		`INSERT INTO names VALUES('arch','local','osuser','codex','host','/co','the architect','active','` + Digest("k1") + `',1,'t0','t0')`,
		`INSERT INTO claims(name, holder, generation, claimed_at, holder_pid, holder_start, holder_exe, released_by, released_at) VALUES('arch','sess-1',3,'t1',0,'','','','')`,
		`INSERT INTO wake_settings VALUES('arch',1,20,'t2','operator')`,
		`INSERT INTO name_events(name, at, actor, action, detail) VALUES('arch','t0','operator','registered','client codex')`,
		`PRAGMA user_version = 8`,
	} {
		if _, err := tx.Exec(q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	return path
}

// fileState reads a database file's version and the rows the rebuild must
// keep, through a connection of its own.
func fileState(t *testing.T, path string) (int, string) {
	t.Helper()
	uri, err := fileURI(path)
	if err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", uri+"?mode=ro")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var v int
	if err := db.QueryRow(`PRAGMA user_version`).Scan(&v); err != nil {
		t.Fatal(err)
	}
	var rows []string
	for _, q := range []string{
		`SELECT name||'|'||registry||'|'||owner||'|'||client||'|'||state||'|'||key_digest||'|'||key_generation FROM names ORDER BY name`,
		`SELECT name||'|'||holder||'|'||generation FROM claims ORDER BY name`,
		`SELECT name||'|'||enabled||'|'||per_hour FROM wake_settings ORDER BY name`,
		`SELECT name||'|'||action FROM name_events ORDER BY id`,
	} {
		r, err := db.Query(q)
		if err != nil {
			t.Fatal(err)
		}
		for r.Next() {
			var s string
			if err := r.Scan(&s); err != nil {
				t.Fatal(err)
			}
			rows = append(rows, s)
		}
		r.Close()
	}
	return v, strings.Join(rows, "\n")
}

func TestMigrate9FromReleasedSchemaKeepsRowsAndReferences(t *testing.T) {
	root := t.TempDir()
	path := version8(t, root, localFile)
	_, before := fileState(t, path)
	s, err := Open(root)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	v, after := fileState(t, path)
	if v != schemaVersion {
		t.Fatalf("version %d after the open, want %d", v, schemaVersion)
	}
	if after != before {
		t.Fatalf("rows changed by the rebuild:\nbefore:\n%s\nafter:\n%s", before, after)
	}
	// The references point at names, and nothing is left of the
	// temporary table.
	var schema string
	if err := s.db.QueryRow(`SELECT group_concat(sql, ';') FROM sqlite_schema WHERE sql IS NOT NULL`).Scan(&schema); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(schema, "names_v9") {
		t.Fatalf("the schema still names the temporary table:\n%s", schema)
	}
	for _, table := range []string{"claims", "wake_settings"} {
		var parent string
		if err := s.db.QueryRow(`SELECT "table" FROM pragma_foreign_key_list(?)`, table).Scan(&parent); err != nil {
			t.Fatal(err)
		}
		if parent != "names" {
			t.Fatalf("%s refers to %q, want names", table, parent)
		}
	}
	if !strings.Contains(schema, "CHECK(registry IN ('local','hub'))") {
		t.Fatalf("the registry check is not widened:\n%s", schema)
	}
	// The connection is back with its foreign keys on, and they hold.
	var fk int
	if err := s.db.QueryRow(`PRAGMA foreign_keys`).Scan(&fk); err != nil || fk != 1 {
		t.Fatalf("foreign_keys = %d (%v) after the migration, want 1", fk, err)
	}
	if _, err := s.db.Exec(`INSERT INTO claims(name, holder, generation, claimed_at) VALUES('nobody','',0,'')`); err == nil {
		t.Fatal("a claim of no name was accepted after the migration")
	}
	// The local name is read as before.
	n, err := s.Get("arch")
	if err != nil || n.Holder != "sess-1" || n.Claim != 3 || n.Address != "local:arch" {
		t.Fatalf("the migrated name reads %+v, %v", n, err)
	}
}

func TestMigrate9StopBeforeCommitLeavesVersion8(t *testing.T) {
	root := t.TempDir()
	path := version8(t, root, localFile)
	_, before := fileState(t, path)
	beforeMigrateCommit = func() error { return errors.New("stopped before the commit") }
	_, err := Open(root)
	beforeMigrateCommit = nil
	if err == nil || !strings.Contains(err.Error(), "stopped before the commit") {
		t.Fatalf("open = %v, want the stop", err)
	}
	v, after := fileState(t, path)
	if v != 8 || after != before {
		t.Fatalf("after a stop the file is at %d with rows\n%s\nwant 8 with\n%s", v, after, before)
	}
	s, err := Open(root)
	if err != nil {
		t.Fatalf("the next open: %v", err)
	}
	s.Close()
	if v, after := fileState(t, path); v != schemaVersion || after != before {
		t.Fatalf("the next open left %d with rows\n%s", v, after)
	}
}

// TestMigrateEveryExitTurnsTheKeysOn stops the migration by an error and
// by a panic, and reads the pooled connection's foreign keys after each.
func TestMigrateEveryExitTurnsTheKeysOn(t *testing.T) {
	for _, stop := range []string{"error", "panic"} {
		t.Run(stop, func(t *testing.T) {
			root := t.TempDir()
			path := version8(t, root, localFile)
			uri, err := fileURI(path)
			if err != nil {
				t.Fatal(err)
			}
			db, err := sql.Open("sqlite", uri+"?_txlock=immediate&_pragma=busy_timeout(5000)&_pragma=foreign_keys(ON)")
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			db.SetMaxOpenConns(1)
			s := &Store{db: db, registry: RegistryLocal}
			beforeMigrateCommit = func() error {
				if stop == "panic" {
					panic("stopped")
				}
				return errors.New("stopped")
			}
			defer func() { beforeMigrateCommit = nil }()
			func() {
				defer func() { recover() }()
				if err := s.migrate(); err == nil {
					t.Error("the migration did not stop")
				}
			}()
			var fk int
			if err := db.QueryRow(`PRAGMA foreign_keys`).Scan(&fk); err != nil || fk != 1 {
				t.Fatalf("foreign_keys = %d (%v) after a stop by %s, want 1", fk, err, stop)
			}
			if v, _ := fileState(t, path); v != 8 {
				t.Fatalf("version %d after a stop by %s, want 8", v, stop)
			}
		})
	}
}

func TestMigrate9RefusesAStoreThatAlreadyBreaksAReference(t *testing.T) {
	root := t.TempDir()
	path := version8(t, root, localFile)
	uri, _ := fileURI(path)
	db, err := sql.Open("sqlite", uri+"?_pragma=foreign_keys(OFF)")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO claims(name, holder, generation, claimed_at) VALUES('ghost','',0,'')`); err != nil {
		t.Fatal(err)
	}
	db.Close()
	_, before := fileState(t, path)
	_, err = Open(root)
	if err == nil || !strings.Contains(err.Error(), "refers to a row that is not there") || !strings.Contains(err.Error(), "stays at version 8") {
		t.Fatalf("open = %v, want the refusal naming the broken reference", err)
	}
	if v, after := fileState(t, path); v != 8 || after != before {
		t.Fatalf("a refused store is at %d with rows\n%s", v, after)
	}
}

// TestMigrate9TwoOpensAtOnce opens one version 8 file from two stores at
// once, each with its own connection as two processes have: both open, and
// the rebuild runs once.
func TestMigrate9TwoOpensAtOnce(t *testing.T) {
	root := t.TempDir()
	path := version8(t, root, localFile)
	_, before := fileState(t, path)
	var mu sync.Mutex
	rebuilds := 0
	beforeMigrateCommit = func() error {
		mu.Lock()
		rebuilds++
		mu.Unlock()
		return nil
	}
	defer func() { beforeMigrateCommit = nil }()
	var wg sync.WaitGroup
	errs := make([]error, 2)
	for i := range errs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			s, err := Open(root)
			if err == nil {
				s.Close()
			}
			errs[i] = err
		}()
	}
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			t.Fatalf("open %d: %v", i, err)
		}
	}
	if rebuilds != 1 {
		t.Fatalf("the migration ran %d times, want once", rebuilds)
	}
	if v, after := fileState(t, path); v != schemaVersion || after != before {
		t.Fatalf("after two opens the file is at %d with rows\n%s", v, after)
	}
}

func TestPendingMigrationHub(t *testing.T) {
	root := t.TempDir()
	if v, err := PendingMigrationHub(root); err != nil || v != 0 {
		t.Fatalf("no hub.db: pending %d, %v; want 0", v, err)
	}
	if _, err := os.Stat(HubPath(root)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the check created hub.db: %v", err)
	}
	version8(t, root, hubFile)
	if v, err := PendingMigrationHub(root); err != nil || v != 8 {
		t.Fatalf("hub.db at 8: pending %d, %v; want 8", v, err)
	}
	if v, err := PendingMigration(root); err != nil || v != 0 {
		t.Fatalf("messages.db absent: pending %d, %v; the hub file must not be read for it", v, err)
	}
	// The gate covers hub.db: a refusal leaves the file at its version.
	MigrateGate = func(path string, from, to int) error {
		return errors.New("refused " + filepath.Base(path))
	}
	defer func() { MigrateGate = nil }()
	if _, err := OpenHub(root); err == nil || !strings.Contains(err.Error(), "refused hub.db") {
		t.Fatalf("OpenHub under the gate = %v, want its refusal naming hub.db", err)
	}
	if v, err := PendingMigrationHub(root); err != nil || v != 8 {
		t.Fatalf("after the gate's refusal hub.db is pending %d, %v; want 8", v, err)
	}
}
