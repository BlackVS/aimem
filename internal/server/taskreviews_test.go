package server

// Review records over the real TLS listener (board task 01a263fc): the
// write rule in team and personal mode, the typed record, the
// administrator's change, and the team service's review.read with the
// writers' roles as of the read. Each refused row is tried with its nearest
// cheat, and every audited refusal asserts its row.

import (
	"encoding/json"
	"net/url"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"aimem/internal/access"
	"aimem/internal/store"
)

const (
	revHead  = "0123456789abcdef0123456789abcdef01234567"
	revHead2 = "89abcdef0123456789abcdef0123456789abcdef"
	revPR    = "https://forge.example/owner/repo/pull/7"
)

type reviewRig struct {
	*reservationRig
	carol, carolID, carol2 string // read grant on alpha only; two tokens
	carol2Tok              string
	dave, daveID           string // no grant on alpha
	reviewRead             string // review.read credential of aicrew-example
	keys                   int
}

func newReviewRig(t *testing.T) *reviewRig {
	t.Helper()
	g := &reviewRig{reservationRig: newReservationRig(t)}
	g.grantTeam2(t)
	user := func(name string, grant bool) (string, string) {
		u, err := g.db.CreateUser("admin", name)
		if err != nil {
			t.Fatal(err)
		}
		if grant {
			if _, err := g.db.SetGrantAccess("admin", g.alphaInstance, "user", u.ID, access.GrantRead); err != nil {
				t.Fatal(err)
			}
		}
		_, secret, err := g.db.IssueScoped("admin", u.ID, name, access.ScopeUser, "", time.Now().Add(time.Hour))
		if err != nil {
			t.Fatal(err)
		}
		g.secrets = append(g.secrets, secret)
		return u.ID, secret
	}
	g.carolID, g.carol = user("Carol", true)
	tok2, carol2, err := g.db.IssueScoped("admin", g.carolID, "carol-2", access.ScopeUser, "", time.Now().Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	g.carol2, g.carol2Tok = carol2, tok2.ID
	g.secrets = append(g.secrets, carol2)
	g.daveID, g.dave = user("Dave", false)
	_, g.reviewRead = g.issueCredentialFor(t, "aicrew-example", "review.read", time.Now().Add(24*time.Hour))
	return g
}

func reviewBody(over map[string]any) map[string]any {
	b := map[string]any{"pull_request": revPR, "subject": map[string]any{"kind": "head", "value": revHead},
		"verdict": "READY_FOR_HUMAN_MERGE", "level": "high", "body": "No blocker."}
	for k, v := range over {
		if v == nil {
			delete(b, k)
		} else {
			b[k] = v
		}
	}
	return b
}

// write posts a record; team is nil in personal mode.
func (g *reviewRig) write(t *testing.T, bearer string, team map[string]string, taskID string, b map[string]any) identityResp {
	t.Helper()
	g.keys++
	return g.call(t, g.tls, "POST", "/v1/tasks/"+taskID+"/reviews", bearer, merge(team, map[string]string{"Idempotency-Key": "rk-" + strconv.Itoa(g.keys)}), body(t, b), true)
}

func (g *reviewRig) assign(t *testing.T, team, userID string, roles ...string) {
	t.Helper()
	if roles == nil {
		roles = []string{} // revokes every assigned role
	}
	b, _ := json.Marshal(map[string]any{"roles": roles})
	if r := g.admin(t, "PUT", teamsPath+"/"+team+"/roles/"+userID, string(b)); r.status != 200 {
		t.Fatalf("assign %v in %s: %d %s", roles, team, r.status, r.body)
	}
}

func decodeReview(t *testing.T, r identityResp) reviewView {
	t.Helper()
	var v reviewView
	if r.status != 201 || json.Unmarshal(r.body, &v) != nil {
		t.Fatalf("write: %d %s", r.status, r.body)
	}
	return v
}

// reviewCount is the number of records the task holds.
func (g *reviewRig) reviewCount(t *testing.T, taskID string) int {
	t.Helper()
	r := g.call(t, g.tls, "GET", "/v1/tasks/"+taskID+"/reviews", g.env, nil, "", true)
	if r.status != 200 {
		t.Fatalf("list: %d %s", r.status, r.body)
	}
	return strings.Count(string(r.body), `"task_sequence"`)
}

// refusedAudits counts the write refusals of one code in the audit.
func (g *reviewRig) refusedAudits(t *testing.T, code string) int {
	t.Helper()
	n := 0
	for _, ev := range g.audit(t) {
		if ev.Action == "task_review.write.refused."+code {
			n++
		}
	}
	return n
}

// V1, V5, V15 in team mode: every role of a team writes; the team and the
// role are the verified context's; a body that names a team or a writer is
// refused; a task held by the team's attempt takes a record and is left as
// it was; a project the team is not granted is refused.
func TestTaskReviewTeamMode(t *testing.T) {
	g := newReviewRig(t)
	for _, role := range []string{"coordinator", "worker", "independent"} {
		v := decodeReview(t, g.write(t, g.alice, g.teamMember(t, "team-1", role, "agent-"+role, "sess-"+role), g.alphaTask, reviewBody(nil)))
		if v.Team != (store.ReviewTeam{ServiceID: "aicrew-example", TeamID: "team-1"}) || v.Context != (store.ReviewContext{Mode: "team", Role: role}) ||
			v.Writer.UserID != g.aliceID || v.Writer.TokenID != g.aliceTok || v.Project != "alpha" {
			t.Fatalf("%s: %+v", role, v)
		}
	}
	// The nearest cheats: the body names another team, or a writer.
	for name, over := range map[string]map[string]any{
		"a team in the body":     {"team_id": "team-2"},
		"a service in the body":  {"service_id": "aicrew-example"},
		"a writer in the body":   {"writer": map[string]any{"user_id": g.bobID}},
		"a user_id in the body":  {"user_id": g.bobID},
		"a token_id in the body": {"token_id": g.bobTok},
		"roles in the body":      {"roles": []string{"reviewer"}},
		// D5: a selector is refused when present, whatever its value.
		"an empty team_id":    {"team_id": ""},
		"a null service_id":   {"service_id": json.RawMessage("null")},
		"an empty service_id": {"service_id": ""},
		"a null team_id":      {"team_id": json.RawMessage("null")},
	} {
		before := g.reviewCount(t, g.alphaTask)
		if r := g.write(t, g.alice, g.teamMember(t, "team-1", "worker", "agent-w", "sess-w"), g.alphaTask, reviewBody(over)); r.status != 400 {
			t.Fatalf("%s: %d %s", name, r.status, r.body)
		}
		if n := g.reviewCount(t, g.alphaTask); n != before {
			t.Fatalf("%s: the refused write left a record (%d, %d before)", name, n, before)
		}
	}
	// beta is not granted to team-1: the team route's own refusal.
	if r := g.write(t, g.alice, g.teamMember(t, "team-1", "worker", "agent-w", "sess-w"), g.betaTk, reviewBody(nil)); r.status != 403 || r.code() != "grant_denied" {
		t.Fatalf("ungranted project: %d %s", r.status, r.body)
	}
	// V15: the task held by team-1's attempt takes a record from a worker
	// of team-1 and from one of team-2 (also granted alpha), and stays as it was.
	held := g.heldByTeam1(t)
	before := g.heldState(t, held.ID)
	decodeReview(t, g.write(t, g.alice, g.teamMember(t, "team-1", "worker", "agent-worker", "sess-w1"), held.ID, reviewBody(nil)))
	v := decodeReview(t, g.write(t, g.alice, g.teamMember(t, "team-2", "worker", "agent-w2", "sess-w2"), held.ID, reviewBody(nil)))
	if v.Team.TeamID != "team-2" || v.TaskSequence != 2 {
		t.Fatalf("team-2's record: %+v", v)
	}
	if after := g.heldState(t, held.ID); !reflect.DeepEqual(before, after) {
		t.Fatalf("a record changed the held task:\nbefore %+v\nafter  %+v", before, after)
	}
	g.assertNoSecretLeak(t)
}

// V2 to V6, V9, V14, D5 and D6 in personal mode, each refusal with its
// audit row or its absence.
func TestTaskReviewPersonalMode(t *testing.T) {
	g := newReviewRig(t)
	// No role anywhere: alice (a write grant on alpha, the author's own
	// user), an admin token, and carol before her assignment.
	for name, bearer := range map[string]string{"alice": g.alice, "admin": g.env, "carol": g.carol} {
		if r := g.write(t, bearer, nil, g.alphaTask, reviewBody(nil)); r.status != 403 || !strings.Contains(string(r.body), "not_a_team_member") {
			t.Fatalf("%s without a role: %d %s", name, r.status, r.body)
		}
	}
	if n := g.refusedAudits(t, "not_a_team_member"); n != 3 {
		t.Fatalf("not_a_team_member audits: %d", n)
	}
	g.auditHas(t, "task_review.write.refused.not_a_team_member", "user:"+g.aliceID, "project=alpha", "task="+g.alphaTask)

	// Carol, a reviewer of team-1 with a read grant on alpha, writes; the
	// record names team-1 without her naming it.
	g.assign(t, "team-1", g.carolID, "reviewer")
	v := decodeReview(t, g.write(t, g.carol, nil, g.alphaTask, reviewBody(nil)))
	if v.Team.TeamID != "team-1" || v.Context != (store.ReviewContext{Mode: "personal"}) || v.Writer.UserID != g.carolID {
		t.Fatalf("carol's record: %+v", v)
	}
	// V9: her second token writes as the same user, its own token.
	v2 := decodeReview(t, g.write(t, g.carol2, nil, g.alphaTask, reviewBody(nil)))
	if v2.Writer.UserID != g.carolID || v2.Writer.TokenID == v.Writer.TokenID || v2.TaskSequence != v.TaskSequence+1 {
		t.Fatalf("second token: %+v after %+v", v2, v)
	}
	// Token scopes. Carol's grant on alpha is read: an ordinary token
	// writes (above). A token whose own scope is read-only is refused, not
	// audited, and still reads; a token scoped to alpha writes as her user
	// token does; one scoped to beta gets the project's 404.
	scoped := func(label string, scope access.TokenScope, instance string) string {
		_, secret, err := g.db.IssueScoped("admin", g.carolID, label, scope, instance, time.Now().Add(time.Hour))
		if err != nil {
			t.Fatal(err)
		}
		g.secrets = append(g.secrets, secret)
		return secret
	}
	readOnly := scoped("carol-read", access.ScopeReadOnly, "")
	audits := len(g.audit(t))
	if r := g.write(t, readOnly, nil, g.alphaTask, reviewBody(nil)); r.status != 403 || !strings.Contains(string(r.body), "a read-only token does not write review records") {
		t.Fatalf("read-only scope: %d %s", r.status, r.body)
	}
	if n := len(g.audit(t)); n != audits {
		t.Fatalf("the read-only refusal was audited: %d rows, %d before", n, audits)
	}
	if r := g.call(t, g.tls, "GET", "/v1/tasks/"+g.alphaTask+"/reviews", readOnly, nil, "", true); r.status != 200 {
		t.Fatalf("read-only scope reads: %d %s", r.status, r.body)
	}
	if v := decodeReview(t, g.write(t, scoped("carol-alpha", access.ScopeProject, g.alphaInstance), nil, g.alphaTask, reviewBody(nil))); v.Writer.UserID != g.carolID || v.Team.TeamID != "team-1" {
		t.Fatalf("alpha-scoped token: %+v", v)
	}
	betaInstance, err := g.s.reg.ProjectAccessID("beta")
	if err != nil {
		t.Fatal(err)
	}
	// A project token is issued only on a grant: carol reads beta too.
	if _, err := g.db.SetGrantAccess("admin", betaInstance, "user", g.carolID, access.GrantRead); err != nil {
		t.Fatal(err)
	}
	if r := g.write(t, scoped("carol-beta", access.ScopeProject, betaInstance), nil, g.alphaTask, reviewBody(nil)); r.status != 404 {
		t.Fatalf("a token scoped to another project: %d %s", r.status, r.body)
	}
	// Naming a team she holds no role in.
	if r := g.write(t, g.carol, nil, g.alphaTask, reviewBody(map[string]any{"team_id": "team-2"})); r.status != 403 {
		t.Fatalf("a team without her role: %d %s", r.status, r.body)
	}
	g.auditHas(t, "task_review.write.refused.not_a_team_member", "user:"+g.carolID, "team=team-2")
	// A credential pasted into the selectors by mistake: the refusal is
	// audited, and its row names neither selector, only that they name
	// nothing registered on the hub.
	if r := g.write(t, g.carol, nil, g.alphaTask, reviewBody(map[string]any{"service_id": g.carol2, "team_id": g.carol2})); r.status != 403 {
		t.Fatalf("a pasted credential: %d %s", r.status, r.body)
	}
	g.auditHas(t, "task_review.write.refused.not_a_team_member", "user:"+g.carolID, "service=unregistered team=unregistered")
	for _, ev := range g.audit(t) {
		if strings.Contains(ev.Subject, g.carol2) || strings.Contains(ev.Subject, g.carol2[len(g.carol2)-16:]) {
			t.Fatalf("the audit holds the pasted credential: %s %s", ev.Action, ev.Subject)
		}
	}
	// Roles in two teams: she must name one.
	g.assign(t, "team-2", g.carolID, "architect")
	if r := g.write(t, g.carol, nil, g.alphaTask, reviewBody(nil)); r.status != 400 || !strings.Contains(string(r.body), "more than one team") {
		t.Fatalf("two teams, none named: %d %s", r.status, r.body)
	}
	if v := decodeReview(t, g.write(t, g.carol, nil, g.alphaTask, reviewBody(map[string]any{"service_id": "aicrew-example", "team_id": "team-2"}))); v.Team.TeamID != "team-2" {
		t.Fatalf("team-2 named: %+v", v)
	}
	// V4: a team that holds her role but no grant on alpha.
	if r := g.admin(t, "POST", teamsPath, `{"team_id":"team-3"}`); r.status != 201 {
		t.Fatalf("team-3: %d %s", r.status, r.body)
	}
	g.assign(t, "team-3", g.carolID, "reviewer")
	if r := g.write(t, g.carol, nil, g.alphaTask, reviewBody(map[string]any{"team_id": "team-3"})); r.status != 404 {
		t.Fatalf("a team not granted the project: %d %s", r.status, r.body)
	}
	g.auditHas(t, "task_review.write.refused.not_found", "user:"+g.carolID, "team=team-3", "project=alpha")
	// D6: a role holder without a grant on the project: not found for her.
	g.assign(t, "team-1", g.daveID, "reviewer")
	if r := g.write(t, g.dave, nil, g.alphaTask, reviewBody(nil)); r.status != 404 {
		t.Fatalf("no grant on the project: %d %s", r.status, r.body)
	}
	// V5 and V6: malformed records, each refused 400 and none audited.
	audits = len(g.audit(t))
	for name, over := range map[string]map[string]any{
		"an abbreviated head":       {"subject": map[string]any{"kind": "head", "value": revHead[:12]}},
		"a head without a PR":       {"pull_request": nil},
		"a verdict outside the set": {"verdict": "LGTM"},
		"no level":                  {"level": nil},
		"an unknown kind":           {"subject": map[string]any{"kind": "artifact", "value": revHead}},
		"an unknown subject field":  {"subject": map[string]any{"kind": "head", "value": revHead, "by": "x"}},
		"a writer field":            {"writer": "carol"},
		"an owner risk as text":     {"owner_risk": "OWNER-RISK: x"},
	} {
		if r := g.write(t, g.carol, nil, g.alphaTask, reviewBody(over)); r.status != 400 {
			t.Fatalf("%s: %d %s", name, r.status, r.body)
		}
	}
	if n := len(g.audit(t)); n != audits {
		t.Fatalf("a malformed record was audited: %d rows, %d before", n, audits)
	}
	// V14: an archived task.
	archived := g.create(t, "POST", "/v1/projects/alpha/tasks", `{"title":"archived","state":"DONE","archived":true}`)
	if r := g.write(t, g.carol, nil, archived, reviewBody(map[string]any{"team_id": "team-1"})); r.status != 409 {
		t.Fatalf("archived: %d %s", r.status, r.body)
	}
	// A record is listed for readers with a read grant, without roles, and
	// alice (the author) reads the same.
	r := g.call(t, g.tls, "GET", "/v1/tasks/"+g.alphaTask+"/reviews", g.alice, nil, "", true)
	if r.status != 200 || strings.Contains(string(r.body), "writer_roles") || strings.Count(string(r.body), `"task_sequence"`) != 4 {
		t.Fatalf("list: %d %s", r.status, r.body)
	}
	if r := g.call(t, g.tls, "GET", "/v1/tasks/"+g.alphaTask+"/reviews", g.dave, nil, "", true); r.status != 404 {
		t.Fatalf("list without a grant: %d %s", r.status, r.body)
	}
	if r := g.call(t, g.tls, "GET", "/v1/tasks/"+g.alphaTask+"/reviews/"+v.ID, g.carol, nil, "", true); r.status != 200 {
		t.Fatalf("one record: %d %s", r.status, r.body)
	}
	if r := g.call(t, g.tls, "GET", "/v1/tasks/"+g.betaTk+"/reviews/"+v.ID, g.env, nil, "", true); r.status != 404 {
		t.Fatalf("a record under the wrong task: %d %s", r.status, r.body)
	}
	g.assertNoSecretLeak(t)
}

// V7 and V8: no route changes or deletes a record; the administrator's
// change rewrites the body only and is audited.
func TestTaskReviewChange(t *testing.T) {
	g := newReviewRig(t)
	g.assign(t, "team-1", g.carolID, "reviewer")
	v := decodeReview(t, g.write(t, g.carol, nil, g.alphaTask, reviewBody(map[string]any{"body": "a mistaken secretish note"})))
	path := "/v1/tasks/" + g.alphaTask + "/reviews/" + v.ID
	for _, method := range []string{"PUT", "PATCH", "DELETE", "POST"} {
		for name, bearer := range map[string]string{"the writer": g.carol, "the admin": g.env} {
			if r := g.call(t, g.tls, method, path, bearer, map[string]string{"Idempotency-Key": "x"}, `{"body":"changed"}`, true); r.status != 405 && r.status != 404 && r.status != 403 {
				t.Fatalf("%s %s by %s: %d %s", method, path, name, r.status, r.body)
			}
		}
	}
	change := "/v1/admin/reviews/" + v.ID + "/change"
	for name, bearer := range map[string]string{"the writer": g.carol, "alice": g.alice} {
		if r := g.call(t, g.tls, "POST", change, bearer, nil, `{"form":"redacted"}`, true); r.status != 403 && r.status != 401 {
			t.Fatalf("%s on the admin route: %d %s", name, r.status, r.body)
		}
	}
	// The administrator's find: refused to an ordinary token, a team
	// context and the peer credential; served to the admin without the body.
	find := "/v1/admin/reviews/" + v.ID
	for name, c := range map[string]struct {
		bearer  string
		headers map[string]string
	}{
		"an ordinary token":   {g.carol, nil},
		"a team context":      {g.alice, g.teamMember(t, "team-1", "worker", "agent-f", "sess-f")},
		"the peer credential": {g.reviewRead, v1},
	} {
		if r := g.call(t, g.tls, "GET", find, c.bearer, c.headers, "", true); r.status != 403 && r.status != 401 && r.status != 404 {
			t.Fatalf("%s on the admin find: %d %s", name, r.status, r.body)
		} else if strings.Contains(string(r.body), "secretish") {
			t.Fatalf("%s on the admin find leaked the body: %s", name, r.body)
		}
	}
	audits := len(g.audit(t))
	r := g.call(t, g.tls, "GET", find, g.env, nil, "", true)
	if r.status != 200 || strings.Contains(string(r.body), "secretish") || !strings.Contains(string(r.body), `"body_bytes":25`) ||
		!strings.Contains(string(r.body), `"verdict":"READY_FOR_HUMAN_MERGE"`) || !strings.Contains(string(r.body), revHead) || !strings.Contains(string(r.body), `"team_id":"team-1"`) {
		t.Fatalf("admin find: %d %s", r.status, r.body)
	}
	if n := len(g.audit(t)); n != audits {
		t.Fatalf("the admin find was audited: %d rows, %d before", n, audits)
	}
	r = g.call(t, g.tls, "POST", change, g.env, nil, `{"form":"redacted","reason":"not ours"}`, true)
	if strings.Contains(string(r.body), "secretish") {
		t.Fatalf("the change answer carries the body: %s", r.body)
	}
	if r.status != 200 || !strings.Contains(string(r.body), `"written":true`) {
		t.Fatalf("redact: %d %s", r.status, r.body)
	}
	var got reviewView
	r = g.call(t, g.tls, "GET", path, g.carol, nil, "", true)
	if r.status != 200 || json.Unmarshal(r.body, &got) != nil || got.Changed == nil || got.Changed.Form != "redacted" ||
		strings.Contains(got.Record.Body, "secretish") || got.Record.Subject != v.Record.Subject || got.Record.Verdict != v.Record.Verdict ||
		got.Record.PullRequest != v.Record.PullRequest || got.Writer != v.Writer || got.Team != v.Team || got.Sequence != v.Sequence {
		t.Fatalf("after the change: %d %s", r.status, r.body)
	}
	// The same change again, as a caller cut off after the store's commit
	// and before the audit would send it: nothing changes, and the call is
	// audited, so a change whose first audit was lost still has a row.
	r = g.call(t, g.tls, "POST", change, g.env, nil, `{"form":"redacted","reason":"not ours"}`, true)
	if r.status != 200 || !strings.Contains(string(r.body), `"written":false`) {
		t.Fatalf("redact again: %d %s", r.status, r.body)
	}
	var changes []string
	for _, ev := range g.audit(t) {
		if ev.Action == "task_review.change" && strings.HasPrefix(ev.Actor, "admin:") && strings.Contains(ev.Subject, "review="+v.ID) && strings.Contains(ev.Subject, "form=redacted") {
			changes = append(changes, ev.Subject[strings.LastIndex(ev.Subject, " ")+1:])
		}
	}
	if !slices.Contains(changes, "written=true") || !slices.Contains(changes, "written=false") || len(changes) != 2 {
		t.Fatalf("task_review.change audits: %v", changes)
	}
}

// reviewFeed reads review.read's feed.
func (g *reviewRig) reviewFeed(t *testing.T, bearer, service, team, query string) identityResp {
	t.Helper()
	return g.call(t, g.tls, "GET", "/v1/identity/peers/"+service+"/review-reads/"+team+query, bearer, v1, "", true)
}

type reviewFeedView struct {
	ServiceID string           `json:"service_id"`
	TeamID    string           `json:"team_id"`
	Reviews   []peerReviewView `json:"reviews"`
	Cursor    string           `json:"cursor"`
	More      bool             `json:"more"`
}

// V10 to V13, D2, D3 and 848 points 1 and 7: the team service reads the
// records of its team's projects, each with the team it was written for
// and the writer's roles in the path's team as of the read; a role
// removed between the write and the read is gone from the read.
func TestReviewPeerReads(t *testing.T) {
	g := newReviewRig(t)
	g.assign(t, "team-1", g.carolID, "reviewer", "architect")
	g.assign(t, "team-2", g.carolID, "reviewer")
	mine := decodeReview(t, g.write(t, g.carol, nil, g.alphaTask, reviewBody(map[string]any{"team_id": "team-1"})))
	theirs := decodeReview(t, g.write(t, g.carol, nil, g.alphaTask, reviewBody(map[string]any{"team_id": "team-2", "verdict": "RETURN_TO_IMPLEMENTATION"})))
	worker := decodeReview(t, g.write(t, g.alice, g.teamMember(t, "team-1", "worker", "agent-w", "sess-w"), g.alphaTask, reviewBody(map[string]any{"subject": map[string]any{"kind": "head", "value": revHead2}})))

	read := func(query string) reviewFeedView {
		t.Helper()
		r := g.reviewFeed(t, g.reviewRead, "aicrew-example", "team-1", query)
		var out reviewFeedView
		if r.status != 200 || json.Unmarshal(r.body, &out) != nil {
			t.Fatalf("feed %s: %d %s", query, r.status, r.body)
		}
		return out
	}
	out := read("")
	if out.TeamID != "team-1" || len(out.Reviews) != 3 || out.More {
		t.Fatalf("feed: %+v", out)
	}
	byID := map[string]peerReviewView{}
	for _, e := range out.Reviews {
		byID[e.ID] = e
	}
	// D2: the record written for team-2 is in team-1's feed, marked so; the
	// roles are carol's in team-1 (the path's team), never team-2's.
	if e := byID[theirs.ID]; e.Team.TeamID != "team-2" || !reflect.DeepEqual(e.WriterRoles, []string{"architect", "reviewer"}) {
		t.Fatalf("team-2's record in team-1's feed: %+v", e)
	}
	if e := byID[mine.ID]; e.Team.TeamID != "team-1" || !reflect.DeepEqual(e.WriterRoles, []string{"architect", "reviewer"}) || e.Project != "alpha" {
		t.Fatalf("carol's record: %+v", e)
	}
	if e := byID[worker.ID]; e.Context.Role != "worker" || e.WriterRoles == nil || len(e.WriterRoles) != 0 {
		t.Fatalf("the worker's record: %+v", e)
	}
	// Paging: limit 1 drains the same three, in order, and the end cursor
	// reads nothing new.
	var paged []string
	cursor := ""
	for i := 0; i < 5; i++ {
		q := "?limit=1"
		if cursor != "" {
			q += "&cursor=" + url.QueryEscape(cursor)
		}
		p := read(q)
		for _, e := range p.Reviews {
			paged = append(paged, e.ID)
		}
		cursor = p.Cursor
		if !p.More {
			break
		}
	}
	if !reflect.DeepEqual(paged, []string{mine.ID, theirs.ID, worker.ID}) {
		t.Fatalf("paged: %v", paged)
	}
	// 848 point 7: carol's architect role is removed between the write and
	// the read; a taken role ended before the read is gone too.
	g.assign(t, "team-1", g.carolID, "reviewer")
	if err := g.db.SetMayTakeRoles("admin", g.carolID, true); err != nil {
		t.Fatal(err)
	}
	taskRead := func(team, project, task string) identityResp {
		return g.call(t, g.tls, "GET", "/v1/identity/peers/aicrew-example/review-reads/"+team+"/tasks/"+project+"/"+task, g.reviewRead, v1, "", true)
	}
	var one struct {
		TeamID  string           `json:"team_id"`
		Reviews []peerReviewView `json:"reviews"`
	}
	r := taskRead("team-1", "alpha", g.alphaTask)
	if r.status != 200 || json.Unmarshal(r.body, &one) != nil || len(one.Reviews) != 3 {
		t.Fatalf("task read: %d %s", r.status, r.body)
	}
	// Released aicrewd decodes this answer strictly: it gains no key
	// (task 01a27321 added the typed size elsewhere, never here).
	if got, want := jsonPaths(t, r.body), []string{".project", ".reviews", ".reviews[].at", ".reviews[].changed", ".reviews[].context",
		".reviews[].context.mode", ".reviews[].context.role", ".reviews[].id", ".reviews[].project", ".reviews[].record",
		".reviews[].record.body", ".reviews[].record.level", ".reviews[].record.owner_risk", ".reviews[].record.pull_request",
		".reviews[].record.subject", ".reviews[].record.subject.kind", ".reviews[].record.subject.value", ".reviews[].record.verdict",
		".reviews[].sequence", ".reviews[].task_id", ".reviews[].task_sequence", ".reviews[].team", ".reviews[].team.service_id",
		".reviews[].team.team_id", ".reviews[].writer", ".reviews[].writer.kind", ".reviews[].writer.name", ".reviews[].writer.token_id",
		".reviews[].writer.user_id", ".reviews[].writer_roles", ".service_id", ".task_id", ".team_id"}; !slices.Equal(got, want) {
		t.Fatalf("review.read task answer shape %q", got)
	}
	for i, e := range one.Reviews {
		if e.TaskSequence != int64(i+1) {
			t.Fatalf("task read order: %+v", one.Reviews)
		}
	}
	if e := one.Reviews[0]; e.ID != mine.ID || !reflect.DeepEqual(e.WriterRoles, []string{"reviewer"}) {
		t.Fatalf("roles after the removal: %+v", e)
	}
	// A taken role counts while it runs and not after its end.
	g.assign(t, "team-1", g.carolID)
	taking, _, err := g.db.TakeTeamRole(func(string) bool { return true }, g.carolID, g.carol2Tok, "aicrew-example", "team-1", "reviewer", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if r := taskRead("team-1", "alpha", g.alphaTask); r.status != 200 || json.Unmarshal(r.body, &one) != nil || !reflect.DeepEqual(one.Reviews[0].WriterRoles, []string{"reviewer"}) {
		t.Fatalf("while taken: %d %s", r.status, r.body)
	}
	if err := g.db.EndRoleTaking("user:"+g.carolID, g.carolID, taking.TakenID, false); err != nil {
		t.Fatal(err)
	}
	if r := taskRead("team-1", "alpha", g.alphaTask); r.status != 200 || json.Unmarshal(r.body, &one) != nil || len(one.Reviews[0].WriterRoles) != 0 {
		t.Fatalf("after the taking ended: %d %s", r.status, r.body)
	}
	// D3: the administrator's change does not come back in the feed; the
	// task read shows the changed mark.
	if r := g.call(t, g.tls, "POST", "/v1/admin/reviews/"+mine.ID+"/change", g.env, nil, `{"form":"redacted"}`, true); r.status != 200 {
		t.Fatalf("change: %d %s", r.status, r.body)
	}
	if again := read("?cursor=" + url.QueryEscape(cursor)); len(again.Reviews) != 0 {
		t.Fatalf("the change came back in the feed: %+v", again)
	}
	if r := taskRead("team-1", "alpha", g.alphaTask); r.status != 200 || json.Unmarshal(r.body, &one) != nil || one.Reviews[0].Changed == nil {
		t.Fatalf("the task read's changed mark: %d %s", r.status, r.body)
	}

	// Refusals. V12: beta is not granted to team-1; an unknown task; another
	// service's team; an unknown team; a disabled profile.
	if r := taskRead("team-1", "beta", g.betaTk); r.status != 404 || r.code() != "task_not_found" {
		t.Fatalf("ungranted project: %d %s", r.status, r.body)
	}
	g.auditHas(t, "review.read.refused.task_not_found", "peer:aicrew-example", "reason=not_granted")
	if r := taskRead("team-1", "alpha", "01a00000-0000-7000-8000-000000000000"); r.status != 404 || r.code() != "task_not_found" {
		t.Fatalf("unknown task: %d %s", r.status, r.body)
	}
	if r := g.reviewFeed(t, g.reviewRead, "aicrew-example", "team-nobody", ""); r.status != 404 || r.code() != "not_found" {
		t.Fatalf("unknown team: %d %s", r.status, r.body)
	}
	g.auditHas(t, "review.read.refused.not_found", "peer:aicrew-example", "reason=unknown_team")
	if r := g.reviewFeed(t, g.reviewRead, "other-peer", "team-1", ""); r.status != 403 || r.code() != "peer_forbidden" {
		t.Fatalf("another peer's path: %d %s", r.status, r.body)
	}
	// V13: one operation per credential; a user bearer is not a peer.
	_, board := g.issueCredentialFor(t, "aicrew-example", "board.read", time.Now().Add(time.Hour))
	_, teamRead := g.issueCredentialFor(t, "aicrew-example", "team.read", time.Now().Add(time.Hour))
	for name, bearer := range map[string]string{"board.read": board, "team.read": teamRead} {
		if r := g.reviewFeed(t, bearer, "aicrew-example", "team-1", ""); r.status != 403 || r.code() != "peer_forbidden" {
			t.Fatalf("%s credential: %d %s", name, r.status, r.body)
		}
		if r := g.call(t, g.tls, "GET", "/v1/identity/peers/aicrew-example/review-reads/team-1/tasks/alpha/"+g.alphaTask, bearer, v1, "", true); r.status != 403 {
			t.Fatalf("%s credential, task read: %d %s", name, r.status, r.body)
		}
	}
	g.auditHas(t, "review.read.refused.peer_forbidden", "peer:aicrew-example", "review-reads/team-1")
	if r := g.reviewFeed(t, g.carol, "aicrew-example", "team-1", ""); r.status != 401 {
		t.Fatalf("user bearer: %d %s", r.status, r.body)
	}
	// A team conversation's user token is no peer either.
	if r := g.call(t, g.tls, "GET", "/v1/identity/peers/aicrew-example/review-reads/team-1", g.alice, g.teamMember(t, "team-1", "worker", "agent-p", "sess-p"), "", true); r.status != 401 && r.status != 403 {
		t.Fatalf("a team context on the feed: %d %s", r.status, r.body)
	}
	// The peer credential reaches no task route: neither the write nor
	// the reads.
	for _, c := range []struct{ method, path, body string }{
		{"POST", "/v1/tasks/" + g.alphaTask + "/reviews", `{"pull_request":"` + revPR + `"}`},
		{"GET", "/v1/tasks/" + g.alphaTask + "/reviews", ""},
		{"GET", "/v1/tasks/" + g.alphaTask + "/reviews/" + mine.ID, ""},
	} {
		if r := g.call(t, g.tls, c.method, c.path, g.reviewRead, map[string]string{"Idempotency-Key": "peer-k"}, c.body, true); r.status != 401 && r.status != 403 {
			t.Fatalf("the peer credential on %s %s: %d %s", c.method, c.path, r.status, r.body)
		}
	}
	if r := g.admin(t, "PUT", teamsPath+"/team-1", `{"disabled":true}`); r.status != 200 {
		t.Fatalf("disable: %d %s", r.status, r.body)
	}
	if r := g.reviewFeed(t, g.reviewRead, "aicrew-example", "team-1", ""); r.status != 404 || r.code() != "not_found" {
		t.Fatalf("disabled profile: %d %s", r.status, r.body)
	}
	g.auditHas(t, "review.read.refused.not_found", "peer:aicrew-example", "reason=disabled_profile")
	g.auditHas(t, "review.read", "peer:aicrew-example", "team=team-1", "reviews=3")
	g.auditHas(t, "review.read.task", "peer:aicrew-example", "team=team-1", "project=alpha")
	g.assertNoSecretLeak(t)
}

// Every answer that carries a review body writes <, > and & as they are:
// escaped, each takes six bytes, and 200 records of 64 KiB would pass the
// 32 MiB a client reads (the bound itself is tested in internal/mcp).
func TestReviewAnswersAreNotHTMLEscaped(t *testing.T) {
	g := newReviewRig(t)
	g.assign(t, "team-1", g.carolID, "reviewer")
	const text = "if a < b && c > d"
	plain := func(name string, r identityResp) {
		t.Helper()
		if r.status/100 != 2 || !strings.Contains(string(r.body), text) {
			t.Fatalf("%s: %d %s", name, r.status, r.body)
		}
	}
	created := g.write(t, g.carol, nil, g.alphaTask, reviewBody(map[string]any{"body": text}))
	plain("the write's answer", created)
	v := decodeReview(t, created)
	plain("the list", g.call(t, g.tls, "GET", "/v1/tasks/"+g.alphaTask+"/reviews", g.carol, nil, "", true))
	plain("one record", g.call(t, g.tls, "GET", "/v1/tasks/"+g.alphaTask+"/reviews/"+v.ID, g.carol, nil, "", true))
	plain("the peer feed", g.reviewFeed(t, g.reviewRead, "aicrew-example", "team-1", ""))
	plain("the peer task read", g.call(t, g.tls, "GET", "/v1/identity/peers/aicrew-example/review-reads/team-1/tasks/alpha/"+g.alphaTask, g.reviewRead, v1, "", true))
}
