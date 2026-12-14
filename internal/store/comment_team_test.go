package store

import (
	"errors"
	"testing"
)

// AddTaskCommentAsTeam (task 01a25b7d): a hold admits a comment only from
// the coordinator of the team its binding names, by service and team; an
// empty binding, or an empty service or team on either side, never matches.
// The bindings are written as rows, as a recovery or an old schema leaves
// them, so each column's empty value is tried directly.
func TestAddTaskCommentAsTeamBinding(t *testing.T) {
	_, db := taskDB(t)
	actor := aliceActor
	task, err := db.CreateTask(TaskContent{Title: "held", State: "READY"}, actor, "create")
	if err != nil {
		t.Fatal(err)
	}
	hold := func(active, mode, service, team string) {
		t.Helper()
		if _, err := db.sql.Exec(`INSERT INTO task_reservations(task_id, fence, active_id, holder_mode, holder_ref, bound_mode, bound_service, bound_team)
			VALUES(?,7,?,CASE WHEN ?2<>'' THEN 'external' ELSE '' END,CASE WHEN ?2<>'' THEN 'w' ELSE '' END,?,?,?) ON CONFLICT(task_id) DO UPDATE SET active_id=excluded.active_id,
			holder_mode=excluded.holder_mode, holder_ref=excluded.holder_ref, bound_mode=excluded.bound_mode, bound_service=excluded.bound_service, bound_team=excluded.bound_team`,
			task.ID, active, mode, service, team); err != nil {
			t.Fatal(err)
		}
	}

	try := func(name, service, team string, want error) {
		t.Helper()

		_, err := db.AddTaskCommentAsTeam(task.ID, "note", actor, name, service, team)
		if !errors.Is(err, want) && !(want == nil && err == nil) {
			t.Fatalf("%s: %v, want %v", name, err, want)
		}
	}
	held := ErrTaskReserved

	hold("r1", "team", "svc", "team-1")
	try("the holding team", "svc", "team-1", nil)
	try("another team", "svc", "team-2", held)
	try("the same team of another service", "svc-2", "team-1", held)
	try("an empty caller service", "", "team-1", held)
	try("an empty caller team", "svc", "", held)
	try("an empty caller", "", "", held)

	hold("r1", "team", "", "team-1") // a hold bound before bound_service existed
	try("a binding without a service", "", "team-1", held)
	hold("r1", "team", "svc", "")
	try("a binding without a team", "svc", "", held)
	hold("r1", "", "", "") // a recovery's empty binding on an active row
	try("an empty binding", "", "", held)
	try("an empty binding, a real caller", "svc", "team-1", held)
	hold("r1", "personal", "svc", "team-1")
	try("a personal binding", "svc", "team-1", held)

	hold("", "", "", "") // released
	try("no hold", "svc", "team-9", nil)

	page, err := db.TaskComments(task.ID, 0, 100)
	if err != nil || len(page.Comments) != 2 {
		t.Fatalf("comments: %d %v", len(page.Comments), err)
	}
	after, err := db.GetTask(task.ID)
	if err != nil || after.Revision != task.Revision {
		t.Fatalf("a comment moved the task: %+v %v", after, err)
	}

}

// A repeated idempotency key after the hold changed: the hold is checked
// first, so a key whose comment was accepted answers task_held once another
// team holds the task, and replays the one comment once the hold is gone;
// it never writes a second comment.
func TestAddTaskCommentAsTeamRetryAfterTheHoldChanged(t *testing.T) {
	_, db := taskDB(t)
	actor := aliceActor
	task, err := db.CreateTask(TaskContent{Title: "held", State: "READY"}, actor, "create")
	if err != nil {
		t.Fatal(err)
	}
	setHold := func(active, team string) {
		t.Helper()
		if _, err := db.sql.Exec(`INSERT INTO task_reservations(task_id, fence, active_id, holder_mode, holder_ref, bound_mode, bound_service, bound_team)
			VALUES(?,1,?,CASE WHEN ?2<>'' THEN 'external' ELSE '' END,CASE WHEN ?2<>'' THEN 'w' ELSE '' END,'team','svc',?) ON CONFLICT(task_id) DO UPDATE SET active_id=excluded.active_id,
			holder_mode=excluded.holder_mode, holder_ref=excluded.holder_ref, bound_team=excluded.bound_team`,
			task.ID, active, team); err != nil {
			t.Fatal(err)
		}
	}
	setHold("r1", "team-1")
	first, err := db.AddTaskCommentAsTeam(task.ID, "escalated", actor, "k", "svc", "team-1")
	if err != nil {
		t.Fatal(err)
	}
	setHold("r2", "team-2")
	if _, err := db.AddTaskCommentAsTeam(task.ID, "escalated", actor, "k", "svc", "team-1"); !errors.Is(err, ErrTaskReserved) {
		t.Fatalf("the key after another team took the hold: %v", err)
	}
	setHold("", "")
	again, err := db.AddTaskCommentAsTeam(task.ID, "escalated", actor, "k", "svc", "team-1")
	if err != nil || again.ID != first.ID {
		t.Fatalf("the key after the hold ended: %+v %v, want the replay of %s", again, err, first.ID)
	}
	page, err := db.TaskComments(task.ID, 0, 100)
	if err != nil || len(page.Comments) != 1 {
		t.Fatalf("comments: %d %v", len(page.Comments), err)
	}
}
