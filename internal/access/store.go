// Package access owns hub-local users, access groups, project grants and ordinary
// tokens. Knowledge groups and host-console admin tokens remain separate.
package access

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"aimem/internal/uuidv7"
	_ "modernc.org/sqlite"
)

var ErrDenied = errors.New("access denied")

type TokenScope string

const (
	ScopeUser     TokenScope = "user"
	ScopeProject  TokenScope = "project"
	ScopeReadOnly TokenScope = "read-only"
)

// ResolveScope preserves the legacy issuance contract when scope is omitted.
func ResolveScope(scope TokenScope, project string) (TokenScope, error) {
	if scope == "" {
		scope = ScopeReadOnly
		if project != "" {
			scope = ScopeProject
		}
	}
	if (scope == ScopeProject && project != "") || ((scope == ScopeUser || scope == ScopeReadOnly) && project == "") {
		return scope, nil
	}
	return "", fmt.Errorf("scope must be user or read-only without a project, or project with a project")
}

type Store struct {
	db *sql.DB
	// clock is replaced only by tests of time-bounded identity records.
	clock func() time.Time
}

func (s *Store) now() time.Time {
	if s.clock != nil {
		return s.clock()
	}
	return time.Now()
}

// Open creates only the hub access store, never a project. The caller must own
// the state root. No schema/version change is made to existing project databases.
func Open(root string) (*Store, error) {
	if err := os.MkdirAll(root, 0700); err != nil {
		return nil, err
	}
	path := filepath.Join(root, "access.db")
	if fi, err := os.Lstat(path); err == nil && fi.Mode()&os.ModeSymlink != 0 {
		return nil, fmt.Errorf("access database is a symlink")
	} else if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	if err := f.Close(); err != nil {
		return nil, err
	}
	if err := os.Chmod(path, 0600); err != nil {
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
	s := &Store{db: db}
	if err := s.migrate(); err != nil {
		db.Close()
		return nil, err
	}
	return s, nil
}

func (s *Store) Close() error { return s.db.Close() }

// OpenExisting is for authentication: an unauthenticated request must not create
// an access store on a hub that has never enabled ordinary credentials.
func OpenExisting(root string) (*Store, error) {
	if _, err := os.Stat(filepath.Join(root, "access.db")); err != nil {
		return nil, err
	}
	return Open(root)
}

// accessSchema is the access database version this binary writes.
const accessSchema = 14

// MigrateGate, when set, is asked before an existing access database is
// moved from an older version to this binary's; a non-nil answer is
// returned instead of the migration. The binary sets it for a build that is
// not a release, with the same function it gives the project stores.
var MigrateGate func(path string, from, to int) error

// Schema is the access database version this binary writes.
const Schema = accessSchema

// PendingMigration reports the version of root's access database when it is
// older than this binary's, and 0 when it is absent, current or newer. It
// opens the file read-only.
func PendingMigration(root string) (int, error) {
	path := filepath.Join(root, "access.db")
	if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
		return 0, nil
	}
	// The access database is not in WAL mode, so a read-only open writes
	// nothing beside it. The URI is Open's, so the check reads the file Open
	// would migrate.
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
	if v > 0 && v < accessSchema {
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
	if v > 0 && v < accessSchema {
		return MigrateGate(path, v, accessSchema)
	}
	return nil
}

func (s *Store) migrate() error {
	var current int
	if err := s.db.QueryRow("PRAGMA user_version").Scan(&current); err != nil {
		return err
	}
	if current == accessSchema {
		return nil
	}
	if current > accessSchema {
		return fmt.Errorf("access schema %d is newer than supported schema %d", current, accessSchema)
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var version int
	if err := tx.QueryRow("PRAGMA user_version").Scan(&version); err != nil {
		return err
	}
	if version > accessSchema {
		return fmt.Errorf("access schema %d is newer than supported schema %d", version, accessSchema)
	}
	if version == 0 {
		_, err = tx.Exec(`
CREATE TABLE users(id TEXT PRIMARY KEY, name TEXT NOT NULL, disabled INTEGER NOT NULL DEFAULT 0);
CREATE TABLE access_groups(id TEXT PRIMARY KEY, name TEXT NOT NULL);
CREATE TABLE members(group_id TEXT NOT NULL REFERENCES access_groups(id), user_id TEXT NOT NULL REFERENCES users(id), PRIMARY KEY(group_id,user_id));
CREATE TABLE grants(project TEXT NOT NULL, kind TEXT NOT NULL CHECK(kind IN ('user','group')), subject TEXT NOT NULL, PRIMARY KEY(project,kind,subject));
CREATE TABLE tokens(id TEXT PRIMARY KEY, user_id TEXT NOT NULL REFERENCES users(id), label TEXT NOT NULL, project TEXT NOT NULL, digest TEXT NOT NULL UNIQUE, expires_at INTEGER NOT NULL, revoked INTEGER NOT NULL DEFAULT 0);
CREATE TABLE audit(id TEXT PRIMARY KEY, at TEXT NOT NULL, actor TEXT NOT NULL, action TEXT NOT NULL, subject TEXT NOT NULL);
PRAGMA user_version=1;`)
		if err != nil {
			return err
		}
		version = 1
	}
	if version == 1 {
		if _, err := tx.Exec(`ALTER TABLE tokens ADD COLUMN scope TEXT NOT NULL DEFAULT 'read-only' CHECK(scope IN ('user','project','read-only'));
UPDATE tokens SET scope=CASE WHEN project='' THEN 'read-only' ELSE 'project' END;
PRAGMA user_version=2;`); err != nil {
			return err
		}
		version = 2
	}
	if version == 2 {
		if _, err := tx.Exec(`
CREATE TABLE hub_identity(singleton INTEGER PRIMARY KEY CHECK(singleton=1), id TEXT NOT NULL UNIQUE);
CREATE TABLE team_access_profiles(
 id TEXT PRIMARY KEY,
 service_id TEXT NOT NULL,
 team_id TEXT NOT NULL,
 disabled INTEGER NOT NULL DEFAULT 0 CHECK(disabled IN (0,1)),
 UNIQUE(service_id,team_id)
);
CREATE TABLE team_profile_grants(
 project TEXT NOT NULL,
 profile_id TEXT NOT NULL REFERENCES team_access_profiles(id),
 PRIMARY KEY(project,profile_id)
);`); err != nil {
			return err
		}
		if _, err := tx.Exec("INSERT INTO hub_identity(singleton,id) VALUES(1,?)", uuidv7.New()); err != nil {
			return err
		}
		if _, err := tx.Exec("PRAGMA user_version=3"); err != nil {
			return err
		}
		version = 3
	}
	if version == 3 {
		// identity.v1 proof ledger. Secrets are stored only as SHA-256 digests.
		if _, err := tx.Exec(`
CREATE TABLE identity_peers(
 service_id TEXT PRIMARY KEY,
 hub_id TEXT NOT NULL,
 operation TEXT NOT NULL CHECK(operation='identity.redeem'),
 endpoint TEXT NOT NULL,
 tls_mode TEXT NOT NULL CHECK(tls_mode IN ('ca_dns','spki_sha256')),
 tls_value TEXT NOT NULL,
 disabled INTEGER NOT NULL DEFAULT 0 CHECK(disabled IN (0,1))
);
CREATE TABLE identity_peer_credentials(
 id TEXT PRIMARY KEY,
 service_id TEXT NOT NULL REFERENCES identity_peers(service_id),
 digest TEXT NOT NULL UNIQUE,
 created_at INTEGER NOT NULL,
 expires_at INTEGER NOT NULL,
 revoked INTEGER NOT NULL DEFAULT 0 CHECK(revoked IN (0,1))
);
CREATE TABLE identity_receipts(
 id TEXT PRIMARY KEY,
 digest TEXT NOT NULL UNIQUE,
 service_id TEXT NOT NULL,
 hub_id TEXT NOT NULL,
 challenge_id TEXT NOT NULL,
 user_id TEXT NOT NULL,
 token_id TEXT NOT NULL,
 created_ms INTEGER NOT NULL,
 expires_ms INTEGER NOT NULL,
 state TEXT NOT NULL CHECK(state IN ('live','superseded','redeemed'))
);
CREATE INDEX identity_receipts_binding ON identity_receipts(token_id,service_id,challenge_id,state);
CREATE INDEX identity_receipts_created ON identity_receipts(token_id,created_ms);
CREATE TABLE identity_redemptions(
 service_id TEXT NOT NULL,
 request_key TEXT NOT NULL,
 input_digest TEXT NOT NULL,
 id TEXT NOT NULL UNIQUE,
 receipt_id TEXT NOT NULL UNIQUE,
 hub_id TEXT NOT NULL,
 challenge_id TEXT NOT NULL,
 user_id TEXT NOT NULL,
 token_id TEXT NOT NULL,
 redeemed_ms INTEGER NOT NULL,
 PRIMARY KEY(service_id,request_key)
);
PRAGMA user_version=4;`); err != nil {
			return err
		}
		version = 4
	}
	if version == 4 {
		// A peer credential permits one operation (task C6b, D6-3a): the
		// redemption credentials issued so far keep identity.redeem, and
		// aicrew's read scope gets its own reservation.read credentials.
		if _, err := tx.Exec(`
ALTER TABLE identity_peer_credentials ADD COLUMN operation TEXT NOT NULL DEFAULT 'identity.redeem'
 CHECK(operation IN ('identity.redeem','reservation.read'));
PRAGMA user_version=5;`); err != nil {
			return err
		}
		version = 5
	}
	if version == 5 {
		// The first pilot's two peer operations (DESIGN-AIFORGE-PILOT-1 §3):
		// a column CHECK cannot be widened in place, so the credential table
		// is rebuilt with every row and its operation kept. Team profiles
		// gain the name aicrewd registers, unique per peer once set.
		if _, err := tx.Exec(`
CREATE TABLE identity_peer_credentials_v6(
 id TEXT PRIMARY KEY,
 service_id TEXT NOT NULL REFERENCES identity_peers(service_id),
 digest TEXT NOT NULL UNIQUE,
 created_at INTEGER NOT NULL,
 expires_at INTEGER NOT NULL,
 revoked INTEGER NOT NULL DEFAULT 0 CHECK(revoked IN (0,1)),
 operation TEXT NOT NULL DEFAULT 'identity.redeem'
  CHECK(operation IN ('identity.redeem','reservation.read','team.register','team.read'))
);
INSERT INTO identity_peer_credentials_v6(id,service_id,digest,created_at,expires_at,revoked,operation)
 SELECT id,service_id,digest,created_at,expires_at,revoked,operation FROM identity_peer_credentials;
DROP TABLE identity_peer_credentials;
ALTER TABLE identity_peer_credentials_v6 RENAME TO identity_peer_credentials;
ALTER TABLE team_access_profiles ADD COLUMN team_name TEXT NOT NULL DEFAULT '';
CREATE UNIQUE INDEX team_access_profiles_name ON team_access_profiles(service_id,team_name) WHERE team_name<>'';
PRAGMA user_version=6;`); err != nil {
			return err
		}
		version = 6
	}
	if version == 6 {
		// The D1 enrollment ledger (enrollment.v1): one row per bundle. The
		// subcode is kept only as its digest. The redemption columns stay
		// empty until D1-b serves the redemption route.
		if _, err := tx.Exec(`
CREATE TABLE enrollments(
 bundle_id TEXT PRIMARY KEY,
 purpose TEXT NOT NULL CHECK(purpose IN ('new_user','existing_user_reissue')),
 digest TEXT NOT NULL UNIQUE,
 input_digest TEXT NOT NULL,
 created_at INTEGER NOT NULL,
 expires_at INTEGER NOT NULL,
 issued_by TEXT NOT NULL,
 user_name TEXT NOT NULL DEFAULT '',
 revoked_at INTEGER,
 redeemed_at INTEGER,
 redeemed_user_id TEXT,
 redeemed_token_id TEXT,
 request_key TEXT,
 redeem_input_digest TEXT,
 delivery TEXT
);
PRAGMA user_version=7;`); err != nil {
			return err
		}
		version = 7
	}
	if version == 7 {
		// board.read, the board feed of aicrew's control plane: the
		// credential table is rebuilt as in schema 6 to widen its CHECK,
		// keeping every row and its operation.
		if _, err := tx.Exec(`
CREATE TABLE identity_peer_credentials_v8(
 id TEXT PRIMARY KEY,
 service_id TEXT NOT NULL REFERENCES identity_peers(service_id),
 digest TEXT NOT NULL UNIQUE,
 created_at INTEGER NOT NULL,
 expires_at INTEGER NOT NULL,
 revoked INTEGER NOT NULL DEFAULT 0 CHECK(revoked IN (0,1)),
 operation TEXT NOT NULL DEFAULT 'identity.redeem'
  CHECK(operation IN ('identity.redeem','reservation.read','team.register','team.read','board.read'))
);
INSERT INTO identity_peer_credentials_v8(id,service_id,digest,created_at,expires_at,revoked,operation)
 SELECT id,service_id,digest,created_at,expires_at,revoked,operation FROM identity_peer_credentials;
DROP TABLE identity_peer_credentials;
ALTER TABLE identity_peer_credentials_v8 RENAME TO identity_peer_credentials;
PRAGMA user_version=8;`); err != nil {
			return err
		}
		version = 8
	}
	if version == 8 {
		// task.read, one task's text for aicrew's offer: the credential
		// table is rebuilt as in schema 8 to widen its CHECK, keeping every
		// row and its operation.
		if _, err := tx.Exec(`
CREATE TABLE identity_peer_credentials_v9(
 id TEXT PRIMARY KEY,
 service_id TEXT NOT NULL REFERENCES identity_peers(service_id),
 digest TEXT NOT NULL UNIQUE,
 created_at INTEGER NOT NULL,
 expires_at INTEGER NOT NULL,
 revoked INTEGER NOT NULL DEFAULT 0 CHECK(revoked IN (0,1)),
 operation TEXT NOT NULL DEFAULT 'identity.redeem'
  CHECK(operation IN ('identity.redeem','reservation.read','team.register','team.read','board.read','task.read'))
);
INSERT INTO identity_peer_credentials_v9(id,service_id,digest,created_at,expires_at,revoked,operation)
 SELECT id,service_id,digest,created_at,expires_at,revoked,operation FROM identity_peer_credentials;
DROP TABLE identity_peer_credentials;
ALTER TABLE identity_peer_credentials_v9 RENAME TO identity_peer_credentials;
PRAGMA user_version=9;`); err != nil {
			return err
		}
		version = 9
	}
	if version == 9 {
		// A grant carries its access: read or write. Every grant made before
		// the kind existed let its user write, so it stays a write grant.
		if _, err := tx.Exec(`ALTER TABLE grants ADD COLUMN access TEXT NOT NULL DEFAULT 'write' CHECK(access IN ('read','write'));
PRAGMA user_version=10;`); err != nil {
			return err
		}
		version = 10
	}
	if version == 10 {
		// Team roles (architect, reviewer): assigned to a user in an aicrew
		// team profile by the hub administrator, or taken for a time by a
		// user the administrator marked may_take_roles. One-way: an older
		// binary still starts on this schema but refuses to open the access
		// store, so every access request answers 500.
		if _, err := tx.Exec(`ALTER TABLE users ADD COLUMN may_take_roles INTEGER NOT NULL DEFAULT 0 CHECK(may_take_roles IN (0,1));
CREATE TABLE team_roles(
 profile_id TEXT NOT NULL REFERENCES team_access_profiles(id),
 user_id TEXT NOT NULL REFERENCES users(id),
 role TEXT NOT NULL CHECK(role IN ('architect','reviewer')),
 assigned_by TEXT NOT NULL,
 assigned_at INTEGER NOT NULL,
 PRIMARY KEY(profile_id,user_id,role));
CREATE TABLE team_role_takings(
 id TEXT PRIMARY KEY,
 profile_id TEXT NOT NULL REFERENCES team_access_profiles(id),
 user_id TEXT NOT NULL REFERENCES users(id),
 role TEXT NOT NULL CHECK(role IN ('architect','reviewer')),
 taken_by_token TEXT NOT NULL,
 taken_at INTEGER NOT NULL,
 until INTEGER NOT NULL,
 ended_at INTEGER,
 ended_by TEXT);
CREATE INDEX team_role_takings_user ON team_role_takings(user_id, until);
CREATE INDEX team_role_takings_profile ON team_role_takings(profile_id, until);
PRAGMA user_version=11;`); err != nil {
			return err
		}
		version = 11
	}
	if version == 11 {
		// review.read, the team service's read of the review records on
		// its teams' tasks: the credential table is rebuilt as in schema 9
		// to widen its CHECK, keeping every row and its operation.
		if _, err := tx.Exec(`
CREATE TABLE identity_peer_credentials_v12(
 id TEXT PRIMARY KEY,
 service_id TEXT NOT NULL REFERENCES identity_peers(service_id),
 digest TEXT NOT NULL UNIQUE,
 created_at INTEGER NOT NULL,
 expires_at INTEGER NOT NULL,
 revoked INTEGER NOT NULL DEFAULT 0 CHECK(revoked IN (0,1)),
 operation TEXT NOT NULL DEFAULT 'identity.redeem'
  CHECK(operation IN ('identity.redeem','reservation.read','team.register','team.read','board.read','task.read','review.read'))
);
INSERT INTO identity_peer_credentials_v12(id,service_id,digest,created_at,expires_at,revoked,operation)
 SELECT id,service_id,digest,created_at,expires_at,revoked,operation FROM identity_peer_credentials;
DROP TABLE identity_peer_credentials;
ALTER TABLE identity_peer_credentials_v12 RENAME TO identity_peer_credentials;
PRAGMA user_version=12;`); err != nil {
			return err
		}
		version = 12
	}
	if version == 12 {
		// A credential carries a list of operations: the list moves to its
		// own table, one row per operation with the CHECK on each name, and
		// every credential of schema 12 becomes a list of its one operation.
		// The credential table is rebuilt without the operation column, as
		// in schema 12, keeping each row's id, digest, times and state.
		// The lists hang on identity_peer_credentials by ON DELETE CASCADE
		// with foreign keys on: a later migration that rebuilds that table
		// by DROP TABLE deletes every list, so it copies the lists out first,
		// as this step copies the operations.
		if _, err := tx.Exec(`
CREATE TEMP TABLE peer_ops_12 AS SELECT id,operation FROM identity_peer_credentials;
CREATE TABLE identity_peer_credentials_v13(
 id TEXT PRIMARY KEY,
 service_id TEXT NOT NULL REFERENCES identity_peers(service_id),
 digest TEXT NOT NULL UNIQUE,
 created_at INTEGER NOT NULL,
 expires_at INTEGER NOT NULL,
 revoked INTEGER NOT NULL DEFAULT 0 CHECK(revoked IN (0,1))
);
INSERT INTO identity_peer_credentials_v13(id,service_id,digest,created_at,expires_at,revoked)
 SELECT id,service_id,digest,created_at,expires_at,revoked FROM identity_peer_credentials;
DROP TABLE identity_peer_credentials;
ALTER TABLE identity_peer_credentials_v13 RENAME TO identity_peer_credentials;
CREATE TABLE identity_peer_credential_operations(
 credential_id TEXT NOT NULL REFERENCES identity_peer_credentials(id) ON DELETE CASCADE,
 operation TEXT NOT NULL
  CHECK(operation IN ('identity.redeem','reservation.read','team.register','team.read','board.read','task.read','review.read')),
 PRIMARY KEY(credential_id,operation)
) WITHOUT ROWID;
INSERT INTO identity_peer_credential_operations(credential_id,operation) SELECT id,operation FROM peer_ops_12;
DROP TABLE peer_ops_12;
PRAGMA user_version=13;`); err != nil {
			return err
		}
		version = 13
	}
	if version == 13 {
		// A credential can carry team.names: SQLite cannot change a CHECK,
		// so the lists' table is rebuilt with its rows under the wider one.
		// Nothing refers to it, so the rebuild deletes no other row.
		if _, err := tx.Exec(`
CREATE TABLE identity_peer_credential_operations_v14(
 credential_id TEXT NOT NULL REFERENCES identity_peer_credentials(id) ON DELETE CASCADE,
 operation TEXT NOT NULL
  CHECK(operation IN ('identity.redeem','reservation.read','team.register','team.read','board.read','task.read','review.read','team.names')),
 PRIMARY KEY(credential_id,operation)
) WITHOUT ROWID;
INSERT INTO identity_peer_credential_operations_v14(credential_id,operation) SELECT credential_id,operation FROM identity_peer_credential_operations;
DROP TABLE identity_peer_credential_operations;
ALTER TABLE identity_peer_credential_operations_v14 RENAME TO identity_peer_credential_operations;
PRAGMA user_version=14;`); err != nil {
			return err
		}
	}
	return tx.Commit()
}

type User struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Disabled bool   `json:"disabled"`
}
type Group struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}
type Member struct {
	GroupID string `json:"group_id"`
	UserID  string `json:"user_id"`
}
type Grant struct {
	Project string      `json:"project_instance"`
	Kind    string      `json:"kind"`
	Subject string      `json:"subject"`
	Access  GrantAccess `json:"access"`
}

// GrantAccess is what a project grant allows its user or group: read, or
// write (which includes read).
type GrantAccess string

const (
	GrantRead  GrantAccess = "read"
	GrantWrite GrantAccess = "write"
)

// ParseGrantAccess reads a grant's access; "" is a write grant, the only
// kind there was before grants carried one.
func ParseGrantAccess(s string) (GrantAccess, error) {
	switch GrantAccess(s) {
	case "", GrantWrite:
		return GrantWrite, nil
	case GrantRead:
		return GrantRead, nil
	}
	return "", fmt.Errorf("access must be read or write, not %q", s)
}

type Token struct {
	ID        string     `json:"id"`
	UserID    string     `json:"user_id"`
	Label     string     `json:"label"`
	Scope     TokenScope `json:"scope"`
	Project   string     `json:"project_instance,omitempty"`
	ExpiresAt time.Time  `json:"expires_at"`
	Revoked   bool       `json:"revoked"`
}
type Event struct {
	ID      string `json:"id"`
	At      string `json:"at"`
	Actor   string `json:"actor"`
	Action  string `json:"action"`
	Subject string `json:"subject"`
}
type Snapshot struct {
	Users   []User   `json:"users"`
	Groups  []Group  `json:"groups"`
	Members []Member `json:"members"`
	Grants  []Grant  `json:"grants"`
	Tokens  []Token  `json:"tokens"`
	Audit   []Event  `json:"recent_audit"`
}

func validName(name string) error {
	if strings.TrimSpace(name) != name || name == "" || len(name) > 128 || !utf8.ValidString(name) || strings.ContainsAny(name, "\r\n\x00") {
		return fmt.Errorf("name must be 1-128 UTF-8 bytes without surrounding whitespace or control lines")
	}
	for _, r := range name {
		if unicode.IsControl(r) {
			return fmt.Errorf("name contains a control character")
		}
	}
	return nil
}

func audit(tx *sql.Tx, actor, action, subject string) error {
	if actor == "" {
		return fmt.Errorf("authenticated actor is required")
	}
	_, err := tx.Exec("INSERT INTO audit VALUES(?,?,?,?,?)", uuidv7.New(), time.Now().UTC().Format(time.RFC3339Nano), actor, action, subject)
	return err
}
func (s *Store) change(actor, action, subject string, fn func(*sql.Tx) error) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err = fn(tx); err != nil {
		return err
	}
	if err = audit(tx, actor, action, subject); err != nil {
		return err
	}
	return tx.Commit()
}
func requireRow(tx *sql.Tx, table, id string) error {
	var n int
	// table is selected by these methods, never supplied as SQL by callers.
	if err := tx.QueryRow("SELECT count(*) FROM "+table+" WHERE id=?", id).Scan(&n); err != nil {
		return err
	}
	if n != 1 {
		return fmt.Errorf("unknown %s ID", table)
	}
	return nil
}

func (s *Store) CreateUser(actor, name string) (User, error) {
	if err := validName(name); err != nil {
		return User{}, err
	}
	u := User{ID: uuidv7.New(), Name: name}
	err := s.change(actor, "user.create", u.ID, func(tx *sql.Tx) error {
		_, err := tx.Exec("INSERT INTO users(id,name) VALUES(?,?)", u.ID, u.Name)
		return err
	})
	return u, err
}
func (s *Store) SetUser(actor, id, name string, disabled bool) error {
	if err := validName(name); err != nil {
		return err
	}
	return s.change(actor, "user.update", id, func(tx *sql.Tx) error {
		if err := requireRow(tx, "users", id); err != nil {
			return err
		}
		_, err := tx.Exec("UPDATE users SET name=?,disabled=? WHERE id=?", name, disabled, id)
		return err
	})
}
func (s *Store) CreateGroup(actor, name string) (Group, error) {
	if err := validName(name); err != nil {
		return Group{}, err
	}
	g := Group{ID: uuidv7.New(), Name: name}
	err := s.change(actor, "group.create", g.ID, func(tx *sql.Tx) error {
		_, err := tx.Exec("INSERT INTO access_groups VALUES(?,?)", g.ID, g.Name)
		return err
	})
	return g, err
}
func (s *Store) SetMember(actor, group, user string, present bool) error {
	return s.change(actor, fmt.Sprintf("member.%t", present), group+"/"+user, func(tx *sql.Tx) error {
		if err := requireRow(tx, "access_groups", group); err != nil {
			return err
		}
		if err := requireRow(tx, "users", user); err != nil {
			return err
		}
		query := "DELETE FROM members WHERE group_id=? AND user_id=?"
		if present {
			query = "INSERT OR IGNORE INTO members VALUES(?,?)"
		}
		_, err := tx.Exec(query, group, user)
		return err
	})
}

// SetGrant adds a write grant, or removes the grant whatever its access.
func (s *Store) SetGrant(actor, project, kind, subject string, present bool) error {
	if present {
		_, err := s.SetGrantAccess(actor, project, kind, subject, GrantWrite)
		return err
	}
	_, err := s.setGrant(actor, project, kind, subject, "", false)
	return err
}

// SetGrantAccess grants project to a user or group with the given access,
// replacing the access of a grant it already holds. previous is the access
// the subject's own grant had before, "" for none, so a caller can say when
// a read grant was raised to write.
func (s *Store) SetGrantAccess(actor, project, kind, subject string, access GrantAccess) (previous GrantAccess, err error) {
	if access != GrantRead && access != GrantWrite {
		return "", fmt.Errorf("access must be read or write, not %q", access)
	}
	return s.setGrant(actor, project, kind, subject, access, true)
}

func (s *Store) setGrant(actor, project, kind, subject string, access GrantAccess, present bool) (previous GrantAccess, err error) {
	if project == "" {
		return "", fmt.Errorf("project instance is required")
	}
	table := "users"
	if kind == "group" {
		table = "access_groups"
	} else if kind != "user" {
		return "", fmt.Errorf("kind must be user or group")
	}
	// The audit action of a write grant and of a removal is the one they
	// always had; a read grant is recorded as grant.read.
	action := fmt.Sprintf("grant.%t", present)
	if access == GrantRead {
		action = "grant.read"
	}
	err = s.change(actor, action, project+"/"+kind+"/"+subject, func(tx *sql.Tx) error {
		if err := requireRow(tx, table, subject); err != nil {
			return err
		}
		previous = ""
		if err := tx.QueryRow("SELECT access FROM grants WHERE project=? AND kind=? AND subject=?", project, kind, subject).Scan(&previous); err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if !present {
			_, err := tx.Exec("DELETE FROM grants WHERE project=? AND kind=? AND subject=?", project, kind, subject)
			return err
		}
		_, err := tx.Exec(`INSERT INTO grants(project,kind,subject,access) VALUES(?,?,?,?)
ON CONFLICT(project,kind,subject) DO UPDATE SET access=excluded.access`, project, kind, subject, access)
		return err
	})
	return previous, err
}

type rowQuery interface{ QueryRow(string, ...any) *sql.Row }

// IdentityExists reports whether kind ("user" or "group") and id name a
// known identity, disabled or not: an assignment must point at something
// real; whether it is still active is the reader's concern.
func (s *Store) IdentityExists(kind, id string) (bool, error) {
	table := map[string]string{"user": "users", "group": "access_groups"}[kind]
	if table == "" {
		return false, nil
	}
	var n int
	err := s.db.QueryRow("SELECT count(*) FROM "+table+" WHERE id=?", id).Scan(&n)
	return n == 1, err
}

// holdsGrant reports whether user is enabled and holds a current direct or
// group grant of either kind on project. Issuance asks only this: a
// project-scoped token may go to a reader, and what it may do is decided at
// each use (DecideWrite, CanReadToken).
func holdsGrant(q rowQuery, user, project string) (bool, error) {
	var n int
	err := q.QueryRow(`SELECT count(*) FROM users u WHERE u.id=? AND u.disabled=0 AND EXISTS(
SELECT 1 FROM grants g WHERE g.project=? AND ((g.kind='user' AND g.subject=u.id) OR
(g.kind='group' AND EXISTS(SELECT 1 FROM members m WHERE m.group_id=g.subject AND m.user_id=u.id))))`, user, project).Scan(&n)
	return n == 1, err
}

// Issue never accepts a role or an admin capability. Its return value is the
// only place the secret appears; snapshot/audit contain no digest or secret.
func (s *Store) Issue(actor, user, label, project string, expires time.Time) (Token, string, error) {
	return s.IssueScoped(actor, user, label, "", project, expires)
}

func (s *Store) IssueScoped(actor, user, label string, scope TokenScope, project string, expires time.Time) (Token, string, error) {
	scope, err := ResolveScope(scope, project)
	if err != nil {
		return Token{}, "", err
	}
	if err := validName(label); err != nil {
		return Token{}, "", err
	}
	if !expires.After(time.Now()) || expires.After(time.Now().Add(366*24*time.Hour)) {
		return Token{}, "", fmt.Errorf("expiry must be in the future and within 366 days")
	}
	var random [32]byte
	if _, err := rand.Read(random[:]); err != nil {
		return Token{}, "", err
	}
	secret := "aimem_user_" + hex.EncodeToString(random[:])
	sum := sha256.Sum256([]byte(secret))
	t := Token{ID: uuidv7.New(), UserID: user, Label: label, Scope: scope, Project: project, ExpiresAt: expires.UTC().Truncate(time.Second)}
	err = s.change(actor, "token.issue", t.ID, func(tx *sql.Tx) error {
		var disabled bool
		if err := tx.QueryRow("SELECT disabled FROM users WHERE id=?", user).Scan(&disabled); err != nil {
			return fmt.Errorf("unknown user: %w", err)
		}
		if disabled {
			return ErrDenied
		}
		if project != "" {
			ok, err := holdsGrant(tx, user, project)
			if err != nil {
				return err
			}
			if !ok {
				return ErrDenied
			}
		}
		_, err := tx.Exec("INSERT INTO tokens(id,user_id,label,project,digest,expires_at,scope) VALUES(?,?,?,?,?,?,?)", t.ID, user, label, project, hex.EncodeToString(sum[:]), t.ExpiresAt.Unix(), scope)
		return err
	})
	if err != nil {
		return Token{}, "", err
	}
	return t, secret, nil
}
func (s *Store) Revoke(actor, id string) error {
	return s.change(actor, "token.revoke", id, func(tx *sql.Tx) error {
		if err := requireRow(tx, "tokens", id); err != nil {
			return err
		}
		_, err := tx.Exec("UPDATE tokens SET revoked=1 WHERE id=?", id)
		return err
	})
}

type Identity struct {
	UserID  string     `json:"user_id"`
	TokenID string     `json:"token_id"`
	Name    string     `json:"name"`
	Scope   TokenScope `json:"scope"`
	Project string     `json:"project_instance,omitempty"`
}

func (s *Store) Authenticate(secret string) (Identity, error) {
	return s.AuthenticateContext(context.Background(), secret)
}

// AuthenticateContext is Authenticate with the wait for the store bounded by
// ctx; on expiry it returns ctx.Err().
func (s *Store) AuthenticateContext(ctx context.Context, secret string) (Identity, error) {
	sum := sha256.Sum256([]byte(secret))
	var id Identity
	err := s.db.QueryRowContext(ctx, `SELECT u.id,t.id,u.name,t.project,t.scope FROM tokens t JOIN users u ON u.id=t.user_id
WHERE t.digest=? AND t.revoked=0 AND t.expires_at>? AND u.disabled=0`, hex.EncodeToString(sum[:]), time.Now().Unix()).Scan(&id.UserID, &id.TokenID, &id.Name, &id.Project, &id.Scope)
	if errors.Is(err, sql.ErrNoRows) {
		return Identity{}, ErrDenied
	}
	return id, err
}

// TokenMeta returns a token's label and expiry. The identity answer reads
// them for the caller's own token, so a client can name the credential later,
// after the hub has stopped accepting it.
func (s *Store) TokenMeta(id string) (label string, expires time.Time, err error) {
	var unix int64
	err = s.db.QueryRow("SELECT label,expires_at FROM tokens WHERE id=?", id).Scan(&label, &unix)
	if err != nil {
		return "", time.Time{}, err
	}
	return label, time.Unix(unix, 0).UTC(), nil
}

// WriteDecision is the answer to a mutation of a project by an ordinary
// token.
type WriteDecision int

const (
	// WriteHidden: the token may not even read the project. The caller
	// answers exactly as it answers a project that does not exist.
	WriteHidden WriteDecision = iota
	// WriteReadOnly: the token reads the project (a read grant, or a
	// read-only-scope token) but may not write it. Its existence is no secret
	// from this caller, so the refusal says what a write needs.
	WriteReadOnly
	// WriteAllowed: a live user- or project-scope token of an enabled user
	// and a current direct or access-group write grant.
	WriteAllowed
)

// DecideWrite is the one decision on a mutation by an ordinary token: every
// task, epic, comment, triage and team-session write, the reservation owner
// check and the identity route's write answer come here. IDs come from
// authentication, but token state, scope and grants are read again on every
// call, so an in-process MCP call cannot retain stale authority.
func (s *Store) DecideWrite(user, token, project string) (WriteDecision, error) {
	if project == "" {
		return WriteHidden, nil
	}
	switch ok, err := s.writesProject(user, token, project); {
	case err != nil:
		return WriteHidden, err
	case ok:
		return WriteAllowed, nil
	}
	if ok, err := s.CanReadToken(user, token, project); err != nil || !ok {
		return WriteHidden, err
	}
	return WriteReadOnly, nil
}

// writesProject is DecideWrite's write test: a live user- or project-scope
// token of an enabled user, and a current direct or access-group write grant.
func (s *Store) writesProject(user, token, project string) (bool, error) {
	var n int
	err := s.db.QueryRow(`SELECT count(*) FROM tokens t JOIN users u ON u.id=t.user_id
WHERE t.id=? AND u.id=? AND u.disabled=0 AND t.revoked=0 AND t.expires_at>?
AND ((t.scope='user' AND t.project='') OR (t.scope='project' AND t.project=?))
AND EXISTS(SELECT 1 FROM grants g WHERE g.project=? AND g.access='write' AND
((g.kind='user' AND g.subject=u.id) OR (g.kind='group' AND EXISTS
(SELECT 1 FROM members m WHERE m.group_id=g.subject AND m.user_id=u.id))))`,
		token, user, time.Now().Unix(), project, project).Scan(&n)
	return n == 1, err
}

// CanReadToken is the project read check for task, knowledge and
// repository reads: DecideWrite's live token and enabled user, with two
// differences. A read-only-scope token qualifies too, and a grant of either
// kind, read or write, is enough.
func (s *Store) CanReadToken(user, token, project string) (bool, error) {
	if project == "" {
		return false, nil
	}
	var n int
	err := s.db.QueryRow(`SELECT count(*) FROM tokens t JOIN users u ON u.id=t.user_id
WHERE t.id=? AND u.id=? AND u.disabled=0 AND t.revoked=0 AND t.expires_at>?
AND (((t.scope='user' OR t.scope='read-only') AND t.project='') OR (t.scope='project' AND t.project=?))
AND EXISTS(SELECT 1 FROM grants g WHERE g.project=? AND
((g.kind='user' AND g.subject=u.id) OR (g.kind='group' AND EXISTS
(SELECT 1 FROM members m WHERE m.group_id=g.subject AND m.user_id=u.id))))`,
		token, user, time.Now().Unix(), project, project).Scan(&n)
	return n == 1, err
}

// TokenLive reports whether token is a live, unexpired credential of the
// enabled user whose scope reaches project. It checks no grant.
func (s *Store) TokenLive(user, token, project string) (bool, error) {
	if project == "" {
		return false, nil
	}
	var n int
	err := s.db.QueryRow(`SELECT count(*) FROM tokens t JOIN users u ON u.id=t.user_id
WHERE t.id=? AND u.id=? AND u.disabled=0 AND t.revoked=0 AND t.expires_at>?
AND ((t.scope='user' AND t.project='') OR (t.scope='project' AND t.project=?))`,
		token, user, time.Now().Unix(), project).Scan(&n)
	return n == 1, err
}

// Snapshot is an administrator-only view. Audit is bounded; credentials remain
// usable regardless of whether their metadata has been listed.
// AuditLimit bounds one audit read.
const AuditLimit = 1000

// AuditEvents returns the administration audit, newest first: events at
// or after since (the zero time: no bound), by actor and of action when
// those are given, at most limit (1..AuditLimit).
func (s *Store) AuditEvents(since time.Time, actor, action string, limit int) ([]Event, error) {
	if limit < 1 || limit > AuditLimit {
		return nil, fmt.Errorf("limit must be 1-%d", AuditLimit)
	}
	q := "SELECT id,at,actor,action,subject FROM audit WHERE 1=1"
	var args []any
	if !since.IsZero() {
		// at is RFC 3339 in UTC with a fixed-width date and time, so the
		// second's prefix orders it; a fraction only follows the second.
		q += " AND at >= ?"
		args = append(args, since.UTC().Format("2006-01-02T15:04:05"))
	}
	if actor != "" {
		q += " AND actor = ?"
		args = append(args, actor)
	}
	if action != "" {
		q += " AND action = ?"
		args = append(args, action)
	}
	q += " ORDER BY id DESC LIMIT ?"
	args = append(args, limit)
	rows, err := s.db.Query(q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Event{}
	for rows.Next() {
		var v Event
		if err := rows.Scan(&v.ID, &v.At, &v.Actor, &v.Action, &v.Subject); err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

func (s *Store) Snapshot() (Snapshot, error) {
	out := Snapshot{Users: []User{}, Groups: []Group{}, Members: []Member{}, Grants: []Grant{}, Tokens: []Token{}, Audit: []Event{}}
	queries := []struct {
		query string
		scan  func(*sql.Rows) error
	}{
		{"SELECT id,name,disabled FROM users ORDER BY id", func(r *sql.Rows) error {
			var v User
			err := r.Scan(&v.ID, &v.Name, &v.Disabled)
			out.Users = append(out.Users, v)
			return err
		}},
		{"SELECT id,name FROM access_groups ORDER BY id", func(r *sql.Rows) error {
			var v Group
			err := r.Scan(&v.ID, &v.Name)
			out.Groups = append(out.Groups, v)
			return err
		}},
		{"SELECT group_id,user_id FROM members ORDER BY group_id,user_id", func(r *sql.Rows) error {
			var v Member
			err := r.Scan(&v.GroupID, &v.UserID)
			out.Members = append(out.Members, v)
			return err
		}},
		{"SELECT project,kind,subject,access FROM grants ORDER BY project,kind,subject", func(r *sql.Rows) error {
			var v Grant
			err := r.Scan(&v.Project, &v.Kind, &v.Subject, &v.Access)
			out.Grants = append(out.Grants, v)
			return err
		}},
		{"SELECT id,user_id,label,project,expires_at,revoked,scope FROM tokens ORDER BY id", func(r *sql.Rows) error {
			var v Token
			var expiry int64
			err := r.Scan(&v.ID, &v.UserID, &v.Label, &v.Project, &expiry, &v.Revoked, &v.Scope)
			v.ExpiresAt = time.Unix(expiry, 0).UTC()
			out.Tokens = append(out.Tokens, v)
			return err
		}},
		{"SELECT id,at,actor,action,subject FROM audit ORDER BY id DESC LIMIT 100", func(r *sql.Rows) error {
			var v Event
			err := r.Scan(&v.ID, &v.At, &v.Actor, &v.Action, &v.Subject)
			out.Audit = append(out.Audit, v)
			return err
		}},
	}
	for _, q := range queries {
		rows, err := s.db.Query(q.query)
		if err != nil {
			return Snapshot{}, err
		}
		for rows.Next() {
			if err = q.scan(rows); err != nil {
				rows.Close()
				return Snapshot{}, err
			}
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return Snapshot{}, err
		}
	}
	return out, nil
}
