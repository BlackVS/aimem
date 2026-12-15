package server

// A task's typed size and the review gates record on the peer reads (task
// 01a27321): the size is written by triage alone, under its right, and is
// carried by task.read and board.read with the key always present; the
// review gates record is carried by team.read with the key always present
// and not_set never answered as none. Every refused row of the table is
// tried with its nearest cheat.

import (
	"encoding/json"
	"maps"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"aimem/internal/access"
	"aimem/internal/store"
)

// jsonPaths is every key path of a JSON document, arrays collapsed to [],
// sorted: the shape a strict decoder reads.
func jsonPaths(t *testing.T, raw []byte) []string {
	t.Helper()
	var v any
	if err := json.Unmarshal(raw, &v); err != nil {
		t.Fatalf("not JSON: %s", raw)
	}
	set := map[string]bool{}
	var walk func(prefix string, v any)
	walk = func(prefix string, v any) {
		switch x := v.(type) {
		case map[string]any:
			for k, e := range x {
				set[prefix+"."+k] = true
				walk(prefix+"."+k, e)
			}
		case []any:
			for _, e := range x {
				walk(prefix+"[]", e)
			}
		}
	}
	walk("", v)
	return slices.Sorted(maps.Keys(set))
}

// TestTriageSizeOverHTTP: the writers' rows. Personal mode follows the
// ordinary task-write check (write grant and admin allowed, read grant
// refused); in team mode only the coordinator; update and create never
// carry a size, and keep it.
func TestTriageSizeOverHTTP(t *testing.T) {
	g := newReservationRig(t)
	task := g.backlogTask(t)
	var out taskResponse
	size := func(r identityResp) string {
		t.Helper()
		out = taskResponse{}
		if r.status != 200 || json.Unmarshal(r.body, &out) != nil {
			t.Fatalf("triage: %d %s", r.status, r.body)
		}
		return out.Size
	}

	// Personal, write grant: set, kept by update, cleared.
	if got := size(g.triage(t, g.alice, nil, task.ID, map[string]any{"expected_revision": task.Revision, "size": "M"})); got != "M" || out.NextAction != "assess" {
		t.Fatalf("set M: %q %+v", got, out.Task)
	}
	rev := out.Revision
	upd := `{"expected_revision":` + itoa(rev) + `,"title":"triage me","state":"BACKLOG"}`
	r := g.call(t, g.tls, "PUT", "/v1/tasks/"+task.ID, g.alice, map[string]string{"Idempotency-Key": "upd-keep"}, upd, true)
	out = taskResponse{} // an answer without the size must not read as the old one
	if r.status != 200 || json.Unmarshal(r.body, &out) != nil || out.Size != "M" {
		t.Fatalf("update dropped the size: %d %s", r.status, r.body)
	}
	rev = out.Revision
	// The nearest cheat of an updater: the size inside update_task, and
	// in any letter case of its key; create the same.
	for i, k := range []string{"size", "Size", "SIZE"} {
		b := `{"expected_revision":` + itoa(rev) + `,"title":"triage me","state":"BACKLOG","` + k + `":"XS"}`
		if r := g.call(t, g.tls, "PUT", "/v1/tasks/"+task.ID, g.alice, map[string]string{"Idempotency-Key": "upd-size-" + itoa(int64(i))}, b, true); r.status != 400 || !strings.Contains(string(r.body), "unknown field") {
			t.Fatalf("update carrying %s: %d %s", k, r.status, r.body)
		}
	}
	if r := g.call(t, g.tls, "POST", "/v1/projects/alpha/tasks", g.alice, map[string]string{"Idempotency-Key": "create-size"}, `{"title":"sized at birth","state":"BACKLOG","size":"XS"}`, true); r.status != 400 {
		t.Fatalf("create carrying a size: %d %s", r.status, r.body)
	}
	for _, bad := range []any{"m", " M", "Medium", "XXL", 3, nil, true} {
		if r := g.triage(t, g.alice, nil, task.ID, map[string]any{"expected_revision": rev, "size": bad}); r.status != 400 {
			t.Fatalf("size %v: %d %s", bad, r.status, r.body)
		}
	}
	if cur, _ := g.alpha.GetTask(task.ID); cur.Size != "M" || cur.Revision != rev {
		t.Fatalf("a refused write changed the task: %+v", cur)
	}
	// null is the same as absent (alone it names nothing, refused above):
	// with a next action it keeps the size.
	if got := size(g.triage(t, g.alice, nil, task.ID, map[string]any{"expected_revision": rev, "size": nil, "next_action": "go"})); got != "M" || out.NextAction != "go" {
		t.Fatalf("a null size with a next action: %q %+v", got, out.Task)
	}
	rev = out.Revision
	// A read grant does not triage; no grant is not found.
	carol, err := g.db.CreateUser("admin", "Carol")
	if err != nil {
		t.Fatal(err)
	}
	_, carolTok, err := g.db.IssueScoped("admin", carol.ID, "agent", access.ScopeUser, "", time.Now().Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	g.secrets = append(g.secrets, carolTok)
	if r := g.triage(t, carolTok, nil, task.ID, map[string]any{"expected_revision": rev, "size": "XS"}); r.status != 404 {
		t.Fatalf("no grant: %d %s", r.status, r.body)
	}
	if _, err := g.db.SetGrantAccess("admin", g.alphaInstance, "user", carol.ID, access.GrantRead); err != nil {
		t.Fatal(err)
	}
	if r := g.triage(t, carolTok, nil, task.ID, map[string]any{"expected_revision": rev, "size": "XS"}); r.status != 403 {
		t.Fatalf("read grant: %d %s", r.status, r.body)
	}
	// The admin may.
	if got := size(g.triage(t, g.env, nil, task.ID, map[string]any{"expected_revision": rev, "size": ""})); got != "" {
		t.Fatalf("admin clear: %q", got)
	}
	rev = out.Revision

	// Team mode: a worker (and an independent) is refused, the coordinator sets it.
	for _, role := range []string{"worker", "independent"} {
		h := g.teamAs(t, role, "agent-"+role, "sess-"+role)
		if r := g.triage(t, g.alice, h, task.ID, map[string]any{"expected_revision": rev, "size": "XS"}); r.status != 403 || r.code() != "role_forbidden" {
			t.Fatalf("%s sets a size: %d %s", role, r.status, r.body)
		}
	}
	coord := g.teamAs(t, "coordinator", "agent-coord", "sess-c")
	if got := size(g.triage(t, g.alice, coord, task.ID, map[string]any{"expected_revision": rev, "size": "L"})); got != "L" {
		t.Fatalf("coordinator: %q", got)
	}
	// Team mode has no update route at all.
	if r := g.call(t, g.tls, "PUT", "/v1/tasks/"+task.ID, g.alice, merge(g.teamAs(t, "worker", "agent-w", "sess-w"), map[string]string{"Idempotency-Key": "team-upd"}), `{"expected_revision":1,"title":"x","state":"BACKLOG","size":"XS"}`, true); r.status == 200 {
		t.Fatalf("a team member updated a task: %s", r.body)
	}
	// The history names who set each size.
	hist, err := g.alpha.TaskHistory(task.ID, 0, 20)
	if err != nil {
		t.Fatal(err)
	}
	var who []string
	for i, ch := range hist.Changes {
		if i > 0 && ch.Task.Size != hist.Changes[i-1].Task.Size {
			who = append(who, ch.Actor.Kind+":"+ch.Task.Size)
		}
	}
	if strings.Join(who, " ") != "user:M admin: user:L" {
		t.Fatalf("history: %v", who)
	}
	g.assertNoSecretLeak(t)
}

// TestPeerReadsCarryTheTaskSize: task.read and board.read always carry the
// key, null when not set; a project not granted to the peer's teams is
// refused (task.read) or absent (board.read).
func TestPeerReadsCarryTheTaskSize(t *testing.T) {
	g := newTaskReadRig(t)
	alpha, err := g.s.reg.OpenExisting("alpha")
	if err != nil {
		t.Fatal(err)
	}
	task, err := alpha.CreateTask(store.TaskContent{Title: "[P1/XS] the title says XS", State: "BACKLOG"}, boardActor, "ps-1")
	if err != nil {
		t.Fatal(err)
	}
	if r := g.readTask(t, g.taskRead, "alpha", task.ID); r.status != 200 || !strings.Contains(string(r.body), `"size":null`) {
		t.Fatalf("task.read of a task without a size: %d %s", r.status, r.body)
	}
	if r := g.read(t, g.board, ""); r.status != 200 || !strings.Contains(string(r.body), `"size":null`) {
		t.Fatalf("board.read of a task without a size: %d %s", r.status, r.body)
	}
	sized, err := alpha.TriageTask(task.ID, store.TaskTriage{Size: strp("M")}, task.Revision, boardActor, "ps-2")
	if err != nil {
		t.Fatal(err)
	}
	if v := g.text(t, "alpha", task.ID); v.Size == nil || *v.Size != "M" || v.Revision != sized.Revision {
		t.Fatalf("task.read after the triage: %+v", v)
	}
	if _, err := alpha.TriageTask(task.ID, store.TaskTriage{State: strp("READY")}, sized.Revision, boardActor, "ps-3"); err != nil {
		t.Fatal(err)
	}
	v := g.page(t, "", 50)
	var sizes []string
	for _, c := range v.Changes {
		if c.TaskID != task.ID {
			continue
		}
		s := "null"
		if c.Size != nil {
			s = *c.Size
		}
		sizes = append(sizes, c.To+"="+s)
	}
	if strings.Join(sizes, " ") != "BACKLOG=null READY=M" {
		t.Fatalf("board sizes: %v", sizes)
	}

	// delta is granted only to another peer's team: its task is refused,
	// and the feed carries nothing of it.
	delta, err := g.s.reg.OpenExisting("delta")
	if err != nil {
		t.Fatal(err)
	}
	other, err := delta.CreateTask(store.TaskContent{Title: "not ours", State: "READY"}, boardActor, "ps-d")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := delta.TriageTask(other.ID, store.TaskTriage{Size: strp("XL")}, other.Revision, boardActor, "ps-d2"); err != nil {
		t.Fatal(err)
	}
	if r := g.readTask(t, g.taskRead, "delta", other.ID); r.status != 404 || r.code() != "task_not_found" {
		t.Fatalf("another peer's project: %d %s", r.status, r.body)
	}
	for _, c := range g.page(t, "", 100).Changes {
		if c.Project == "delta" {
			t.Fatalf("the feed carries another peer's project: %+v", c)
		}
	}
	// Another operation's credential does not read a task.
	if r := g.readTask(t, g.board, "alpha", task.ID); r.status != 403 || r.code() != "peer_forbidden" {
		t.Fatalf("board credential on task.read: %d %s", r.status, r.body)
	}
	g.assertNoSecretLeak(t)
}

// TestTeamReadCarriesTheReviewGates: every state of the record, the key
// always present, not_set never none, a project not granted absent, and a
// stored record no set could store refusing the whole read.
func TestTeamReadCarriesTheReviewGates(t *testing.T) {
	g := newBoardRig(t)
	gatesOf := func() map[string]string {
		t.Helper()
		r := g.readAll(t, g.teamRegRig.read)
		var v struct {
			Teams []struct {
				Projects []struct {
					Project     string          `json:"project"`
					ReviewGates json.RawMessage `json:"review_gates"`
				} `json:"projects"`
			} `json:"teams"`
		}
		if r.status != 200 || json.Unmarshal(r.body, &v) != nil {
			t.Fatalf("team.read: %d %s", r.status, r.body)
		}
		out := map[string]string{}
		for _, tm := range v.Teams {
			for _, p := range tm.Projects {
				out[p.Project] = string(p.ReviewGates)
			}
		}
		return out
	}
	notSet := `{"status":"not_set","external_review":null,"external_reviewer":null}`
	got := gatesOf()
	for _, p := range []string{"alpha", "beta", "gamma"} {
		if got[p] != notSet {
			t.Fatalf("%s not set: %s", p, got[p])
		}
	}
	if _, ok := got["delta"]; ok {
		t.Fatalf("another peer's project is listed: %v", got)
	}
	put := func(project, b string) {
		t.Helper()
		if r := g.admin(t, "PUT", "/v1/projects/"+project+"/review-gates", b); r.status != 200 {
			t.Fatalf("set %s: %d %s", project, r.status, r.body)
		}
	}
	put("alpha", `{"external_review":"none"}`)
	if r := g.admin(t, "PUT", "/v1/projects/beta/repository", `{"kind":"github","url":"https://github.com/example/beta.git"}`); r.status != 200 {
		t.Fatalf("repository: %d %s", r.status, r.body)
	}
	put("beta", `{"external_review":"required","external_reviewer":"review-bot[bot]"}`)
	put("delta", `{"external_review":"none"}`)
	got = gatesOf()
	if got["alpha"] != `{"status":"set","external_review":"none","external_reviewer":null}` ||
		got["beta"] != `{"status":"set","external_review":"required","external_reviewer":"review-bot[bot]"}` ||
		got["gamma"] != notSet {
		t.Fatalf("set records: %v", got)
	}
	if _, ok := got["delta"]; ok {
		t.Fatalf("another peer's project is listed: %v", got)
	}
	// Cleared again: not_set, not none.
	if r := g.admin(t, "PUT", "/v1/projects/alpha/review-gates", `{"clear":true}`); r.status != 200 {
		t.Fatalf("clear: %d %s", r.status, r.body)
	}
	if got := gatesOf(); got["alpha"] != notSet {
		t.Fatalf("cleared: %s", got["alpha"])
	}
	// Another operation's credential does not read the record.
	if r := g.readAll(t, g.board); r.status != 403 || r.code() != "peer_forbidden" {
		t.Fatalf("board credential on team.read: %d %s", r.status, r.body)
	}
	// A record no set could store (required without a reviewer, written
	// as data no command writes) refuses the whole read: never a partial
	// or guessed answer.
	gamma, err := g.s.reg.OpenExisting("gamma")
	if err != nil {
		t.Fatal(err)
	}
	if err := gamma.SetMeta(reviewGatesMetaKey, `{"external_review":"required"}`); err != nil {
		t.Fatal(err)
	}
	if r := g.readAll(t, g.teamRegRig.read); r.status == 200 || strings.Contains(string(r.body), "review_gates") {
		t.Fatalf("a malformed record was answered: %d %s", r.status, r.body)
	}
	g.assertNoSecretLeak(t)
}

// TestStrictPeerReadsKeepTheirShape: released aicrewd decodes review.read's
// per-task answer and team.read's role holders strictly, so neither gains a
// key (the reservation read scope is held to its fixtures by sameShape).
func TestStrictPeerReadsKeepTheirShape(t *testing.T) {
	g := newRoleRig(t)
	if r := g.admin(t, "PUT", rolesPath(teamA)+"/"+g.bobID, `{"roles":["reviewer"]}`); r.status != 200 {
		t.Fatalf("assign: %d %s", r.status, r.body)
	}
	r := g.call(t, g.tls, "GET", "/v1/identity/peers/aicrew-example/team-reads/"+teamA+"/roles", g.read, v1, "", true)
	if r.status != 200 {
		t.Fatalf("holders: %d %s", r.status, r.body)
	}
	want := []string{".enabled", ".holders", ".holders[].role", ".holders[].since", ".holders[].source", ".holders[].user_id", ".holders[].user_name", ".team_id"}
	if got := jsonPaths(t, r.body); !slices.Equal(got, want) {
		t.Fatalf("role holders shape %v, want %v", got, want)
	}
}

func strp(s string) *string { return &s }

// TestManagedEditCannotCarryASize: the coordinator's managed edit replaces
// the content, which has no size; a size key inside it, in any letter
// case, is refused by the session decoder before any write.
func TestManagedEditCannotCarryASize(t *testing.T) {
	for _, k := range []string{"size", "Size", "SIZE"} {
		b := `{"coordinator_generation":1,"expected_revision":1,"reason":"r","content":{"title":"t","state":"READY","` + k + `":"XS"}}`
		r := httptest.NewRequest("POST", "/x", strings.NewReader(b))
		var req store.TeamManagedEditCommand
		if err := decodeSessionBody(httptest.NewRecorder(), r, &req); err == nil {
			t.Fatalf("a managed edit carried %s", k)
		}
	}
	// The same body without the size decodes: the refusal is the size's.
	r := httptest.NewRequest("POST", "/x", strings.NewReader(`{"coordinator_generation":1,"expected_revision":1,"reason":"r","content":{"title":"t","state":"READY"}}`))
	var req store.TeamManagedEditCommand
	if err := decodeSessionBody(httptest.NewRecorder(), r, &req); err != nil {
		t.Fatalf("a plain managed edit: %v", err)
	}
}

// The triage request schema's size is string-only, so its text must not
// promise a null (the handler reads one as absent, but a schema-validating
// client never sends it).
func TestOpenAPITriageSizeIsStringOnly(t *testing.T) {
	var spec map[string]any
	if err := json.Unmarshal(openAPISpec, &spec); err != nil {
		t.Fatal(err)
	}
	at := func(m any, keys ...string) any {
		for _, k := range keys {
			mm, ok := m.(map[string]any)
			if !ok {
				t.Fatalf("no %q on the way to the triage size", k)
			}
			m = mm[k]
		}
		return m
	}
	size, ok := at(spec, "paths", "/v1/tasks/{id}/triage", "post", "requestBody", "content", "application/json", "schema", "properties", "size").(map[string]any)
	if !ok {
		t.Fatal("the triage request schema has no size property")
	}
	assertStringOnlySize(t, size)
}

func assertStringOnlySize(t *testing.T, size map[string]any) {
	t.Helper()
	if size["type"] != "string" || size["nullable"] != nil {
		t.Fatalf("size type: %v nullable %v", size["type"], size["nullable"])
	}
	enum, _ := size["enum"].([]any)
	for _, v := range enum {
		if v == nil {
			t.Fatalf("size enum carries null: %v", enum)
		}
	}
	if d, _ := size["description"].(string); strings.Contains(strings.ToLower(d), "null") {
		t.Fatalf("size description promises null to a string-only schema: %q", d)
	}
}
