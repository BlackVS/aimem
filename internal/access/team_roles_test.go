package access

import (
	"errors"
	"reflect"
	"testing"
	"time"
)

// roleFixture: one peer with two teams. team-a is granted the project
// instance "p1", which the operator's user holds a grant on; team-b is
// granted "p2", which nobody holds.
type roleFixture struct {
	s                 *Store
	operator, member  User
	opToken, memToken Token
	a, b              TeamProfile
}

func newRoleFixture(t *testing.T) roleFixture {
	t.Helper()
	s := testStore(t)
	registerTestPeer(t, s, "service-1")
	f := roleFixture{s: s}
	var err error
	if f.operator, err = s.CreateUser("admin", "Operator"); err != nil {
		t.Fatal(err)
	}
	if f.member, err = s.CreateUser("admin", "Member"); err != nil {
		t.Fatal(err)
	}
	if f.a, err = s.CreateTeamProfile("admin", "service-1", "team-a"); err != nil {
		t.Fatal(err)
	}
	if f.b, err = s.CreateTeamProfile("admin", "service-1", "team-b"); err != nil {
		t.Fatal(err)
	}
	for _, g := range []struct{ project, profile string }{{"p1", f.a.ID}, {"p2", f.b.ID}} {
		if err := s.SetTeamGrant("admin", g.project, g.profile, true); err != nil {
			t.Fatal(err)
		}
	}
	for _, u := range []string{f.operator.ID, f.member.ID} {
		if err := s.SetGrant("admin", "p1", "user", u, true); err != nil {
			t.Fatal(err)
		}
	}
	if f.opToken, _, err = s.IssueScoped("admin", f.operator.ID, "op", ScopeUser, "", time.Now().Add(48*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if f.memToken, _, err = s.IssueScoped("admin", f.member.ID, "member", ScopeUser, "", time.Now().Add(48*time.Hour)); err != nil {
		t.Fatal(err)
	}
	return f
}

// liveAll: every instance is a live project's (the store tests have no project registry).
func liveAll(string) bool { return true }

func roleNames(rs []TeamRole) []string {
	out := []string{}
	for _, r := range rs {
		out = append(out, r.TeamID+"/"+r.Role+"/"+r.Source)
	}
	return out
}

func TestTeamRolesAreAssignedByTheAdministratorAndReplaced(t *testing.T) {
	f := newRoleFixture(t)
	prev, err := f.s.SetTeamRoles("admin", "service-1", "team-a", f.member.ID, []string{"reviewer", "architect"})
	if err != nil || len(prev) != 0 {
		t.Fatalf("assign: %v, previous %v", err, prev)
	}
	got, err := f.s.RolesOf(f.member.ID)
	if err != nil || !reflect.DeepEqual(roleNames(got), []string{"team-a/architect/assigned", "team-a/reviewer/assigned"}) {
		t.Fatalf("roles %v: %v", roleNames(got), err)
	}
	if got[0].By != "admin" || got[0].TeamName != "" || got[0].Until != nil {
		t.Fatalf("assigned entry %+v", got[0])
	}
	prev, err = f.s.SetTeamRoles("admin", "service-1", "team-a", f.member.ID, []string{"reviewer"})
	if err != nil || !reflect.DeepEqual(prev, []string{"architect", "reviewer"}) {
		t.Fatalf("replace: %v, previous %v", err, prev)
	}
	if prev, err = f.s.SetTeamRoles("admin", "service-1", "team-a", f.member.ID, nil); err != nil || !reflect.DeepEqual(prev, []string{"reviewer"}) {
		t.Fatalf("revoke: %v, previous %v", err, prev)
	}
	if got, _ := f.s.RolesOf(f.member.ID); len(got) != 0 {
		t.Fatalf("revoked roles remain: %v", roleNames(got))
	}
	if acts := auditActions(t, f.s, "team_roles."); len(acts) != 3 {
		t.Fatalf("audit %v", acts)
	}
}

func TestTeamRoleAssignmentRefusals(t *testing.T) {
	f := newRoleFixture(t)
	cases := []struct {
		name  string
		team  string
		user  string
		roles []string
		want  error
	}{
		{"unknown role", "team-a", f.member.ID, []string{"coordinator"}, ErrRoleUnknown},
		{"duplicate role", "team-a", f.member.ID, []string{"reviewer", "reviewer"}, ErrInvalidRequest},
		{"unknown team", "team-z", f.member.ID, []string{"reviewer"}, ErrTeamNotFound},
		{"unknown user", "team-a", "no-such-user", []string{"reviewer"}, ErrUserUnknown},
	}
	for _, c := range cases {
		if _, err := f.s.SetTeamRoles("admin", "service-1", c.team, c.user, c.roles); !errors.Is(err, c.want) {
			t.Errorf("%s: %v, want %v", c.name, err, c.want)
		}
	}
	if err := f.s.SetUser("admin", f.member.ID, "Member", true); err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.SetTeamRoles("admin", "service-1", "team-a", f.member.ID, []string{"reviewer"}); !errors.Is(err, ErrUserDisabled) {
		t.Errorf("disabled user: %v", err)
	}
	if err := f.s.SetTeamProfileDisabled("admin", f.b.ID, true); err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.SetTeamRoles("admin", "service-1", "team-b", f.operator.ID, []string{"reviewer"}); !errors.Is(err, ErrTeamProfileDisabled) {
		t.Errorf("disabled profile: %v", err)
	}
	if got, _ := f.s.TeamRoleHolders("service-1", "team-a"); len(got) != 0 {
		t.Fatalf("a refused assignment wrote %v", roleNames(got))
	}
}

// R5: an empty set revokes on a disabled profile too, so the role does not
// come back when the profile is enabled again; a new assignment stays refused.
func TestRevokingOnADisabledProfile(t *testing.T) {
	f := newRoleFixture(t)
	if _, err := f.s.SetTeamRoles("admin", "service-1", "team-a", f.member.ID, []string{"reviewer"}); err != nil {
		t.Fatal(err)
	}
	if err := f.s.SetTeamProfileDisabled("admin", f.a.ID, true); err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.SetTeamRoles("admin", "service-1", "team-a", f.member.ID, []string{"architect"}); !errors.Is(err, ErrTeamProfileDisabled) {
		t.Fatalf("assign on a disabled profile: %v", err)
	}
	if prev, err := f.s.SetTeamRoles("admin", "service-1", "team-a", f.member.ID, nil); err != nil || !reflect.DeepEqual(prev, []string{"reviewer"}) {
		t.Fatalf("revoke on a disabled profile: %v, previous %v", err, prev)
	}
	if err := f.s.SetTeamProfileDisabled("admin", f.a.ID, false); err != nil {
		t.Fatal(err)
	}
	if got, _ := f.s.RolesOf(f.member.ID); len(got) != 0 {
		t.Fatalf("a revoked role came back: %v", roleNames(got))
	}
}

// A role kept in a replacement set keeps who assigned it and when.
func TestAKeptRoleKeepsItsAssignment(t *testing.T) {
	f := newRoleFixture(t)
	t0 := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	f.s.clock = func() time.Time { return t0 }
	if _, err := f.s.SetTeamRoles("first-admin", "service-1", "team-a", f.member.ID, []string{"architect"}); err != nil {
		t.Fatal(err)
	}
	f.s.clock = func() time.Time { return t0.Add(time.Hour) }
	if _, err := f.s.SetTeamRoles("second-admin", "service-1", "team-a", f.member.ID, []string{"architect", "reviewer"}); err != nil {
		t.Fatal(err)
	}
	got, err := f.s.RolesOf(f.member.ID)
	if err != nil || len(got) != 2 {
		t.Fatalf("roles %v: %v", roleNames(got), err)
	}
	if a := got[0]; a.Role != "architect" || a.By != "first-admin" || !a.Since.Equal(t0) {
		t.Fatalf("kept role: %+v", a)
	}
	if r := got[1]; r.Role != "reviewer" || r.By != "second-admin" || !r.Since.Equal(t0.Add(time.Hour)) {
		t.Fatalf("added role: %+v", r)
	}
}

func TestADisabledUserOrProfileHoldsNoRole(t *testing.T) {
	f := newRoleFixture(t)
	if _, err := f.s.SetTeamRoles("admin", "service-1", "team-a", f.member.ID, []string{"reviewer"}); err != nil {
		t.Fatal(err)
	}
	if err := f.s.SetUser("admin", f.member.ID, "Member", true); err != nil {
		t.Fatal(err)
	}
	if got, _ := f.s.TeamRoleHolders("service-1", "team-a"); len(got) != 0 {
		t.Fatalf("a disabled user holds %v", roleNames(got))
	}
	if err := f.s.SetUser("admin", f.member.ID, "Member", false); err != nil {
		t.Fatal(err)
	}
	if err := f.s.SetTeamProfileDisabled("admin", f.a.ID, true); err != nil {
		t.Fatal(err)
	}
	if got, _ := f.s.RolesOf(f.member.ID); len(got) != 0 {
		t.Fatalf("a disabled profile holds %v", roleNames(got))
	}
}

func TestTakingARoleNeedsTheMarkAndASharedGrant(t *testing.T) {
	f := newRoleFixture(t)
	// Not marked: refused, also for the operator.
	if _, _, err := f.s.TakeTeamRole(liveAll, f.operator.ID, f.opToken.ID, "service-1", "team-a", "reviewer", time.Hour); !errors.Is(err, ErrRoleTakingNotAllowed) {
		t.Fatalf("unmarked: %v", err)
	}
	if err := f.s.SetMayTakeRoles("admin", f.operator.ID, true); err != nil {
		t.Fatal(err)
	}
	// Another user's token is not the user's own.
	if _, _, err := f.s.TakeTeamRole(liveAll, f.operator.ID, f.memToken.ID, "service-1", "team-a", "reviewer", time.Hour); !errors.Is(err, ErrRoleTakingNotAllowed) {
		t.Fatalf("another user's token: %v", err)
	}
	// team-b grants no project the operator holds; an unknown team answers the same.
	for _, team := range []string{"team-b", "team-z"} {
		if _, _, err := f.s.TakeTeamRole(liveAll, f.operator.ID, f.opToken.ID, "service-1", team, "reviewer", time.Hour); !errors.Is(err, ErrTeamNotFound) {
			t.Fatalf("%s: %v", team, err)
		}
	}
	for _, d := range []time.Duration{0, 30 * time.Second, MaxRoleTaking + time.Minute} {
		if _, _, err := f.s.TakeTeamRole(liveAll, f.operator.ID, f.opToken.ID, "service-1", "team-a", "reviewer", d); !errors.Is(err, ErrInvalidRequest) {
			t.Fatalf("duration %v: %v", d, err)
		}
	}
	r, created, err := f.s.TakeTeamRole(liveAll, f.operator.ID, f.opToken.ID, "service-1", "team-a", "reviewer", time.Hour)
	if err != nil || !created || r.Source != "taken" || r.By != f.opToken.ID || r.Until == nil || r.TakenID == "" {
		t.Fatalf("take: %+v, %v, %v", r, created, err)
	}
	again, created, err := f.s.TakeTeamRole(liveAll, f.operator.ID, f.opToken.ID, "service-1", "team-a", "reviewer", 2*time.Hour)
	if err != nil || created || again.TakenID != r.TakenID {
		t.Fatalf("a second taking of a held role: %+v, %v, %v", again, created, err)
	}
	// The member, unmarked, still cannot.
	if _, _, err := f.s.TakeTeamRole(liveAll, f.member.ID, f.memToken.ID, "service-1", "team-a", "reviewer", time.Hour); !errors.Is(err, ErrRoleTakingNotAllowed) {
		t.Fatalf("member: %v", err)
	}
	acts := auditActions(t, f.s, "team_role.take.")
	want := map[string]int{"team_role.take.refused.role_taking_not_allowed": 3, "team_role.take.refused.team_not_found": 2,
		"team_role.take.taken": 1, "team_role.take.held": 1}
	for _, a := range acts {
		want[a]--
	}
	for a, n := range want {
		if n != 0 {
			t.Fatalf("audit %v (off by %d for %s)", acts, n, a)
		}
	}
}

func TestATakenRoleEndsAtItsTimeOrEarlier(t *testing.T) {
	f := newRoleFixture(t)
	if err := f.s.SetMayTakeRoles("admin", f.operator.ID, true); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	f.s.clock = func() time.Time { return now }
	r, _, err := f.s.TakeTeamRole(liveAll, f.operator.ID, f.opToken.ID, "service-1", "team-a", "architect", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := f.s.TeamRoleHolders("service-1", "team-a"); !reflect.DeepEqual(roleNames(got), []string{"team-a/architect/taken"}) {
		t.Fatalf("holders %v", roleNames(got))
	}
	f.s.clock = func() time.Time { return now.Add(time.Hour + time.Second) }
	if got, _ := f.s.RolesOf(f.operator.ID); len(got) != 0 {
		t.Fatalf("an expired taking is held: %v", roleNames(got))
	}
	if err := f.s.EndRoleTaking("user:"+f.operator.ID, f.operator.ID, r.TakenID, false); !errors.Is(err, ErrRoleTakingUnknown) {
		t.Fatalf("ending an expired taking: %v", err)
	}
	f.s.clock = func() time.Time { return now }
	r, _, err = f.s.TakeTeamRole(liveAll, f.operator.ID, f.opToken.ID, "service-1", "team-a", "reviewer", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.s.EndRoleTaking("user:"+f.member.ID, f.member.ID, r.TakenID, false); !errors.Is(err, ErrRoleTakingUnknown) {
		t.Fatalf("another user ends it: %v", err)
	}
	if err := f.s.EndRoleTaking("user:"+f.operator.ID, f.operator.ID, r.TakenID, false); err != nil {
		t.Fatal(err)
	}
	// The architect taking, back inside its hour on this clock, is still held; the ended reviewer is not.
	if got, _ := f.s.RolesOf(f.operator.ID); !reflect.DeepEqual(roleNames(got), []string{"team-a/architect/taken"}) {
		t.Fatalf("an ended taking is held: %v", roleNames(got))
	}
	r, _, err = f.s.TakeTeamRole(liveAll, f.operator.ID, f.opToken.ID, "service-1", "team-a", "reviewer", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.s.EndRoleTaking("admin", "", r.TakenID, true); err != nil {
		t.Fatalf("the administrator ends it: %v", err)
	}
}

func TestAnAssignedRoleAndATakingAreBothListed(t *testing.T) {
	f := newRoleFixture(t)
	if _, err := f.s.SetTeamRoles("admin", "service-1", "team-a", f.operator.ID, []string{"architect"}); err != nil {
		t.Fatal(err)
	}
	if err := f.s.SetMayTakeRoles("admin", f.operator.ID, true); err != nil {
		t.Fatal(err)
	}
	// Taking the assigned role is a no-op that returns the assignment.
	r, created, err := f.s.TakeTeamRole(liveAll, f.operator.ID, f.opToken.ID, "service-1", "team-a", "architect", time.Hour)
	if err != nil || created || r.Source != "assigned" {
		t.Fatalf("taking an assigned role: %+v, %v, %v", r, created, err)
	}
	if _, _, err := f.s.TakeTeamRole(liveAll, f.operator.ID, f.opToken.ID, "service-1", "team-a", "reviewer", time.Hour); err != nil {
		t.Fatal(err)
	}
	got, err := f.s.TeamRoleHolders("service-1", "team-a")
	if err != nil || !reflect.DeepEqual(roleNames(got), []string{"team-a/architect/assigned", "team-a/reviewer/taken"}) {
		t.Fatalf("holders %v: %v", roleNames(got), err)
	}
	if got[0].UserName != "Operator" {
		t.Fatalf("holder name %+v", got[0])
	}
	if got, _ := f.s.TeamRoleHolders("service-1", "team-b"); len(got) != 0 {
		t.Fatalf("another team's holders %v", roleNames(got))
	}
}
