package server

// Team roles over the real listeners: the administrator assigns, a marked
// user takes for a time, a user reads its own, the team service reads who
// holds a role in its own team (team.read).

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"aimem/internal/access"
)

type roleRig struct {
	*teamRegRig
	bob, bobID string // a second user, granted alpha, never marked
}

func newRoleRig(t *testing.T) *roleRig {
	t.Helper()
	g := &roleRig{teamRegRig: newTeamRegRig(t)}
	for _, team := range []struct{ id, name string }{{teamA, "pilot"}, {teamB, "reviewers"}} {
		if r := g.reg(t, g.register, "aicrew-example", team.id, team.name); r.status != 200 {
			t.Fatalf("register %s: %d %s", team.name, r.status, r.body)
		}
	}
	if _, err := g.s.reg.Open("beta"); err != nil {
		t.Fatal(err)
	}
	// teamA is granted alpha (which alice and bob hold); teamB is granted beta (which nobody holds).
	for team, project := range map[string]string{teamA: "alpha", teamB: "beta"} {
		if r := g.admin(t, "PUT", "/v1/identity/peers/aicrew-example/teams/"+team+"/grants/"+project, ""); r.status != 200 {
			t.Fatalf("grant %s: %d %s", project, r.status, r.body)
		}
	}
	db, err := g.s.openAccess(false)
	if err != nil {
		t.Fatal(err)
	}
	u, err := db.CreateUser("admin", "Bob")
	if err != nil {
		t.Fatal(err)
	}
	instance, err := g.s.reg.ProjectAccessID("alpha")
	if err != nil {
		t.Fatal(err)
	}
	if err := db.SetGrant("admin", instance, "user", u.ID, true); err != nil {
		t.Fatal(err)
	}
	_, secret, err := db.IssueScoped("admin", u.ID, "bob", access.ScopeUser, "", time.Now().Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	g.bob, g.bobID = secret, u.ID
	g.secrets = append(g.secrets, g.bob)
	return g
}

func (g *roleRig) user(t *testing.T, bearer, method, path, body string) identityResp {
	t.Helper()
	return g.call(t, g.tls, method, path, bearer, nil, body, true)
}

func rolesPath(team string) string {
	return "/v1/identity/peers/aicrew-example/teams/" + team + "/roles"
}

func TestTeamRoleAssignmentIsTheAdministrators(t *testing.T) {
	g := newRoleRig(t)
	put := `{"roles":["reviewer","architect"]}`
	// R3: no user token, project token or peer credential reaches the admin routes (the nearest cheat:
	// a member assigning itself).
	for name, bearer := range map[string]string{"user": g.bob, "project token": g.project, "team.read peer": g.read} {
		if r := g.call(t, g.tls, "PUT", rolesPath(teamA)+"/"+g.bobID, bearer, v1, put, true); r.status != 403 {
			t.Fatalf("%s assigns: %d %s", name, r.status, r.body)
		}
	}
	// The administrator's routes are TLS-only, like the other team profile routes.
	if r := g.call(t, g.plain, "PUT", rolesPath(teamA)+"/"+g.bobID, g.env, nil, put, true); r.status != 403 || !strings.Contains(string(r.body), "tls_required") {
		t.Fatalf("plain HTTP: %d %s", r.status, r.body)
	}
	// R1: the administrator assigns.
	r := g.admin(t, "PUT", rolesPath(teamA)+"/"+g.bobID, put)
	if r.status != 200 || !strings.Contains(string(r.body), `"roles":["architect","reviewer"]`) || !strings.Contains(string(r.body), `"previous":[]`) {
		t.Fatalf("assign: %d %s", r.status, r.body)
	}
	// R4: refusals.
	for _, c := range []struct {
		path, body string
		status     int
	}{
		{rolesPath(teamA) + "/" + g.bobID, `{"roles":["coordinator"]}`, 400},
		{rolesPath(teamA) + "/" + g.bobID, `{}`, 400},
		{rolesPath(teamA) + "/" + g.bobID, `{"roles":["reviewer"],"user_id":"x"}`, 400},
		{rolesPath("0190a1b2-c3d4-7e5f-8a9b-0c1d2e3f4aff") + "/" + g.bobID, `{"roles":["reviewer"]}`, 404},
		{rolesPath(teamA) + "/no-such-user", `{"roles":["reviewer"]}`, 404},
	} {
		if r := g.admin(t, "PUT", c.path, c.body); r.status != c.status {
			t.Fatalf("%s %s: %d %s", c.path, c.body, r.status, r.body)
		}
	}
	var listing struct {
		Holders []roleHolder `json:"holders"`
	}
	r = g.admin(t, "GET", rolesPath(teamA), "")
	if r.status != 200 || json.Unmarshal(r.body, &listing) != nil || len(listing.Holders) != 2 || listing.Holders[0].UserName != "Bob" || listing.Holders[0].Source != "assigned" {
		t.Fatalf("listing: %d %s", r.status, r.body)
	}
	// R12: bob reads its own roles; alice holds none.
	r = g.user(t, g.bob, "GET", "/v1/access/roles", "")
	if r.status != 200 || strings.Count(string(r.body), `"source":"assigned"`) != 2 || !strings.Contains(string(r.body), `"team_name":"pilot"`) || !strings.Contains(string(r.body), `"may_take_roles":false`) {
		t.Fatalf("own roles: %d %s", r.status, r.body)
	}
	if r := g.user(t, g.alice, "GET", "/v1/access/roles", ""); r.status != 200 || !strings.Contains(string(r.body), `"roles":[]`) {
		t.Fatalf("alice's roles: %d %s", r.status, r.body)
	}
	// R13: no other credential has roles of its own.
	if r := g.call(t, g.tls, "GET", "/v1/access/roles", g.read, v1, "", true); r.status == 200 {
		t.Fatalf("a peer reads roles: %d %s", r.status, r.body)
	}
	// R5: DELETE revokes.
	if r := g.admin(t, "DELETE", rolesPath(teamA)+"/"+g.bobID, ""); r.status != 200 || !strings.Contains(string(r.body), `"roles":[]`) {
		t.Fatalf("revoke: %d %s", r.status, r.body)
	}
	g.auditHas(t, "team_roles.set", "env", "user="+g.bobID)
	g.assertNoSecretLeak(t)
}

func TestTeamRoleTakingIsTheMarkedUsersOnly(t *testing.T) {
	g := newRoleRig(t)
	body := func(team, role string, minutes int) string {
		b, _ := json.Marshal(map[string]any{"service_id": "aicrew-example", "team_id": team, "role": role, "minutes": minutes})
		return string(b)
	}
	// R9: an unmarked user calling the route by name (the nearest cheat: the tool outside its list).
	for name, bearer := range map[string]string{"alice": g.alice, "bob": g.bob} {
		if r := g.user(t, bearer, "POST", "/v1/access/roles/takings", body(teamA, "reviewer", 60)); r.status != 403 || !strings.Contains(string(r.body), "role_taking_not_allowed") {
			t.Fatalf("%s unmarked: %d %s", name, r.status, r.body)
		}
	}
	// R7: the administrator marks alice; a user cannot mark itself.
	if r := g.user(t, g.alice, "PUT", "/v1/access/users/"+g.aliceID+"/role-taking", `{"allowed":true}`); r.status != 403 {
		t.Fatalf("self-mark: %d %s", r.status, r.body)
	}
	if r := g.admin(t, "PUT", "/v1/access/users/"+g.aliceID+"/role-taking", `{"allowed":true}`); r.status != 200 {
		t.Fatalf("mark: %d %s", r.status, r.body)
	}
	// The identity answer and the own-roles read say whether the client lists the taking tools:
	// true only for the marked user's user-scoped token.
	for _, c := range []struct {
		bearer, path string
		want         bool
	}{
		{g.alice, "/v1/access/identity", true}, {g.alice, "/v1/access/roles", true},
		{g.project, "/v1/access/identity", false}, {g.project, "/v1/access/roles", false},
		{g.bob, "/v1/access/identity", false}, {g.bob, "/v1/access/roles", false},
	} {
		var out struct {
			May *bool `json:"may_take_roles"`
		}
		if r := g.user(t, c.bearer, "GET", c.path, ""); r.status != 200 || json.Unmarshal(r.body, &out) != nil || out.May == nil || *out.May != c.want {
			t.Fatalf("%s may_take_roles, want %v: %d %s", c.path, c.want, r.status, r.body)
		}
	}
	// Only the operator's own session takes a role: in a team conversation the marked user's own
	// token, calling the taking routes by name, is refused before any context is verified.
	h := validHandle(t)
	g.secrets = append(g.secrets, h)
	for _, c := range []struct{ method, path, body string }{
		{"POST", "/v1/access/roles/takings", body(teamA, "reviewer", 60)},
		{"DELETE", "/v1/access/roles/takings/any", ""},
	} {
		if r := g.call(t, g.tls, c.method, c.path, g.alice, teamHeader(h), c.body, true); r.status != 403 || r.code() != "team_operation_unsupported" {
			t.Fatalf("team mode %s %s: %d %s", c.method, c.path, r.status, r.body)
		}
	}
	// A project-scoped token of the marked user is not its user-scoped one.
	if r := g.user(t, g.project, "POST", "/v1/access/roles/takings", body(teamA, "reviewer", 60)); r.status != 403 {
		t.Fatalf("project token: %d %s", r.status, r.body)
	}
	// R8: a team that grants no project alice holds, another peer's team and an unknown team answer the same.
	for _, team := range []string{teamB, teamTheirs, "0190a1b2-c3d4-7e5f-8a9b-0c1d2e3f4aff"} {
		if r := g.user(t, g.alice, "POST", "/v1/access/roles/takings", body(team, "reviewer", 60)); r.status != 404 || !strings.Contains(string(r.body), "team_not_found") {
			t.Fatalf("%s: %d %s", team, r.status, r.body)
		}
	}
	for _, minutes := range []int{0, 1441, 307445736} { // the last overflows time.Duration to about one minute
		if r := g.user(t, g.alice, "POST", "/v1/access/roles/takings", body(teamA, "reviewer", minutes)); r.status != 400 {
			t.Fatalf("%d minutes: %d %s", minutes, r.status, r.body)
		}
	}
	r := g.user(t, g.alice, "POST", "/v1/access/roles/takings", body(teamA, "reviewer", 60))
	var taken struct {
		Role    access.TeamRole `json:"role"`
		Created bool            `json:"created"`
	}
	if r.status != 200 || json.Unmarshal(r.body, &taken) != nil || !taken.Created || taken.Role.Until == nil || taken.Role.By != g.aliceTok {
		t.Fatalf("take: %d %s", r.status, r.body)
	}
	if left := time.Until(*taken.Role.Until); left < 59*time.Minute || left > 61*time.Minute {
		t.Fatalf("until %v", taken.Role.Until)
	}
	// R11: bob cannot end alice's taking, nor can alice's project-scoped token; alice can.
	if r := g.user(t, g.project, "DELETE", "/v1/access/roles/takings/"+taken.Role.TakenID, ""); r.status != 404 {
		t.Fatalf("project token ends: %d %s", r.status, r.body)
	}
	if r := g.user(t, g.bob, "DELETE", "/v1/access/roles/takings/"+taken.Role.TakenID, ""); r.status != 404 {
		t.Fatalf("bob ends alice's: %d %s", r.status, r.body)
	}
	if r := g.user(t, g.alice, "DELETE", "/v1/access/roles/takings/"+taken.Role.TakenID, ""); r.status != 200 {
		t.Fatalf("end: %d %s", r.status, r.body)
	}
	if r := g.user(t, g.alice, "GET", "/v1/access/roles", ""); !strings.Contains(string(r.body), `"roles":[]`) || !strings.Contains(string(r.body), `"may_take_roles":true`) {
		t.Fatalf("after the end: %d %s", r.status, r.body)
	}
	// The administrator ends any taking.
	r = g.user(t, g.alice, "POST", "/v1/access/roles/takings", body(teamA, "architect", 30))
	if json.Unmarshal(r.body, &taken) != nil || r.status != 200 {
		t.Fatalf("take again: %d %s", r.status, r.body)
	}
	if r := g.admin(t, "DELETE", "/v1/access/roles/takings/"+taken.Role.TakenID, ""); r.status != 200 {
		t.Fatalf("admin ends: %d %s", r.status, r.body)
	}
	// R8, a live project: alice is granted beta, which teamB is granted, and takes a role there.
	// Dropped, beta keeps its grant rows, but its instance is no shared project for a new taking;
	// the taking already made keeps its time.
	db, err := g.s.openAccess(false)
	if err != nil {
		t.Fatal(err)
	}
	beta, err := g.s.reg.ProjectAccessID("beta")
	if err != nil {
		t.Fatal(err)
	}
	if err := db.SetGrant("admin", beta, "user", g.aliceID, true); err != nil {
		t.Fatal(err)
	}
	if r := g.user(t, g.alice, "POST", "/v1/access/roles/takings", body(teamB, "reviewer", 60)); r.status != 200 {
		t.Fatalf("take in teamB through beta: %d %s", r.status, r.body)
	}
	if err := g.s.reg.Drop("beta"); err != nil {
		t.Fatal(err)
	}
	if r := g.user(t, g.alice, "POST", "/v1/access/roles/takings", body(teamB, "architect", 60)); r.status != 404 || !strings.Contains(string(r.body), "team_not_found") {
		t.Fatalf("take through a dropped project: %d %s", r.status, r.body)
	}
	if r := g.user(t, g.alice, "GET", "/v1/access/roles", ""); !strings.Contains(string(r.body), `"team_id":"`+teamB+`","team_name":"reviewers","user_id":"`+g.aliceID+`","role":"reviewer","source":"taken"`) {
		t.Fatalf("the taking made before the drop: %d %s", r.status, r.body)
	}
	g.auditHas(t, "team_role.take.refused.role_taking_not_allowed", "user:"+g.bobID)
	g.auditHas(t, "team_role.end.refused.not_found", "user:"+g.bobID)
	g.auditHas(t, "team_role.end.refused.not_found", "user:"+g.aliceID) // her project-scoped token's try
	g.auditHas(t, "team_role.end", "user:"+g.aliceID)
	g.auditHas(t, "team_role.take.taken", "user:"+g.aliceID, "role=reviewer")
	g.assertNoSecretLeak(t)
}

func TestTeamRoleHoldersPeerRead(t *testing.T) {
	g := newRoleRig(t)
	if r := g.admin(t, "PUT", rolesPath(teamA)+"/"+g.bobID, `{"roles":["reviewer"]}`); r.status != 200 {
		t.Fatalf("assign: %d %s", r.status, r.body)
	}
	read := func(bearer, service, team string) identityResp {
		return g.call(t, g.tls, "GET", "/v1/identity/peers/"+service+"/team-reads/"+team+"/roles", bearer, v1, "", true)
	}
	var out struct {
		TeamID  string       `json:"team_id"`
		Enabled bool         `json:"enabled"`
		Holders []roleHolder `json:"holders"`
	}
	r := read(g.read, "aicrew-example", teamA)
	if r.status != 200 || json.Unmarshal(r.body, &out) != nil || out.TeamID != teamA || !out.Enabled || len(out.Holders) != 1 ||
		out.Holders[0].UserID != g.bobID || out.Holders[0].Role != "reviewer" || out.Holders[0].Source != "assigned" {
		t.Fatalf("holders: %d %s", r.status, r.body)
	}
	if r := read(g.read, "aicrew-example", teamB); r.status != 200 || !strings.Contains(string(r.body), `"holders":[]`) {
		t.Fatalf("team without holders: %d %s", r.status, r.body)
	}
	// A peer of another team: another service's team through our path, or our team through its path.
	if r := read(g.read, "aicrew-example", teamTheirs); r.status != 404 || r.code() != "not_found" {
		t.Fatalf("another peer's team: %d %s", r.status, r.body)
	}
	if r := read(g.read, "other-peer", teamTheirs); r.status != 403 || r.code() != "peer_forbidden" {
		t.Fatalf("another peer's path: %d %s", r.status, r.body)
	}
	// Only team.read reads it; no user or other credential.
	for name, bearer := range map[string]string{"team.register": g.register, "identity.redeem": g.redeem} {
		if r := read(bearer, "aicrew-example", teamA); r.status != 403 || r.code() != "peer_forbidden" {
			t.Fatalf("%s credential: %d %s", name, r.status, r.body)
		}
	}
	if r := read(g.bob, "aicrew-example", teamA); r.status != 401 {
		t.Fatalf("user bearer: %d %s", r.status, r.body)
	}
	// The read is read only: the team.read credential assigns nothing.
	if r := g.call(t, g.tls, "PUT", rolesPath(teamA)+"/"+g.aliceID, g.read, v1, `{"roles":["reviewer"]}`, true); r.status != 403 {
		t.Fatalf("peer assigns: %d %s", r.status, r.body)
	}
	if r := g.admin(t, "PUT", "/v1/identity/peers/aicrew-example/teams/"+teamA, `{"disabled":true}`); r.status != 200 {
		t.Fatalf("disable: %d %s", r.status, r.body)
	}
	if r := read(g.read, "aicrew-example", teamA); r.status != 200 || !strings.Contains(string(r.body), `"enabled":false`) || !strings.Contains(string(r.body), `"holders":[]`) {
		t.Fatalf("disabled team: %d %s", r.status, r.body)
	}
	g.auditHas(t, "team.read.roles", "peer:aicrew-example", "team="+teamA)
	g.auditHas(t, "team.read.roles.refused.not_found", "peer:aicrew-example", teamTheirs)
	g.assertNoSecretLeak(t)
}
