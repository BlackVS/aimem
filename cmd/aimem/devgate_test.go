package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"io/fs"
	"net"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"aimem/internal/access"
	"aimem/internal/msgstore"
	"aimem/internal/store"
)

const oldProject = "proj-old"

type aimemRun struct {
	code           int
	stdout, stderr string
}

// childEnv is the environment of a child aimem: this process's without
// any AIMEM_ or home variable, then the state root, a short socket path
// and a home of the test's own, then extra.
func childEnv(t *testing.T, root, sock, ver string, extra ...string) []string {
	t.Helper()
	return childEnvHome(t, t.TempDir(), root, sock, ver, extra...)
}

// childEnvHome is childEnv with the child's home given, so a test can put
// an environment file there.
func childEnvHome(t *testing.T, home, root, sock, ver string, extra ...string) []string {
	t.Helper()
	var env []string
	for _, kv := range os.Environ() {
		k, _, _ := strings.Cut(kv, "=")
		switch {
		case strings.HasPrefix(strings.ToUpper(k), "AIMEM_"),
			strings.HasPrefix(strings.ToUpper(k), "XDG_"),
			strings.EqualFold(k, "HOME"), strings.EqualFold(k, "USERPROFILE"):
			continue
		}
		env = append(env, kv)
	}
	env = append(env, "AIMEM_TEST_MAIN=1", "AIMEM_TEST_VERSION="+ver,
		"AIMEM_STATE_DIR="+root, "AIMEM_SOCKET="+sock, "HOME="+home, "USERPROFILE="+home)
	return append(env, extra...)
}

// runChild runs `aimem args...` in a child process (TestHelperMain) as a
// build stamped with the version childEnv gave it.
func runChild(t *testing.T, env []string, args ...string) aimemRun {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestHelperMain$")
	cmd.Env = append(env, "AIMEM_TEST_ARGS="+strings.Join(args, "\x1f"))
	cmd.Stdin = strings.NewReader(`{"hook_event_name":"Stop","session_id":"s","cwd":"."}`)
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	err := cmd.Run()
	r := aimemRun{stdout: out.String(), stderr: errb.String()}
	var ee *exec.ExitError
	switch {
	case err == nil:
	case errors.As(err, &ee):
		r.code = ee.ExitCode()
	default:
		t.Fatalf("aimem %v: %v", args, err)
	}
	return r
}

// holdSocket stands in for a running service: it accepts on sock and counts
// the connections.
func holdSocket(t *testing.T, sock string) *atomic.Int64 {
	t.Helper()
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	var n atomic.Int64
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			n.Add(1)
			c.Close()
		}
	}()
	return &n
}

// oldStoreRoot is a state root holding one project store one schema behind
// this binary's: step 29 (the task size column) undone, as the store
// package's own step-29 test does.
func oldStoreRoot(t *testing.T) string {
	t.Helper()
	if store.CurrentSchema != 29 {
		t.Fatalf("the fixture undoes step 29; update it for schema %d", store.CurrentSchema)
	}
	root := t.TempDir()
	reg, err := store.NewRegistry(root)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := reg.Open(oldProject); err != nil {
		t.Fatal(err)
	}
	reg.Close()
	setStore(t, journalPath(root, oldProject), `ALTER TABLE tasks DROP COLUMN size; UPDATE meta SET value='28' WHERE key='schema_version'`)
	return root
}

// testURI is a database file's escaped file: URI, as the stores build it:
// SQLite decodes escapes, so a raw path holding % would name another file.
func testURI(path string) string {
	p := filepath.ToSlash(path)
	if !strings.HasPrefix(p, "/") {
		p = "/" + p
	}
	return (&url.URL{Scheme: "file", Path: p}).String()
}

func journalPath(root, id string) string {
	return filepath.Join(root, "projects", id, "journal.db")
}

func setStore(t *testing.T, path, stmts string) {
	t.Helper()
	db, err := sql.Open("sqlite", testURI(path))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(stmts); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`PRAGMA wal_checkpoint(TRUNCATE)`); err != nil {
		t.Fatal(err)
	}
}

func storeSchema(t *testing.T, path string) string {
	t.Helper()
	db, err := sql.Open("sqlite", testURI(path)+"?mode=ro")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var v string
	if err := db.QueryRow(`SELECT value FROM meta WHERE key='schema_version'`).Scan(&v); err != nil {
		t.Fatal(err)
	}
	return v
}

// rootSnapshot is every file under root with its content's digest, and every
// directory.
func rootSnapshot(t *testing.T, root string) map[string]string {
	t.Helper()
	m := map[string]string{}
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(root, p)
		if d.IsDir() {
			m[rel] = "dir"
			return nil
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		sum := sha256.Sum256(b)
		m[rel] = hex.EncodeToString(sum[:])
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func sameRootSnapshot(t *testing.T, what string, before, after map[string]string) {
	t.Helper()
	for k, v := range before {
		if after[k] != v {
			t.Errorf("%s: %s changed (%q -> %q)", what, k, v, after[k])
		}
	}
	for k := range after {
		if _, ok := before[k]; !ok {
			t.Errorf("%s: %s appeared", what, k)
		}
	}
}

// Criterion (b): every command that takes no flags refuses any argument
// with usage and exit 2, before it reads stdin, asks the service or
// touches the state root.
func TestNoArgCommandsRefuseArguments(t *testing.T) {
	root := oldStoreRoot(t)
	sock := shortSocket(t)
	asked := holdSocket(t, sock)
	before := rootSnapshot(t, root)
	env := childEnv(t, root, sock, "v9.9.9")
	type tc struct {
		cmd  string
		args []string
	}
	var cases []tc
	// The expected list, pinned here against the PR's table rather than read
	// from noArgCommands, so a command dropped from the guard fails here.
	for _, c := range []string{
		"serve", "tui", "import-group-config",
		"health", "projects", "state-root", "version", "--version", "-v",
		"append", "submit", "submit-claude", "submit-codex", "failure-recall",
		"import-events", "import-memories", "spool-flush",
	} {
		cases = append(cases, tc{c, []string{"-h"}})
	}
	cases = append(cases, tc{"serve", []string{"--help"}}, tc{"serve", []string{"bogus"}}, tc{"submit-claude", []string{"x", "y"}})
	for _, c := range cases {
		r := runChild(t, env, append([]string{c.cmd}, c.args...)...)
		if r.code != 2 || !strings.HasPrefix(r.stderr, "usage: aimem <command>") || r.stdout != "" {
			t.Errorf("%s %v: exit %d, stdout %q, stderr starts %.60q", c.cmd, c.args, r.code, r.stdout, r.stderr)
		}
	}
	if n := asked.Load(); n != 0 {
		t.Errorf("the service was asked %d times", n)
	}
	sameRootSnapshot(t, "state root", before, rootSnapshot(t, root))
	if v := storeSchema(t, journalPath(root, oldProject)); v != "28" {
		t.Errorf("schema %s, want 28", v)
	}
}

// Criterion (a): with another service on the socket, serve from a build
// with a higher schema stops before it opens any store.
func TestServeLeavesStoresWhenAnotherServes(t *testing.T) {
	root := oldStoreRoot(t)
	sock := shortSocket(t)
	holdSocket(t, sock)
	before := rootSnapshot(t, root)
	r := runChild(t, childEnv(t, root, sock, "v9.9.9"), "serve")
	if r.code != 1 || !strings.Contains(r.stderr, "another aimem is already serving on "+sock) {
		t.Fatalf("exit %d, stderr %q", r.code, r.stderr)
	}
	sameRootSnapshot(t, "state root", before, rootSnapshot(t, root))
	if v := storeSchema(t, journalPath(root, oldProject)); v != "28" {
		t.Errorf("schema %s, want 28", v)
	}
}

// A socket file nothing answers on (a killed service's) still lets serve
// start, as before.
func TestServeStartsOverDeadSocketFile(t *testing.T) {
	root := t.TempDir()
	sock := shortSocket(t)
	if err := os.WriteFile(sock, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(os.Args[0], "-test.run=^TestHelperMain$")
	cmd.Env = append(childEnv(t, root, sock, "v9.9.9"), "AIMEM_TEST_ARGS=serve")
	var errb bytes.Buffer
	cmd.Stderr = &errb
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	defer func() {
		cmd.Process.Kill()
		<-done
	}()
	deadline := time.Now().Add(time.Minute)
	for {
		if c, err := net.DialTimeout("unix", sock, time.Second); err == nil {
			c.Close()
			return
		}
		select {
		case err := <-done:
			done <- err
			t.Fatalf("serve ended: %v, stderr %q", err, errb.String())
		default:
		}
		if time.Now().After(deadline) {
			t.Fatalf("serve did not answer; stderr %q", errb.String())
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// Cell (c)(i): exactly vX.Y.Z is a release; every other stamp is gated.
func TestReleaseVersionSpellings(t *testing.T) {
	root := t.TempDir()
	for v, release := range map[string]bool{
		"v0.23.0": true, "v1.2.3": true, "v10.0.12": true,
		"dev": false, "": false, "v1.2.3-rc1": false, "v1.2.3+meta": false,
		"1.2.3": false, "v1.2": false, "v01.2.3": false, "v1.2.3 ": false, "V1.2.3": false,
	} {
		if g := devMigrateGate(v, root, ""); (g == nil) != release {
			t.Errorf("version %q: gated %v, want %v", v, g != nil, !release)
		}
	}
}

// Cell (c)(ii): AIMEM_DEV_MIGRATE names the root after the cleaning both
// spellings get; a mismatch or an empty value refuses.
func TestDevMigrateRootSpellings(t *testing.T) {
	root := t.TempDir()
	sep := string(filepath.Separator)
	cases := map[string]bool{
		root:                          true,
		root + sep:                    true,
		root + sep + "." + sep:        true,
		root + sep + "x" + sep + "..": true,
		"":                            false,
		"  ":                          false,
		root + "x":                    false,
		filepath.Dir(root):            false,
		strings.ToUpper(root):         runtime.GOOS == "windows" || strings.ToUpper(root) == root,
	}
	for allow, want := range cases {
		if got := devMigrateGate("dev", root, allow) == nil; got != want {
			t.Errorf("AIMEM_DEV_MIGRATE=%q: allowed %v, want %v", allow, got, want)
		}
	}
	t.Chdir(filepath.Dir(root))
	if devMigrateGate("dev", root, filepath.Base(root)) != nil {
		t.Errorf("a relative spelling of the root is refused")
	}
	if devMigrateGate("dev", filepath.Base(root), root) != nil {
		t.Errorf("a relative root is not matched by its absolute spelling")
	}
}

// Cells (c)(iii) and (iv), and criterion 4: a source build refuses a root
// with an older store, names the root and the store, and migrates when
// AIMEM_DEV_MIGRATE names that root.
func TestDevBuildRefusesMigration(t *testing.T) {
	root := oldStoreRoot(t)
	store1 := journalPath(root, oldProject)
	sock := shortSocket(t)
	before := rootSnapshot(t, root)
	refused := func(what string, r aimemRun) {
		t.Helper()
		if r.code != 1 || !strings.Contains(r.stderr, "migration refused") ||
			!strings.Contains(r.stderr, store1) || !strings.Contains(r.stderr, "state root "+root) ||
			!strings.Contains(r.stderr, "AIMEM_DEV_MIGRATE="+root) {
			t.Errorf("%s: exit %d, stderr %q", what, r.code, r.stderr)
		}
	}
	dev := childEnv(t, root, sock, "dev")
	refused("serve", runChild(t, dev, "serve"))
	if _, err := os.Stat(sock); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("a refused serve listened: %v", err)
	}
	// Pinned against the PR's table, not read from localStoreCommands.
	for _, c := range []string{
		"tui", "import-group-config", "meta", "group", "fts-rebuild", "doc",
		"dedup", "budget", "export-events", "export-memories",
		"export-group-config", "curate", "embed", "sync",
	} {
		refused(c, runChild(t, dev, c))
	}
	refused("meta", runChild(t, dev, "meta", "-p", oldProject, "schema_version"))
	refused("wrong root", runChild(t, childEnv(t, root, sock, "dev", "AIMEM_DEV_MIGRATE="+filepath.Dir(root)), "meta", "-p", oldProject, "schema_version"))
	refused("empty value", runChild(t, childEnv(t, root, sock, "dev", "AIMEM_DEV_MIGRATE="), "meta", "-p", oldProject, "schema_version"))
	// A value saved in the environment file never opens a migration: with
	// the matching root saved there, an explicit empty value and an unset
	// one both refuse.
	saved := t.TempDir()
	if err := os.MkdirAll(filepath.Join(saved, ".config", "aimem"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(saved, ".config", "aimem", "env"), []byte("AIMEM_DEV_MIGRATE="+root+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	refused("saved, explicit empty", runChild(t, childEnvHome(t, saved, root, sock, "dev", "AIMEM_DEV_MIGRATE="), "meta", "-p", oldProject, "schema_version"))
	refused("saved, unset", runChild(t, childEnvHome(t, saved, root, sock, "dev"), "meta", "-p", oldProject, "schema_version"))
	refused("saved, serve", runChild(t, childEnvHome(t, saved, root, sock, "dev"), "serve"))
	sameRootSnapshot(t, "state root", before, rootSnapshot(t, root))
	if v := storeSchema(t, store1); v != "28" {
		t.Fatalf("schema %s after refusals, want 28", v)
	}

	// An explicit matching value migrates, with the same value saved too.
	allowed := childEnvHome(t, saved, root, sock, "dev", "AIMEM_DEV_MIGRATE="+root+string(filepath.Separator))
	if r := runChild(t, allowed, "meta", "-p", oldProject, "schema_version"); r.code != 0 || strings.TrimSpace(r.stdout) != "29" {
		t.Fatalf("allowed: exit %d, stdout %q, stderr %q", r.code, r.stdout, r.stderr)
	}
	// (iv) A store at this build's schema opens as before, a new one is
	// created, and a newer one is refused as before.
	if r := runChild(t, dev, "meta", "-p", oldProject, "schema_version"); r.code != 0 || strings.TrimSpace(r.stdout) != "29" {
		t.Errorf("current store: exit %d, stdout %q, stderr %q", r.code, r.stdout, r.stderr)
	}
	if r := runChild(t, dev, "meta", "-p", "proj-new", "schema_version"); r.code != 0 || strings.TrimSpace(r.stdout) != "29" {
		t.Errorf("new store: exit %d, stdout %q, stderr %q", r.code, r.stdout, r.stderr)
	}
	setStore(t, store1, `UPDATE meta SET value='999' WHERE key='schema_version'`)
	if r := runChild(t, dev, "meta", "-p", oldProject, "schema_version"); r.code != 1 || !strings.Contains(r.stderr, "database schema v999 is newer than this binary (v29)") {
		t.Errorf("newer store: exit %d, stderr %q", r.code, r.stderr)
	}
}

// The gate covers the access database too: a source build's serve refuses
// an older one before it listens.
func TestDevBuildRefusesAccessMigration(t *testing.T) {
	root := t.TempDir()
	a, err := access.Open(root)
	if err != nil {
		t.Fatal(err)
	}
	a.Close()
	path := filepath.Join(root, "access.db")
	db, err := sql.Open("sqlite", testURI(path))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`PRAGMA user_version=12`); err != nil {
		t.Fatal(err)
	}
	db.Close()
	sock := shortSocket(t)
	before := rootSnapshot(t, root)
	r := runChild(t, childEnv(t, root, sock, "dev"), "serve")
	if r.code != 1 || !strings.Contains(r.stderr, "migration refused") || !strings.Contains(r.stderr, path) {
		t.Fatalf("exit %d, stderr %q", r.code, r.stderr)
	}
	if _, err := os.Stat(sock); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("a refused serve listened: %v", err)
	}
	sameRootSnapshot(t, "state root", before, rootSnapshot(t, root))
	// The open itself refuses as well, for a path that skipped the check.
	access.MigrateGate = devMigrateGate("dev", root, "")
	defer func() { access.MigrateGate = nil }()
	if _, err := access.Open(root); !errors.Is(err, store.ErrMigrateRefused) {
		t.Errorf("access.Open: %v", err)
	}
}

// undoMessagesStep10 takes step 10 out of a messages database: a claim's
// handle digest and its kept fetch.
const undoMessagesStep10 = `ALTER TABLE claims DROP COLUMN handle_digest; ALTER TABLE claims DROP COLUMN fetch_key;
ALTER TABLE claims DROP COLUMN fetch_generation; ALTER TABLE claims DROP COLUMN fetch_point; ALTER TABLE claims DROP COLUMN fetch_items;
`

// undoMessagesStep11 takes a version 11 messages database back to version
// 10 (0.26.0's): no rights table, and name_events with the check of 10.
const undoMessagesStep11 = `DROP TABLE rights;
CREATE TABLE name_events_v10(
 id INTEGER PRIMARY KEY AUTOINCREMENT,
 name TEXT NOT NULL,
 at TEXT NOT NULL,
 actor TEXT NOT NULL,
 action TEXT NOT NULL CHECK(action IN ('registered','disabled','enabled','key_reissued','key_revoked','claimed','taken_over','claim_refused','released','replaced')),
 detail TEXT NOT NULL
);
INSERT INTO name_events_v10 SELECT * FROM name_events;
DROP TABLE name_events;
ALTER TABLE name_events_v10 RENAME TO name_events;
CREATE INDEX name_events_by_name ON name_events(name, id);
`

// undoMessagesTo takes a messages database (messages.db or hub.db) back to
// version 15 (0.35.0's), 14 (0.33.0's), 13 (0.30.0's), 12 (0.28.0's), 11, 10 (0.26.0's), 9 (H1's) or 8 (0.24.0's). The test URI turns no
// foreign keys on, as the rebuild of step 9 needs.
var undoMessagesTo = map[int]string{
	15: undoMessagesStep16 + `PRAGMA user_version = 15`,
	14: undoMessagesStep16 + undoMessagesStep15 + `PRAGMA user_version = 14`,
	13: undoMessagesStep16 + undoMessagesStep15 + undoMessagesStep14 + `PRAGMA user_version = 13`,
	12: undoMessagesStep16 + undoMessagesStep15 + undoMessagesStep14 + undoMessagesStep13 + `PRAGMA user_version = 12`,
	11: undoMessagesStep16 + undoMessagesStep15 + undoMessagesStep14 + undoMessagesStep13 + undoMessagesStep12 + `PRAGMA user_version = 11`,
	10: undoMessagesStep16 + undoMessagesStep15 + undoMessagesStep14 + undoMessagesStep13 + undoMessagesStep12 + undoMessagesStep11 + `PRAGMA user_version = 10`,
	9:  undoMessagesStep16 + undoMessagesStep15 + undoMessagesStep14 + undoMessagesStep13 + undoMessagesStep12 + undoMessagesStep11 + undoMessagesStep10 + `PRAGMA user_version = 9`,
	8:  undoMessagesStep16 + undoMessagesStep15 + undoMessagesStep14 + undoMessagesStep13 + undoMessagesStep12 + undoMessagesStep11 + undoMessagesStep10 + undoMessagesStep9,
}

// undoMessagesStep16 takes a version 16 messages database back to version
// 15: the member records.
const undoMessagesStep16 = `DROP TABLE members;
`

// undoMessagesStep15 takes a version 15 messages database back to version
// 14: the mark of a critical message.
const undoMessagesStep15 = `ALTER TABLE messages DROP COLUMN critical;
`

// undoMessagesStep14 takes a version 14 messages database back to version
// 13: the waking settings and the record of wakes of hub names.
const undoMessagesStep14 = `DROP TABLE hub_wake_settings; DROP TABLE hub_wakes;
`

// undoMessagesStep13 takes a version 13 messages database back to version
// 12: the rates an operator set and the record.
const undoMessagesStep13 = `DROP TABLE rates; DROP TABLE bound_log;
`

// undoMessagesStep12 takes a version 12 messages database back to version
// 11: a hub name's origin and who disabled it.
const undoMessagesStep12 = `DROP INDEX names_team_membership;
ALTER TABLE names DROP COLUMN origin;
ALTER TABLE names DROP COLUMN origin_service;
ALTER TABLE names DROP COLUMN origin_agent;
ALTER TABLE names DROP COLUMN origin_team;
ALTER TABLE names DROP COLUMN disabled_by;
`

// undoMessagesStep9 takes a version 9 messages database back to version 8:
// names rebuilt with the check of one registry.
const undoMessagesStep9 = `CREATE TABLE names_v8(
 name TEXT PRIMARY KEY,
 registry TEXT NOT NULL CHECK(registry = 'local'),
 owner TEXT NOT NULL,
 client TEXT NOT NULL CHECK(client IN ('claude-code','codex','opencode')),
 host TEXT NOT NULL,
 checkout TEXT NOT NULL,
 role TEXT NOT NULL,
 state TEXT NOT NULL CHECK(state IN ('active','disabled')),
 key_digest TEXT NOT NULL,
 key_generation INTEGER NOT NULL,
 created_at TEXT NOT NULL,
 updated_at TEXT NOT NULL
);
INSERT INTO names_v8 SELECT * FROM names;
DROP TABLE names;
ALTER TABLE names_v8 RENAME TO names;
PRAGMA user_version = 8`

// olderMessagesRoot is a state root holding a messages database at the
// older version to.
func olderMessagesRoot(t *testing.T, to int) (string, string) {
	t.Helper()
	if msgstore.Schema != 16 {
		t.Fatalf("the fixture undoes step 16; update it for schema %d", msgstore.Schema)
	}
	root := t.TempDir()
	m, err := msgstore.Open(root)
	if err != nil {
		t.Fatal(err)
	}
	m.Close()
	path := filepath.Join(msgstore.Dir(root), "messages.db")
	setUserVersion(t, path, undoMessagesTo[to])
	return root, path
}

// olderHubNamesRoot is a state root holding a hub's store of hub names at
// the older version to, and a current messages.db.
func olderHubNamesRoot(t *testing.T, to int) (string, string) {
	t.Helper()
	root := t.TempDir()
	for _, open := range []func(string) (*msgstore.Store, error){msgstore.Open, msgstore.OpenHub} {
		m, err := open(root)
		if err != nil {
			t.Fatal(err)
		}
		m.Close()
	}
	path := msgstore.HubPath(root)
	setUserVersion(t, path, undoMessagesTo[to])
	return root, path
}

func setUserVersion(t *testing.T, path, stmts string) {
	t.Helper()
	db, err := sql.Open("sqlite", testURI(path))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(stmts); err != nil {
		t.Fatal(err)
	}
}

func userVersion(t *testing.T, path string) int {
	t.Helper()
	db, err := sql.Open("sqlite", testURI(path)+"?mode=ro")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var v int
	if err := db.QueryRow(`PRAGMA user_version`).Scan(&v); err != nil {
		t.Fatal(err)
	}
	return v
}

// startServe starts `aimem serve` in a child with env and waits until it
// answers on sock; the cleanup stops that child.
func startServe(t *testing.T, env []string, sock string) {
	t.Helper()
	cmd := exec.Command(os.Args[0], "-test.run=^TestHelperMain$")
	cmd.Env = append(env, "AIMEM_TEST_ARGS=serve")
	var errb bytes.Buffer
	cmd.Stderr = &errb
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	t.Cleanup(func() {
		cmd.Process.Kill()
		<-done
	})
	deadline := time.Now().Add(time.Minute)
	for {
		if c, err := net.DialTimeout("unix", sock, time.Second); err == nil {
			c.Close()
			return
		}
		select {
		case err := <-done:
			done <- err
			t.Fatalf("serve ended: %v, stderr %q", err, errb.String())
		default:
		}
		if time.Now().After(deadline) {
			t.Fatalf("serve did not answer; stderr %q", errb.String())
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// The gate covers the messages database, the third database with its own
// migration: a source build's serve refuses an older one before it listens,
// and migrates it when AIMEM_DEV_MIGRATE names the root; a release build
// migrates it as before.
func TestDevBuildRefusesMessagesMigration(t *testing.T) {
	for _, from := range []int{8, 9, 10, 11, 12, 15} {
		root, path := olderMessagesRoot(t, from)
		sock := shortSocket(t)
		before := rootSnapshot(t, root)
		r := runChild(t, childEnv(t, root, sock, "dev"), "serve")
		if r.code != 1 || !strings.Contains(r.stderr, "migration refused") || !strings.Contains(r.stderr, path) ||
			!strings.Contains(r.stderr, "state root "+root) {
			t.Fatalf("from %d: exit %d, stderr %q", from, r.code, r.stderr)
		}
		if _, err := os.Stat(sock); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("from %d: a refused serve listened: %v", from, err)
		}
		sameRootSnapshot(t, "state root", before, rootSnapshot(t, root))
		if v := userVersion(t, path); v != from {
			t.Fatalf("user_version %d after the refusal, want %d", v, from)
		}

		// The open itself refuses as well, for a path that skipped the check.
		msgstore.MigrateGate = devMigrateGate("dev", root, "")
		_, err := msgstore.Open(root)
		msgstore.MigrateGate = nil
		if !errors.Is(err, store.ErrMigrateRefused) || userVersion(t, path) != from {
			t.Fatalf("from %d: msgstore.Open: %v, user_version %d", from, err, userVersion(t, path))
		}
	}

	for _, c := range []struct {
		what, ver string
		allow     bool
		from      int
	}{
		{"AIMEM_DEV_MIGRATE", "dev", true, 8},
		{"release", "v9.9.9", false, 8},
		{"AIMEM_DEV_MIGRATE from 9", "dev", true, 9},
		{"release from 9", "v9.9.9", false, 9},
		{"AIMEM_DEV_MIGRATE from 10", "dev", true, 10},
		{"release from 10", "v9.9.9", false, 10},
		{"AIMEM_DEV_MIGRATE from 11", "dev", true, 11},
		{"release from 11", "v9.9.9", false, 11},
		{"AIMEM_DEV_MIGRATE from 12", "dev", true, 12},
		{"release from 12", "v9.9.9", false, 12},
	} {
		root, path := olderMessagesRoot(t, c.from)
		sock := shortSocket(t)
		var extra []string
		if c.allow {
			extra = append(extra, "AIMEM_DEV_MIGRATE="+root)
		}
		env := childEnv(t, root, sock, c.ver, extra...)
		startServe(t, env, sock)
		if r := runChild(t, env, "conversations", "list"); r.code != 0 {
			t.Fatalf("%s: conversations list: exit %d, stderr %q", c.what, r.code, r.stderr)
		}
		if v := userVersion(t, path); v != msgstore.Schema {
			t.Errorf("%s: user_version %d, want %d", c.what, v, msgstore.Schema)
		}
	}
}

// The gate covers a hub's store of hub names, the fourth database with its
// own migration: a source build's serve refuses an older hub.db before it
// listens, the open refuses it too, and AIMEM_DEV_MIGRATE lets serve start.
// The file migrates at its first open (the first hub names request).
func TestDevBuildRefusesHubNamesMigration(t *testing.T) {
	for _, from := range []int{8, 9, 10, 11, 12, 15} {
		root, path := olderHubNamesRoot(t, from)
		sock := shortSocket(t)
		before := rootSnapshot(t, root)
		r := runChild(t, childEnv(t, root, sock, "dev"), "serve")
		if r.code != 1 || !strings.Contains(r.stderr, "migration refused") || !strings.Contains(r.stderr, path) {
			t.Fatalf("from %d: exit %d, stderr %q", from, r.code, r.stderr)
		}
		if _, err := os.Stat(sock); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("from %d: a refused serve listened: %v", from, err)
		}
		sameRootSnapshot(t, "state root", before, rootSnapshot(t, root))
		if v := userVersion(t, path); v != from {
			t.Fatalf("user_version %d after the refusal, want %d", v, from)
		}
		msgstore.MigrateGate = devMigrateGate("dev", root, "")
		_, err := msgstore.OpenHub(root)
		msgstore.MigrateGate = nil
		if !errors.Is(err, store.ErrMigrateRefused) || userVersion(t, path) != from {
			t.Fatalf("from %d: msgstore.OpenHub: %v, user_version %d", from, err, userVersion(t, path))
		}
	}
	// A preflight with nothing pending: no hub.db at all.
	fresh := t.TempDir()
	if err := refusePendingMigrations(fresh, devMigrateGate("dev", fresh, "")); err != nil {
		t.Fatalf("a root without hub.db: %v", err)
	}
	if _, err := os.Stat(msgstore.HubPath(fresh)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the preflight created hub.db: %v", err)
	}
	root, path := olderHubNamesRoot(t, 8)
	sock := shortSocket(t)
	startServe(t, childEnv(t, root, sock, "dev", "AIMEM_DEV_MIGRATE="+root), sock)
	if v := userVersion(t, path); v != 8 {
		t.Fatalf("serve migrated hub.db at its start: user_version %d", v)
	}
	msgstore.MigrateGate = devMigrateGate("dev", root, root)
	m, err := msgstore.OpenHub(root)
	msgstore.MigrateGate = nil
	if err != nil {
		t.Fatalf("OpenHub with AIMEM_DEV_MIGRATE: %v", err)
	}
	m.Close()
	if v := userVersion(t, path); v != msgstore.Schema {
		t.Fatalf("user_version %d after the allowed open, want %d", v, msgstore.Schema)
	}
}

// A root whose name holds a percent escape, beside a sibling with the
// decoded name: the preflight reads the root's own file, as the real open
// does, so a source build's serve refuses the root's older database and
// never listens. The sibling's databases are current, which a check that
// decoded the escape would have read instead.
func TestDevBuildPreflightReadsTheEscapedRoot(t *testing.T) {
	for _, db := range []string{"access", "messages", "hub"} {
		t.Run(db, func(t *testing.T) {
			base := t.TempDir()
			root := filepath.Join(base, "team%20one")
			sibling := filepath.Join(base, "team one")
			var path string
			for _, r := range []string{root, sibling} {
				switch db {
				case "access":
					a, err := access.Open(r)
					if err != nil {
						t.Fatal(err)
					}
					a.Close()
					path = filepath.Join(r, "access.db")
				case "messages":
					m, err := msgstore.Open(r)
					if err != nil {
						t.Fatal(err)
					}
					m.Close()
					path = filepath.Join(msgstore.Dir(r), "messages.db")
				case "hub":
					m, err := msgstore.OpenHub(r)
					if err != nil {
						t.Fatal(err)
					}
					m.Close()
					path = msgstore.HubPath(r)
				}
			}
			// Only the escaped root's database goes one version back.
			path = strings.Replace(path, sibling, root, 1)
			if db == "access" {
				setUserVersion(t, path, `PRAGMA user_version = 12`)
			} else {
				setUserVersion(t, path, undoMessagesTo[9])
			}
			sock := shortSocket(t)
			beforeRoot, beforeSibling := rootSnapshot(t, root), rootSnapshot(t, sibling)
			r := runChild(t, childEnv(t, root, sock, "dev"), "serve")
			if r.code != 1 || !strings.Contains(r.stderr, "migration refused") || !strings.Contains(r.stderr, path) {
				t.Fatalf("exit %d, stderr %q", r.code, r.stderr)
			}
			if _, err := os.Stat(sock); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("a refused serve listened: %v", err)
			}
			sameRootSnapshot(t, "root", beforeRoot, rootSnapshot(t, root))
			sameRootSnapshot(t, "sibling", beforeSibling, rootSnapshot(t, sibling))
		})
	}
}
