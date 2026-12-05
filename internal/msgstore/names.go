package msgstore

import (
	"crypto/subtle"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"unicode"
)

// Registry is the one registry of this goal: the machine's local service.
// A hub registry comes with the hub channel.
const Registry = "local"

// Clients a name may be registered for: the service picks the delivery
// adapter by it in a later part.
var Clients = []string{"claude-code", "codex", "opencode"}

// ValidName checks a name: 1 to 64 characters of lowercase letters, digits,
// '-' and '.', starting with a letter or a digit, and never "all", which is
// the recipient value for every participant of a conversation. A name
// carries no ':', so an address can carry its registry in front of it.
func ValidName(name string) error {
	if name == "" || len(name) > 64 {
		return refuse("invalid", "a name is 1 to 64 characters long")
	}
	for i, r := range name {
		ok := (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || (i > 0 && (r == '-' || r == '.'))
		if !ok {
			return refuse("invalid", "the name %s is not valid: use lowercase letters, digits, '-' and '.', starting with a letter or a digit", quote(name))
		}
	}
	if name == "all" {
		return refuse("invalid", `"all" is not a name: it addresses every participant of a conversation`)
	}
	if conversationLike(name) {
		return refuse("invalid", "the name %s is not valid: 'c' followed by digits only is a conversation's address (local:%s)", quote(name), name)
	}
	return nil
}

// Address is how a tool shows a name: its registry, a colon and the name.
func Address(name string) string { return Registry + ":" + name }

// ParseAddress reads a name as a person or a tool gives it: "local:NAME",
// or a bare NAME, which in this goal is a local name.
func ParseAddress(addr string) (string, error) {
	name := addr
	if reg, rest, ok := strings.Cut(addr, ":"); ok {
		if reg != Registry {
			return "", refuse("invalid", "the address %s names the registry %s; this machine's local service knows only %q names", quote(addr), quote(reg), Registry)
		}
		name = rest
	}
	if err := ValidName(name); err != nil {
		return "", err
	}
	return name, nil
}

// ValidSession checks a client's session id as the claim records it.
func ValidSession(id string) error {
	if id == "" || len(id) > 128 {
		return refuse("invalid", "a session id is 1 to 128 characters long")
	}
	for _, r := range id {
		if !(r < unicode.MaxASCII && (unicode.IsLetter(r) || unicode.IsDigit(r) || strings.ContainsRune("-_.:", r))) {
			return refuse("invalid", "a session id holds only ASCII letters, digits and '-', '_', '.', ':'")
		}
	}
	return nil
}

func validLine(field, v string, max int, required bool) error {
	if required && strings.TrimSpace(v) == "" {
		return refuse("invalid", "the %s is required", field)
	}
	if len(v) > max {
		return refuse("invalid", "the %s is at most %d bytes", field, max)
	}
	for _, r := range v {
		if unicode.IsControl(r) || IsLineBreak(r) || r == unicode.ReplacementChar {
			return refuse("invalid", "the %s is one line of text", field)
		}
	}
	return nil
}

// NewName is a registration as the operator's command sends it. The key
// itself never reaches the service: only its digest.
type NewName struct {
	Name      string `json:"name"`
	Client    string `json:"client"`
	Role      string `json:"role"`
	Checkout  string `json:"checkout"`
	KeyDigest string `json:"key_digest"`
}

// Name is a registered name as the directory shows it. It holds no key and
// no key digest.
type Name struct {
	Name          string `json:"name"`
	Address       string `json:"address"`
	Registry      string `json:"registry"`
	Owner         string `json:"owner"`
	Client        string `json:"client"`
	Host          string `json:"host"`
	Checkout      string `json:"checkout"`
	Role          string `json:"role"`
	State         string `json:"state"`
	HasKey        bool   `json:"has_key"`
	KeyGeneration int64  `json:"key_generation"`
	Holder        string `json:"holder"`
	Claim         int64  `json:"claim_generation"`
	ClaimedAt     string `json:"claimed_at,omitempty"`
	CreatedAt     string `json:"created_at"`
	UpdatedAt     string `json:"updated_at"`
}

// Event is one record of a name's history.
type Event struct {
	At     string `json:"at"`
	Actor  string `json:"actor"`
	Action string `json:"action"`
	Detail string `json:"detail"`
}

// Operator is the actor of every command the operator runs.
const Operator = "operator"

// Register adds a name to the registry with the digest of its key. owner
// and host are the service's own: the OS user it runs as and its machine.
func (s *Store) Register(n NewName, owner, host string) (Name, error) {
	if err := ValidName(n.Name); err != nil {
		return Name{}, err
	}
	known := false
	for _, c := range Clients {
		known = known || n.Client == c
	}
	if !known {
		return Name{}, refuse("invalid", "the client is one of %s", strings.Join(Clients, ", "))
	}
	if err := validLine("role", n.Role, 200, true); err != nil {
		return Name{}, err
	}
	if err := validLine("checkout", n.Checkout, 1024, false); err != nil {
		return Name{}, err
	}
	if !validDigest(n.KeyDigest) {
		return Name{}, refuse("invalid", "the key digest is 64 lowercase hex digits")
	}
	var out Name
	err := s.write(func(tx *sql.Tx) error {
		var one int
		switch err := tx.QueryRow(`SELECT 1 FROM names WHERE name = ?`, n.Name).Scan(&one); {
		case err == nil:
			return refuse("exists", "the name %s is already registered", n.Name)
		case !errors.Is(err, sql.ErrNoRows):
			return err
		}
		now := s.now()
		if _, err := tx.Exec(`INSERT INTO names(name, registry, owner, client, host, checkout, role, state, key_digest, key_generation, created_at, updated_at)
VALUES(?,?,?,?,?,?,?,'active',?,1,?,?)`, n.Name, Registry, owner, n.Client, host, n.Checkout, n.Role, n.KeyDigest, now, now); err != nil {
			return err
		}
		if err := s.step("register"); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO claims(name, holder, generation, claimed_at) VALUES(?, '', 0, '')`, n.Name); err != nil {
			return err
		}
		if err := s.event(tx, n.Name, Operator, "registered", "client "+n.Client); err != nil {
			return err
		}
		var err error
		out, err = get(tx, n.Name)
		return err
	})
	if err != nil {
		return Name{}, err
	}
	return out, nil
}

// write runs fn in one transaction: every write of the registry is whole
// or absent.
func (s *Store) write(fn func(tx *sql.Tx) error) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := fn(tx); err != nil {
		return err
	}
	return tx.Commit()
}

const nameColumns = `n.name, n.registry, n.owner, n.client, n.host, n.checkout, n.role, n.state, n.key_digest != '', n.key_generation, c.holder, c.generation, c.claimed_at, n.created_at, n.updated_at`

type scanner interface{ Scan(dest ...any) error }

// querier is the database or a transaction: a write's receipt is read
// inside its own transaction, so it is the state that write left.
type querier interface {
	QueryRow(query string, args ...any) *sql.Row
}

func scanName(r scanner) (Name, error) {
	var n Name
	if err := r.Scan(&n.Name, &n.Registry, &n.Owner, &n.Client, &n.Host, &n.Checkout, &n.Role, &n.State, &n.HasKey,
		&n.KeyGeneration, &n.Holder, &n.Claim, &n.ClaimedAt, &n.CreatedAt, &n.UpdatedAt); err != nil {
		return Name{}, err
	}
	n.Address = Address(n.Name)
	if n.Holder == "" {
		n.ClaimedAt = ""
	}
	return n, nil
}

// Get reads one name.
func (s *Store) Get(name string) (Name, error) { return get(s.db, name) }

func get(q querier, name string) (Name, error) {
	n, err := scanName(q.QueryRow(`SELECT `+nameColumns+` FROM names n JOIN claims c USING(name) WHERE n.name = ?`, name))
	if errors.Is(err, sql.ErrNoRows) {
		return Name{}, refuse("not_found", "no name %s is registered", name)
	}
	return n, err
}

// List is the directory: every name, in name order.
func (s *Store) List() ([]Name, error) {
	rows, err := s.db.Query(`SELECT ` + nameColumns + ` FROM names n JOIN claims c USING(name) ORDER BY n.name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Name{}
	for rows.Next() {
		n, err := scanName(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, n)
	}
	return out, rows.Err()
}

// Events is a name's history, oldest first.
func (s *Store) Events(name string) ([]Event, error) {
	if _, err := s.Get(name); err != nil {
		return nil, err
	}
	rows, err := s.db.Query(`SELECT at, actor, action, detail FROM name_events WHERE name = ? ORDER BY id`, name)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Event{}
	for rows.Next() {
		var e Event
		if err := rows.Scan(&e.At, &e.Actor, &e.Action, &e.Detail); err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

// release ends the name's live claim inside tx; the generation stays.
func release(tx *sql.Tx, name string) error {
	_, err := tx.Exec(`UPDATE claims SET holder = '', claimed_at = '' WHERE name = ?`, name)
	return err
}

// SetState disables or enables a name. Disabling ends its live claim; a
// disabled name keeps its history, and enabling it does not restore the
// claim: the session claims again.
func (s *Store) SetState(name, state string) (Name, error) {
	if state != "active" && state != "disabled" {
		return Name{}, refuse("invalid", "the state is active or disabled")
	}
	var out Name
	err := s.write(func(tx *sql.Tx) error {
		var cur string
		if err := tx.QueryRow(`SELECT state FROM names WHERE name = ?`, name).Scan(&cur); errors.Is(err, sql.ErrNoRows) {
			return refuse("not_found", "no name %s is registered", name)
		} else if err != nil {
			return err
		}
		if cur == state {
			var err error
			out, err = get(tx, name)
			return err
		}
		if _, err := tx.Exec(`UPDATE names SET state = ?, updated_at = ? WHERE name = ?`, state, s.now(), name); err != nil {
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
		if err := s.event(tx, name, Operator, action, ""); err != nil {
			return err
		}
		var err error
		out, err = get(tx, name)
		return err
	})
	if err != nil {
		return Name{}, err
	}
	return out, nil
}

// SetKey replaces a name's key by the digest of a new one (a reissue), or
// removes it when digest is empty (a revocation). Either way the old key
// stops working and the live claim ends.
func (s *Store) SetKey(name, digest string) (Name, error) {
	return s.ReissueKey(name, digest, nil)
}

// ReissueKey is SetKey for a command that writes the new key over a file:
// replaces is the digest of the key that file holds now, "" when there is
// no file, nil when the command does not say (an older client). In the
// transaction that would accept the new digest it refuses, naming the
// other name, when replaces is another name's current key: a reissue never
// replaces the file another name claims with. A digest that is the name's
// own current key, or nobody's (revoked or stale), is accepted.
func (s *Store) ReissueKey(name, digest string, replaces *string) (Name, error) {
	if digest != "" && !validDigest(digest) {
		return Name{}, refuse("invalid", "the key digest is 64 lowercase hex digits")
	}
	if replaces != nil && *replaces != "" && !validDigest(*replaces) {
		return Name{}, refuse("invalid", "the replaced key's digest is 64 lowercase hex digits")
	}
	var out Name
	err := s.write(func(tx *sql.Tx) error {
		if replaces != nil && *replaces != "" {
			var other string
			err := tx.QueryRow(`SELECT name FROM names WHERE key_digest = ? AND name <> ? LIMIT 1`, *replaces, name).Scan(&other)
			if err == nil {
				return refuse("other_key", "the key file holds the current key of %s; it is left as it is: give %s a key file of its own with --key-file", Address(other), Address(name))
			} else if !errors.Is(err, sql.ErrNoRows) {
				return err
			}
		}
		res, err := tx.Exec(`UPDATE names SET key_digest = ?, key_generation = key_generation + 1, updated_at = ? WHERE name = ?`, digest, s.now(), name)
		if err != nil {
			return err
		}
		if n, err := res.RowsAffected(); err != nil {
			return err
		} else if n == 0 {
			return refuse("not_found", "no name %s is registered", name)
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
		if err := s.event(tx, name, Operator, action, ""); err != nil {
			return err
		}
		out, err = get(tx, name)
		return err
	})
	if err != nil {
		return Name{}, err
	}
	return out, nil
}

// Claim makes session the live holder of name, when key is the name's key.
// A claim by the session that already holds the name changes nothing, so a
// repeated claim is safe. A claim while another session holds the name is
// refused, unless takeOver, which replaces the holder and is recorded.
// Every refusal of a registered name is recorded too.
func (s *Store) Claim(name, key, session string, takeOver bool) (Name, error) {
	if err := ValidName(name); err != nil {
		return Name{}, err
	}
	if err := ValidSession(session); err != nil {
		// A registered name records the refused attempt, with a fixed
		// reason that echoes nothing of what was sent.
		if werr := s.write(func(tx *sql.Tx) error {
			var one int
			if err := tx.QueryRow(`SELECT 1 FROM names WHERE name = ?`, name).Scan(&one); errors.Is(err, sql.ErrNoRows) {
				return nil
			} else if err != nil {
				return err
			}
			return s.event(tx, name, name, "claim_refused", "the session id is not valid")
		}); werr != nil {
			return Name{}, werr
		}
		return Name{}, err
	}
	var refusal error
	var out Name
	err := s.write(func(tx *sql.Tx) error {
		var state, digest, holder string
		var gen int64
		err := tx.QueryRow(`SELECT n.state, n.key_digest, c.holder, c.generation FROM names n JOIN claims c USING(name) WHERE n.name = ?`, name).
			Scan(&state, &digest, &holder, &gen)
		if errors.Is(err, sql.ErrNoRows) {
			return refuse("not_found", "no name %s is registered", name)
		} else if err != nil {
			return err
		}
		switch {
		case state != "active":
			refusal = refuse("disabled", "the name %s is disabled; the operator enables it with `aimem names enable %s`", name, name)
		case digest == "":
			refusal = refuse("key", "the name %s has no key: its key was revoked; the operator issues a new one with `aimem names reissue-key %s`", name, name)
		case subtle.ConstantTimeCompare([]byte(Digest(key)), []byte(digest)) != 1:
			refusal = refuse("key", "the key does not match the name %s", name)
		case holder == session:
			out, err = get(tx, name)
			return err
		case holder != "" && !takeOver:
			refusal = refuse("held", "the name %s is held by another session; claim it with --take-over to take it over", name)
		}
		if refusal != nil {
			return s.event(tx, name, name, "claim_refused", refusal.Error())
		}
		if _, err := tx.Exec(`UPDATE claims SET holder = ?, generation = ?, claimed_at = ? WHERE name = ?`, session, gen+1, s.now(), name); err != nil {
			return err
		}
		if err := s.step("claim"); err != nil {
			return err
		}
		action, detail := "claimed", "session "+session
		if holder != "" {
			action, detail = "taken_over", fmt.Sprintf("session %s replaces session %s", session, holder)
		}
		if err := s.event(tx, name, name, action, detail); err != nil {
			return err
		}
		out, err = get(tx, name)
		return err
	})
	if err != nil {
		return Name{}, err
	}
	if refusal != nil {
		return Name{}, refusal
	}
	return out, nil
}

// Holds says whether session is the live holder of name, and when it is not,
// why. This is the session link: a session acts under a name only while its
// own session id is the one the claim recorded.
func (s *Store) Holds(name, session string) (bool, string, error) { return holds(s.db, name, session) }

// holds is Holds read through q, so a write checks the holder inside its
// own transaction.
func holds(q querier, name, session string) (bool, string, error) {
	n, err := get(q, name)
	if err != nil {
		var r *Refusal
		if errors.As(err, &r) {
			return false, r.Reason, nil
		}
		return false, "", err
	}
	switch {
	case session == "":
		return false, "this session has no session id from its client, so it cannot be told apart from another session; it does not hold the name " + name, nil
	case n.State != "active":
		return false, "the name " + name + " is disabled", nil
	case !n.HasKey:
		return false, "the name " + name + " has no key: its key was revoked", nil
	case n.Holder == "":
		return false, "the name " + name + " is not claimed; a session claims it at its start with `aimem names claim`", nil
	case n.Holder != session:
		return false, "the name " + name + " is held by another session: this session's id is not the one the claim recorded", nil
	}
	return true, "", nil
}
