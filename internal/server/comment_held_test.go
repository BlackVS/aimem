package server

// A coordinator may comment on a task its own team holds (task 01a25b7d,
// docs/DESIGN-AIFORGE-PILOT-1.md §4, docs/DESIGN-AIFORGE-RESERVATIONS.md
// "Work mutation"): one test per cell of the caller-by-state table, through
// the real route.

import (
	"reflect"
	"testing"
	"time"

	"aimem/internal/access"
	"aimem/internal/store"
)

// heldByTeam1 makes a READY task and claims it as team-1's coordinator
// (session sess-c), with agent-worker as the intended worker.
func (g *reservationRig) heldByTeam1(t *testing.T) store.Task {
	t.Helper()
	g.selectProcess(t, testPin)
	task := g.backlogTask(t)
	coord := g.teamAs(t, "coordinator", "agent-coord", "sess-c")
	if r := g.triage(t, g.alice, coord, task.ID, map[string]any{"expected_revision": task.Revision, "state": "READY"}); r.status != 200 {
		t.Fatalf("triage: %d %s", r.status, r.body)
	}
	cur, err := g.alpha.GetTask(task.ID)
	if err != nil {
		t.Fatal(err)
	}
	f := g.factAs("coordinator", "agent-coord", "sess-c", "offer", "claim", task.ID, "held-offer")
	f["offer_ref"], f["process"] = "offer-held", pinOf(testPin)
	f["intended_worker"] = map[string]any{"user_id": g.aliceID, "agent_id": "agent-worker"}
	g.answerFact(f)
	p := testProof(t)
	g.secrets = append(g.secrets, p)
	claim := body(t, map[string]any{"expected_revision": cur.Revision, "holder": map[string]any{"mode": "external", "work_ref": "offer-held"},
		"coordination_proof": p})
	decodeOutcome(t, g.call(t, g.tls, "POST", g.rpath(task.ID, "/claim"), g.alice, rhdr("held-offer", g.teamAs(t, "coordinator", "agent-coord", "sess-c")), claim, true))
	return task
}

// teamMember verifies Alice's next team request in team, role and session.
func (g *reservationRig) teamMember(t *testing.T, team, role, agent, session string) map[string]string {
	t.Helper()
	g.answerActive(func(m map[string]any) {
		m["team_id"], m["role"], m["agent_id"], m["session_id"] = team, role, agent, session
	})
	h := validHandle(t)
	g.secrets = append(g.secrets, h)
	return teamHeader(h)
}

// grantTeam2 creates team-2's profile and grants it alpha.
func (g *reservationRig) grantTeam2(t *testing.T) {
	t.Helper()
	if r := g.admin(t, "POST", teamsPath, `{"team_id":"team-2"}`); r.status != 201 {
		t.Fatalf("team-2: %d %s", r.status, r.body)
	}
	if r := g.admin(t, "PUT", teamsPath+"/team-2/grants/alpha", ""); r.status != 200 {
		t.Fatalf("team-2 grant: %d %s", r.status, r.body)
	}
}

func (g *reservationRig) comment(t *testing.T, bearer string, team map[string]string, taskID, key, text string) identityResp {
	t.Helper()
	return g.call(t, g.tls, "POST", "/v1/tasks/"+taskID+"/comments", bearer, merge(team, map[string]string{"Idempotency-Key": key}),
		body(t, map[string]any{"body": text}), true)
}

// heldState is everything a comment must leave as it was.
type heldState struct {
	task    store.Task
	hold    store.TaskReservation
	history int
}

func (g *reservationRig) heldState(t *testing.T, id string) heldState {
	t.Helper()
	task, err := g.alpha.GetTask(id)
	if err != nil {
		t.Fatal(err)
	}
	hold, err := g.alpha.GetTaskReservation(id)
	if err != nil {
		t.Fatal(err)
	}
	h, err := g.alpha.TaskHistory(id, 0, 100)
	if err != nil {
		t.Fatal(err)
	}
	return heldState{task, hold, len(h.Changes)}
}

func TestCommentOnAHeldTask(t *testing.T) {
	g := newReservationRig(t)
	g.grantTeam2(t)
	task := g.heldByTeam1(t)
	before := g.heldState(t, task.ID)
	if before.hold.ID == "" || before.hold.Binding.TeamID != "team-1" || before.hold.Binding.Mode != "team" {
		t.Fatalf("the rig's hold: %+v", before.hold)
	}

	// The changed cells: a coordinator of the holding team, in the holder's
	// own session and in another one (the holder's session has ended; the
	// hold survives it), is accepted.
	for i, sess := range []string{"sess-c", "sess-c-later"} {
		r := g.comment(t, g.alice, g.teamMember(t, "team-1", "coordinator", "agent-coord", sess), task.ID, "held-"+sess, "Escalated: waiting for the operator.")
		if r.status != 201 {
			t.Fatalf("coordinator of the holding team, %s: %d %s", sess, r.status, r.body)
		}
		page, err := g.alpha.TaskComments(task.ID, 0, 100)
		if err != nil || len(page.Comments) != i+1 {
			t.Fatalf("comments after %s: %+v %v", sess, page.Comments, err)
		}
	}
	if after := g.heldState(t, task.ID); !reflect.DeepEqual(before, after) {
		t.Fatalf("a comment changed the held task:\nbefore %+v\nafter  %+v", before, after)
	}

	// Guarded cells keep today's answers.
	// Each header is verified just before its call: the fake aicrew answers
	// the latest context it was given.
	cases := []struct {
		name, team, role, agent string
		status                  int
		code                    string
	}{
		{"a coordinator of another team", "team-2", "coordinator", "agent-c2", 409, "task_held"},
		{"the holding worker", "team-1", "worker", "agent-worker", 403, "role_forbidden"},
		{"a worker of another team", "team-2", "worker", "agent-w2", 403, "role_forbidden"},
		{"an independent member of the holding team", "team-1", "independent", "agent-i", 403, "role_forbidden"},
	}
	for _, c := range cases {
		h := g.teamMember(t, c.team, c.role, c.agent, "sess-"+c.agent)
		if r := g.comment(t, g.alice, h, task.ID, "guard-"+c.agent, "not here"); r.status != c.status || r.code() != c.code {
			t.Fatalf("%s: %d %s", c.name, r.status, r.body)
		}
	}
	// A personal-mode user with a write grant: today's answer, accepted.
	if r := g.comment(t, g.alice, nil, task.ID, "personal-held", "personal note"); r.status != 201 {
		t.Fatalf("personal comment on a held task: %d %s", r.status, r.body)
	}
	if after := g.heldState(t, task.ID); !reflect.DeepEqual(before, after) {
		t.Fatalf("a refused or personal comment changed the held task: %+v", after)
	}
	page, err := g.alpha.TaskComments(task.ID, 0, 100)
	if err != nil || len(page.Comments) != 3 {
		t.Fatalf("comments: %+v %v", page.Comments, err)
	}
	g.assertNoSecretLeak(t)
}

// Not held and archived: today's answers for every caller.
func TestCommentOnAnUnheldOrArchivedTask(t *testing.T) {
	g := newReservationRig(t)
	g.grantTeam2(t)
	task := g.backlogTask(t)
	for _, team := range []string{"team-1", "team-2"} {
		if r := g.comment(t, g.alice, g.teamMember(t, team, "coordinator", "agent-c", "sess-"+team), task.ID, "free-"+team, "assessed"); r.status != 201 {
			t.Fatalf("%s coordinator, not held: %d %s", team, r.status, r.body)
		}
	}
	if r := g.comment(t, g.alice, g.teamMember(t, "team-1", "worker", "agent-w", "sess-w"), task.ID, "free-w", "x"); r.status != 403 || r.code() != "role_forbidden" {
		t.Fatalf("worker, not held: %d %s", r.status, r.body)
	}
	if r := g.comment(t, g.alice, nil, task.ID, "free-p", "x"); r.status != 201 {
		t.Fatalf("personal, not held: %d %s", r.status, r.body)
	}

	if _, err := g.alpha.UpdateTask(task.ID, store.TaskContent{Title: "triage me", State: "DONE", Archived: true}, task.Revision, store.TaskActor{Kind: "admin", Name: "admin"}, "arch-1"); err != nil {
		t.Fatal(err)
	}
	if r := g.comment(t, g.alice, g.teamMember(t, "team-1", "coordinator", "agent-c", "sess-a"), task.ID, "arch-c", "x"); r.status != 409 {
		t.Fatalf("coordinator on an archived task: %d %s", r.status, r.body)
	}
	if r := g.comment(t, g.alice, nil, task.ID, "arch-p", "x"); r.status != 409 {
		t.Fatalf("personal on an archived task: %d %s", r.status, r.body)
	}
	if r := g.comment(t, g.alice, g.teamMember(t, "team-1", "worker", "agent-w", "sess-w"), task.ID, "arch-w", "x"); r.status != 403 || r.code() != "role_forbidden" {
		t.Fatalf("worker, archived: %d %s", r.status, r.body)
	}
}

// Callers without a grant, and a read-only personal token, keep today's
// answers on a held task.
func TestCommentWithoutAGrantOnAHeldTask(t *testing.T) {
	g := newReservationRig(t)
	task := g.heldByTeam1(t)
	// team-3 has a profile but no grant on alpha.
	if r := g.admin(t, "POST", teamsPath, `{"team_id":"team-3"}`); r.status != 201 {
		t.Fatalf("team-3: %d %s", r.status, r.body)
	}
	if r := g.comment(t, g.alice, g.teamMember(t, "team-3", "coordinator", "agent-c3", "sess-c3"), task.ID, "nogrant-team", "x"); r.status != 403 || r.code() != "grant_denied" {
		t.Fatalf("an ungranted team's coordinator: %d %s", r.status, r.body)
	}
	u, err := g.db.CreateUser("admin", "Carol")
	if err != nil {
		t.Fatal(err)
	}
	_, secret, err := g.db.IssueScoped("admin", u.ID, "agent", access.ScopeUser, "", time.Now().Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	g.secrets = append(g.secrets, secret)
	if r := g.comment(t, secret, nil, task.ID, "nogrant-p", "x"); r.status != 404 {
		t.Fatalf("a personal user without a grant: %d %s", r.status, r.body)
	}
	_, ro, err := g.db.IssueScoped("admin", g.aliceID, "reader", access.ScopeReadOnly, "", time.Now().Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	g.secrets = append(g.secrets, ro)
	if r := g.comment(t, ro, nil, task.ID, "ro-p", "x"); r.status != 403 {
		t.Fatalf("a read-only personal token: %d %s", r.status, r.body)
	}
	page, err := g.alpha.TaskComments(task.ID, 0, 100)
	if err != nil || len(page.Comments) != 0 {
		t.Fatalf("a refused caller left a comment: %+v %v", page.Comments, err)
	}
}
