package store

import (
	"errors"
	"fmt"
	"testing"

	"aimem/internal/uuidv7"
)

var carolActor = TaskActor{Kind: "user", UserID: uuidv7.New(), TokenID: uuidv7.New(), Name: "carol"}

// sizeColumn reads the indexed column, which must agree with the snapshot.
func sizeColumn(t *testing.T, db *DB, id string) string {
	t.Helper()
	var v string
	if err := db.sql.QueryRow(`SELECT size FROM tasks WHERE id=?`, id).Scan(&v); err != nil {
		t.Fatal(err)
	}
	return v
}

// The size's table: each size and not set are written by triage only, kept
// by every update that does not name it (update_task replaces the content,
// and the size is beside it), and recorded in the history with who and when.
func TestTaskSizeSetByTriageKeptByUpdate(t *testing.T) {
	_, db := taskDB(t)
	task := mustCreate(t, db, "[P1/M] a title prefix is never read", "s-create")
	if task.Size != "" || sizeColumn(t, db, task.ID) != "" {
		t.Fatalf("a new task has a size: %q", task.Size)
	}
	cur := task
	for i, size := range append(append([]string{}, TaskSizes...), "") {
		got, err := db.TriageTask(cur.ID, TaskTriage{Size: strp(size)}, cur.Revision, carolActor, fmt.Sprintf("s-%d", i))
		if err != nil || got.Size != size || got.Revision != cur.Revision+1 || got.Title != task.Title || got.State != task.State {
			t.Fatalf("triage size %q: %+v %v", size, got, err)
		}
		if c := sizeColumn(t, db, cur.ID); c != size {
			t.Fatalf("column %q, snapshot %q", c, size)
		}
		cur = got
	}
	set, err := db.TriageTask(cur.ID, TaskTriage{Size: strp("M")}, cur.Revision, carolActor, "s-m")
	if err != nil {
		t.Fatal(err)
	}
	// An update that does not know the size keeps it, the state change too.
	c := set.TaskContent
	c.Title, c.State = "edited", "READY"
	upd, err := db.UpdateTask(set.ID, c, set.Revision, aliceActor, "s-upd")
	if err != nil || upd.Size != "M" || sizeColumn(t, db, set.ID) != "M" {
		t.Fatalf("update dropped the size: %+v %v", upd, err)
	}
	// Triage of next_action or state alone keeps it.
	tri, err := db.TriageTask(upd.ID, TaskTriage{NextAction: strp("go")}, upd.Revision, aliceActor, "s-na")
	if err != nil || tri.Size != "M" {
		t.Fatalf("triage dropped the size: %+v %v", tri, err)
	}
	// The history names who set the size, and when.
	page, err := db.TaskHistory(task.ID, 0, 100)
	if err != nil {
		t.Fatal(err)
	}
	var setBy []string
	prev := ""
	for _, ch := range page.Changes {
		if ch.Task.Size != prev {
			setBy = append(setBy, ch.Actor.Name+":"+ch.Task.Size)
			if ch.Task.UpdatedAt == "" {
				t.Fatalf("a change without its time: %+v", ch)
			}
			prev = ch.Task.Size
		}
	}
	if want := "[carol:XS carol:S carol:M carol:L carol:XL carol: carol:M]"; fmt.Sprint(setBy) != want {
		t.Fatalf("history %v, want %s", setBy, want)
	}
}

// Every spelling but the five exact sizes (and "" to clear) is refused, and
// nothing is written.
func TestTaskSizeSpellingsRefused(t *testing.T) {
	_, db := taskDB(t)
	task := mustCreate(t, db, "spell", "sp-create")
	for i, bad := range []string{"m", "xs", " M", "M ", "Medium", "XXL", "XS ", "1", "S\x00", "Ｍ"} {
		if _, err := db.TriageTask(task.ID, TaskTriage{Size: strp(bad)}, task.Revision, aliceActor, fmt.Sprintf("sp-%d", i)); !errors.Is(err, ErrTaskInvalid) {
			t.Fatalf("size %q: %v", bad, err)
		}
	}
	if got, err := db.GetTask(task.ID); err != nil || got.Revision != task.Revision || got.Size != "" {
		t.Fatalf("a refused size wrote: %+v %v", got, err)
	}
	// The column refuses what no write path can send.
	if _, err := db.sql.Exec(`UPDATE tasks SET size='m' WHERE id=?`, task.ID); err == nil {
		t.Fatal("the column took a size outside the CHECK")
	}
}

// Triage's limits hold for the size: refused on a feature, on a task under
// a reservation or managed by a team, and on an archived task.
func TestTaskSizeUnderTriageLimits(t *testing.T) {
	_, db := taskDB(t)
	goal := goalEpic(t, db, "sl-goal")
	f := mustCreateFeature(t, db, goal, "a feature", "sl-f")
	if _, err := db.TriageTask(f.ID, TaskTriage{Size: strp("S")}, f.Revision, aliceActor, "sl-fs"); !errors.Is(err, ErrTaskInvalid) {
		t.Fatalf("size on a feature: %v", err)
	}

	held := mustCreate(t, db, "held", "sl-held")
	if _, err := db.sql.Exec(`INSERT INTO task_reservations(task_id, fence, active_id, holder_mode, holder_ref) VALUES(?,1,'r1','personal','someone')`, held.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := db.TriageTask(held.ID, TaskTriage{Size: strp("XS")}, held.Revision, aliceActor, "sl-hs"); !errors.Is(err, ErrTaskReserved) {
		t.Fatalf("size under a reservation: %v", err)
	}

	managed := mustCreate(t, db, "managed", "sl-man")
	if _, err := db.sql.Exec(`INSERT INTO teams(id,name,body) VALUES('team-1','a team','{}')`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.sql.Exec(`INSERT INTO team_managed_tasks(task_id, team_id, managed) VALUES(?, 'team-1', 1)`, managed.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := db.TriageTask(managed.ID, TaskTriage{Size: strp("XS")}, managed.Revision, aliceActor, "sl-ms"); !errors.Is(err, ErrManagedTask) {
		t.Fatalf("size on a managed task: %v", err)
	}

	arch := mustCreate(t, db, "archived", "sl-arch")
	c := arch.TaskContent
	c.State, c.Archived = "CANCELLED", true
	arch, err := db.UpdateTask(arch.ID, c, arch.Revision, aliceActor, "sl-arch-u")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.TriageTask(arch.ID, TaskTriage{Size: strp("XS")}, arch.Revision, aliceActor, "sl-as"); !errors.Is(err, ErrTaskArchived) {
		t.Fatalf("size on an archived task: %v", err)
	}
	for _, id := range []string{f.ID, held.ID, managed.ID, arch.ID} {
		if got, _ := db.GetTask(id); got.Size != "" {
			t.Fatalf("%s got a size", id)
		}
	}
}

// The board feed carries the size at each change's revision; a triage that
// changes only the size writes history and no feed entry.
func TestTaskSizeInBoardFeed(t *testing.T) {
	_, db := taskDB(t)
	task := mustCreate(t, db, "feed", "f-create")
	sized, err := db.TriageTask(task.ID, TaskTriage{Size: strp("L")}, task.Revision, aliceActor, "f-size")
	if err != nil {
		t.Fatal(err)
	}
	if got := feedOf(t, db); len(got) != 1 || got[0].Size != "" {
		t.Fatalf("a size-only triage wrote a feed entry: %+v", got)
	}
	if _, err := db.TriageTask(task.ID, TaskTriage{State: strp("READY")}, sized.Revision, aliceActor, "f-ready"); err != nil {
		t.Fatal(err)
	}
	got := feedOf(t, db)
	if len(got) != 2 || got[0].Size != "" || got[1].Size != "L" || got[1].To != "READY" {
		t.Fatalf("feed %+v", got)
	}
}

// v29 is one-way and keeps every earlier row: a store of schema 28 gains the
// column with every task not set, and a store newer than the binary is
// refused (the generic check in tasks_test.go covers the older binary).
func TestSchema29AddsTaskSize(t *testing.T) {
	r, db := taskDB(t)
	task := mustCreate(t, db, "kept", "v-t1")
	if _, err := db.sql.Exec(`ALTER TABLE tasks DROP COLUMN size; UPDATE meta SET value='28' WHERE key='schema_version'`); err != nil {
		t.Fatal(err)
	}
	root := r.Root()
	r.Close()
	r2, err := NewRegistry(root)
	if err != nil {
		t.Fatal(err)
	}
	defer r2.Close()
	db2, err := r2.OpenExisting("proj-a")
	if err != nil {
		t.Fatal(err)
	}
	if v, _ := db2.GetMeta("schema_version"); v != "29" || currentSchema != 29 {
		t.Fatalf("schema %s", v)
	}
	got, err := db2.GetTask(task.ID)
	if err != nil || got.Size != "" || sizeColumn(t, db2, task.ID) != "" {
		t.Fatalf("migrated task: %+v %v", got, err)
	}
	if _, err := db2.TriageTask(task.ID, TaskTriage{Size: strp("S")}, got.Revision, aliceActor, "v-s"); err != nil {
		t.Fatal(err)
	}
}
