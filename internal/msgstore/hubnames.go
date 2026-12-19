package msgstore

import (
	"crypto/subtle"
	"database/sql"
	"encoding/base64"
	"errors"
	"fmt"
	"strings"
)

// migrate9 adds version 9: the registry column admits a hub name. SQLite
// cannot change a CHECK, so names is rebuilt with its rows; claims and
// wake_settings refer to it by name, which stays. The migration runs with
// the foreign keys off (Store.migrate) and checks them before its commit.
// A version 8 binary reads a version 9 file as newer and refuses it, so the
// step is one-way; no row of the local store is ever "hub".
func migrate9(tx *sql.Tx) error {
	_, err := tx.Exec(`
CREATE TABLE names_v9(
 name TEXT PRIMARY KEY,
 registry TEXT NOT NULL CHECK(registry IN ('local','hub')),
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
INSERT INTO names_v9(name, registry, owner, client, host, checkout, role, state, key_digest, key_generation, created_at, updated_at)
 SELECT name, registry, owner, client, host, checkout, role, state, key_digest, key_generation, created_at, updated_at FROM names;
DROP TABLE names;
ALTER TABLE names_v9 RENAME TO names;`)
	return err
}

// foreignKeysHold refuses a migration from version from that would leave
// a row referring to a row that is not there. Such a row may also have been
// there before the step: either way nothing is changed.
func foreignKeysHold(tx *sql.Tx, from int) error {
	rows, err := tx.Query(`PRAGMA foreign_key_check`)
	if err != nil {
		return err
	}
	defer rows.Close()
	if rows.Next() {
		var table, parent string
		var rowid sql.NullInt64
		var fkid int
		if err := rows.Scan(&table, &rowid, &parent, &fkid); err != nil {
			return err
		}
		return fmt.Errorf("the messages database holds a row of %s that refers to a row that is not there (PRAGMA foreign_key_check), so it is not migrated; it stays at version %d", table, from)
	}
	return rows.Err()
}

// HubActor is who acts on a hub name: the hub's administrator (Admin set,
// Label naming the admin credential) or a hub user's ordinary token
// (UserID and TokenID). It is recorded in the name's history.
type HubActor struct {
	Admin   bool
	Label   string
	UserID  string
	TokenID string
}

// record is the actor as the history records it: never a secret.
func (a HubActor) record() string {
	if a.Admin {
		return "admin " + a.Label
	}
	return "user " + a.UserID + " token " + a.TokenID
}

// hubOnly refuses a hub-name call on the local store.
func (s *Store) hubOnly() error {
	if s.registry != RegistryHub {
		return errors.New("a hub name's call reached the local store")
	}
	return nil
}

// errHubUnknown is the one answer for a name the caller may not see: it
// does not say whether the name exists.
func errHubUnknown(name string) error {
	return refuse("not_found", "no hub name %s is registered for you", name)
}

// HubRegister adds a hub name owned by the hub user owner, with no key: the
// owner sets the key from the agent's machine (HubSetKey). Only the hub's
// administrator registers (the server's rule).
func (s *Store) HubRegister(name, client, role, owner string, by HubActor) (Name, error) {
	if err := s.hubOnly(); err != nil {
		return Name{}, err
	}
	if err := CheckHubRegister(name, client, role); err != nil {
		return Name{}, err
	}
	if owner == "" {
		return Name{}, refuse("invalid", "the owner is required")
	}
	var out Name
	err := s.write(func(tx *sql.Tx) error {
		var one int
		switch err := tx.QueryRow(`SELECT 1 FROM names WHERE name = ?`, name).Scan(&one); {
		case err == nil:
			return refuse("exists", "the hub name %s is already registered", name)
		case !errors.Is(err, sql.ErrNoRows):
			return err
		}
		now := s.now()
		if _, err := tx.Exec(`INSERT INTO names(name, registry, owner, client, host, checkout, role, state, key_digest, key_generation, created_at, updated_at)
VALUES(?,?,?,?,'','',?,'active','',0,?,?)`, name, RegistryHub, owner, client, role, now, now); err != nil {
			return err
		}
		if err := s.step("register"); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO claims(name, holder, generation, claimed_at) VALUES(?, '', 0, '')`, name); err != nil {
			return err
		}
		if err := s.event(tx, name, by.record(), "registered", "owner "+owner+", client "+client); err != nil {
			return err
		}
		var err error
		out, err = s.get(tx, name)
		return err
	})
	return out, err
}

// CheckHubRegister checks a register's own fields: the name, the client
// and the role. The hub checks them before it opens or creates its store,
// so a register refused for them creates nothing.
func CheckHubRegister(name, client, role string) error {
	return checkHubName(name, client, role, true)
}

// checkHubName is CheckHubRegister with the role optional: a team member's
// name may have none, since aicrew may not name one.
func checkHubName(name, client, role string, roleRequired bool) error {
	if err := HubReg.ValidName(name); err != nil {
		return err
	}
	return checkClient(client, role, roleRequired)
}

// checkClientRole is a team member's client and role: the client one of
// Clients, the role optional.
func checkClientRole(client, role string) error { return checkClient(client, role, false) }

func checkClient(client, role string, roleRequired bool) error {
	known := false
	for _, c := range Clients {
		known = known || client == c
	}
	if !known {
		return refuse("invalid", "the client is one of %s", strings.Join(Clients, ", "))
	}
	return validLine("role", role, 200, roleRequired)
}

// hubRow reads what a hub call decides on, inside tx: the owner, the state
// and the key digest. A name of another registry is not there.
func (s *Store) hubRow(tx *sql.Tx, name string) (owner, state, digest string, err error) {
	err = tx.QueryRow(`SELECT owner, state, key_digest FROM names WHERE name = ? AND registry = ?`, name, s.registry).Scan(&owner, &state, &digest)
	if errors.Is(err, sql.ErrNoRows) {
		return "", "", "", errHubUnknown(name)
	}
	return owner, state, digest, err
}

// mayAct says whether by may act on a name owned by owner: the
// administrator when admin is allowed, else only the owner.
func mayAct(by HubActor, owner string, admin bool) bool {
	if by.Admin {
		return admin
	}
	return by.UserID != "" && by.UserID == owner
}

// HubSetState disables or enables a hub name (the administrator's).
// Disabling ends its live claim, and enabling does not restore it.
func (s *Store) HubSetState(name, state string, by HubActor) (Name, error) {
	if err := s.hubOnly(); err != nil {
		return Name{}, err
	}
	if err := s.reg.ValidName(name); err != nil {
		return Name{}, err
	}
	if state != "active" && state != "disabled" {
		return Name{}, refuse("invalid", "the state is active or disabled")
	}
	var out Name
	err := s.write(func(tx *sql.Tx) error {
		owner, cur, _, err := s.hubRow(tx, name)
		if err != nil {
			return err
		}
		if !mayAct(by, owner, true) || !by.Admin {
			return errHubUnknown(name)
		}
		// The administrator's disable is recorded as the administrator's,
		// also over a peer's: a peer's ensure never enables such a name.
		// The administrator's enable enables a name whoever disabled it.
		var disabledBy string
		if err := tx.QueryRow(`SELECT disabled_by FROM names WHERE name = ? AND registry = ?`, name, s.registry).Scan(&disabledBy); err != nil {
			return err
		}
		if cur == state && state == "disabled" && disabledBy != "admin" {
			if _, err := tx.Exec(`UPDATE names SET disabled_by = 'admin', updated_at = ? WHERE name = ? AND registry = ?`, s.now(), name, s.registry); err != nil {
				return err
			}
			if err := s.event(tx, name, by.record(), "disabled", "over the peer's disable"); err != nil {
				return err
			}
		}
		if cur != state {
			newBy := ""
			if state == "disabled" {
				newBy = "admin"
			}
			if _, err := tx.Exec(`UPDATE names SET state = ?, disabled_by = ?, updated_at = ? WHERE name = ? AND registry = ?`, state, newBy, s.now(), name, s.registry); err != nil {
				return err
			}
			if err := s.step("state"); err != nil {
				return err
			}
			action := "enabled"
			if state == "disabled" {
				action = "disabled"
				if err := release(tx, name); err != nil {
					return err
				}
			}
			if err := s.event(tx, name, by.record(), action, ""); err != nil {
				return err
			}
		}
		out, err = s.get(tx, name)
		return err
	})
	return out, err
}

// HubSetKey sets a hub name's key by its digest: the key is made and kept on
// the agent's machine, and only its digest reaches the hub. Only the owner
// sets it, and only while the name is active. A set ends the live claim:
// every claim after it needs the new key.
func (s *Store) HubSetKey(name, digest string, by HubActor) (Name, error) {
	if err := s.hubOnly(); err != nil {
		return Name{}, err
	}
	if err := s.reg.ValidName(name); err != nil {
		return Name{}, err
	}
	if !validDigest(digest) {
		return Name{}, refuse("invalid", "the key digest is 64 lowercase hex digits")
	}
	return s.hubKey(name, digest, by, false)
}

// HubRevokeKey removes a hub name's key: its owner's or the
// administrator's. The live claim ends, and no claim succeeds until the
// owner sets a key again.
func (s *Store) HubRevokeKey(name string, by HubActor) (Name, error) {
	if err := s.hubOnly(); err != nil {
		return Name{}, err
	}
	if err := s.reg.ValidName(name); err != nil {
		return Name{}, err
	}
	return s.hubKey(name, "", by, true)
}

func (s *Store) hubKey(name, digest string, by HubActor, admin bool) (Name, error) {
	var out Name
	err := s.write(func(tx *sql.Tx) error {
		owner, state, _, err := s.hubRow(tx, name)
		if err != nil {
			return err
		}
		if !mayAct(by, owner, admin) {
			return errHubUnknown(name)
		}
		if digest != "" && state != "active" {
			return refuse("disabled", "the hub name %s is disabled; the hub's administrator enables it before a key is set", name)
		}
		if _, err := tx.Exec(`UPDATE names SET key_digest = ?, key_generation = key_generation + 1, updated_at = ? WHERE name = ? AND registry = ?`, digest, s.now(), name, s.registry); err != nil {
			return err
		}
		if err := s.step("key"); err != nil {
			return err
		}
		if err := release(tx, name); err != nil {
			return err
		}
		action := "key_reissued"
		if digest == "" {
			action = "key_revoked"
		}
		if err := s.event(tx, name, by.record(), action, ""); err != nil {
			return err
		}
		out, err = s.get(tx, name)
		return err
	})
	return out, err
}

// HubClaim makes session the holder of a hub name, for its owner's token
// with the name's key. There is no lease and no process to watch: a claim
// ends only by its release, a take-over, a key set or revoke, or a disable.
// Every successful claim answers a new handle once (Name.Handle), the
// holding session's repeated claim included, and ends the handle and the
// kept fetch of the claim before it: a claim whose answer was lost is made
// again. The session that released the claim takes it back with its
// generation; a claim while another session holds the name is refused
// unless takeOver, which moves it with a new generation. A name without a
// key and a wrong or old key are refused, each with its own reason; only
// the owner reaches either.
func (s *Store) HubClaim(name, key, session string, takeOver bool, by HubActor) (Name, error) {
	if err := s.hubOnly(); err != nil {
		return Name{}, err
	}
	if err := s.reg.ValidName(name); err != nil {
		return Name{}, err
	}
	if err := ValidSession(session); err != nil {
		return Name{}, err
	}
	if err := sessionHoldsNoKey(session, key, ""); err != nil {
		return Name{}, err
	}
	if err := sessionHoldsNoHandle(session); err != nil {
		return Name{}, err
	}
	handle, err := newHandle()
	if err != nil {
		return Name{}, err
	}
	var refusal error
	var out Name
	err = s.write(func(tx *sql.Tx) error {
		owner, state, digest, err := s.hubRow(tx, name)
		if err != nil {
			return err
		}
		if by.Admin || !mayAct(by, owner, false) {
			return errHubUnknown(name)
		}
		if err := sessionHoldsNoKey(session, key, digest); err != nil {
			return err
		}
		var holder, releasedBy string
		var gen int64
		if err := tx.QueryRow(`SELECT holder, generation, released_by FROM claims WHERE name = ?`, name).Scan(&holder, &gen, &releasedBy); err != nil {
			return err
		}
		switch {
		case state != "active":
			refusal = refuse("disabled", "the hub name %s is disabled; the hub's administrator enables it", name)
		case digest == "":
			refusal = refuse("key", "the hub name %s has no key; its owner sets one with `aimem names hub key %s`", name, name)
		case !ValidKey(key) || subtle.ConstantTimeCompare([]byte(Digest(key)), []byte(digest)) != 1:
			refusal = refuse("key", "the key does not match the hub name %s", name)
		case holder != "" && holder != session && !takeOver:
			refusal = refuse("held", "the hub name %s is held by another session; claim it with take_over to take it over", name)
		}
		if refusal != nil {
			return s.event(tx, name, by.record(), "claim_refused", refusal.Error())
		}
		action, detail := "claimed", "session "+session
		switch {
		case holder == session:
			detail = "session " + session + " claims again; the handle of its claim before is ended"
		case holder == "" && releasedBy == session:
			detail = "session " + session + " takes back the claim it released"
		case holder != "":
			gen++
			action, detail = "taken_over", fmt.Sprintf("session %s replaces session %s", session, holder)
		default:
			gen++
		}
		if _, err := tx.Exec(`UPDATE claims SET holder = ?, generation = ?, claimed_at = ?, `+noProcess+`, handle_digest = ?, `+fetchCleared+`, released_by = '', released_at = '' WHERE name = ?`,
			session, gen, s.now(), Digest(handle), name); err != nil {
			return err
		}
		if err := s.step("claim"); err != nil {
			return err
		}
		if err := s.event(tx, name, by.record(), action, fmt.Sprintf("%s, generation %d", detail, gen)); err != nil {
			return err
		}
		out, err = s.get(tx, name)
		out.HolderChanged = holder != session
		return err
	})
	if err != nil {
		return Name{}, err
	}
	if refusal != nil {
		return Name{}, refusal
	}
	out.Handle = handle
	return out, nil
}

// errSessionKey is the one answer for a session id that holds a name key:
// the id is stored, recorded and repeated back, so it never carries one.
var errSessionKey = refuse("invalid", "a session id must not hold a name key or its digest; nothing was changed")

// sessionHoldsNoKey refuses a session id that holds a name key, the random
// part of one, or the name's digest: the key prefix in any case, the
// request's own key without its prefix, and, given the name's digest, that
// digest in any case and any run of a key's length that is the name's key
// without its prefix. A session id is at most 128 characters, so the runs
// are few.
func sessionHoldsNoKey(session, key, digest string) error {
	if strings.Contains(strings.ToLower(session), strings.ToLower(KeyPrefix)) {
		return errSessionKey
	}
	if rest := strings.TrimPrefix(key, KeyPrefix); len(rest) >= 16 && strings.Contains(session, rest) {
		return errSessionKey
	}
	if digest == "" {
		return nil
	}
	if strings.Contains(strings.ToLower(session), strings.ToLower(digest)) {
		return errSessionKey
	}
	n := base64.RawURLEncoding.EncodedLen(32)
	for i := 0; i+n <= len(session); i++ {
		if subtle.ConstantTimeCompare([]byte(Digest(KeyPrefix+session[i:i+n])), []byte(digest)) == 1 {
			return errSessionKey
		}
	}
	return nil
}

// HubRelease ends the claim of the session that holds a hub name, for its
// owner's token with the name's key. The generation stays, and the same
// session claiming again with no claim between takes it back unchanged.
func (s *Store) HubRelease(name, key, session string, by HubActor) (Name, error) {
	if err := s.hubOnly(); err != nil {
		return Name{}, err
	}
	if err := s.reg.ValidName(name); err != nil {
		return Name{}, err
	}
	if err := ValidSession(session); err != nil {
		return Name{}, err
	}
	if err := sessionHoldsNoKey(session, key, ""); err != nil {
		return Name{}, err
	}
	if err := sessionHoldsNoHandle(session); err != nil {
		return Name{}, err
	}
	var out Name
	err := s.write(func(tx *sql.Tx) error {
		owner, _, digest, err := s.hubRow(tx, name)
		if err != nil {
			return err
		}
		if by.Admin || !mayAct(by, owner, false) {
			return errHubUnknown(name)
		}
		if err := sessionHoldsNoKey(session, key, digest); err != nil {
			return err
		}
		var holder string
		var gen int64
		if err := tx.QueryRow(`SELECT holder, generation FROM claims WHERE name = ?`, name).Scan(&holder, &gen); err != nil {
			return err
		}
		switch {
		case digest == "" || !ValidKey(key) || subtle.ConstantTimeCompare([]byte(Digest(key)), []byte(digest)) != 1:
			return refuse("key", "the key does not match the hub name %s", name)
		case holder != session:
			return refuse("not_holder", "this session does not hold the hub name %s; nothing was released", name)
		}
		now := s.now()
		if _, err := tx.Exec(`UPDATE claims SET holder = '', claimed_at = '', `+claimCleared+`, released_by = ?, released_at = ? WHERE name = ?`, session, now, name); err != nil {
			return err
		}
		if err := s.step("release"); err != nil {
			return err
		}
		if err := s.event(tx, name, by.record(), "released", fmt.Sprintf("session %s, generation %d", session, gen)); err != nil {
			return err
		}
		out, err = s.get(tx, name)
		return err
	})
	return out, err
}

// HubGet reads one hub name for by: the administrator reads every name, a
// hub user only the names they own.
func (s *Store) HubGet(name string, by HubActor) (Name, error) {
	if err := s.hubOnly(); err != nil {
		return Name{}, err
	}
	if err := s.reg.ValidName(name); err != nil {
		return Name{}, err
	}
	n, err := s.get(s.db, name)
	if err != nil {
		var r *Refusal
		if errors.As(err, &r) && r.Kind == "not_found" {
			return Name{}, errHubUnknown(name)
		}
		return Name{}, err
	}
	if !mayAct(by, n.Owner, true) {
		return Name{}, errHubUnknown(name)
	}
	return n, nil
}

// HubList lists the hub names by may read: every one for the
// administrator, a hub user's own for their token.
func (s *Store) HubList(by HubActor) ([]Name, error) {
	if err := s.hubOnly(); err != nil {
		return nil, err
	}
	all, err := s.List()
	if err != nil {
		return nil, err
	}
	out := []Name{}
	for _, n := range all {
		if mayAct(by, n.Owner, true) {
			out = append(out, n)
		}
	}
	return out, nil
}

// HubEvents is a hub name's history for by, as HubGet decides who reads it.
func (s *Store) HubEvents(name string, by HubActor) ([]Event, error) {
	if _, err := s.HubGet(name, by); err != nil {
		return nil, err
	}
	return s.Events(name)
}
