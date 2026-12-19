package msgstore

import (
	"strings"
	"testing"
)

// The rows of section 10.2's tables of PR "team.names" as the store holds
// them: the ensure, who disabled a record, the other acts and retirement.

const (
	tnService = "aicrew-example"
	tnTeam    = "0196a3e0-0000-7000-8000-000000000001"
	tnAgent   = "0196a3e0-0000-7000-8000-0000000000a1"
	tnAgent2  = "0196a3e0-0000-7000-8000-0000000000a2"
)

var tnOrigin = TeamOrigin{Service: tnService, Agent: tnAgent, Team: tnTeam}

func ensure(t *testing.T, s *Store, o TeamOrigin, label, owner string) (Name, bool) {
	t.Helper()
	n, created, err := s.HubEnsureTeam(o, label, "Core", "codex", "a worker", owner)
	if err != nil {
		t.Fatalf("ensure %+v %s: %v", o, label, err)
	}
	return n, created
}

func refusedAs(t *testing.T, err error, kind string) *Refusal {
	t.Helper()
	if !isRefusal(err, kind) {
		t.Fatalf("got %v, want a %s refusal", err, kind)
	}
	r, _ := err.(*Refusal)
	return r
}

func TestEnsureTeamRegistersOnceAndAnswersAfter(t *testing.T) {
	s, _ := openHub(t)
	n, created := ensure(t, s, tnOrigin, "sol", hubOwner.UserID)
	if !created || n.Name != "sol.core" || n.State != "active" || n.Owner != hubOwner.UserID || n.Origin != OriginTeam ||
		n.OriginAgent != tnAgent || n.OriginTeam != tnTeam || n.OriginService != tnService || n.HasKey {
		t.Fatalf("first ensure: created %t %+v", created, n)
	}
	// A repeat, a relabel and a renamed team answer the same name and write nothing.
	before := countEvents(t, s, "sol.core", "registered")
	for _, c := range []struct{ label, team string }{{"sol", "Core"}, {"other", "Core"}, {"sol", "renamed"}, {"BAD LABEL", "x y"}} {
		got, created, err := s.HubEnsureTeam(tnOrigin, c.label, c.team, "codex", "", hubOwner.UserID)
		if err != nil || created || got.Name != "sol.core" {
			t.Fatalf("later ensure %+v: %v created %t %+v", c, err, created, got)
		}
	}
	if countEvents(t, s, "sol.core", "registered") != before {
		t.Fatal("a later ensure wrote a registration")
	}
	var actor string
	s.db.QueryRow(`SELECT actor FROM name_events WHERE name = 'sol.core' AND action = 'registered'`).Scan(&actor)
	if actor != "peer "+tnService {
		t.Fatalf("history actor %q", actor)
	}
}

func TestEnsureTeamLabelAndNameRows(t *testing.T) {
	s, _ := openHub(t)
	for _, label := range []string{"Sol", "", strings.Repeat("a", 33), "a.b", "a_b", "a b", "é", "-a"} {
		_, _, err := s.HubEnsureTeam(tnOrigin, label, "core", "codex", "", hubOwner.UserID)
		r := refusedAs(t, err, "invalid")
		if !strings.Contains(r.Reason, "label") {
			t.Fatalf("label %q: %q", label, r.Reason)
		}
	}
	// A label that fits, with a team name that makes the name too long.
	_, _, err := s.HubEnsureTeam(tnOrigin, strings.Repeat("a", 32), strings.Repeat("t", 32), "codex", "", hubOwner.UserID)
	refusedAs(t, err, "invalid")
	// A team name that cannot form a name, a client and a role.
	for _, c := range []struct{ team, client, role string }{{"a team", "codex", ""}, {"core", "vim", ""}, {"core", "codex", "two\nlines"}} {
		_, _, err := s.HubEnsureTeam(tnOrigin, "sol", c.team, c.client, c.role, hubOwner.UserID)
		refusedAs(t, err, "invalid")
	}
	// An uppercase team name is lowercased; the label never is.
	if n, _ := ensure(t, s, tnOrigin, "sol", hubOwner.UserID); n.Name != "sol.core" {
		t.Fatalf("name %s", n.Name)
	}
	if _, err := s.HubGet("sol.core", hubAdmin); err != nil {
		t.Fatal(err)
	}
}

// The name string's states: every other origin is a clash, whose text
// names only the name the hub formed.
func TestEnsureTeamClashes(t *testing.T) {
	s, _ := openHub(t)
	if _, err := s.HubRegister("op.core", "codex", "an operator name", hubOther.UserID, hubAdmin); err != nil {
		t.Fatal(err)
	}
	ensure(t, s, TeamOrigin{Service: "other-svc", Agent: tnAgent, Team: tnTeam}, "svc", hubOther.UserID)
	ensure(t, s, TeamOrigin{Service: tnService, Agent: tnAgent2, Team: tnTeam}, "mate", hubOwner.UserID)
	ensure(t, s, TeamOrigin{Service: "gone-svc", Agent: tnAgent, Team: tnTeam}, "gone", hubOther.UserID)
	if _, err := s.HubRetireOrigin("gone-svc", hubAdmin); err != nil {
		t.Fatal(err)
	}
	for _, label := range []string{"op", "svc", "mate", "gone"} {
		_, _, err := s.HubEnsureTeam(tnOrigin, label, "core", "codex", "", hubOwner.UserID)
		r := refusedAs(t, err, "exists")
		if r.Reason != "the hub name "+label+".core is registered with another origin" {
			t.Fatalf("clash text %q", r.Reason)
		}
	}
	// The administrator's register is unchanged beside a team name.
	if _, err := s.HubRegister("mate.core", "codex", "a clash", hubOwner.UserID, hubAdmin); !isRefusal(err, "exists") {
		t.Fatalf("admin register over a team name: %v", err)
	}
}

func TestEnsureTeamOwnerNeverChanges(t *testing.T) {
	s, _ := openHub(t)
	ensure(t, s, tnOrigin, "sol", hubOwner.UserID)
	_, _, err := s.HubEnsureTeam(tnOrigin, "sol", "core", "codex", "", hubOther.UserID)
	r := refusedAs(t, err, "owner_mismatch")
	if strings.Contains(r.Reason, hubOwner.UserID) || strings.Contains(r.Reason, hubOther.UserID) {
		t.Fatalf("owner_mismatch names a user: %q", r.Reason)
	}
	// The same with the name disabled by the peer: never enabled for another user.
	if _, err := s.HubDisableTeam(tnOrigin); err != nil {
		t.Fatal(err)
	}
	_, _, err = s.HubEnsureTeam(tnOrigin, "sol", "core", "codex", "", hubOther.UserID)
	refusedAs(t, err, "owner_mismatch")
	if n, _ := s.HubGet("sol.core", hubAdmin); n.State != "disabled" || n.Owner != hubOwner.UserID {
		t.Fatalf("after a mismatch: %+v", n)
	}
}

// "Who disabled a record", each sequence then an ensure and then the
// administrator's enable.
func TestTeamNameWhoDisabled(t *testing.T) {
	type step func(s *Store) error
	peer := func(s *Store) error { _, err := s.HubDisableTeam(tnOrigin); return err }
	admin := func(s *Store) error { _, err := s.HubSetState("sol.core", "disabled", hubAdmin); return err }
	adminOn := func(s *Store) error { _, err := s.HubSetState("sol.core", "active", hubAdmin); return err }
	for _, c := range []struct {
		what      string
		steps     []step
		ensureErr string // "" when the ensure answers the active name
		by        string // disabled_by after the steps
	}{
		{"by the peer", []step{peer}, "", "peer"},
		{"by the administrator", []step{admin}, "disabled", "admin"},
		{"by the peer, then enabled by the administrator", []step{peer, adminOn}, "", ""},
		{"by the peer, then by the administrator", []step{peer, admin}, "disabled", "admin"},
		{"by the administrator, then by the peer", []step{admin, peer}, "disabled", "admin"},
	} {
		t.Run(c.what, func(t *testing.T) {
			s, _ := openHub(t)
			ensure(t, s, tnOrigin, "sol", hubOwner.UserID)
			for _, st := range c.steps {
				if err := st(s); err != nil {
					t.Fatal(err)
				}
			}
			n, _ := s.HubGet("sol.core", hubAdmin)
			if n.DisabledBy != c.by {
				t.Fatalf("disabled_by %q, want %q (%+v)", n.DisabledBy, c.by, n)
			}
			before := countEvents(t, s, "sol.core", "enabled")
			got, _, err := s.HubEnsureTeam(tnOrigin, "sol", "core", "codex", "", hubOwner.UserID)
			if c.ensureErr != "" {
				r := refusedAs(t, err, c.ensureErr)
				if !strings.Contains(r.Reason, "disabled by the hub's administrator") {
					t.Fatalf("text %q", r.Reason)
				}
				if countEvents(t, s, "sol.core", "enabled") != before {
					t.Fatal("a refused ensure wrote")
				}
			} else if err != nil || got.State != "active" || got.DisabledBy != "" {
				t.Fatalf("ensure: %v %+v", err, got)
			}
			// The administrator's enable enables any record; a later ensure answers it.
			if err := adminOn(s); err != nil {
				t.Fatal(err)
			}
			if got, _, err := s.HubEnsureTeam(tnOrigin, "sol", "core", "codex", "", hubOwner.UserID); err != nil || got.State != "active" {
				t.Fatalf("after the administrator's enable: %v %+v", err, got)
			}
		})
	}
}

func TestDisableTeamNameRows(t *testing.T) {
	s, _ := openHub(t)
	ensure(t, s, tnOrigin, "sol", hubOwner.UserID)
	if _, err := s.HubSetKey("sol.core", Digest(hubKey), hubOwner); err != nil {
		t.Fatal(err)
	}
	if _, err := s.HubClaim("sol.core", hubKey, hubSess1, false, hubOwner); err != nil {
		t.Fatal(err)
	}
	for range 2 { // idempotent
		n, err := s.HubDisableTeam(tnOrigin)
		if err != nil || n.State != "disabled" || n.Holder != "" || n.DisabledBy != "peer" {
			t.Fatalf("disable: %v %+v", err, n)
		}
	}
	if countEvents(t, s, "sol.core", "disabled") != 1 {
		t.Fatal("a repeated disable wrote again")
	}
	// Operator origin, another service's, another agent's and a retired origin: not found.
	if _, err := s.HubRegister("op.core", "codex", "an operator name", hubOwner.UserID, hubAdmin); err != nil {
		t.Fatal(err)
	}
	ensure(t, s, TeamOrigin{Service: "gone-svc", Agent: tnAgent2, Team: tnTeam}, "gone", hubOwner.UserID)
	if _, err := s.HubRetireOrigin("gone-svc", hubAdmin); err != nil {
		t.Fatal(err)
	}
	for _, o := range []TeamOrigin{{"other-svc", tnAgent, tnTeam}, {tnService, tnAgent2, tnTeam}, {"gone-svc", tnAgent2, tnTeam}, {tnService, tnAgent, "0196a3e0-0000-7000-8000-000000000009"}} {
		_, err := s.HubDisableTeam(o)
		r := refusedAs(t, err, "not_found")
		if r.Reason != "no hub name is registered for this member" {
			t.Fatalf("not-found text %q", r.Reason)
		}
	}
}

func TestTeamNameRightsRows(t *testing.T) {
	s, _ := openHub(t)
	ensure(t, s, tnOrigin, "sol", hubOwner.UserID)
	for range 2 {
		r, err := s.HubAllowTeam(tnOrigin, "hub:lead.core")
		if err != nil || r.Name != "hub:sol.core" || r.Sender != "hub:lead.core" {
			t.Fatalf("allow an unregistered sender: %v %+v", err, r)
		}
	}
	if countEvents(t, s, "sol.core", "allowed") != 1 {
		t.Fatal("a repeated allow wrote again")
	}
	_, err := s.HubAllowTeam(tnOrigin, "sol.core")
	refusedAs(t, err, "invalid")
	_, err = s.HubAllowTeam(tnOrigin, "BAD")
	refusedAs(t, err, "invalid")
	if _, err := s.HubDisableTeam(tnOrigin); err != nil {
		t.Fatal(err)
	}
	_, err = s.HubAllowTeam(tnOrigin, "other.core")
	refusedAs(t, err, "disabled")
	// Withdraw works in any state, and twice.
	for range 2 {
		if err := s.HubDisallowTeam(tnOrigin, "lead.core"); err != nil {
			t.Fatal(err)
		}
	}
	if countEvents(t, s, "sol.core", "disallowed") != 1 {
		t.Fatal("a repeated withdraw wrote again")
	}
	if _, err := s.HubAllowTeam(TeamOrigin{"other-svc", tnAgent, tnTeam}, "lead.core"); !isRefusal(err, "not_found") {
		t.Fatalf("another service's right: %v", err)
	}
	if err := s.HubDisallowTeam(TeamOrigin{"other-svc", tnAgent, tnTeam}, "lead.core"); !isRefusal(err, "not_found") {
		t.Fatalf("another service's withdraw: %v", err)
	}
}

func TestRetireOriginDisablesAndUnkeys(t *testing.T) {
	s, _ := openHub(t)
	ensure(t, s, tnOrigin, "sol", hubOwner.UserID)
	ensure(t, s, TeamOrigin{tnService, tnAgent2, tnTeam}, "mate", hubOwner.UserID)
	ensure(t, s, TeamOrigin{"other-svc", tnAgent, tnTeam}, "keep", hubOwner.UserID)
	if _, err := s.HubSetState("mate.core", "disabled", hubAdmin); err != nil {
		t.Fatal(err)
	}
	if _, err := s.HubSetKey("sol.core", Digest(hubKey), hubOwner); err != nil {
		t.Fatal(err)
	}
	if _, err := s.HubClaim("sol.core", hubKey, hubSess1, false, hubOwner); err != nil {
		t.Fatal(err)
	}
	n, err := s.HubRetireOrigin(tnService, hubAdmin)
	if err != nil || n != 2 {
		t.Fatalf("retire: %d %v", n, err)
	}
	for name, by := range map[string]string{"sol.core": "peer", "mate.core": "admin"} {
		got, _ := s.HubGet(name, hubAdmin)
		if got.Origin != OriginRetired || got.State != "disabled" || got.Holder != "" || got.DisabledBy != by {
			t.Fatalf("%s after retirement: %+v", name, got)
		}
	}
	if got, _ := s.HubGet("keep.core", hubAdmin); got.Origin != OriginTeam || got.State != "active" {
		t.Fatalf("another service's name: %+v", got)
	}
	// A peer registered again under the service ID matches none of them:
	// the same label clashes, and a disable finds nothing.
	_, _, err = s.HubEnsureTeam(tnOrigin, "sol", "core", "codex", "", hubOwner.UserID)
	refusedAs(t, err, "exists")
	_, err = s.HubDisableTeam(tnOrigin)
	refusedAs(t, err, "not_found")
	// A repeated retirement completes and changes nothing more.
	if n, err := s.HubRetireOrigin(tnService, hubAdmin); err != nil || n != 0 {
		t.Fatalf("repeated retire: %d %v", n, err)
	}
	// The administrator's enable does not bring the origin back.
	if got, err := s.HubSetState("sol.core", "active", hubAdmin); err != nil || got.Origin != OriginRetired {
		t.Fatalf("admin enable of a retired name: %v %+v", err, got)
	}
}

// Step 12 keeps every name as of operator origin, and a disabled hub name as
// the administrator's; a machine's own names get no disabled_by.
func TestMigrate12OriginsOfExistingNames(t *testing.T) {
	s := rightsHub(t)
	if _, err := s.HubSetState("t2", "disabled", hubAdmin); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(rollBack12 + `PRAGMA user_version = 11`); err != nil {
		t.Fatal(err)
	}
	if err := s.migrate(); err != nil {
		t.Fatal(err)
	}
	for name, by := range map[string]string{"t1": "", "t2": "admin", "x": ""} {
		n, err := s.HubGet(name, hubAdmin)
		if err != nil || n.Origin != OriginOperator || n.DisabledBy != by {
			t.Fatalf("%s: %v %+v", name, err, n)
		}
	}
	// The membership index is back: a second record of one membership is refused.
	ensure(t, s, tnOrigin, "sol", hubOwner.UserID)
	if _, err := s.db.Exec(`UPDATE names SET origin = 'team', origin_service = ?, origin_agent = ?, origin_team = ? WHERE name = 't1'`, tnService, tnAgent, tnTeam); err == nil {
		t.Fatal("two records of one membership")
	}
}

// Return 1, B3: the client and the role are checked on every ensure, before
// the record is read, so a refused repeat changes nothing, also of a name
// the peer disabled. The label and the team name stay unread on a repeat.
func TestEnsureTeamRepeatChecksClientAndRole(t *testing.T) {
	s, _ := openHub(t)
	ensure(t, s, tnOrigin, "sol", hubOwner.UserID)
	if _, err := s.HubDisableTeam(tnOrigin); err != nil {
		t.Fatal(err)
	}
	before := countEvents(t, s, "sol.core", "enabled")
	for _, c := range []struct{ client, role string }{{"vim", ""}, {"", ""}, {"codex", "two\nlines"}, {"codex", strings.Repeat("r", 201)}} {
		_, _, err := s.HubEnsureTeam(tnOrigin, "sol", "core", c.client, c.role, hubOwner.UserID)
		refusedAs(t, err, "invalid")
		if n, _ := s.HubGet("sol.core", hubAdmin); n.State != "disabled" || n.DisabledBy != "peer" {
			t.Fatalf("a refused repeat (%q, %q) changed the name: %+v", c.client, c.role, n)
		}
	}
	if countEvents(t, s, "sol.core", "enabled") != before {
		t.Fatal("a refused repeat wrote")
	}
	// A valid repeat with another label and an invalid team name still enables it.
	if n, _, err := s.HubEnsureTeam(tnOrigin, "BAD LABEL", "x y", "codex", "", hubOwner.UserID); err != nil || n.State != "active" || n.Name != "sol.core" {
		t.Fatalf("a valid repeat: %v %+v", err, n)
	}
}
