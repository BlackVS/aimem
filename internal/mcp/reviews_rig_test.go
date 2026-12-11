package mcp

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"aimem/internal/access"
	"aimem/internal/adapter"
	"aimem/internal/hubtest"
	"aimem/internal/store"
	"aimem/internal/taskcred"
)

// reviewHolderRig is a real hub over TLS where Alice holds a reviewer role
// in a team granted alpha, and Bob holds none and reads alpha.
type reviewHolderRig struct {
	f        *hubFixture
	acc      *access.Store
	ts       *httptest.Server
	instance string
}

func newReviewHolderRig(t *testing.T) *reviewHolderRig {
	t.Helper()
	f := newHub(t)
	acc, err := access.Open(f.reg.Root())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { acc.Close() })
	hub, err := acc.HubID()
	if err != nil {
		t.Fatal(err)
	}
	if err := acc.RegisterIdentityPeer("admin", access.IdentityPeer{ServiceID: "aicrew-example", HubID: hub,
		Endpoint: "https://aicrew.example/v1/crew/introspect", TLSMode: "ca_dns", TLSValue: "aicrew.example"}); err != nil {
		t.Fatal(err)
	}
	profile, err := acc.CreateTeamProfile("admin", "aicrew-example", reviewsStdioTeam)
	if err != nil {
		t.Fatal(err)
	}
	instance, err := f.reg.ProjectAccessID("alpha")
	if err != nil {
		t.Fatal(err)
	}
	if err := acc.SetTeamGrant("admin", instance, profile.ID, true); err != nil {
		t.Fatal(err)
	}
	if _, err := acc.SetTeamRoles("admin", "aicrew-example", reviewsStdioTeam, f.aliceID, []string{"reviewer"}); err != nil {
		t.Fatal(err)
	}
	if _, err := acc.SetGrantAccess("admin", instance, "user", f.bobID, access.GrantRead); err != nil {
		t.Fatal(err)
	}
	ts := hubtest.NewServer(f.h)
	t.Cleanup(ts.Close)
	return &reviewHolderRig{f: f, acc: acc, ts: ts, instance: instance}
}

func (g *reviewHolderRig) userToken(t *testing.T, userID, label string) string {
	t.Helper()
	_, secret, err := g.acc.IssueScoped("admin", userID, label, access.ScopeUser, "", time.Now().Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	return secret
}

// session is a checkout of PROJECT whose task calls carry TOKEN as the
// hub's task token, probed at its start as the stdio facade is.
func (g *reviewHolderRig) session(t *testing.T, token, project string) *srv {
	t.Helper()
	root, dir := g.checkout(t, project, token)
	return g.started(dir, root, project)
}

func (g *reviewHolderRig) checkout(t *testing.T, project, taskToken string) (root, dir string) {
	t.Helper()
	root, dir = t.TempDir(), t.TempDir()
	if err := adapter.SaveHubs(root, map[string]*adapter.HubConfig{"home": {URL: g.ts.URL, Pin: hubtest.Pin(g.ts), Token: g.f.env, TaskToken: taskToken}}, "home"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".aimem.json"), []byte(`{"project":"`+project+`","hub":"home"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	return root, dir
}

func (g *reviewHolderRig) started(dir, root, project string) *srv {
	state, facts := probeStart(dir, root, project)
	return &srv{project: project, taskSetup: func() (TaskCallFunc, error) { return taskCallerIn(dir, root) },
		taskState: state, mayTake: &facts.may, holdsRoles: &facts.holds, local: &localCheckout{dir: dir, root: root}}
}

// listsReviews reports which of the two review tools S lists.
func listsReviews(t *testing.T, s *srv) (add, list bool) {
	t.Helper()
	for _, raw := range listedTools(t, s) {
		var d struct {
			Name string `json:"name"`
		}
		if err := json.Unmarshal(raw, &d); err != nil {
			t.Fatal(err)
		}
		add = add || d.Name == addReviewTool
		list = list || d.Name == listReviewsTool
	}
	return add, list
}

// newTask creates a task in alpha through S and answers its id.
func newTask(t *testing.T, s *srv, key string) string {
	t.Helper()
	text, err := s.taskTool(context.Background(), "create_task", []byte(`{"title":"reviewed work","objective":"carry records","idempotency_key":"`+key+`"}`))
	if err != nil {
		t.Fatal(err)
	}
	var task struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal([]byte(text), &task); err != nil || task.ID == "" {
		t.Fatalf("create_task: %v %s", err, text)
	}
	return task.ID
}

// The finding of return 1: a role holder whose project-local credential's
// grant was reduced to read still sees both tools at the session's start.
// The start's identity read makes no write check; the task tools' check
// stays (a write tool is refused by the facade before the hub).
func TestStdioReviewToolsForAHolderWithAReadLocalCredential(t *testing.T) {
	g := newReviewHolderRig(t)
	// Her project token for alpha is set while her grant is write, then
	// the grant is reduced to read and the session starts again.
	root, dir := g.checkout(t, "alpha", "")
	if err := taskcred.Set(context.Background(), dir, root, g.f.alice); err != nil {
		t.Fatal(err)
	}
	if s := g.started(dir, root, "alpha"); !*s.holdsRoles {
		t.Fatal("holds_roles with a write grant: false")
	}
	if _, err := g.acc.SetGrantAccess("admin", g.instance, "user", g.f.aliceID, access.GrantRead); err != nil {
		t.Fatal(err)
	}
	s := g.started(dir, root, "alpha")
	if add, list := listsReviews(t, s); !add || !list {
		t.Fatalf("a holder with a read local credential: add_task_review %v, list_task_reviews %v", add, list)
	}
	if _, err := s.taskTool(context.Background(), "create_task", []byte(`{"title":"t","idempotency_key":"ro"}`)); err == nil {
		t.Fatal("a task write with a read local credential passed the facade's check")
	}
}

// A checkout whose project keeps tasks off serves the review tools by name
// to the hub, which decides per task: a task of alpha is read and written
// from a checkout of beta, and the holder sees the tools listed there.
func TestStdioReviewToolsFromADisabledCheckout(t *testing.T) {
	g := newReviewHolderRig(t)
	beta, err := g.f.reg.Open("beta")
	if err != nil {
		t.Fatal(err)
	}
	if err := beta.SetMeta(store.TasksMetaKey, "off"); err != nil {
		t.Fatal(err)
	}
	betaInstance, err := g.f.reg.ProjectAccessID("beta")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := g.acc.SetGrantAccess("admin", betaInstance, "user", g.f.aliceID, access.GrantRead); err != nil {
		t.Fatal(err)
	}
	alice := g.userToken(t, g.f.aliceID, "alice-user")
	id := newTask(t, g.session(t, alice, "alpha"), "rv-off")
	s := g.session(t, alice, "beta")
	if s.taskState != taskStateDisabled {
		t.Fatalf("beta's checkout: %s", s.taskState)
	}
	if add, list := listsReviews(t, s); !add || !list {
		t.Fatalf("a holder in a disabled checkout: add_task_review %v, list_task_reviews %v", add, list)
	}
	text, isErr := callTool(t, s, addReviewTool, map[string]any{"id": id, "pull_request": "https://forge.example/o/r/pull/7",
		"head": strings.Repeat("ab", 20), "verdict": "READY_FOR_HUMAN_MERGE", "level": "high", "body": "Reviewed.", "idempotency_key": "rv-off-1"})
	if isErr || !strings.Contains(text, `"project": "alpha"`) {
		t.Fatalf("a write by name from a disabled checkout: %s", text)
	}
	if text, isErr := callTool(t, s, listReviewsTool, map[string]any{"id": id}); isErr || strings.Count(text, `"task_sequence"`) != 1 {
		t.Fatalf("a read by name from a disabled checkout: %s", text)
	}
	// Another task tool by name stays refused there.
	if text, isErr := callTool(t, s, "get_task", map[string]any{"id": id}); !isErr || !strings.Contains(text, "tasks are not enabled") {
		t.Fatalf("get_task from a disabled checkout: %v %s", isErr, text)
	}
}

// The records' bounds on the wire, through the client's own caller and its
// 32 MiB response bound. The body classes that grow: with HTML escaping
// off, <, > and & take one byte; ", \, \n, \r and \t take two; U+2028 and
// U+2029 take six for their three; the store refuses every other control
// character and invalid UTF-8. So a body grows at most twofold.
//   - The largest write: a 64 KiB body of '>' (sixfold under the default
//     encoder, 384 KiB, past the hub's 256 KiB request bound) and one of
//     '\' (the twofold worst case, 128 KiB) are both stored.
//   - The largest list: 200 records, the task's most, each with every
//     field at its bound in a twofold class, read whole in one answer.
func TestReviewRecordsAtTheirWireBounds(t *testing.T) {
	if testing.Short() {
		t.Skip("writes 200 records of 64 KiB")
	}
	g := newReviewHolderRig(t)
	s := g.session(t, g.userToken(t, g.f.aliceID, "alice-user"), "alpha")
	id := newTask(t, s, "rv-big")
	write := func(key string, over map[string]any) string {
		t.Helper()
		args := map[string]any{"id": id, "pull_request": "https://forge.example/o/r/pull/7", "head": strings.Repeat("ab", 20),
			"verdict": "READY_FOR_HUMAN_MERGE", "level": "high", "idempotency_key": key}
		for k, v := range over {
			args[k] = v
		}
		raw, _ := json.Marshal(args)
		text, err := s.taskTool(context.Background(), addReviewTool, raw)
		if err != nil {
			t.Fatalf("write %s: %v", key, err)
		}
		return text
	}
	const max = store.MaxTaskReviewBodyBytes
	write("gt", map[string]any{"body": strings.Repeat(">", max)})
	// U+2028 is three bytes: 21845 of them and one '\' fill the 64 KiB.
	write("sep", map[string]any{"body": strings.Repeat(" ", max/3) + `\`})
	largest := map[string]any{
		"pull_request": "https://forge.example/o/r/pull/" + strings.Repeat(`\`, 512-len("https://forge.example/o/r/pull/")),
		"attempt_id":   strings.Repeat(`"`, 128),
		"owner_risk":   "OWNER-RISK:" + strings.Repeat(`\`, 512-len("OWNER-RISK:")),
		"body":         strings.Repeat(`\`, max),
	}
	for i := 3; i <= store.MaxTaskReviews; i++ {
		write("big-"+itoa(i), largest)
	}
	call, err := s.taskSetup()
	if err != nil {
		t.Fatal(err)
	}
	status, resp, err := call(context.Background(), "GET", "/v1/tasks/"+id+"/reviews", nil, nil)
	if err != nil || status != 200 {
		t.Fatalf("the list of %d records: %d %v", store.MaxTaskReviews, status, err)
	}
	t.Logf("the list of %d records: %d bytes, the client reads %d", store.MaxTaskReviews, len(resp), maxTaskResponseBytes)
	if n := strings.Count(string(resp), `"task_sequence"`); n != store.MaxTaskReviews {
		t.Fatalf("the list holds %d records", n)
	}
	text, err := s.taskTool(context.Background(), listReviewsTool, []byte(`{"id":"`+id+`"}`))
	if err != nil || strings.Count(text, `"task_sequence"`) != store.MaxTaskReviews {
		t.Fatalf("list_task_reviews of %d records: %v", store.MaxTaskReviews, err)
	}
}

func itoa(i int) string { b, _ := json.Marshal(i); return string(b) }
