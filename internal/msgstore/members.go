package msgstore

// The members of a project on this machine (docs/DESIGN-simple-team.md,
// sections 2 and 4): which role a local name holds in which project, in
// which folder, and which member is its lead. `aimem wire --member` writes
// a record, the operator's command alone; no command removes one. A hub's
// store has the table too and keeps it empty.

import (
	"database/sql"
	"errors"
	"path/filepath"
	"slices"
	"strings"
)

// MemberClients are the clients a member's name may be registered for.
var MemberClients = []string{"claude-code", "codex"}

// Member is one member record, with its name's client and state.
type Member struct {
	Name    string `json:"name"`
	Address string `json:"address"`
	Client  string `json:"client"`
	State   string `json:"state"`
	Project string `json:"project"`
	Hub     string `json:"hub"` // the configured hub's name on this machine
	Dir     string `json:"dir"`
	Role    string `json:"role"`
	Lead    string `json:"lead"` // "" when the role answers to the person
	// Sole: when the record was made, some role reported to this one.
	Sole bool `json:"sole"`
	// RecordedAt and RecordedBy are when and by which account the record was
	// made; UpdatedAt is when its folder or its lead last changed.
	RecordedAt string `json:"recorded_at"`
	RecordedBy string `json:"recorded_by"`
	UpdatedAt  string `json:"updated_at"`
}

// MemberRequest is one member as the operator's command asks for it. The
// command has read the process and the files; the store decides on its own
// rows, inside the transaction that writes.
type MemberRequest struct {
	Name    string `json:"name"`
	Client  string `json:"client"`
	Project string `json:"project"`
	Hub     string `json:"hub"`
	Dir     string `json:"dir"`
	Role    string `json:"role"`
	// ReportsTo is the role the process gives this one as its lead's; ""
	// when it answers to the person. Sole marks a role that some role of the
	// process reports to, which one name holds.
	ReportsTo string `json:"reports_to"`
	Sole      bool   `json:"sole"`
	// KeyDigest is the digest of the key in the name's key file, "" when
	// there is no such file.
	KeyDigest string `json:"key_digest"`
	// WasDir is the recorded folder, when the command found it gone.
	WasDir string `json:"was_dir"`
}

// MemberResult is what a request does, or did, or why it is refused.
type MemberResult struct {
	Member Member      `json:"member"`
	Wake   WakeSetting `json:"wake"`
	Holder string      `json:"holder"` // the session that holds the name
	// Registered: the name is new. Recorded: the member record is new.
	// Moved: the record got another folder. WakeSet: waking was turned on.
	Registered bool `json:"registered"`
	Recorded   bool `json:"recorded"`
	Moved      bool `json:"moved"`
	WakeSet    bool `json:"wake_set"`
	// FormerLead is the disabled lead that the record had until now, ""
	// where the lead did not change. LeadOff: the lead is disabled, and no
	// other member holds its role.
	FormerLead string `json:"former_lead,omitempty"`
	LeadOff    bool   `json:"lead_off,omitempty"`
	// Refused and Kind are the refusal, "" when there is none.
	Refused string `json:"refused,omitempty"`
	Kind    string `json:"kind,omitempty"`
}

// migrate16 adds version 16: the member records.
func migrate16(tx *sql.Tx) error {
	_, err := tx.Exec(`
CREATE TABLE members(
 name TEXT PRIMARY KEY REFERENCES names(name),
 project TEXT NOT NULL,
 hub TEXT NOT NULL,
 dir TEXT NOT NULL,
 role TEXT NOT NULL,
 lead TEXT NOT NULL,
 sole INTEGER NOT NULL,
 recorded_at TEXT NOT NULL,
 recorded_by TEXT NOT NULL,
 updated_at TEXT NOT NULL
);`)
	return err
}

// holds reports whether m holds role in r's project on r's hub: as the one
// holder of a role that others report to, and as their lead. A disabled name
// holds none, though its record stays.
func (m Member) holds(role string, r MemberRequest) bool {
	return m.State == "active" && m.was(role, r)
}

// was is holds for a member in any state.
func (m Member) was(role string, r MemberRequest) bool {
	return m.Role == role && m.Project == r.Project && m.Hub == r.Hub
}

// Members lists the member records in the order of their names.
func (s *Store) Members() ([]Member, error) {
	var out []Member
	err := s.read(func(tx *sql.Tx) (err error) {
		out, err = s.members(tx)
		return err
	})
	return out, err
}

func (s *Store) members(tx *sql.Tx) ([]Member, error) {
	rows, err := tx.Query(`SELECT m.name, n.client, n.state, m.project, m.hub, m.dir, m.role, m.lead, m.sole, m.recorded_at, m.recorded_by, m.updated_at
FROM members m JOIN names n USING(name) WHERE n.registry = ? ORDER BY m.name`, s.registry)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Member{}
	for rows.Next() {
		var m Member
		if err := rows.Scan(&m.Name, &m.Client, &m.State, &m.Project, &m.Hub, &m.Dir, &m.Role, &m.Lead, &m.Sole, &m.RecordedAt, &m.RecordedBy, &m.UpdatedAt); err != nil {
			return nil, err
		}
		m.Address = s.reg.Name(m.Name)
		out = append(out, m)
	}
	return out, rows.Err()
}

// PutMember registers the name when it is new and writes its member record,
// with waking on where it was never set, in one transaction. A request equal
// to what is recorded writes nothing.
func (s *Store) PutMember(r MemberRequest, owner, host string) (MemberResult, error) {
	var out MemberResult
	err := s.write(func(tx *sql.Tx) (err error) {
		out, err = s.putMember(tx, r, owner, host)
		return err
	})
	if err != nil {
		return MemberResult{}, err
	}
	return out, nil
}

// errChecked rolls a check back.
var errChecked = errors.New("checked")

// CheckMembers answers what PutMember would do with each request, one after
// the other, and writes nothing: it runs them in one transaction and rolls
// it back. A new name without a key yet is taken as if it had one.
func (s *Store) CheckMembers(rs []MemberRequest, owner, host string) ([]MemberResult, error) {
	out := make([]MemberResult, 0, len(rs))
	err := s.write(func(tx *sql.Tx) error {
		for _, r := range rs {
			if r.KeyDigest == "" {
				var n int
				if err := tx.QueryRow(`SELECT COUNT(*) FROM names WHERE name = ?`, r.Name).Scan(&n); err != nil {
					return err
				}
				if n == 0 {
					r.KeyDigest = Digest("a key not made yet, of " + r.Name)
				}
			}
			res, err := s.putMember(tx, r, owner, host)
			var ref *Refusal
			if errors.As(err, &ref) {
				res = MemberResult{Refused: ref.Reason, Kind: ref.Kind}
			} else if err != nil {
				return err
			}
			res.Member.Name = r.Name
			out = append(out, res)
		}
		return errChecked
	})
	if !errors.Is(err, errChecked) {
		return nil, err
	}
	return out, nil
}

// ValidFolder refuses a path that no line of a report or of a refusal can
// repeat as it is.
func ValidFolder(dir string) error {
	if validLine("folder", dir, 1024, true) != nil {
		return refuse("invalid", "the path of the folder %s is not one line of text of at most 1024 bytes, so it cannot be used", Quote(dir))
	}
	return nil
}

func (s *Store) checkRequest(r MemberRequest) error {
	if err := s.reg.ValidName(r.Name); err != nil {
		return err
	}
	if !slices.Contains(MemberClients, r.Client) {
		return refuse("invalid", "a member's client is %s", strings.Join(MemberClients, " or "))
	}
	for _, f := range []struct {
		field, v string
		max      int
		required bool
	}{
		{"project", r.Project, 64, true}, {"hub", r.Hub, 64, true}, {"role", r.Role, 32, true},
		{"role it reports to", r.ReportsTo, 32, false}, {"former folder", r.WasDir, 1024, false},
	} {
		if err := validLine(f.field, f.v, f.max, f.required); err != nil {
			return err
		}
	}
	if err := ValidFolder(r.Dir); err != nil {
		return err
	}
	if !filepath.IsAbs(r.Dir) {
		return refuse("invalid", "the folder is an absolute path")
	}
	return nil
}

// putMember decides first and writes after, so a refusal inside a check
// leaves no row of its own for the next request.
func (s *Store) putMember(tx *sql.Tx, r MemberRequest, owner, host string) (MemberResult, error) {
	var out MemberResult
	if err := s.checkRequest(r); err != nil {
		return out, err
	}
	addr := s.reg.Name(r.Name)
	n, err := s.get(tx, r.Name)
	var ref *Refusal
	switch {
	case errors.As(err, &ref) && ref.Kind == "not_found":
		out.Registered = true
		if err := s.newMemberKey(tx, r, addr); err != nil {
			return out, err
		}
	case err != nil:
		return out, err
	default:
		if err := s.adoptable(tx, n, r); err != nil {
			return out, err
		}
	}
	all, err := s.members(tx)
	if err != nil {
		return out, err
	}
	rec, lead, err := s.place(all, r)
	if err != nil {
		return out, err
	}

	if rec != nil && rec.Dir != r.Dir && rec.Dir != r.WasDir {
		return out, refuse("exists", "%s is recorded with the folder %s, not %s: a member has one folder, and another one is recorded only when that one is gone", rec.Address, rec.Dir, r.Dir)
	}

	if out.Registered {
		if err := s.register(tx, NewName{Name: r.Name, Client: r.Client, Role: "the " + r.Role + " of project " + r.Project, Checkout: r.Dir, KeyDigest: r.KeyDigest}, owner, host); err != nil {
			return out, err
		}
	}
	now := s.now()
	switch {
	case rec == nil:
		out.Recorded = true
		if _, err := tx.Exec(`INSERT INTO members(name, project, hub, dir, role, lead, sole, recorded_at, recorded_by, updated_at) VALUES(?,?,?,?,?,?,?,?,?,?)`,
			r.Name, r.Project, r.Hub, r.Dir, r.Role, lead, r.Sole, now, owner, now); err != nil {
			return out, err
		}
		if err := s.step("member"); err != nil {
			return out, err
		}
		// A waking a person has set, on or off, with its bound, stays.
		res, err := tx.Exec(`INSERT INTO wake_settings(name, enabled, per_hour, updated_at, updated_by) VALUES(?, 1, ?, ?, ?) ON CONFLICT(name) DO NOTHING`, r.Name, WakeBound, now, owner)
		if err != nil {
			return out, err
		}
		set, err := res.RowsAffected()
		if err != nil {
			return out, err
		}
		out.WakeSet = set == 1
	case rec.Dir != r.Dir || rec.Lead != lead:
		out.Moved = rec.Dir != r.Dir
		if rec.Lead != lead {
			out.FormerLead = rec.Lead
		}
		if _, err := tx.Exec(`UPDATE members SET dir = ?, lead = ?, updated_at = ? WHERE name = ?`, r.Dir, lead, now, r.Name); err != nil {
			return out, err
		}
	}
	if err := s.step("waking"); err != nil {
		return out, err
	}
	return out, s.readMember(tx, r.Name, &out)
}

func (s *Store) readMember(tx *sql.Tx, name string, out *MemberResult) error {
	all, err := s.members(tx)
	if err != nil {
		return err
	}
	for _, m := range all {
		if m.Name == name {
			out.Member = m
		}
	}
	out.LeadOff = slices.ContainsFunc(all, func(m Member) bool { return m.Name == out.Member.Lead && m.State != "active" })
	n, err := s.get(tx, name)
	if err != nil {
		return err
	}
	out.Holder = n.Holder
	out.Wake, err = wakeSetting(tx, s.reg, name)
	return err
}

// newMemberKey refuses a name that is not registered when the key in its
// key file cannot become its key.
func (s *Store) newMemberKey(tx *sql.Tx, r MemberRequest, addr string) error {
	if !validDigest(r.KeyDigest) {
		return refuse("key", "%s is not registered and has no key", addr)
	}
	var other string
	err := tx.QueryRow(`SELECT name FROM names WHERE key_digest = ? AND registry = ? LIMIT 1`, r.KeyDigest, s.registry).Scan(&other)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	} else if err != nil {
		return err
	}
	return refuse("other_key", "%s is not registered, and its key file holds the current key of %s: move that file elsewhere", addr, s.reg.Name(other))
}

// adoptable refuses a registered name that contradicts the request.
func (s *Store) adoptable(tx *sql.Tx, n Name, r MemberRequest) error {
	addr := s.reg.Name(n.Name)
	if n.Client != r.Client {
		return refuse("exists", "%s is registered for the client %s, not %s, and a name's client cannot be changed: take another name", addr, n.Client, r.Client)
	}
	if n.State != "active" {
		return refuse("disabled", "%s is disabled: `aimem names enable %s` accepts it again", addr, n.Name)
	}
	var digest string
	if err := tx.QueryRow(`SELECT key_digest FROM names WHERE name = ?`, n.Name).Scan(&digest); err != nil {
		return err
	}
	switch {
	case digest == "":
		return refuse("key", "the key of %s is revoked: `aimem names reissue-key %s` issues a new one", addr, n.Name)
	case digest != r.KeyDigest:
		return refuse("key", "the key file does not hold the current key of %s: `aimem names reissue-key %s` issues a new one", addr, n.Name)
	}
	return nil
}

// place decides the request against the member records: the name's own
// record, when there is one, and its lead, or the refusal.
func (s *Store) place(all []Member, r MemberRequest) (rec *Member, lead string, err error) {
	addr := s.reg.Name(r.Name)
	var peers, leads, former []Member // the role's other holders; those of the role it reports to, active and disabled
	for i, m := range all {
		switch {
		case m.Name == r.Name:
			rec = &all[i]
			continue
		case m.Dir == r.Dir && m.State == "active":
			return nil, "", refuse("exists", "%s is the folder of the member %s (%s of project %s): each member has a folder of its own", r.Dir, m.Address, m.Role, m.Project)
		case m.holds(r.Role, r):
			peers = append(peers, m)
		case r.ReportsTo == "" || !m.was(r.ReportsTo, r):
		case m.State == "active":
			leads = append(leads, m)
		default:
			former = append(former, m)
		}
	}
	if rec != nil {
		switch {
		case rec.Project == r.Project && rec.Hub != r.Hub:
			return nil, "", refuse("exists", "%s is recorded as a member of project %s on the hub %s, not on %s: `--hub %s` goes on with the recorded one", addr, rec.Project, rec.Hub, r.Hub, rec.Hub)
		case rec.Project != r.Project:
			return nil, "", refuse("exists", "%s is recorded as a member of project %s on the hub %s, not of %s on %s, and a name has one member record: take another name", addr, rec.Project, rec.Hub, r.Project, r.Hub)
		case rec.Role != r.Role:
			return nil, "", refuse("exists", "%s is recorded as the %s of project %s, not as its %s, and a recorded role is not changed: take another name", addr, rec.Role, rec.Project, r.Role)
		}
	}
	if r.Sole && len(peers) > 0 {
		return nil, "", refuse("exists", "%s is already the %s of project %s on this machine, in %s: a role that others report to has one holder", peers[0].Address, r.Role, r.Project, peers[0].Dir)
	}
	// A recorded lead that is disabled gives way to the role's new holder
	// (the owner's decision of 2026-12-29); while there is none it stays.
	leadOff := rec != nil && slices.ContainsFunc(former, func(m Member) bool { return m.Name == rec.Lead })
	if rec != nil && !(leadOff && len(leads) > 0) {
		return rec, rec.Lead, s.sameLead(*rec, leads, leadOff, r)
	}
	switch {
	case r.ReportsTo == "":
	case len(leads) == 1:
		lead = leads[0].Name
	case len(leads) > 1:
		return nil, "", refuse("exists", "%s would have more than one lead: the role %s reports to %s, which %s and %s hold in project %s", addr, r.Role, r.ReportsTo, leads[0].Address, leads[1].Address, r.Project)
	case len(former) > 0:
		return nil, "", refuse("not_found", "%s has no lead: the role %s reports to %s, and %s, which has that role in project %s, is disabled: `aimem names enable %s` accepts it again, or give a new holder in the same command, --member %s:NAME:CLIENT:DIR", addr, r.Role, r.ReportsTo, former[0].Address, r.Project, former[0].Name, r.ReportsTo)
	default:
		return nil, "", refuse("not_found", "%s has no lead: the role %s reports to %s, and no member of project %s holds that role on this machine: give one in the same command, --member %s:NAME:CLIENT:DIR", addr, r.Role, r.ReportsTo, r.Project, r.ReportsTo)
	}
	return rec, lead, nil
}

// sameLead refuses a recorded member whose lead, by the process now, is
// another one than its record has.
func (s *Store) sameLead(rec Member, leads []Member, leadOff bool, r MemberRequest) error {
	was, now := "the person", "the person"
	if rec.Lead != "" {
		was = s.reg.Name(rec.Lead)
	}
	same := leadOff || rec.Lead == "" && r.ReportsTo == ""
	if r.ReportsTo != "" {
		now = "the role " + r.ReportsTo + ", which nobody holds"
		for i, l := range leads {
			same = same || l.Name == rec.Lead
			if i == 0 {
				now = l.Address
			}
		}
	}
	if !same {
		return refuse("exists", "%s is recorded with the lead %s, and by the project's process now its role %s reports to %s: a recorded lead is changed only when it is disabled", rec.Address, was, rec.Role, now)
	}
	return nil
}

// mayEnable refuses to enable a member while another active one has its
// folder, or holds its role and others report to that role: they would have
// two leads. Whether others do is what the process said when either record
// was made.
func (s *Store) mayEnable(tx *sql.Tx, name string) error {
	all, err := s.members(tx)
	if err != nil {
		return err
	}
	i := slices.IndexFunc(all, func(m Member) bool { return m.Name == name })
	if i < 0 {
		return nil
	}
	rec := all[i] // disabled, so it holds nothing itself
	for _, m := range all {
		if m.State == "active" && m.Dir == rec.Dir {
			return refuse("exists", "%s stays disabled: its folder %s is the folder of the member %s (%s of project %s) now, and each member has a folder of its own: `aimem names disable %s` ends that first, or take another name", rec.Address, rec.Dir, m.Address, m.Role, m.Project, m.Name)
		}
		if m.holds(rec.Role, MemberRequest{Project: rec.Project, Hub: rec.Hub}) && (m.Sole || rec.Sole) {
			return refuse("exists", "%s stays disabled: %s is the %s of project %s on this machine now, in %s, and a role that others report to has one holder: `aimem names disable %s` ends that first", rec.Address, m.Address, m.Role, m.Project, m.Dir, m.Name)
		}
	}
	return nil
}
