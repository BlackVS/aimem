package server

// team.names (docs/DESIGN-agent-messaging.md section 10.2), served over the
// real TLS listener with real peer credentials and real redemptions.

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"aimem/internal/access"
)

const (
	tnAgent  = "0190a1b2-c3d4-7e5f-8a9b-0c1d2e3f4a01"
	tnAgent2 = "0190a1b2-c3d4-7e5f-8a9b-0c1d2e3f4a02"
)

type teamNamesRig struct {
	*identityRig
	peer  string // a credential with identity.redeem, team.register and team.names
	other string // a credential without team.names
	bob   string // a second hub user's ID
	bobTk string // and its user-scoped bearer
}

func newTeamNamesRig(t *testing.T) *teamNamesRig {
	t.Helper()
	g := &teamNamesRig{identityRig: newIdentityRig(t)}
	g.registerPeer(t, "aicrew-example")
	_, g.peer = g.issueList(t, "aicrew-example", []string{access.PeerOperationRedeem, access.PeerOperationTeamRegister, access.PeerOperationTeamNames})
	_, g.other = g.issueList(t, "aicrew-example", []string{access.PeerOperationTeamRead})
	for team, name := range map[string]string{teamA: "Core", teamB: "Side"} {
		r := g.call(t, g.tls, "PUT", "/v1/identity/peers/aicrew-example/team-registrations/"+team, g.peer, v1, `{"team_name":"`+name+`"}`, true)
		if r.status != 200 {
			t.Fatalf("register %s: %d %s", name, r.status, r.body)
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
	tok, secret, err := db.IssueScoped("admin", u.ID, "agent", access.ScopeUser, "", time.Now().Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	_ = tok
	g.bob, g.bobTk = u.ID, secret
	g.secrets = append(g.secrets, secret)
	return g
}

// redemption proves bearer's user to the peer and answers the redemption ID.
func (g *teamNamesRig) redemption(t *testing.T, bearer, challenge string) string {
	t.Helper()
	r, receipt := g.proof(t, bearer, "aicrew-example", challenge)
	if receipt == "" {
		t.Fatalf("proof: %d %s", r.status, r.body)
	}
	red := fakeVerifier{g.identityRig, "aicrew-example", g.peer}.redeem(t, challenge, receipt, "key-"+challenge)
	var out struct {
		RedemptionID string `json:"redemption_id"`
	}
	if err := json.Unmarshal(red.body, &out); red.status != 200 || out.RedemptionID == "" {
		t.Fatalf("redeem: %d %s %v", red.status, red.body, err)
	}
	return out.RedemptionID
}

func memberPath(service, team, agent, tail string) string {
	return "/v1/identity/peers/" + service + "/team-names/" + team + "/members/" + agent + tail
}

func (g *teamNamesRig) ensure(t *testing.T, bearer, team, agent, redemption, label string) identityResp {
	t.Helper()
	body, _ := json.Marshal(map[string]string{"redemption_id": redemption, "label": label, "client": "codex", "role": "a worker"})
	return g.call(t, g.tls, "PUT", memberPath("aicrew-example", team, agent, ""), bearer, v1, string(body), true)
}

func (g *teamNamesRig) act(t *testing.T, method, tail, agent string) identityResp {
	t.Helper()
	return g.call(t, g.tls, method, memberPath("aicrew-example", teamA, agent, tail), g.peer, v1, "{}", true)
}

func nameView(t *testing.T, r identityResp) teamNameView {
	t.Helper()
	var v teamNameView
	if r.status != 200 || json.Unmarshal(r.body, &v) != nil {
		t.Fatalf("answer: %d %s", r.status, r.body)
	}
	return v
}

func TestTeamNamesEnsure(t *testing.T) {
	g := newTeamNamesRig(t)
	red := g.redemption(t, g.alice, "c-1")
	v := nameView(t, g.ensure(t, g.peer, teamA, tnAgent, red, "sol"))
	if v != (teamNameView{Name: "sol.core", Address: "hub:sol.core", State: "active", OriginTeam: teamA, OriginAgent: tnAgent, Created: true}) {
		t.Fatalf("first ensure: %+v", v)
	}
	// The answer carries nothing of a key or a claim.
	r := g.ensure(t, g.peer, teamA, tnAgent, red, "other")
	for _, field := range []string{"key", "digest", "holder", "claim", red} {
		if strings.Contains(string(r.body), field) {
			t.Fatalf("the answer carries %q: %s", field, r.body)
		}
	}
	if v := nameView(t, r); v.Name != "sol.core" || v.Created {
		t.Fatalf("relabel: %+v", v)
	}
	// A renamed team: the name stays, the directory shows the new team name.
	if r := g.call(t, g.tls, "PUT", "/v1/identity/peers/aicrew-example/team-registrations/"+teamA, g.peer, v1, `{"team_name":"Renamed"}`, true); r.status != 200 {
		t.Fatalf("rename: %d %s", r.status, r.body)
	}
	if v := nameView(t, g.ensure(t, g.peer, teamA, tnAgent, red, "sol")); v.Name != "sol.core" || v.Created {
		t.Fatalf("after the rename: %+v", v)
	}
	shown := g.admin(t, "GET", "/v1/hub/names/sol.core", "")
	var n struct {
		Owner, Origin, Team, OriginAgent string
	}
	json.Unmarshal(shown.body, &n)
	if shown.status != 200 || n.Owner != g.aliceID || n.Origin != "team" || n.Team != "Renamed" || strings.Contains(string(shown.body), "aicrew-example") {
		t.Fatalf("directory: %d %s", shown.status, shown.body)
	}
	// The history names the peer, never the redemption.
	ev := g.admin(t, "GET", "/v1/hub/names/sol.core/events", "")
	if !strings.Contains(string(ev.body), "peer aicrew-example") || strings.Contains(string(ev.body), red) {
		t.Fatalf("history: %s", ev.body)
	}
	if strings.Contains(g.logs.String(), red) {
		t.Fatal("the log carries the redemption ID")
	}
	// Another user's proof for the same membership: owner_mismatch, naming no user.
	bobRed := g.redemption(t, g.bobTk, "c-bob")
	r = g.ensure(t, g.peer, teamA, tnAgent, bobRed, "sol")
	if r.status != 409 || r.code() != "owner_mismatch" || strings.Contains(string(r.body), g.aliceID) || strings.Contains(string(r.body), g.bob) {
		t.Fatalf("rebind: %d %s", r.status, r.body)
	}
	// Bob's own membership in another team is his.
	if v := nameView(t, g.ensure(t, g.peer, teamB, tnAgent2, bobRed, "bob")); v.Name != "bob.side" {
		t.Fatalf("bob: %+v", v)
	}
}

func TestTeamNamesEnsureRefusals(t *testing.T) {
	g := newTeamNamesRig(t)
	red := g.redemption(t, g.alice, "c-r")
	cases := []struct {
		what, bearer, team, agent, red, label string
		status                                int
		code                                  string
	}{
		{"no team.names", g.other, teamA, tnAgent, red, "sol", 403, "peer_forbidden"},
		{"an uppercase team ID", g.peer, strings.ToUpper(teamA), tnAgent, red, "sol", 400, "invalid_request"},
		{"an agent ID with braces", g.peer, teamA, "{" + tnAgent + "}", red, "sol", 400, "invalid_request"},
		{"an agent ID without dashes", g.peer, teamA, strings.ReplaceAll(tnAgent, "-", ""), red, "sol", 400, "invalid_request"},
		{"a team not registered", g.peer, teamTheirs, tnAgent, red, "sol", 404, "not_found"},
		{"no redemption", g.peer, teamA, tnAgent, "", "sol", 400, "invalid_request"},
		{"an unknown redemption", g.peer, teamA, tnAgent, "0190a1b2-0000-7000-8000-00000000dead", "sol", 403, "redemption_unknown"},
		{"an uppercase label", g.peer, teamA, tnAgent, red, "Sol", 400, "name_invalid"},
		{"an empty label", g.peer, teamA, tnAgent, red, "", 400, "name_invalid"},
		{"a label with a dot", g.peer, teamA, tnAgent, red, "a.b", 400, "name_invalid"},
		{"a leading dash", g.peer, teamA, tnAgent, red, "-a", 400, "name_invalid"},
	}
	for _, c := range cases {
		r := g.ensure(t, c.bearer, c.team, c.agent, c.red, c.label)
		if r.status != c.status || r.code() != c.code {
			t.Errorf("%s: %d %s, want %d %s", c.what, r.status, r.body, c.status, c.code)
		}
	}
	// The label's rule is the message; nothing was registered.
	r := g.ensure(t, g.peer, teamA, tnAgent, red, "Sol")
	if !strings.Contains(string(r.body), "lowercase letters") {
		t.Fatalf("label text: %s", r.body)
	}
	if l := g.admin(t, "GET", "/v1/hub/names", ""); strings.Contains(string(l.body), "core") {
		t.Fatalf("a refused ensure registered: %s", l.body)
	}
	// A body field the route does not know.
	body := `{"redemption_id":"` + red + `","label":"sol","client":"codex","owner":"x"}`
	if r := g.call(t, g.tls, "PUT", memberPath("aicrew-example", teamA, tnAgent, ""), g.peer, v1, body, true); r.code() != "invalid_request" {
		t.Fatalf("an unknown field: %d %s", r.status, r.body)
	}
	// Another service's path.
	if r := g.call(t, g.tls, "PUT", memberPath("other-peer", teamA, tnAgent, ""), g.peer, v1, "{}", true); r.code() != "peer_forbidden" {
		t.Fatalf("another service's path: %d %s", r.status, r.body)
	}
	// A clash names only the formed name.
	if r := g.admin(t, "POST", "/v1/hub/names", `{"name":"sol.core","owner":"`+g.aliceID+`","client":"codex","role":"op"}`); r.status != 201 {
		t.Fatalf("admin register: %d %s", r.status, r.body)
	}
	r = g.ensure(t, g.peer, teamA, tnAgent, red, "sol")
	if r.status != 409 || r.code() != "name_taken" || !strings.Contains(string(r.body), "the hub name sol.core is registered with another origin") || strings.Contains(string(r.body), g.aliceID) {
		t.Fatalf("clash: %d %s", r.status, r.body)
	}
	// A disabled profile, then a disabled user.
	db, _ := g.s.openAccess(false)
	p, err := db.TeamProfileByKey("aicrew-example", teamB)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.SetTeamProfileDisabled("admin", p.ID, true); err != nil {
		t.Fatal(err)
	}
	if r := g.ensure(t, g.peer, teamB, tnAgent, red, "sol"); r.code() != "profile_disabled" {
		t.Fatalf("a disabled profile: %d %s", r.status, r.body)
	}
	if err := db.SetUser("admin", g.aliceID, "Alice", true); err != nil {
		t.Fatal(err)
	}
	if r := g.ensure(t, g.peer, teamA, tnAgent2, red, "mate"); r.status != 403 || r.code() != "user_disabled" {
		t.Fatalf("a disabled user: %d %s", r.status, r.body)
	}
}

func TestTeamNamesWhoDisabledAndRights(t *testing.T) {
	g := newTeamNamesRig(t)
	red := g.redemption(t, g.alice, "c-d")
	nameView(t, g.ensure(t, g.peer, teamA, tnAgent, red, "sol"))
	// A right to an active name, twice; an unregistered sender is the same.
	for range 2 {
		if r := g.act(t, "PUT", "/rights/hub:lead.core", tnAgent); r.status != 200 || !strings.Contains(string(r.body), "hub:lead.core") {
			t.Fatalf("allow: %d %s", r.status, r.body)
		}
	}
	// The peer's disable, twice; then no right is given, and a withdraw works.
	for range 2 {
		if v := nameView(t, g.act(t, "POST", "/disable", tnAgent)); v.State != "disabled" {
			t.Fatalf("disable: %+v", v)
		}
	}
	if r := g.act(t, "PUT", "/rights/hub:mate.core", tnAgent); r.status != 409 || r.code() != "name_inactive" {
		t.Fatalf("allow to a disabled name: %d %s", r.status, r.body)
	}
	for range 2 {
		if r := g.act(t, "DELETE", "/rights/hub:lead.core", tnAgent); r.status != 200 {
			t.Fatalf("withdraw: %d %s", r.status, r.body)
		}
	}
	// The peer's ensure enables what the peer disabled.
	if v := nameView(t, g.ensure(t, g.peer, teamA, tnAgent, red, "sol")); v.State != "active" {
		t.Fatalf("re-add: %+v", v)
	}
	// The administrator's disable: the ensure is refused, and the peer's
	// disable leaves it the administrator's.
	if r := g.admin(t, "PUT", "/v1/hub/names/sol.core/state", `{"state":"disabled"}`); r.status != 200 {
		t.Fatalf("admin disable: %d %s", r.status, r.body)
	}
	nameView(t, g.act(t, "POST", "/disable", tnAgent))
	if r := g.ensure(t, g.peer, teamA, tnAgent, red, "sol"); r.status != 403 || r.code() != "name_disabled" {
		t.Fatalf("ensure of an admin-disabled name: %d %s", r.status, r.body)
	}
	if r := g.admin(t, "PUT", "/v1/hub/names/sol.core/state", `{"state":"active"}`); r.status != 200 {
		t.Fatalf("admin enable: %d %s", r.status, r.body)
	}
	if v := nameView(t, g.ensure(t, g.peer, teamA, tnAgent, red, "sol")); v.State != "active" {
		t.Fatalf("after the admin's enable: %+v", v)
	}
	// No such membership, and an operator name: not found alike.
	if r := g.act(t, "POST", "/disable", tnAgent2); r.status != 404 || r.code() != "name_not_found" {
		t.Fatalf("no membership: %d %s", r.status, r.body)
	}
	// A disabled profile: the disable still works, a right is refused.
	db, _ := g.s.openAccess(false)
	p, _ := db.TeamProfileByKey("aicrew-example", teamA)
	if err := db.SetTeamProfileDisabled("admin", p.ID, true); err != nil {
		t.Fatal(err)
	}
	if r := g.act(t, "PUT", "/rights/hub:lead.core", tnAgent); r.code() != "profile_disabled" {
		t.Fatalf("allow with a disabled profile: %d %s", r.status, r.body)
	}
	if v := nameView(t, g.act(t, "POST", "/disable", tnAgent)); v.State != "disabled" {
		t.Fatalf("disable with a disabled profile: %+v", v)
	}
	if r := g.act(t, "DELETE", "/rights/hub:lead.core", tnAgent); r.status != 200 {
		t.Fatalf("withdraw with a disabled profile: %d %s", r.status, r.body)
	}
}

func TestTeamNamesRetirement(t *testing.T) {
	g := newTeamNamesRig(t)
	red := g.redemption(t, g.alice, "c-x")
	nameView(t, g.ensure(t, g.peer, teamA, tnAgent, red, "sol"))
	// An enabled peer: refused, and no name changed.
	if r := g.admin(t, "POST", "/v1/identity/peers/aicrew-example/retirement", ""); r.status != 409 {
		t.Fatalf("retire an enabled peer: %d %s", r.status, r.body)
	}
	if r := g.admin(t, "GET", "/v1/hub/names/sol.core", ""); !strings.Contains(string(r.body), `"origin":"team"`) || !strings.Contains(string(r.body), `"state":"active"`) {
		t.Fatalf("a refused retirement changed the name: %s", r.body)
	}
	if r := g.admin(t, "PUT", "/v1/identity/peers/aicrew-example", `{"disabled":true}`); r.status != 200 {
		t.Fatalf("disable peer: %d %s", r.status, r.body)
	}
	r := g.admin(t, "POST", "/v1/identity/peers/aicrew-example/retirement", "")
	if r.status != 200 || !strings.Contains(string(r.body), `"names_retired":1`) {
		t.Fatalf("retire: %d %s", r.status, r.body)
	}
	shown := g.admin(t, "GET", "/v1/hub/names/sol.core", "")
	if !strings.Contains(string(shown.body), `"origin":"retired"`) || !strings.Contains(string(shown.body), `"state":"disabled"`) || strings.Contains(string(shown.body), `"team":`) {
		t.Fatalf("after the retirement: %s", shown.body)
	}
	if ev := g.admin(t, "GET", "/v1/hub/names/sol.core/events", ""); !strings.Contains(string(ev.body), "the peer aicrew-example is retired") ||
		!strings.Contains(string(ev.body), `"actor":"admin `) {
		t.Fatalf("the retirement's history: %s", ev.body)
	}
	// The same service ID registered again matches none of the old names.
	g.registerPeer(t, "aicrew-example")
	_, g.peer = g.issueList(t, "aicrew-example", []string{access.PeerOperationRedeem, access.PeerOperationTeamRegister, access.PeerOperationTeamNames})
	if r := g.call(t, g.tls, "PUT", "/v1/identity/peers/aicrew-example/team-registrations/"+teamA, g.peer, v1, `{"team_name":"Core"}`, true); r.status != 200 {
		t.Fatalf("register again: %d %s", r.status, r.body)
	}
	red2 := g.redemption(t, g.alice, "c-y")
	if r := g.ensure(t, g.peer, teamA, tnAgent, red2, "sol"); r.code() != "name_taken" {
		t.Fatalf("an ensure after the retirement: %d %s", r.status, r.body)
	}
	if r := g.act(t, "POST", "/disable", tnAgent); r.code() != "name_not_found" {
		t.Fatalf("a disable after the retirement: %d %s", r.status, r.body)
	}
}

// The spellings the break-it pass tried: a route that takes no fields
// accepts no body or {} and refuses anything else; an escape of the
// service ID names the same service, another case another one; a sender is
// a hub name.
func TestTeamNamesSpellings(t *testing.T) {
	g := newTeamNamesRig(t)
	red := g.redemption(t, g.alice, "c-s")
	nameView(t, g.ensure(t, g.peer, teamA, tnAgent, red, "sol"))
	p := memberPath("aicrew-example", teamA, tnAgent, "")
	for _, c := range []struct {
		what, method, path, body string
		status                   int
		code                     string
	}{
		{"allow, no body", "PUT", p + "/rights/hub:lead.core", "", 200, ""},
		{"withdraw, no body", "DELETE", p + "/rights/hub:lead.core", "", 200, ""},
		{"withdraw, {}", "DELETE", p + "/rights/hub:lead.core", "{}", 200, ""},
		{"allow, a field", "PUT", p + "/rights/hub:lead.core", `{"x":1}`, 400, "invalid_request"},
		{"disable, two objects", "POST", p + "/disable", "{}{}", 400, "invalid_request"},
		{"an uppercase sender", "PUT", p + "/rights/hub:LEAD.core", "", 400, "name_invalid"},
		{"a local sender", "PUT", p + "/rights/local:lead.core", "", 400, "name_invalid"},
		{"an escaped sender", "PUT", p + "/rights/hub%3Alead.core", "", 200, ""},
		{"another case of the service", "POST", "/v1/identity/peers/AICREW-example/team-names/" + teamA + "/members/" + tnAgent + "/disable", "", 403, "peer_forbidden"},
		{"an uppercase agent", "POST", memberPath("aicrew-example", teamA, strings.ToUpper(tnAgent), "/disable"), "", 400, "invalid_request"},
		{"disable, no body", "POST", p + "/disable", "", 200, ""},
		{"an escape of the service", "POST", "/v1/identity/peers/aicrew%2Dexample/team-names/" + teamA + "/members/" + tnAgent + "/disable", "{}", 200, ""},
	} {
		r := g.call(t, g.tls, c.method, c.path, g.peer, v1, c.body, true)
		if r.status != c.status || r.code() != c.code {
			t.Errorf("%s: %d %s, want %d %s", c.what, r.status, r.body, c.status, c.code)
		}
	}
}

// Return 1, B2: a profile the administrator created has no team name until
// the service registers the team, and it answers as a team not registered,
// on the ensure and on the giving of a right.
func TestTeamNamesProfileWithoutAName(t *testing.T) {
	g := newTeamNamesRig(t)
	const teamC = "0190a1b2-c3d4-7e5f-8a9b-0c1d2e3f4a5e"
	if r := g.admin(t, "POST", "/v1/identity/peers/aicrew-example/teams", `{"team_id":"`+teamC+`"}`); r.status != 201 && r.status != 200 {
		t.Fatalf("admin profile: %d %s", r.status, r.body)
	}
	red := g.redemption(t, g.alice, "c-p")
	if r := g.ensure(t, g.peer, teamC, tnAgent, red, "sol"); r.status != 404 || r.code() != "not_found" {
		t.Fatalf("ensure before team.register: %d %s", r.status, r.body)
	}
	right := memberPath("aicrew-example", teamC, tnAgent, "/rights/hub:lead.core")
	if r := g.call(t, g.tls, "PUT", right, g.peer, v1, "", true); r.status != 404 || r.code() != "not_found" {
		t.Fatalf("a right before team.register: %d %s", r.status, r.body)
	}
	if l := g.admin(t, "GET", "/v1/hub/names", ""); strings.Contains(string(l.body), `"sol.`) {
		t.Fatalf("a name was formed: %s", l.body)
	}
	if r := g.call(t, g.tls, "PUT", "/v1/identity/peers/aicrew-example/team-registrations/"+teamC, g.peer, v1, `{"team_name":"Third"}`, true); r.status != 200 {
		t.Fatalf("team.register: %d %s", r.status, r.body)
	}
	if v := nameView(t, g.ensure(t, g.peer, teamC, tnAgent, red, "sol")); v.Name != "sol.third" || !v.Created {
		t.Fatalf("ensure after team.register: %+v", v)
	}
}

// Return 1, B4: a route that takes no fields takes zero bytes or one empty
// JSON object, and nothing else; a refused body changes nothing.
func TestTeamNamesNoFieldBodies(t *testing.T) {
	g := newTeamNamesRig(t)
	red := g.redemption(t, g.alice, "c-n")
	nameView(t, g.ensure(t, g.peer, teamA, tnAgent, red, "sol"))
	p := memberPath("aicrew-example", teamA, tnAgent, "")
	if r := g.call(t, g.tls, "PUT", p+"/rights/hub:kept.core", g.peer, v1, "", true); r.status != 200 {
		t.Fatalf("allow: %d %s", r.status, r.body)
	}
	for _, body := range []string{" ", "\n", "null", "[]", `""`, "0", `{"a":1}`, "{}{}", "{} x", "{"} {
		for _, c := range []struct{ method, tail string }{{"POST", "/disable"}, {"PUT", "/rights/hub:lead.core"}, {"DELETE", "/rights/hub:kept.core"}} {
			if r := g.call(t, g.tls, c.method, p+c.tail, g.peer, v1, body, true); r.status != 400 || r.code() != "invalid_request" {
				t.Errorf("%s %s with %q: %d %s", c.method, c.tail, body, r.status, r.body)
			}
		}
	}
	shown := g.admin(t, "GET", "/v1/hub/names/sol.core", "")
	rights := g.admin(t, "GET", "/v1/hub/names/sol.core/rights", "")
	if !strings.Contains(string(shown.body), `"state":"active"`) || !strings.Contains(string(rights.body), "hub:kept.core") || strings.Contains(string(rights.body), "hub:lead.core") {
		t.Fatalf("a refused body changed the state: %s %s", shown.body, rights.body)
	}
	for _, body := range []string{"", "{}", "{ }", " {}\n"} {
		if r := g.call(t, g.tls, "PUT", p+"/rights/hub:lead.core", g.peer, v1, body, true); r.status != 200 {
			t.Errorf("allow with %q: %d %s", body, r.status, r.body)
		}
	}
	// An empty sender after the registry is not a hub name.
	if r := g.call(t, g.tls, "PUT", p+"/rights/hub:", g.peer, v1, "", true); r.status != 400 || r.code() != "name_invalid" {
		t.Errorf("an empty sender: %d %s", r.status, r.body)
	}
}
