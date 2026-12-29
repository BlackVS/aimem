package msgstore

import (
	"crypto/subtle"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strings"
	"unicode"

	"aimem/internal/procid"
)

// Registry is the one registry of this goal: the machine's local service.
// A hub registry comes with the hub channel.
const Registry = "local"

// Clients a name may be registered for: the service picks the delivery
// adapter by it in a later part.
var Clients = []string{"claude-code", "codex", "opencode"}

// ValidName checks a local name; Reg.ValidName says the rule.
func ValidName(name string) error { return LocalReg.ValidName(name) }

// ValidName checks a name: 1 to 64 characters of lowercase letters, digits,
// '-' and '.', starting with a letter or a digit, and never "all", which is
// the recipient value for every participant of a conversation. A name
// carries no ':', so an address can carry its registry in front of it.
func (r Reg) ValidName(name string) error {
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
		return refuse("invalid", "the name %s is not valid: 'c' followed by digits only is a conversation's address (%s:%s)", quote(name), string(r), name)
	}
	return nil
}

// Address is how a tool shows a local name: its registry, a colon and the
// name.
func Address(name string) string { return LocalReg.Name(name) }

// ParseAddress reads a local name as a person or a tool gives it:
// "local:NAME", or a bare NAME.
func ParseAddress(addr string) (string, error) { return LocalReg.ParseName(addr) }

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
	// HolderProcess names the holder's client process as its claim recorded
	// it ("claude, process 4242"); empty when none is recorded.
	HolderProcess string `json:"holder_process,omitempty"`
	// ReleasedBy is the session whose end released the claim, while no
	// claim followed; that session takes the claim back unchanged.
	ReleasedBy string `json:"released_by,omitempty"`
	// HolderChanged is set by ClaimAs when the claim made the session the
	// holder (a fresh claim, a take-back, a take-over, a gone holder
	// replaced), and not when the session already held the name. It is
	// the service's, never sent.
	HolderChanged bool `json:"-"`
	// InClient is set in the claim's answer when it replaced a session of
	// the same live client (sameClient). A start that sees it delivers
	// nothing: it may be the late start of a session the client has left,
	// whose output nobody reads. The next prompt delivers.
	InClient bool `json:"in_client,omitempty"`
	// Handle is a hub claim's handle, set only in the answer of the claim
	// that issued it (HubClaim). The hub keeps only its digest.
	Handle     string `json:"handle,omitempty"`
	ReleasedAt string `json:"released_at,omitempty"`
	CreatedAt  string `json:"created_at"`
	UpdatedAt  string `json:"updated_at"`
	// Origin is where a hub name came from: operator, team or retired
	// (section 10.2 of docs/DESIGN-agent-messaging.md). OriginTeam and
	// OriginAgent name the membership of a name of team origin; the
	// service is the hub's, never sent. Team is the team's name as the
	// directory shows it, set by the hub's server at the time of reading.
	Origin        string `json:"origin,omitempty"`
	OriginService string `json:"-"`
	OriginAgent   string `json:"origin_agent,omitempty"`
	OriginTeam    string `json:"origin_team,omitempty"`
	Team          string `json:"team,omitempty"`
	// DisabledBy says who disabled a disabled hub name: peer or admin.
	DisabledBy string `json:"disabled_by,omitempty"`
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
	var out Name
	err := s.write(func(tx *sql.Tx) error {
		if err := s.register(tx, n, owner, host); err != nil {
			return err
		}
		var err error
		out, err = s.get(tx, n.Name)
		return err
	})
	if err != nil {
		return Name{}, err
	}
	return out, nil
}

// register is Register inside a transaction.
func (s *Store) register(tx *sql.Tx, n NewName, owner, host string) error {
	if err := s.reg.ValidName(n.Name); err != nil {
		return err
	}
	if !slices.Contains(Clients, n.Client) {
		return refuse("invalid", "the client is one of %s", strings.Join(Clients, ", "))
	}
	if err := validLine("role", n.Role, 200, true); err != nil {
		return err
	}
	if err := validLine("checkout", n.Checkout, 1024, false); err != nil {
		return err
	}
	if !validDigest(n.KeyDigest) {
		return refuse("invalid", "the key digest is 64 lowercase hex digits")
	}
	var one int
	switch err := tx.QueryRow(`SELECT 1 FROM names WHERE name = ?`, n.Name).Scan(&one); {
	case err == nil:
		return refuse("exists", "the name %s is already registered", n.Name)
	case !errors.Is(err, sql.ErrNoRows):
		return err
	}
	now := s.now()
	if _, err := tx.Exec(`INSERT INTO names(name, registry, owner, client, host, checkout, role, state, key_digest, key_generation, created_at, updated_at)
VALUES(?,?,?,?,?,?,?,'active',?,1,?,?)`, n.Name, s.registry, owner, n.Client, host, n.Checkout, n.Role, n.KeyDigest, now, now); err != nil {
		return err
	}
	if err := s.step("register"); err != nil {
		return err
	}
	if _, err := tx.Exec(`INSERT INTO claims(name, holder, generation, claimed_at) VALUES(?, '', 0, '')`, n.Name); err != nil {
		return err
	}
	return s.event(tx, n.Name, Operator, "registered", "client "+n.Client)
}

// write runs fn in one transaction: every write of the registry is whole
// or absent.
func (s *Store) write(fn func(tx *sql.Tx) error) error {
	return s.writeFor(nil, fn)
}

// ErrCallerGone rolls back a hub call whose caller no longer waits for the
// answer: nothing of it stands.
var ErrCallerGone = errors.New("the caller no longer waits for the answer; nothing was changed")

// writeFor is write for a caller that may give up: gone is asked as the last
// step before the commit; nil never gives up. A caller that gave up has gone
// on without this call, and carried out late it would undo what the caller
// did since. One that gives up after the check is carried out before its next
// call, which waits for the store's one connection.
func (s *Store) writeFor(gone func() bool, fn func(tx *sql.Tx) error) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := fn(tx); err != nil {
		return err
	}
	if gone != nil {
		if err := s.step("asked"); err != nil {
			return err
		}
		if gone() {
			return ErrCallerGone
		}
	}
	return tx.Commit()
}

const nameColumns = `n.name, n.registry, n.owner, n.client, n.host, n.checkout, n.role, n.state, n.key_digest != '', n.key_generation, c.holder, c.generation, c.claimed_at, c.holder_pid, c.holder_exe, c.released_by, c.released_at, n.created_at, n.updated_at, n.origin, n.origin_service, n.origin_agent, n.origin_team, n.disabled_by`

type scanner interface{ Scan(dest ...any) error }

// querier is the database or a transaction: a write's receipt is read
// inside its own transaction, so it is the state that write left.
type querier interface {
	QueryRow(query string, args ...any) *sql.Row
}

func scanName(r scanner) (Name, error) {
	var n Name
	var pid int64
	var exe string
	if err := r.Scan(&n.Name, &n.Registry, &n.Owner, &n.Client, &n.Host, &n.Checkout, &n.Role, &n.State, &n.HasKey,
		&n.KeyGeneration, &n.Holder, &n.Claim, &n.ClaimedAt, &pid, &exe, &n.ReleasedBy, &n.ReleasedAt, &n.CreatedAt, &n.UpdatedAt, &n.Origin, &n.OriginService, &n.OriginAgent, &n.OriginTeam, &n.DisabledBy); err != nil {
		return Name{}, err
	}
	n.Address = n.Registry + ":" + n.Name
	if n.Registry != RegistryHub {
		n.Origin, n.DisabledBy = "", ""
	}
	if n.Holder == "" {
		n.ClaimedAt = ""
	} else if pid > 0 {
		n.HolderProcess = fmt.Sprintf("%s, process %d", exe, pid)
	}
	if n.ReleasedBy == "" {
		n.ReleasedAt = ""
	}
	return n, nil
}

// Get reads one name.
func (s *Store) Get(name string) (Name, error) { return s.get(s.db, name) }

// get reads one name of the store's own registry: a row of the other
// registry is not there.
func (s *Store) get(q querier, name string) (Name, error) {
	n, err := scanName(q.QueryRow(`SELECT `+nameColumns+` FROM names n JOIN claims c USING(name) WHERE n.name = ? AND n.registry = ?`, name, s.registry))
	if errors.Is(err, sql.ErrNoRows) {
		return Name{}, refuse("not_found", "no name %s is registered", name)
	}
	return n, err
}

// List is the directory: every name, in name order.
func (s *Store) List() ([]Name, error) {
	rows, err := s.db.Query(`SELECT `+nameColumns+` FROM names n JOIN claims c USING(name) WHERE n.registry = ? ORDER BY n.name`, s.registry)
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

// release ends the name's live claim inside tx for an operator's command;
// the generation stays, and no session takes this claim back unchanged.
func release(tx *sql.Tx, name string) error {
	_, err := tx.Exec(`UPDATE claims SET holder = '', claimed_at = '', `+claimCleared+`, released_by = '', released_at = '' WHERE name = ?`, name)
	return err
}

// noProcess clears the recorded holder process.
const noProcess = `holder_pid = 0, holder_start = '', holder_exe = ''`

// EndClaim ends the claim at the end of the session that holds it, when key
// is the name's key. The generation stays and the session is kept as the
// one that released it: the same session id claiming again, with no other
// claim between, takes the claim back with its generation, so the marks
// of its turns (repeat.go) are not lost by a client that ends and resumes
// it (`claude -p`). Its client process stays on record too, for a prompt of
// the session that client runs next (ClaimInClient). A session that does
// not hold the name releases nothing, and nothing is recorded.
func (s *Store) EndClaim(name, key, session string) (Name, error) {
	if err := s.reg.ValidName(name); err != nil {
		return Name{}, err
	}
	if err := ValidSession(session); err != nil {
		return Name{}, err
	}
	var out Name
	err := s.write(func(tx *sql.Tx) error {
		var digest, holder string
		err := tx.QueryRow(`SELECT n.key_digest, c.holder FROM names n JOIN claims c USING(name) WHERE n.name = ? AND n.registry = ?`, name, s.registry).Scan(&digest, &holder)
		if errors.Is(err, sql.ErrNoRows) {
			return refuse("not_found", "no name %s is registered", name)
		} else if err != nil {
			return err
		}
		switch {
		case digest == "" || subtle.ConstantTimeCompare([]byte(Digest(key)), []byte(digest)) != 1:
			return refuse("key", "the key does not match the name %s", name)
		case holder != session:
			return refuse("not_holder", "this session does not hold the name %s; nothing was released", name)
		}
		now := s.now()
		if _, err := tx.Exec(`UPDATE claims SET holder = '', claimed_at = '', `+handleCleared+`, released_by = ?, released_at = ? WHERE name = ?`, session, now, name); err != nil {
			return err
		}
		if err := s.step("release"); err != nil {
			return err
		}
		if err := s.event(tx, name, name, "released", "session "+session+" ended"); err != nil {
			return err
		}
		out, err = s.get(tx, name)
		return err
	})
	if err != nil {
		return Name{}, err
	}
	return out, nil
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
		if err := tx.QueryRow(`SELECT state FROM names WHERE name = ? AND registry = ?`, name, s.registry).Scan(&cur); errors.Is(err, sql.ErrNoRows) {
			return refuse("not_found", "no name %s is registered", name)
		} else if err != nil {
			return err
		}
		if cur == state {
			var err error
			out, err = s.get(tx, name)
			return err
		}
		if state == "active" {
			if err := s.mayEnable(tx, name); err != nil {
				return err
			}
		}
		if _, err := tx.Exec(`UPDATE names SET state = ?, updated_at = ? WHERE name = ? AND registry = ?`, state, s.now(), name, s.registry); err != nil {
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
		out, err = s.get(tx, name)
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
			err := tx.QueryRow(`SELECT name FROM names WHERE key_digest = ? AND name <> ? AND registry = ? LIMIT 1`, *replaces, name, s.registry).Scan(&other)
			if err == nil {
				return refuse("other_key", "the key file holds the current key of %s; it is left as it is: give %s a key file of its own with --key-file", s.reg.Name(other), s.reg.Name(name))
			} else if !errors.Is(err, sql.ErrNoRows) {
				return err
			}
		}
		res, err := tx.Exec(`UPDATE names SET key_digest = ?, key_generation = key_generation + 1, updated_at = ? WHERE name = ? AND registry = ?`, digest, s.now(), name, s.registry)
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
		out, err = s.get(tx, name)
		return err
	})
	if err != nil {
		return Name{}, err
	}
	return out, nil
}

// Claim is ClaimAs with no client process: the claim a person's command
// makes, which a later claim never replaces automatically.
func (s *Store) Claim(name, key, session string, takeOver bool) (Name, error) {
	return s.ClaimAs(name, key, session, takeOver, procid.Process{})
}

// ClaimAs makes session the live holder of name, when key is the name's
// key, and records proc as the holder's client process (none when its PID
// is 0). A claim by the session that already holds the name changes
// nothing but the recorded process, which becomes proc (none when proc
// has none), so a repeated claim is safe and a session resumed in a new
// client keeps its own process on record. The
// session whose end released the claim takes it back with the same
// generation. A claim while another session holds the name is refused,
// unless takeOver, which replaces the holder, or the holder's recorded
// client process is gone, or is proc itself (sameClient), which replaces it
// automatically; each is recorded. Where the process cannot be told gone
// (none recorded, or the look fails) the claim is refused. Every refusal of
// a registered name is recorded too.
func (s *Store) ClaimAs(name, key, session string, takeOver bool, proc procid.Process) (Name, error) {
	return s.claimAs(name, key, session, takeOver, false, proc)
}

// ClaimInClient is the claim of a session's prompt: it makes session the
// holder only in the place of a session of its own client process proc,
// one that holds the name or whose end released it last. In every other
// case it is refused as not_holder and records nothing, since each prompt
// would.
func (s *Store) ClaimInClient(name, key, session string, proc procid.Process) (Name, error) {
	return s.claimAs(name, key, session, false, true, proc)
}

// sameClient reports that rec is exactly the live Claude Code process proc.
// One such process runs one session at a time, so a session recorded with
// it has been left (/resume, /clear, /branch) when another one claims.
func (s *Store) sameClient(client string, rec, proc procid.Process) bool {
	return client == ClaudeCode && procid.SameClaude(rec, proc, s.holderState)
}

func (s *Store) claimAs(name, key, session string, takeOver, inClient bool, proc procid.Process) (Name, error) {
	if err := s.reg.ValidName(name); err != nil {
		return Name{}, err
	}
	if err := ValidSession(session); err != nil {
		// A registered name records the refused attempt, with a fixed
		// reason that echoes nothing of what was sent.
		if werr := s.write(func(tx *sql.Tx) error {
			var one int
			if err := tx.QueryRow(`SELECT 1 FROM names WHERE name = ? AND registry = ?`, name, s.registry).Scan(&one); errors.Is(err, sql.ErrNoRows) {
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
		var state, client, digest, holder, releasedBy string
		var gen int64
		var rec procid.Process
		err := tx.QueryRow(`SELECT n.state, n.client, n.key_digest, c.holder, c.generation, c.released_by, c.holder_pid, c.holder_start, c.holder_exe FROM names n JOIN claims c USING(name) WHERE n.name = ? AND n.registry = ?`, name, s.registry).
			Scan(&state, &client, &digest, &holder, &gen, &releasedBy, &rec.PID, &rec.Start, &rec.Exe)
		if errors.Is(err, sql.ErrNoRows) {
			return refuse("not_found", "no name %s is registered", name)
		} else if err != nil {
			return err
		}
		same := (holder != "" || releasedBy != "") && s.sameClient(client, rec, proc)
		switch {
		case state != "active":
			refusal = refuse("disabled", "the name %s is disabled; the operator enables it with `aimem names enable %s`", name, name)
		case digest == "":
			refusal = refuse("key", "the name %s has no key: its key was revoked; the operator issues a new one with `aimem names reissue-key %s`", name, name)
		case subtle.ConstantTimeCompare([]byte(Digest(key)), []byte(digest)) != 1:
			refusal = refuse("key", "the key does not match the name %s", name)
		case inClient && holder != session && !same:
			return refuse("not_holder", "this session does not hold the name %s", name)
		case holder == session:
			// The process this claim brings replaces the record, and a
			// claim that brings none clears it: a session resumed where its
			// client cannot be found must not keep an earlier client's
			// process, which could read as gone while the session lives.
			if _, err := tx.Exec(`UPDATE claims SET holder_pid = ?, holder_start = ?, holder_exe = ? WHERE name = ?`, proc.PID, proc.Start, proc.Exe, name); err != nil {
				return err
			}
			out, err = s.get(tx, name)
			return err
		case holder != "" && !takeOver && !same && s.holderState(rec) != procid.Gone:
			refusal = refuse("held", "the name %s is held by another session; claim it with --take-over to take it over", name)
		}
		if refusal != nil && inClient {
			return nil // nothing recorded: each prompt would
		}
		if refusal != nil {
			return s.event(tx, name, name, "claim_refused", refusal.Error())
		}
		action, detail := "claimed", "session "+session
		switch {
		case holder == "" && releasedBy == session:
			// The session whose end released the claim takes it back: no
			// other claim came between, so its generation stays.
			detail = "session " + session + " takes back the claim it released"
		case holder != "" && takeOver:
			gen++
			action, detail = "taken_over", fmt.Sprintf("session %s replaces session %s", session, holder)
		case holder != "" && same:
			gen++
			action, detail = "replaced", fmt.Sprintf("session %s replaces session %s, which the same client process %s (%d) ran before", session, holder, rec.Exe, rec.PID)
		case holder != "":
			gen++
			action, detail = "replaced", fmt.Sprintf("session %s replaces session %s, whose client process %s (%d) is gone", session, holder, rec.Exe, rec.PID)
		default:
			gen++
		}
		if _, err := tx.Exec(`UPDATE claims SET holder = ?, generation = ?, claimed_at = ?, holder_pid = ?, holder_start = ?, holder_exe = ?, released_by = '', released_at = '' WHERE name = ?`,
			session, gen, s.now(), proc.PID, proc.Start, proc.Exe, name); err != nil {
			return err
		}
		if err := s.step("claim"); err != nil {
			return err
		}
		if err := s.event(tx, name, name, action, detail); err != nil {
			return err
		}
		out, err = s.get(tx, name)
		out.HolderChanged = true
		out.InClient = holder != "" && !takeOver && same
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
func (s *Store) Holds(name, session string) (bool, string, error) {
	ok, reason, _, err := s.holds(s.db, name, session)
	return ok, reason, err
}

// ClaudeCode is the client whose sessions share one MCP process: Claude
// Code starts its MCP servers once, with the session id of that moment, and
// /resume, /clear and /branch then change the session without telling them.
const ClaudeCode = "claude-code"

// HolderIn is the session that holds name in the client process proc: the
// one the claim records, when the name is a Claude Code name and proc is
// exactly the live process the claim records (procid.SameClaude); "" in
// every other case. It proves nothing by itself: a call made as that session
// is still checked against the claim, inside its own transaction.
func (s *Store) HolderIn(name string, proc procid.Process) (string, error) {
	var client, holder string
	var rec procid.Process
	err := s.db.QueryRow(`SELECT n.client, c.holder, c.holder_pid, c.holder_start, c.holder_exe FROM names n JOIN claims c USING(name) WHERE n.name = ? AND n.registry = ?`, name, s.registry).
		Scan(&client, &holder, &rec.PID, &rec.Start, &rec.Exe)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	} else if err != nil {
		return "", err
	}
	if client != ClaudeCode || holder == "" || !procid.SameClaude(rec, proc, s.holderState) {
		return "", nil
	}
	return holder, nil
}

// OtherSession is the reason a Claude Code session does not hold a name
// another session's claim holds: both ids. An id of this process that no
// claim could record, and an id of either that holds a name key, is
// described, never repeated.
func OtherSession(session, holder string) string {
	const withKey = "a session id that holds a name key"
	own, theirs := "session id "+session, "session "+holder
	switch {
	case ValidSession(session) != nil:
		own = "a session id that aimem does not accept"
	case sessionHoldsNoKey(session, "", "") != nil:
		own = withKey
	}
	if sessionHoldsNoKey(holder, "", "") != nil {
		theirs = withKey
	}
	return "this process has " + own + ", and the claim records " + theirs
}

// ReconnectStep is what the person does about OtherSession, the second
// line of the message tools' refusal.
const ReconnectStep = "If this is the session that should hold the name, reconnect the aimem MCP server (in Claude Code: /mcp, aimem, Reconnect); if another session holds it, only that one sends."

// holds is Holds read through q, so a write checks the holder inside its
// own transaction. other is the holder when the reason is OtherSession,
// which a message tool's refusal follows with ReconnectStep, else "".
func (s *Store) holds(q querier, name, session string) (ok bool, reason, other string, err error) {
	n, err := s.get(q, name)
	if err != nil {
		var r *Refusal
		if errors.As(err, &r) {
			return false, r.Reason, "", nil
		}
		return false, "", "", err
	}
	switch {
	case session == "":
		return false, "this session has no session id from its client, so it cannot be told apart from another session; it does not hold the name " + name, "", nil
	case n.State != "active":
		return false, "the name " + name + " is disabled", "", nil
	case !n.HasKey:
		return false, "the name " + name + " has no key: its key was revoked", "", nil
	case n.Holder == "":
		return false, "the name " + name + " is not claimed; a session takes it at its start: a person starts or restarts the session in the name's checkout", "", nil
	case n.Holder != session && n.Client == ClaudeCode:
		return false, OtherSession(session, n.Holder), n.Holder, nil
	case n.Holder != session:
		return false, "the name " + name + " is held by another session: this session's id is not the one the claim recorded", "", nil
	}
	return true, "", "", nil
}
