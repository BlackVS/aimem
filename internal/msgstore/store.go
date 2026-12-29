// Package msgstore is the local service's store of messages between agents
// (docs/DESIGN-agent-messaging.md, sections 4 and 10). It holds the registry
// of names (who may write under which name, the digest of each name's key,
// the live claim of each name and the record of every change) and the
// local conversations: their messages, the names admitted to each, and
// each recipient's status.
//
// The store is a SQLite file of its own under the state root, opened only by
// the local service and reached only through its socket. It is not part of
// any project's journal and is never synchronized: a name belongs to this
// machine's registry, not to a project.
//
// A hub keeps a second store of the same schema, messages/hub.db, for its
// registry of hub names (OpenHub). Each store holds the rows of its own
// registry only, and reads and writes no row of the other.
package msgstore

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"database/sql/driver"
	"encoding/hex"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"aimem/internal/procid"

	_ "modernc.org/sqlite"
)

// timeLayout is the store's fixed-width UTC time, so times sort as text
// and line up in a listing.
const timeLayout = "2006-01-02T15:04:05.000000Z"

// schemaVersion is the version of messages.db this binary writes.
const schemaVersion = 16

// Dir is the directory of the store under the state root.
func Dir(root string) string { return filepath.Join(root, "messages") }

// The two registries. A store holds the rows of one of them.
const (
	// RegistryLocal is the machine's local service: messages/messages.db.
	RegistryLocal = "local"
	// RegistryHub is a hub's registry of hub names: messages/hub.db.
	RegistryHub = "hub"
)

// File names of the two stores under Dir.
const (
	localFile = "messages.db"
	hubFile   = "hub.db"
)

// Store is the open messages database.
type Store struct {
	db *sql.DB
	// registry is the registry whose rows this store holds: RegistryLocal
	// or RegistryHub. A row of the other registry is never read as a name.
	registry string
	// reg is the registry as this store spells it in its texts.
	reg   Reg
	clock func() time.Time
	// fault, set only by this package's tests, fails a write at a named
	// step inside its transaction, to prove that the write leaves the last
	// complete state.
	fault func(step string) error
	// unbounded, set only by tests that are not about the flood control,
	// lifts the bounds of bounds.go; their own tests keep them.
	unbounded bool
	// checkProcess, set only by tests, replaces the look at a holder's
	// recorded client process.
	checkProcess func(procid.Process) procid.State
}

// Open opens (creating and migrating when needed) the local store under
// root: the directory owner-only, the database file owner-only.
func Open(root string) (*Store, error) { return openStore(root, localFile, RegistryLocal) }

// OpenHub opens (creating and migrating when needed) a hub's store of hub
// names under root, messages/hub.db, with the same schema and permissions
// as the local store.
func OpenHub(root string) (*Store, error) { return openStore(root, hubFile, RegistryHub) }

// HubPath is the file OpenHub opens.
func HubPath(root string) string { return filepath.Join(Dir(root), hubFile) }

func openStore(root, file, registry string) (*Store, error) {
	dir := Dir(root)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		return nil, err
	}
	path := filepath.Join(dir, file)
	if fi, err := os.Lstat(path); err == nil && fi.Mode()&os.ModeSymlink != 0 {
		return nil, fmt.Errorf("the messages database %s is a symlink", path)
	} else if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	if err := f.Close(); err != nil {
		return nil, err
	}
	if err := os.Chmod(path, 0o600); err != nil {
		return nil, err
	}
	uri, err := fileURI(path)
	if err != nil {
		return nil, err
	}
	db, err := sql.Open("sqlite", uri+"?_txlock=immediate&_pragma=busy_timeout(5000)&_pragma=foreign_keys(ON)")
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	if err := askMigrateGate(db, path); err != nil {
		db.Close()
		return nil, err
	}
	s := &Store{db: db, registry: registry, reg: Reg(registry), unbounded: liftBounds.Load()}
	if c := testClock.Load(); c != nil {
		s.clock = *c
	}
	if err := s.migrate(); err != nil {
		db.Close()
		return nil, err
	}
	// Best effort: a store that cannot be written now still opens. No send
	// reads a hold, so one that stays stops nobody; the next opening ends it.
	_ = s.endHolds()
	return s, nil
}

// MigrateGate, when set, is asked before an existing messages database is
// moved from an older schema to this binary's; a non-nil answer is returned
// instead of the migration. The binary sets it for a build that is not a
// release, with the same function it gives the project stores.
var MigrateGate func(path string, from, to int) error

// Schema is the messages database schema this binary writes.
const Schema = schemaVersion

// PendingMigration reports the schema of root's messages database when it
// is older than this binary's, and 0 when it is absent, current or newer.
// The database is not in WAL mode, so the read-only open writes nothing
// beside it. The URI is Open's, so the check reads the file Open would
// migrate.
func PendingMigration(root string) (int, error) {
	return pendingMigration(filepath.Join(Dir(root), localFile))
}

// PendingMigrationHub is PendingMigration for the hub's store of hub names,
// the file OpenHub opens. A root that never had a hub name has no such file,
// and nothing is pending.
func PendingMigrationHub(root string) (int, error) { return pendingMigration(HubPath(root)) }

func pendingMigration(path string) (int, error) {
	if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
		return 0, nil
	}
	uri, err := fileURI(path)
	if err != nil {
		return 0, err
	}
	db, err := sql.Open("sqlite", uri+"?mode=ro&_pragma=busy_timeout(5000)")
	if err != nil {
		return 0, err
	}
	defer db.Close()
	var v int
	if err := db.QueryRow("PRAGMA user_version").Scan(&v); err != nil {
		return 0, err
	}
	if v > 0 && v < schemaVersion {
		return v, nil
	}
	return 0, nil
}

// fileURI is the database file's URI: absolute, with its path escaped, so a
// name holding a space, %, ? or # names that file and nothing else (SQLite
// decodes escapes in a file: URI).
func fileURI(path string) (string, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	p := filepath.ToSlash(abs)
	if !strings.HasPrefix(p, "/") {
		p = "/" + p
	}
	return (&url.URL{Scheme: "file", Path: p}).String(), nil
}

func askMigrateGate(db *sql.DB, path string) error {
	if MigrateGate == nil {
		return nil
	}
	var v int
	if err := db.QueryRow("PRAGMA user_version").Scan(&v); err != nil {
		return err
	}
	if v > 0 && v < schemaVersion {
		return MigrateGate(path, v, schemaVersion)
	}
	return nil
}

// Close closes the database.
func (s *Store) Close() error { return s.db.Close() }

func (s *Store) now() string {
	return s.clockNow().UTC().Format(timeLayout)
}

func (s *Store) clockNow() time.Time {
	if s.clock != nil {
		return s.clock()
	}
	return time.Now()
}

// FaultForTests makes each named step of the store's writes call f, so a
// test of another package can pause a write at a step or fail it there.
// Nothing outside tests calls it.
func (s *Store) FaultForTests(f func(at string) error) { s.fault = f }

func (s *Store) step(name string) error {
	if s.fault != nil {
		return s.fault(name)
	}
	return nil
}

func (s *Store) migrate() (err error) {
	// Version 9 rebuilds the names table, which other tables refer to.
	// SQLite's way for that (its documentation, "Making Other Kinds Of
	// Table Schema Changes") turns the foreign keys off outside the
	// transaction and checks them before the commit: one connection is
	// pinned for the whole migration, so the setting and the transaction
	// are on the same one, and the keys are on again after it.
	ctx := context.Background()
	conn, err := s.db.Conn(ctx)
	if err != nil {
		return err
	}
	defer conn.Close()
	var v int
	if err := conn.QueryRowContext(ctx, "PRAGMA user_version").Scan(&v); err != nil {
		return err
	}
	if v > schemaVersion {
		return fmt.Errorf("the messages database has schema %d, newer than this binary's %d", v, schemaVersion)
	}
	if v == schemaVersion {
		return nil
	}
	if err := setForeignKeys(ctx, conn, false); err != nil {
		return err
	}
	// Every exit, a refusal, an error and a panic included, gives the
	// connection back with the keys on, or throws the connection away.
	defer func() {
		if ferr := setForeignKeys(ctx, conn, true); ferr != nil {
			conn.Raw(func(any) error { return driver.ErrBadConn })
			if err == nil {
				err = ferr
			}
		}
	}()
	return s.migrateTx(ctx, conn)
}

// setForeignKeys switches the connection's foreign keys and reads the
// setting back: inside a transaction the switch is silently ignored.
func setForeignKeys(ctx context.Context, conn *sql.Conn, on bool) error {
	want := 0
	if on {
		want = 1
	}
	if _, err := conn.ExecContext(ctx, fmt.Sprintf("PRAGMA foreign_keys = %d", want)); err != nil {
		return err
	}
	var got int
	if err := conn.QueryRowContext(ctx, "PRAGMA foreign_keys").Scan(&got); err != nil {
		return err
	}
	if got != want {
		return fmt.Errorf("the messages database's foreign keys did not switch to %d (they read %d)", want, got)
	}
	return nil
}

// beforeMigrateCommit, set only by tests, runs after every step of a
// migration and before its commit; an error stops the migration there.
var beforeMigrateCommit func() error

// migrateTx moves the database to this binary's schema in one
// transaction, which takes the write lock first: a second process that
// opened the same file at once reads the version again under that lock
// and finds nothing left to do.
func (s *Store) migrateTx(ctx context.Context, conn *sql.Conn) error {
	var v int
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := tx.QueryRow("PRAGMA user_version").Scan(&v); err != nil {
		return err
	}
	if v > schemaVersion {
		return fmt.Errorf("the messages database has schema %d, newer than this binary's %d", v, schemaVersion)
	}
	if v == schemaVersion {
		return nil
	}
	if v < 1 {
		if err := migrate1(tx); err != nil {
			return err
		}
	}
	if v < 2 {
		if err := migrate2(tx); err != nil {
			return err
		}
	}
	if v < 3 {
		if err := migrate3(tx); err != nil {
			return err
		}
	}
	if v < 4 {
		if err := migrate4(tx); err != nil {
			return err
		}
	}
	if v < 5 {
		if err := migrate5(tx); err != nil {
			return err
		}
	}
	if v < 6 {
		if err := migrate6(tx); err != nil {
			return err
		}
	}
	if v < 7 {
		if err := migrate7(tx); err != nil {
			return err
		}
	}
	if v < 8 {
		if err := migrate8(tx); err != nil {
			return err
		}
	}
	if v < 9 {
		if err := migrate9(tx); err != nil {
			return err
		}
	}
	if v < 10 {
		if err := migrate10(tx); err != nil {
			return err
		}
	}
	if v < 11 {
		if err := migrate11(tx); err != nil {
			return err
		}
	}
	if v < 12 {
		if err := migrate12(tx); err != nil {
			return err
		}
	}
	if v < 13 {
		if err := migrate13(tx); err != nil {
			return err
		}
	}
	if v < 14 {
		if err := migrate14(tx); err != nil {
			return err
		}
	}
	if v < 15 {
		if err := migrate15(tx); err != nil {
			return err
		}
	}
	if v < 16 {
		if err := migrate16(tx); err != nil {
			return err
		}
	}
	if err := foreignKeysHold(tx, v); err != nil {
		return err
	}
	if beforeMigrateCommit != nil {
		if err := beforeMigrateCommit(); err != nil {
			return err
		}
	}
	if _, err := tx.Exec(fmt.Sprintf("PRAGMA user_version = %d", schemaVersion)); err != nil {
		return err
	}
	return tx.Commit()
}

// migrate1 creates version 1: the registry of names.
func migrate1(tx *sql.Tx) error {
	// Version 1: the registry of names. A name's key is kept only as its
	// SHA-256 digest; an empty digest is a revoked key. A claim row exists
	// for every name: an empty holder is no live claim, and the generation
	// counts the claims ever made, so a take-over is never confused with
	// the claim it replaced.
	if _, err := tx.Exec(`
CREATE TABLE names(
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
CREATE TABLE claims(
 name TEXT PRIMARY KEY REFERENCES names(name),
 holder TEXT NOT NULL,
 generation INTEGER NOT NULL,
 claimed_at TEXT NOT NULL
);
CREATE TABLE name_events(
 id INTEGER PRIMARY KEY AUTOINCREMENT,
 name TEXT NOT NULL,
 at TEXT NOT NULL,
 actor TEXT NOT NULL,
 action TEXT NOT NULL CHECK(action IN ('registered','disabled','enabled','key_reissued','key_revoked','claimed','taken_over','claim_refused')),
 detail TEXT NOT NULL
);
CREATE INDEX name_events_by_name ON name_events(name, id);`); err != nil {
		return err
	}
	return nil
}

// migrate2 adds version 2: the local conversations. A conversation's
// number is never reused (AUTOINCREMENT), so local:cN always names one
// conversation. Admissions and messages are append-only; a recipient's
// status and a participant's cursor are the two rows that change.
func migrate2(tx *sql.Tx) error {
	_, err := tx.Exec(`
CREATE TABLE conversations(
 num INTEGER PRIMARY KEY AUTOINCREMENT,
 id TEXT NOT NULL UNIQUE,
 creator TEXT NOT NULL,
 created_at TEXT NOT NULL,
 next_seq INTEGER NOT NULL
);
CREATE TABLE admissions(
 id INTEGER PRIMARY KEY AUTOINCREMENT,
 conv INTEGER NOT NULL REFERENCES conversations(num),
 name TEXT NOT NULL,
 action TEXT NOT NULL CHECK(action IN ('added','removed')),
 from_seq INTEGER NOT NULL,
 actor TEXT NOT NULL,
 at TEXT NOT NULL
);
CREATE INDEX admissions_by_conv ON admissions(conv, name, id);
CREATE TABLE messages(
 conv INTEGER NOT NULL REFERENCES conversations(num),
 seq INTEGER NOT NULL,
 id TEXT NOT NULL UNIQUE,
 sender TEXT NOT NULL,
 to_all INTEGER NOT NULL,
 subject TEXT NOT NULL,
 body TEXT NOT NULL,
 reply_to INTEGER NOT NULL,
 important INTEGER NOT NULL,
 reply_required INTEGER NOT NULL,
 reply_by TEXT NOT NULL,
 refs TEXT NOT NULL,
 retry_key TEXT NOT NULL,
 content_digest TEXT NOT NULL,
 at TEXT NOT NULL,
 PRIMARY KEY(conv, seq)
);
CREATE UNIQUE INDEX messages_by_retry_key ON messages(sender, retry_key);
CREATE INDEX messages_by_reply ON messages(conv, reply_to);
CREATE TABLE recipients(
 conv INTEGER NOT NULL,
 seq INTEGER NOT NULL,
 name TEXT NOT NULL,
 status TEXT NOT NULL CHECK(status IN ('accepted','delivered','noticed','read','replied','undeliverable','expired')),
 reason TEXT NOT NULL,
 updated_at TEXT NOT NULL,
 PRIMARY KEY(conv, seq, name),
 FOREIGN KEY(conv, seq) REFERENCES messages(conv, seq)
);
CREATE TABLE cursors(
 conv INTEGER NOT NULL REFERENCES conversations(num),
 name TEXT NOT NULL,
 seq INTEGER NOT NULL,
 PRIMARY KEY(conv, name)
);`)
	return err
}

// migrate3 creates version 3: the full-text index of the messages. It keeps
// its own copy of each subject and text, with the conversation and seq
// beside them as columns that are not indexed, and a search joins it back
// to messages by (conv, seq). An index that pointed at the messages' rows
// could only point at their implicit row numbers, which compacting the file
// may change. The triggers write it in the transaction of the send, and the
// migration indexes every existing message in its one transaction.
//
// A message is removed from the index by its conversation and seq, which
// are not indexed columns, so the delete trigger reads the whole index. No
// version of the store deletes a message yet: retention and redaction,
// which will, give the index a keyed path when they come.
func migrate3(tx *sql.Tx) error {
	_, err := tx.Exec(`
CREATE VIRTUAL TABLE messages_text USING fts5(subject, body, conv UNINDEXED, seq UNINDEXED);
CREATE TRIGGER messages_text_insert AFTER INSERT ON messages BEGIN
 INSERT INTO messages_text(subject, body, conv, seq) VALUES(new.subject, new.body, new.conv, new.seq);
END;
CREATE TRIGGER messages_text_delete AFTER DELETE ON messages BEGIN
 DELETE FROM messages_text WHERE conv = old.conv AND seq = old.seq;
END;
CREATE TRIGGER messages_text_update AFTER UPDATE OF subject, body ON messages BEGIN
 UPDATE messages_text SET subject = new.subject, body = new.body WHERE conv = new.conv AND seq = new.seq;
END;
INSERT INTO messages_text(subject, body, conv, seq) SELECT subject, body, conv, seq FROM messages;`)
	return err
}

// Refusal is a request the registry refuses, with the reason a person or
// an agent reads. Kind tells the caller which HTTP status it is.
type Refusal struct {
	Kind   string // "invalid", "not_found", "exists", "key", "disabled", "held", "other_key"
	Reason string
	// Holder is the session the claim records, for a call refused because
	// it came from another session's process (OtherSession); "" for every
	// other refusal. It is the service's, never part of an answer.
	Holder string
}

func (r *Refusal) Error() string { return r.Reason }

// quoteLimit bounds how much of a caller's value a refusal repeats.
const quoteLimit = 64

// quote is a caller's value as a refusal repeats it: quoted, and past
// quoteLimit characters cut, with "…" after the closing quote. A value of
// any length so gives a refusal of bounded length.
func quote(v string) string {
	if r := []rune(v); len(r) > quoteLimit {
		return strconv.Quote(string(r[:quoteLimit])) + "…"
	}
	return strconv.Quote(v)
}

// Quote is quote for a refusal written outside this package.
func Quote(v string) string { return quote(v) }

func refuse(kind, format string, a ...any) error {
	return &Refusal{Kind: kind, Reason: fmt.Sprintf(format, a...)}
}

// Digest is the stored form of a key: the hex SHA-256 of its text.
func Digest(key string) string {
	sum := sha256.Sum256([]byte(key))
	return hex.EncodeToString(sum[:])
}

func validDigest(d string) bool {
	if len(d) != 64 {
		return false
	}
	_, err := hex.DecodeString(d)
	return err == nil && strings.ToLower(d) == d
}

// event appends one record of the registry's history inside tx.
func (s *Store) event(tx *sql.Tx, name, actor, action, detail string) error {
	_, err := tx.Exec(`INSERT INTO name_events(name, at, actor, action, detail) VALUES(?,?,?,?,?)`,
		name, s.now(), actor, action, detail)
	return err
}
