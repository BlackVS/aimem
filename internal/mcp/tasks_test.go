package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"aimem/internal/access"
	"aimem/internal/adapter"
	"aimem/internal/hubtest"
	"aimem/internal/ident"
	"aimem/internal/server"
	"aimem/internal/store"
	"aimem/internal/writingrule"
)

// hub is a real hub-mode surface (route table + /mcp behind the bearer
// gate) with an ordinary user token on project alpha, a read-only
// ordinary token, and the env admin token.
type hubFixture struct {
	h                  http.Handler
	reg                *store.Registry
	env, alice, reader string
	aliceID            string
	aliceTokenID       string
	// stranger is a user-scoped token of a user with no project grant.
	stranger string
	bobID    string // the stranger's user
}

func newHub(t *testing.T) *hubFixture {
	t.Helper()
	reg, err := store.NewRegistry(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { reg.Close() })
	for _, p := range []string{"alpha", "beta"} {
		db, err := reg.Open(p)
		if err != nil {
			t.Fatal(err)
		}
		if err := db.SetMeta(store.TasksMetaKey, "on"); err != nil { // the admin's decision, made here
			t.Fatal(err)
		}
	}
	srv := server.New(reg, slog.New(slog.NewTextHandler(new(strings.Builder), nil)))
	t.Cleanup(func() { srv.Close() })
	acc, err := access.Open(reg.Root())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { acc.Close() })
	alice, err := acc.CreateUser("admin", "Alice")
	if err != nil {
		t.Fatal(err)
	}
	instance, err := reg.ProjectAccessID("alpha")
	if err != nil {
		t.Fatal(err)
	}
	if err := acc.SetGrant("admin", instance, "user", alice.ID, true); err != nil {
		t.Fatal(err)
	}
	aliceToken, aliceSecret, err := acc.Issue("admin", alice.ID, "agent", instance, time.Now().Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	_, readerSecret, err := acc.Issue("admin", alice.ID, "reader", "", time.Now().Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	bob, err := acc.CreateUser("admin", "Bob")
	if err != nil {
		t.Fatal(err)
	}
	_, strangerSecret, err := acc.Issue("admin", bob.ID, "no-grants", "", time.Now().Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	// The legacy tools' local client points nowhere: nothing in these
	// tests may reach it.
	dead := &http.Client{Transport: http.NewFileTransport(http.Dir(t.TempDir()))}
	mcpHandler := NewHTTPHandler(dead, func(r *http.Request) (TaskCallFunc, bool) {
		call, only := srv.MCPPrincipal(r)
		if call == nil {
			return nil, only
		}
		return call, only
	})
	return &hubFixture{h: srv.TCPHandler("env-secret", map[string]http.Handler{"/mcp": mcpHandler}), reg: reg, env: "env-secret", alice: aliceSecret, reader: readerSecret, aliceID: alice.ID, aliceTokenID: aliceToken.ID, stranger: strangerSecret, bobID: bob.ID}
}

func TestMCPGenericTaskWriteRefusedDuringReservation(t *testing.T) {
	f := newHub(t)
	text, isErr := toolText(f.rpc(t, f.alice, "tools/call", map[string]any{"name": "create_task", "arguments": map[string]any{
		"project": "alpha", "title": "held work", "state": "READY", "idempotency_key": "held-create"}}))
	if isErr {
		t.Fatalf("create_task: %s", text)
	}
	var task struct {
		ID       string `json:"id"`
		Revision int64  `json:"revision"`
	}
	if err := json.Unmarshal([]byte(text), &task); err != nil || task.ID == "" || task.Revision != 1 {
		t.Fatalf("create result: %v %s", err, text)
	}
	db, err := f.reg.OpenExisting("alpha")
	if err != nil {
		t.Fatal(err)
	}
	_, err = db.ApplyTaskReservation(store.ReservationClaim, store.TaskReservationInput{TaskID: task.ID, ExpectedRevision: task.Revision,
		Holder: store.ReservationHolder{Mode: "standalone", Ref: "mcp-work"}}, store.TaskActor{Kind: "user", Name: "Alice", UserID: f.aliceID, TokenID: f.aliceTokenID}, testBinding(

		store.TaskActor{Kind: "user", Name: "Alice", UserID: f.aliceID, TokenID: f.aliceTokenID}), "held-claim", nil, allowReservation)

	if err != nil {
		t.Fatal(err)
	}
	text, isErr = toolText(f.rpc(t, f.alice, "tools/call", map[string]any{"name": "update_task", "arguments": map[string]any{
		"id": task.ID, "title": "bypass", "state": "DONE", "expected_revision": task.Revision, "idempotency_key": "held-update"}}))
	if !isErr || !strings.Contains(text, "active reservation") || strings.Contains(text, "mcp-work") {
		t.Fatalf("MCP generic write bypassed or leaked holder: %v %s", isErr, text)
	}
	// The hub's MCP names the holder's three listed tools, never the
	// command a client without a checkout cannot run.
	if !strings.Contains(text, "task_reservation_release or task_reservation_finalize") || strings.Contains(text, "aimem reservation") {
		t.Fatalf("the refusal's hint on the hub's MCP: %s", text)
	}
	text, isErr = toolText(f.rpc(t, f.alice, "tools/call", map[string]any{"name": "add_task_comment", "arguments": map[string]any{
		"id": task.ID, "body": "discussion", "idempotency_key": "held-comment"}}))
	if isErr {
		t.Fatalf("immutable comment refused: %s", text)
	}
	got, err := db.GetTask(task.ID)
	if err != nil || got.Revision != task.Revision || got.State != "READY" {
		t.Fatalf("held task changed: %+v, %v", got, err)
	}
}

func (f *hubFixture) rpc(t *testing.T, token, method string, params any) map[string]any {
	t.Helper()
	return f.rpcAt(t, "/mcp", token, method, params)
}

// rpcAt is rpc against the MCP URL target, which may carry the "tools"
// parameter.
func (f *hubFixture) rpcAt(t *testing.T, target, token, method string, params any) map[string]any {
	t.Helper()
	raw, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": method, "params": params})
	r := httptest.NewRequest("POST", target, strings.NewReader(string(raw)))
	r.Header.Set("Authorization", "Bearer "+token)
	w := httptest.NewRecorder()
	f.h.ServeHTTP(w, r)
	if w.Code != 200 {
		t.Fatalf("%s: HTTP %d %s", method, w.Code, w.Body)
	}
	var resp struct {
		Result map[string]any `json:"result"`
		Error  *rpcError      `json:"error"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode: %v %s", err, w.Body)
	}
	if resp.Error != nil {
		t.Fatalf("%s: rpc error %+v", method, resp.Error)
	}
	return resp.Result
}

// toolText returns the tool's text content and whether it was an error.
func toolText(res map[string]any) (string, bool) {
	content, _ := res["content"].([]any)
	if len(content) == 0 {
		return "", false
	}
	first, _ := content[0].(map[string]any)
	text, _ := first["text"].(string)
	isErr, _ := res["isError"].(bool)
	return text, isErr
}

func toolNames(res map[string]any) []string {
	var names []string
	for _, tl := range res["tools"].([]any) {
		names = append(names, tl.(map[string]any)["name"].(string))
	}
	return names
}

func TestRemoteMCPTaskToolsUseTheCallersAuthority(t *testing.T) {
	f := newHub(t)
	// An ordinary token sees task tools, the pilot's knowledge reads and the
	// public team guidance only, and hidden tools stay hidden when called by
	// name.
	names := toolNames(f.rpc(t, f.alice, "tools/list", nil))
	// my_roles is listed; the two taking tools only for a marked user.
	if len(names) != len(taskSetDefs(false, reservationHolderTools))+len(scopedKnowledgeToolDefs)+len(guidanceToolDefs)+1 {
		t.Fatalf("ordinary token tool list: %v", names)
	}
	// The URL's tools=teams adds the team protocol's 26 work tools; absent
	// is off, and an unknown value is refused, not ignored.
	if n := len(toolNames(f.rpcAt(t, "/mcp?tools=teams", f.alice, "tools/list", nil))); n != len(names)+26 {
		t.Fatalf("tasks-only with tools=teams: %d tools, want %d", n, len(names)+26)
	}
	for _, q := range []string{"?tools=team", "?tools=", "?tools=teams&tools=teams"} {
		raw, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/list"})
		r := httptest.NewRequest("POST", "/mcp"+q, strings.NewReader(string(raw)))
		r.Header.Set("Authorization", "Bearer "+f.alice)
		w := httptest.NewRecorder()
		f.h.ServeHTTP(w, r)
		if w.Code != 400 || !strings.Contains(w.Body.String(), `takes one value, \"teams\"`) {
			t.Fatalf("%s: HTTP %d %s", q, w.Code, w.Body)
		}
	}
	for _, n := range names {
		if !isTaskTool(n) && !isGuidanceTool(n) && !scopedKnowledgeTools[n] && !isRoleTool(n) {
			t.Fatalf("legacy tool %q exposed to an ordinary token", n)
		}
	}
	text, isErr := toolText(f.rpc(t, f.alice, "tools/call", map[string]any{"name": "remember", "arguments": map[string]any{"text": "x", "project": "alpha"}}))
	if !isErr || !strings.Contains(text, "task tools and the project knowledge reads only") {
		t.Fatalf("hidden tool by name: %q %v", text, isErr)
	}
	// The admin sees everything.
	if n := len(toolNames(f.rpc(t, f.env, "tools/list", nil))); n != len(toolDefs)+len(taskSetDefs(false, nil))+len(guidanceToolDefs)+1 {
		t.Fatalf("admin tool list: %d", n)
	}

	// Lifecycle through MCP: create, read, update with CAS, comment, list.
	text, isErr = toolText(f.rpc(t, f.alice, "tools/call", map[string]any{"name": "create_task", "arguments": map[string]any{
		"project": "alpha", "title": "via mcp", "objective": "prove the boundary", "idempotency_key": "m1"}}))
	if isErr {
		t.Fatalf("create_task: %s", text)
	}
	var task struct {
		ID       string `json:"id"`
		Revision int64  `json:"revision"`
		Project  string `json:"project"`
		State    string `json:"state"`
	}
	if err := json.Unmarshal([]byte(text), &task); err != nil || task.Project != "alpha" || task.State != "BACKLOG" {
		t.Fatalf("create_task result: %v %s", err, text)
	}
	text, isErr = toolText(f.rpc(t, f.alice, "tools/call", map[string]any{"name": "create_task", "arguments": map[string]any{
		"project": "alpha", "title": "via mcp", "objective": "prove the boundary", "idempotency_key": "m1"}}))
	if isErr || !strings.Contains(text, task.ID) {
		t.Fatalf("create_task replay: %v %s", isErr, text)
	}
	text, isErr = toolText(f.rpc(t, f.alice, "tools/call", map[string]any{"name": "create_task", "arguments": map[string]any{
		"project": "beta", "title": "foreign", "idempotency_key": "m2"}}))
	// beta has no access identity, so no ordinary token reads it: the
	// unknown project's answer.
	if !isErr || !strings.Contains(text, "unknown project, or this token's user holds no grant on it") {
		t.Fatalf("alice on beta through MCP: %v %s", isErr, text)
	}
	text, isErr = toolText(f.rpc(t, f.alice, "tools/call", map[string]any{"name": "create_task", "arguments": map[string]any{
		"project": "alpha", "title": "no key"}}))
	if !isErr || !strings.Contains(text, "idempotency_key") {
		t.Fatalf("missing key: %v %s", isErr, text)
	}
	text, isErr = toolText(f.rpc(t, f.alice, "tools/call", map[string]any{"name": "update_task", "arguments": map[string]any{
		"id": task.ID, "title": "via mcp", "state": "IN_PROGRESS", "expected_revision": 1, "idempotency_key": "m3"}}))
	if isErr || !strings.Contains(text, `"revision": 2`) {
		t.Fatalf("update_task: %v %s", isErr, text)
	}
	text, isErr = toolText(f.rpc(t, f.alice, "tools/call", map[string]any{"name": "update_task", "arguments": map[string]any{
		"id": task.ID, "title": "stale", "state": "IN_PROGRESS", "expected_revision": 1, "idempotency_key": "m4"}}))
	if !isErr || !strings.Contains(text, "current:") || !strings.Contains(text, `"revision":2`) {
		t.Fatalf("stale update must hand back the current task: %v %s", isErr, text)
	}
	text, isErr = toolText(f.rpc(t, f.alice, "tools/call", map[string]any{"name": "add_task_comment", "arguments": map[string]any{
		"id": task.ID, "body": "looks **good**", "idempotency_key": "m5"}}))
	if isErr {
		t.Fatalf("add_task_comment: %s", text)
	}
	var comment struct {
		ID string `json:"id"`
	}
	json.Unmarshal([]byte(text), &comment)
	text, isErr = toolText(f.rpc(t, f.reader, "tools/call", map[string]any{"name": "get_task_comment", "arguments": map[string]any{
		"task_id": task.ID, "comment_id": comment.ID}}))
	if isErr || !strings.Contains(text, "looks **good**") {
		t.Fatalf("get_task_comment as reader: %v %s", isErr, text)
	}
	text, isErr = toolText(f.rpc(t, f.reader, "tools/call", map[string]any{"name": "add_task_comment", "arguments": map[string]any{
		"id": task.ID, "body": "nope", "idempotency_key": "m6"}}))
	if !isErr {
		t.Fatalf("read-only token commented: %s", text)
	}
	text, isErr = toolText(f.rpc(t, f.reader, "tools/call", map[string]any{"name": "list_tasks", "arguments": map[string]any{"project": "alpha", "state": "IN_PROGRESS"}}))
	if isErr || !strings.Contains(text, task.ID) {
		t.Fatalf("list_tasks: %v %s", isErr, text)
	}
	text, isErr = toolText(f.rpc(t, f.reader, "tools/call", map[string]any{"name": "search_tasks", "arguments": map[string]any{"project": "alpha", "query": "GOOD"}}))
	if isErr || !strings.Contains(text, task.ID) || !strings.Contains(text, `"matched": "comment"`) || !strings.Contains(text, "[good]") {
		t.Fatalf("search_tasks finds the comment: %v %s", isErr, text)
	}
	if text, isErr = toolText(f.rpc(t, f.reader, "tools/call", map[string]any{"name": "search_tasks", "arguments": map[string]any{"project": "alpha", "query": "good", "limit": 51}})); !isErr || !strings.Contains(text, "at most 50") {
		t.Fatalf("search_tasks over the cap: %v %s", isErr, text)
	}
	for _, args := range []map[string]any{{"project": "alpha"}, {"project": "alpha", "query": "  "}} {
		if text, isErr = toolText(f.rpc(t, f.reader, "tools/call", map[string]any{"name": "search_tasks", "arguments": args})); !isErr || !strings.Contains(text, "query is required") {
			t.Fatalf("search_tasks without words: %v %s", isErr, text)
		}
	}
	if text, isErr = toolText(f.rpc(t, f.reader, "tools/call", map[string]any{"name": "list_tasks", "arguments": map[string]any{"project": "alpha", "query": "good"}})); !isErr || !strings.Contains(text, "search_tasks") {
		t.Fatalf("list_tasks with a query: %v %s", isErr, text)
	}
	text, isErr = toolText(f.rpc(t, f.reader, "tools/call", map[string]any{"name": "get_task_history", "arguments": map[string]any{"id": task.ID, "limit": 1}}))
	if isErr || !strings.Contains(text, `"next_cursor": 1`) || !strings.Contains(text, `"kind": "user"`) || !strings.Contains(text, `"user_id": "`+f.aliceID+`"`) {
		t.Fatalf("get_task_history must page and carry alice's stamp: %v %s", isErr, text)
	}
	// The list filter takes the documented kind/id string; a numeric field
	// sent as a string is a tool error, not a protocol error.
	text, isErr = toolText(f.rpc(t, f.reader, "tools/call", map[string]any{"name": "list_tasks", "arguments": map[string]any{"project": "alpha", "assignee": map[string]string{"kind": "user", "id": f.aliceID}}}))
	if isErr || !strings.Contains(text, `"tasks": []`) {
		t.Fatalf("assignee filter: %v %s", isErr, text)
	}
	text, isErr = toolText(f.rpc(t, f.reader, "tools/call", map[string]any{"name": "list_tasks", "arguments": map[string]any{"project": "alpha", "limit": "20"}}))
	if !isErr || !strings.Contains(text, "arguments") {
		t.Fatalf("bad argument type must be a tool error: %v %s", isErr, text)
	}
	// Strict arguments: a misspelled field is an error, never a silent clear.
	text, isErr = toolText(f.rpc(t, f.alice, "tools/call", map[string]any{"name": "update_task", "arguments": map[string]any{
		"id": task.ID, "title": "via mcp", "state": "IN_PROGRESS", "expected_revision": 2, "idempotency_key": "m7", "next_actions": "typo"}}))
	if !isErr || !strings.Contains(text, "next_actions") {
		t.Fatalf("unknown argument must be refused: %v %s", isErr, text)
	}
	// Comment paging through the tool, cursor echoed as number or string.
	text, isErr = toolText(f.rpc(t, f.reader, "tools/call", map[string]any{"name": "list_task_comments", "arguments": map[string]any{"id": task.ID, "limit": 1}}))
	if isErr || !strings.Contains(text, "looks **good**") || strings.Contains(text, "next_cursor") {
		t.Fatalf("list_task_comments: %v %s", isErr, text)
	}
	// last: the N newest, newest first, and a cursor toward the older ones.
	for i, body := range []string{"second note", "third note"} {
		if text, isErr = toolText(f.rpc(t, f.alice, "tools/call", map[string]any{"name": "add_task_comment", "arguments": map[string]any{
			"id": task.ID, "body": body, "idempotency_key": fmt.Sprintf("m-last-%d", i)}})); isErr {
			t.Fatalf("add comment: %s", text)
		}
	}
	text, isErr = toolText(f.rpc(t, f.reader, "tools/call", map[string]any{"name": "list_task_comments", "arguments": map[string]any{"id": task.ID, "last": 2}}))
	var newest struct {
		Comments []struct {
			Body string `json:"body"`
		} `json:"comments"`
		Next int64 `json:"next_cursor"`
	}
	if isErr || json.Unmarshal([]byte(text), &newest) != nil || len(newest.Comments) != 2 || newest.Comments[0].Body != "third note" ||
		newest.Comments[1].Body != "second note" || newest.Next == 0 {
		t.Fatalf("last 2: %v %s", isErr, text)
	}
	text, isErr = toolText(f.rpc(t, f.reader, "tools/call", map[string]any{"name": "list_task_comments", "arguments": map[string]any{"id": task.ID, "last": 2, "after": newest.Next}}))
	if isErr || !strings.Contains(text, "looks **good**") || strings.Contains(text, "second note") || strings.Contains(text, "next_cursor") {
		t.Fatalf("older than the last 2: %v %s", isErr, text)
	}
	for _, args := range []map[string]any{{"id": task.ID, "last": 101}, {"id": task.ID, "last": -1}, {"id": task.ID, "last": 0},
		{"id": task.ID, "last": 2, "limit": 5}, {"id": task.ID, "last": 2, "limit": 0}} {
		if text, isErr = toolText(f.rpc(t, f.reader, "tools/call", map[string]any{"name": "list_task_comments", "arguments": args})); !isErr || !strings.Contains(text, "last is 1 to 100") {
			t.Fatalf("bad last %v: %v %s", args, isErr, text)
		}
	}
	text, isErr = toolText(f.rpc(t, f.reader, "tools/call", map[string]any{"name": "get_task_history", "arguments": map[string]any{"id": task.ID, "after": "1"}}))
	if isErr || !strings.Contains(text, `"revision": 2`) || strings.Contains(text, `"revision": 1`) {
		t.Fatalf("history after cursor as string: %v %s", isErr, text)
	}
	// Legacy tools still work for the admin path... except that their local
	// client points nowhere here, which is exactly the point: task tools
	// never touched it.
	text, isErr = toolText(f.rpc(t, f.env, "tools/call", map[string]any{"name": "get_task", "arguments": map[string]any{"id": task.ID}}))
	if isErr || !strings.Contains(text, `"via mcp"`) {
		t.Fatalf("admin get_task: %v %s", isErr, text)
	}
}

// The stdio facade resolves the project's hub from hub.json and presents
// that hub's task credential — never its checkpoint token; a missing
// hub or credential is an actionable error, never a fallback.
func TestTaskCallerForUsesHubTaskToken(t *testing.T) {
	var mu sync.Mutex
	var seen []string
	ts := hubtest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		seen = append(seen, r.Header.Get("Authorization"))
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"tasks":[]}`))
	}))
	defer ts.Close()
	root := t.TempDir()
	if err := adapter.SaveHubs(root, map[string]*adapter.HubConfig{
		"home": {URL: ts.URL, Pin: hubtest.Pin(ts), Token: "checkpoint-secret", TaskToken: "aimem_user_alice"},
		"bare": {URL: ts.URL, Pin: hubtest.Pin(ts), Token: "checkpoint-secret"},
	}, "home"); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	callFor := func(name string) (TaskCallFunc, error) {
		raw, _ := json.Marshal(map[string]string{"project": "alpha", "hub": name})
		if err := os.WriteFile(filepath.Join(dir, ".aimem.json"), raw, 0600); err != nil {
			t.Fatal(err)
		}
		return taskCallerIn(dir, root)
	}
	call, err := callFor("")
	if err != nil {
		t.Fatal(err)
	}
	if status, _, err := call(context.Background(), "GET", "/v1/projects/alpha/tasks", nil, nil); err != nil || status != 200 {
		t.Fatalf("call: %d %v", status, err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(seen) != 1 || seen[0] != "Bearer aimem_user_alice" {
		t.Fatalf("the hub must see the task credential, never the checkpoint token: %q", seen)
	}
	if _, err := callFor("bare"); err == nil || !strings.Contains(err.Error(), "aimem hub task-token bare") {
		t.Fatalf("hub without task credential: %v", err)
	}
	if _, err := callFor("work"); err == nil || !strings.Contains(err.Error(), `"work"`) {
		t.Fatalf("bound to an unconfigured hub: %v", err)
	}
	if _, err := taskCallerIn(dir, t.TempDir()); err == nil || !strings.Contains(err.Error(), "no hub configured") {
		t.Fatalf("no hub at all: %v", err)
	}
	if len(seen) != 1 {
		t.Fatalf("refusals must not call the hub: %q", seen)
	}
}

// The stdio facade's tool listing follows per-project enablement as seen
// at session start: disabled hides the task tools and refuses them by
// name; enabled and unknown list them (the hub is the authority for every
// write). The probe returns unknown for anything short of a definite
// answer, and a session that started enabled gets one restart notice when
// the hub later says disabled.
func TestFacadeTaskStateListing(t *testing.T) {
	list := func(s *srv) string {
		return string(s.handle(context.Background(), []byte(`{"jsonrpc":"2.0","id":1,"method":"tools/list","params":{}}`)))
	}
	for _, st := range []string{taskStateEnabled, taskStateUnknown, ""} {
		if out := list(&srv{project: "alpha", taskState: st}); !strings.Contains(out, `"list_tasks"`) {
			t.Fatalf("state %q must list the task tools: %s", st, out)
		}
	}
	off := &srv{project: "alpha", taskState: taskStateDisabled}
	if out := list(off); strings.Contains(out, `"list_tasks"`) || !strings.Contains(out, `"recall_memory"`) {
		t.Fatalf("disabled must hide the task tools only: %s", out)
	}
	resp := off.handle(context.Background(), []byte(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"list_tasks","arguments":{}}}`))
	if !strings.Contains(string(resp), "isError") || !strings.Contains(string(resp), "not enabled") {
		t.Fatalf("hidden tool called by name: %s", resp)
	}
	// A project's review gates are read with its tasks off: listed, and
	// served by name through the task credential.
	var gatesPath string
	off.taskSetup = func() (TaskCallFunc, error) {
		return func(_ context.Context, method, path string, _ map[string]string, _ []byte) (int, []byte, error) {
			gatesPath = method + " " + path
			return 200, []byte(`{"project":"alpha","status":"set","review_gates":{"external_review":"none"}}`), nil
		}, nil
	}
	if out := list(off); !strings.Contains(out, `"project_review_gates"`) || strings.Contains(out, `"project_repository"`) {
		t.Fatalf("disabled must list the review gates read alone of the task tools: %s", out)
	}
	resp = off.handle(context.Background(), []byte(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"project_review_gates","arguments":{}}}`))
	if strings.Contains(string(resp), "isError\":true") || strings.Contains(string(resp), "not enabled") || !strings.Contains(string(resp), "external_review") ||
		gatesPath != "GET /v1/projects/alpha/review-gates" {
		t.Fatalf("review gates with tasks off: %s (%s)", resp, gatesPath)
	}
	// The probe against a hub.
	var enabled atomic.Bool
	var say atomic.Int32 // 0: answer with tasks_enabled; 1: omit it (older hub); 2: 500
	ts := hubtest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// The project's read, and after a failed one the mark's read without a project.
		if r.URL.Path != "/v1/access/identity" || (r.URL.Query().Get("project") != "alpha" && r.URL.RawQuery != "") {
			t.Errorf("unexpected probe: %s %s", r.Method, r.URL)
		}
		switch say.Load() {
		case 1:
			w.Write([]byte(`{"name":"x","role":"user"}`))
		case 2:
			w.WriteHeader(500)
		default:
			fmt.Fprintf(w, `{"name":"x","role":"user","tasks_enabled":%v}`, enabled.Load())
		}
	}))
	defer ts.Close()
	root := t.TempDir()
	if err := adapter.SaveHubs(root, map[string]*adapter.HubConfig{"home": {URL: ts.URL, Pin: hubtest.Pin(ts), Token: "checkpoint", TaskToken: "aimem_user_alice"}}, "home"); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if got := probeTaskState(dir, root, "alpha"); got != taskStateDisabled {
		t.Fatalf("disabled hub: %q", got)
	}
	enabled.Store(true)
	if got := probeTaskState(dir, root, "alpha"); got != taskStateEnabled {
		t.Fatalf("enabled hub: %q", got)
	}
	say.Store(1)
	if got := probeTaskState(dir, root, "alpha"); got != taskStateUnknown {
		t.Fatalf("older hub: %q", got)
	}
	say.Store(2)
	if got := probeTaskState(dir, root, "alpha"); got != taskStateUnknown {
		t.Fatalf("failing hub: %q", got)
	}
	if got := probeTaskState(dir, t.TempDir(), "alpha"); got != taskStateUnknown {
		t.Fatalf("no credential: %q", got)
	}
	if got := probeTaskState(dir, root, ""); got != taskStateUnknown {
		t.Fatalf("no project: %q", got)
	}
	// Started enabled; the hub now refuses as disabled: one notice, once.
	refusing := hubCaller(httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(403)
		w.Write([]byte(`{"error":"tasks are not enabled for this project; an admin enables them"}`))
	})).URL, "aimem_user_alice", http.DefaultClient)
	on := &srv{project: "alpha", taskState: taskStateEnabled, tasks: refusing}
	first := string(on.handle(context.Background(), []byte(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"list_tasks","arguments":{}}}`)))
	second := string(on.handle(context.Background(), []byte(`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"list_tasks","arguments":{}}}`)))
	if !strings.Contains(first, "Restart the session") || strings.Contains(second, "Restart the session") {
		t.Fatalf("restart notice must appear exactly once:\n%s\n%s", first, second)
	}
}

// A project whose .aimem.json exists but cannot be parsed gets a refusal
// from the task tools, not a silent trip to the default hub with that
// hub's credential; the model sees why, and the fixed file works.
func TestTaskCallerRefusesUnreadableConfig(t *testing.T) {
	ts := hubtest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("hub must not be called for an unreadable config: %s %s", r.Method, r.URL.Path)
	}))
	defer ts.Close()
	root := t.TempDir()
	if err := adapter.SaveHubs(root, map[string]*adapter.HubConfig{"home": {URL: ts.URL, Pin: hubtest.Pin(ts), Token: "checkpoint", TaskToken: "aimem_user_alice"}}, "home"); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	cfg := filepath.Join(dir, ".aimem.json")
	if err := os.WriteFile(cfg, []byte(`{"hub": "work",`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := taskCallerIn(dir, root); !errors.Is(err, ident.ErrConfigUnreadable) {
		t.Fatalf("unreadable config: err=%v; want ErrConfigUnreadable", err)
	}
	s := &srv{project: "alpha", taskSetup: func() (TaskCallFunc, error) { return taskCallerIn(dir, root) }}
	resp := s.handle(context.Background(), []byte(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"list_tasks","arguments":{}}}`))
	if !strings.Contains(string(resp), "isError") || !strings.Contains(string(resp), "cannot be parsed") {
		t.Fatalf("the model must see the refusal: %s", resp)
	}
	if err := os.WriteFile(cfg, []byte(`{"hub": "home"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := taskCallerIn(dir, root); err != nil {
		t.Fatalf("fixed config: %v", err)
	}
}

func callTool(t *testing.T, s *srv, name string, args map[string]any) (string, bool) {
	t.Helper()
	raw, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/call", "params": map[string]any{"name": name, "arguments": args}})
	var resp struct {
		Result map[string]any `json:"result"`
	}
	if err := json.Unmarshal(s.handle(context.Background(), raw), &resp); err != nil {
		t.Fatal(err)
	}
	return toolText(resp.Result)
}

// A page larger than the old 1 MiB cap arrives intact; a body beyond the
// real cap is an error, never a truncated success; a malformed body is an
// error too.
func TestLocalTaskCallerLargePages(t *testing.T) {
	f := newHub(t)
	ts := hubtest.NewServer(f.h)
	defer ts.Close()
	root := t.TempDir()
	if err := adapter.SaveHubs(root, map[string]*adapter.HubConfig{"home": {URL: ts.URL, Pin: hubtest.Pin(ts), Token: "checkpoint", TaskToken: f.alice}}, "home"); err != nil {
		t.Fatal(err)
	}
	s := &srv{project: "alpha", taskSetup: func() (TaskCallFunc, error) { return taskCallerIn(root, root) }}
	text, isErr := callTool(t, s, "create_task", map[string]any{"title": "big", "idempotency_key": "big"})
	if isErr {
		t.Fatal(text)
	}
	var task struct {
		ID string `json:"id"`
	}
	json.Unmarshal([]byte(text), &task)
	body := strings.Repeat("The worker ran the tests. ", 30*1024/26) // readable, or the hub refuses it
	for i := range 40 {
		if text, isErr := callTool(t, s, "add_task_comment", map[string]any{"id": task.ID, "body": body, "idempotency_key": "c" + strconv.Itoa(i)}); isErr {
			t.Fatal(text)
		}
	}
	text, isErr = callTool(t, s, "list_task_comments", map[string]any{"id": task.ID, "limit": 40})
	if isErr {
		t.Fatalf("large page: %s", text)
	}
	var page struct {
		Comments []struct{ Body string } `json:"comments"`
	}
	if err := json.Unmarshal([]byte(text), &page); err != nil || len(page.Comments) != 40 || len(page.Comments[39].Body) != len(body) {
		t.Fatalf("large page must arrive intact: %v %d", err, len(page.Comments))
	}
	huge := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"tasks":["`))
		w.Write(bytes.Repeat([]byte("y"), maxTaskResponseBytes))
		w.Write([]byte(`"]}`))
	}))
	defer huge.Close()
	s2 := &srv{project: "alpha", tasks: hubCaller(huge.URL, "aimem_user_x", huge.Client())}
	if text, isErr := callTool(t, s2, "list_tasks", nil); !isErr || !strings.Contains(text, "exceeds") {
		t.Fatalf("oversized body must be an error: %v %s", isErr, text[:min(80, len(text))])
	}
	bad := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write([]byte(`{"tasks": [`)) }))
	defer bad.Close()
	s3 := &srv{project: "alpha", tasks: hubCaller(bad.URL, "aimem_user_x", bad.Client())}
	if text, isErr := callTool(t, s3, "list_tasks", nil); !isErr || !strings.Contains(text, "malformed") {
		t.Fatalf("malformed body must be an error: %v %s", isErr, text)
	}
}

// The stdio facade end to end against a real hub surface.
func TestLocalTaskCallerAgainstHub(t *testing.T) {
	f := newHub(t)
	ts := hubtest.NewServer(f.h)
	defer ts.Close()
	root := t.TempDir()
	if err := adapter.SaveHubs(root, map[string]*adapter.HubConfig{"home": {URL: ts.URL, Pin: hubtest.Pin(ts), Token: "checkpoint", TaskToken: f.alice}}, "home"); err != nil {
		t.Fatal(err)
	}
	s := &srv{project: "alpha", taskSetup: func() (TaskCallFunc, error) { return taskCallerIn(root, root) }}
	resp := s.handle(context.Background(), []byte(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"create_task","arguments":{"title":"from stdio","idempotency_key":"s1"}}}`))
	if !strings.Contains(string(resp), `\"project\": \"alpha\"`) || strings.Contains(string(resp), "isError") {
		t.Fatalf("stdio create: %s", resp)
	}
	// Wrong credential: the hub refuses, the model sees why.
	s2 := &srv{project: "alpha", taskSetup: func() (TaskCallFunc, error) {
		return hubCaller(ts.URL, "aimem_user_wrong", ts.Client()), nil
	}}
	resp = s2.handle(context.Background(), []byte(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"list_tasks","arguments":{}}}`))
	if !strings.Contains(string(resp), "isError") || !strings.Contains(string(resp), "HTTP 401") {
		t.Fatalf("wrong credential: %s", resp)
	}
	// No credential configured: actionable, and the setup error is not cached as success.
	root2 := t.TempDir()
	if err := adapter.SaveHubs(root2, map[string]*adapter.HubConfig{"home": {URL: ts.URL, Pin: hubtest.Pin(ts), Token: "checkpoint"}}, "home"); err != nil {
		t.Fatal(err)
	}
	s3 := &srv{project: "alpha", taskSetup: func() (TaskCallFunc, error) { return taskCallerIn(root2, root2) }}
	resp = s3.handle(context.Background(), []byte(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"get_task","arguments":{"id":"x"}}}`))
	if !strings.Contains(string(resp), "aimem hub task-token home") {
		t.Fatalf("missing credential: %s", resp)
	}
	// A facade with no task route at all (unit default) says so.
	s4 := &srv{project: "alpha"}
	resp = s4.handle(context.Background(), []byte(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"get_task","arguments":{"id":"x"}}}`))
	if !strings.Contains(string(resp), "not available") {
		t.Fatalf("no caller: %s", resp)
	}
}

func TestTaskToolDefsAreValidSchema(t *testing.T) {
	raw, err := json.Marshal(taskToolDefs)
	if err != nil {
		t.Fatal(err)
	}
	// The reference lists advertise the typed object with the kind enum,
	// never the strings the decoder refuses.
	wantKinds, _ := json.Marshal(store.TaskRefKinds)
	seen := 0
	for _, d := range taskToolDefs {
		props := d["inputSchema"].(map[string]any)["properties"].(map[string]any)
		for _, field := range []string{"candidate_refs", "evidence_refs"} {
			list, ok := props[field].(map[string]any)
			if !ok {
				continue
			}
			seen++
			items := list["items"].(map[string]any)
			req, _ := json.Marshal(items["required"])
			kinds, _ := json.Marshal(items["properties"].(map[string]any)["kind"].(map[string]any)["enum"])
			if items["type"] != "object" || string(req) != `["kind","ref"]` || string(kinds) != string(wantKinds) {
				t.Fatalf("%v.%s items: %v", d["name"], field, items)
			}
		}
	}
	if seen != 5 { // create_task and update_task, two lists each; team_submit evidence_refs
		t.Fatalf("reference lists in the tool schemas: %d", seen)
	}
	if strings.Contains(string(raw), `"required":null`) {
		t.Fatal("a null required list breaks strict MCP clients")
	}
	for _, d := range taskToolDefs {
		schema, ok := d["inputSchema"].(map[string]any)
		if !ok || schema["type"] != "object" {
			t.Fatalf("%v: inputSchema must be an object schema", d["name"])
		}
		props := schema["properties"].(map[string]any)
		if reqAny, present := schema["required"]; present {
			required, ok := reqAny.([]string)
			if !ok {
				t.Fatalf("%v: required must be []string, got %T", d["name"], reqAny)
			}
			for _, r := range required {
				if _, ok := props[r]; !ok {
					t.Fatalf("%v: required %q not in properties", d["name"], r)
				}
			}
		}
	}
}

// triage_task's size is string-only, so its text must not promise a null
// (the handler reads one as absent, but a schema-validating client never
// sends it).
func TestTriageTaskSizeIsStringOnly(t *testing.T) {
	for _, d := range taskToolDefs {
		if d["name"] != "triage_task" {
			continue
		}
		size, ok := d["inputSchema"].(map[string]any)["properties"].(map[string]any)["size"].(map[string]any)
		if !ok {
			t.Fatal("triage_task has no size property")
		}
		if size["type"] != "string" || size["nullable"] != nil {
			t.Fatalf("size type: %v nullable %v", size["type"], size["nullable"])
		}
		enum, _ := size["enum"].([]string)
		if len(enum) == 0 {
			t.Fatalf("size enum: %T %v", size["enum"], size["enum"])
		}
		if d, _ := size["description"].(string); strings.Contains(strings.ToLower(d), "null") {
			t.Fatalf("size description promises null to a string-only schema: %q", d)
		}
		return
	}
	t.Fatal("no triage_task tool")
}

func TestHubTaskTokenRoundTrips(t *testing.T) {
	root := t.TempDir()
	hubs := map[string]*adapter.HubConfig{"home": {URL: "https://hub.example", Token: "checkpoint", TaskToken: "aimem_user_abc"}}
	if err := adapter.SaveHubs(root, hubs, "home"); err != nil {
		t.Fatal(err)
	}
	got, def := adapter.LoadHubs(root)
	if def != "home" || got["home"].TaskToken != "aimem_user_abc" || got["home"].Token != "checkpoint" {
		t.Fatalf("task token lost: %+v", got["home"])
	}
}

// The epic tools are task tools: listed with them, hidden and refused
// with them, and dispatched to the project-scoped epic routes.
func TestEpicToolsDispatch(t *testing.T) {
	var got []string
	ts := hubtest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = append(got, r.Method+" "+r.URL.String())
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"epics":[]}`))
	}))
	defer ts.Close()
	s := &srv{project: "alpha", tasks: hubCaller(ts.URL, "aimem_user_alice", ts.Client())}
	for _, name := range []string{"list_epics", "get_epic", "create_epic", "update_epic"} {
		if !isTaskTool(name) {
			t.Fatalf("%s must be a task tool", name)
		}
	}
	calls := []string{
		`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"list_epics","arguments":{"include_retired":true}}}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"create_epic","arguments":{"title":"e","target":"v1","idempotency_key":"k1"}}}`,
	}
	for _, c := range calls {
		if resp := s.handle(context.Background(), []byte(c)); strings.Contains(string(resp), "isError") {
			t.Fatalf("call failed: %s", resp)
		}
	}
	if len(got) != 2 || got[0] != "GET /v1/projects/alpha/epics?include_retired=true" || got[1] != "POST /v1/projects/alpha/epics" {
		t.Fatalf("dispatched: %v", got)
	}
	off := &srv{project: "alpha", taskState: taskStateDisabled}
	if resp := off.handle(context.Background(), []byte(`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"list_epics","arguments":{}}}`)); !strings.Contains(string(resp), "not enabled") {
		t.Fatalf("epic tool by name with tasks off: %s", resp)
	}
}

// The tool arguments carry typed references through unchanged, and a
// string array is refused at the argument decoder with the reason.
func TestTypedReferencesInToolArgs(t *testing.T) {
	a, err := decodeTaskArgs(json.RawMessage(`{"title":"t","idempotency_key":"k","evidence_refs":[{"kind":"ci","ref":"https://example.com/runs/1","note":"green"}]}`))
	if err != nil || len(a.EvidenceRefs) != 1 || a.EvidenceRefs[0].Kind != "ci" || a.EvidenceRefs[0].Note != "green" {
		t.Fatalf("typed args: %+v %v", a, err)
	}
	body, err := a.content()
	if err != nil {
		t.Fatalf("content marshal: %v", err)
	}
	raw, _ := json.Marshal(body["evidence_refs"])
	var back []store.TaskRef
	if json.Unmarshal(raw, &back) != nil || len(back) != 1 || back[0] != (store.TaskRef{Kind: "ci", Ref: "https://example.com/runs/1", Note: "green"}) {
		t.Fatalf("evidence_refs through content(): %s", raw)
	}
	a, err = decodeTaskArgs(json.RawMessage(`{"title":"t","idempotency_key":"k","candidate_refs":[{"kind":"doc","ref":"DESIGN","scope":"other-project"}]}`))
	if err != nil {
		t.Fatalf("scoped doc ref: %v", err)
	}
	body, _ = a.content()
	raw, _ = json.Marshal(body["candidate_refs"])
	if json.Unmarshal(raw, &back) != nil || len(back) != 1 || back[0] != (store.TaskRef{Kind: "doc", Ref: "DESIGN", Scope: "other-project"}) {
		t.Fatalf("candidate_refs through content(): %s", raw)
	}
	if _, err := decodeTaskArgs(json.RawMessage(`{"title":"t","idempotency_key":"k","evidence_refs":["https://example.com/runs/1"]}`)); err == nil || !strings.Contains(err.Error(), "objects {kind, ref") {
		t.Fatalf("legacy strings in args: %v", err)
	}
	// A misspelled key inside a reference is an error, never a silent clear.
	if _, err := decodeTaskArgs(json.RawMessage(`{"title":"t","idempotency_key":"k","evidence_refs":[{"kind":"ci","ref":"https://example.com/runs/1","notes":"green"}]}`)); err == nil || !strings.Contains(err.Error(), "notes") {
		t.Fatalf("unknown key in a reference: %v", err)
	}
}

// triage_task sends only the fields named in the call, so an omitted
// next_action is kept rather than cleared, and every other field survives.
func TestMCPTriageTaskIsPartial(t *testing.T) {
	f := newHub(t)
	text, isErr := toolText(f.rpc(t, f.alice, "tools/call", map[string]any{"name": "create_task", "arguments": map[string]any{
		"project": "alpha", "title": "triage me", "state": "BACKLOG", "next_action": "assess", "epic": "",
		"candidate_refs": []any{map[string]any{"kind": "text", "ref": "kept"}}, "idempotency_key": "tri-create"}}))
	if isErr {
		t.Fatalf("create_task: %s", text)
	}
	var task struct {
		ID       string `json:"id"`
		Revision int64  `json:"revision"`
	}
	json.Unmarshal([]byte(text), &task)
	text, isErr = toolText(f.rpc(t, f.alice, "tools/call", map[string]any{"name": "triage_task", "arguments": map[string]any{
		"id": task.ID, "state": "READY", "expected_revision": task.Revision, "idempotency_key": "tri-1"}}))
	var got struct {
		State         string `json:"state"`
		NextAction    string `json:"next_action"`
		CandidateRefs []any  `json:"candidate_refs"`
	}
	if isErr || json.Unmarshal([]byte(text), &got) != nil || got.State != "READY" || got.NextAction != "assess" || len(got.CandidateRefs) != 1 {
		t.Fatalf("triage_task: %v %s", isErr, text)
	}
	text, isErr = toolText(f.rpc(t, f.alice, "tools/call", map[string]any{"name": "triage_task", "arguments": map[string]any{
		"id": task.ID, "state": "DONE", "expected_revision": task.Revision + 1, "idempotency_key": "tri-2"}}))
	if !isErr || !strings.Contains(text, "BACKLOG and READY") {
		t.Fatalf("triage to DONE: %v %s", isErr, text)
	}
}

// The typed size is set by triage_task alone: update_task and create_task
// refuse a size argument in any letter case, and an update that does not
// name it keeps it.
func TestMCPTaskSizeOnlyThroughTriage(t *testing.T) {
	f := newHub(t)
	call := func(name string, args map[string]any) (string, bool) {
		return toolText(f.rpc(t, f.alice, "tools/call", map[string]any{"name": name, "arguments": args}))
	}
	text, isErr := call("create_task", map[string]any{"project": "alpha", "title": "sized", "state": "BACKLOG", "idempotency_key": "sz-create"})
	if isErr {
		t.Fatalf("create_task: %s", text)
	}
	var task struct {
		ID       string `json:"id"`
		Revision int64  `json:"revision"`
		Size     string `json:"size"`
	}
	json.Unmarshal([]byte(text), &task)
	text, isErr = call("triage_task", map[string]any{"id": task.ID, "size": "S", "expected_revision": task.Revision, "idempotency_key": "sz-1"})
	if isErr || json.Unmarshal([]byte(text), &task) != nil || task.Size != "S" {
		t.Fatalf("triage size: %v %s", isErr, text)
	}
	for i, k := range []string{"size", "Size"} {
		text, isErr = call("update_task", map[string]any{"id": task.ID, "title": "sized", "state": "BACKLOG", k: "XS",
			"expected_revision": task.Revision, "idempotency_key": "sz-u" + strconv.Itoa(i)})
		if !isErr || !strings.Contains(text, "only by triage_task") {
			t.Fatalf("update_task with %s: %v %s", k, isErr, text)
		}
	}
	if text, isErr = call("create_task", map[string]any{"project": "alpha", "title": "x", "size": "XS", "idempotency_key": "sz-c2"}); !isErr {
		t.Fatalf("create_task with a size: %s", text)
	}
	text, isErr = call("update_task", map[string]any{"id": task.ID, "title": "renamed", "state": "BACKLOG", "expected_revision": task.Revision, "idempotency_key": "sz-u9"})
	task.Size = "" // an answer without the size must not read as the old one
	if isErr || json.Unmarshal([]byte(text), &task) != nil || task.Size != "S" {
		t.Fatalf("update kept the size: %v %s", isErr, text)
	}
	if text, isErr = call("triage_task", map[string]any{"id": task.ID, "size": "m", "expected_revision": task.Revision, "idempotency_key": "sz-bad"}); !isErr {
		t.Fatalf("a lowercase size: %s", text)
	}
	// null is the same as absent: a triage of the next action that carries
	// "size": null keeps the size.
	text, isErr = call("triage_task", map[string]any{"id": task.ID, "size": nil, "next_action": "go", "expected_revision": task.Revision, "idempotency_key": "sz-null"})
	task.Size = "" // an answer without the key must not read as the old size
	if isErr || json.Unmarshal([]byte(text), &task) != nil || task.Size != "S" || !strings.Contains(text, `"next_action": "go"`) {
		t.Fatalf("a null size with a next action kept the size: %v %s", isErr, text)
	}
	// A null next_action is the same as absent too: a size triage that
	// carries "next_action": null keeps the next action.
	text, isErr = call("triage_task", map[string]any{"id": task.ID, "size": "M", "next_action": nil, "expected_revision": task.Revision, "idempotency_key": "sz-na-null"})
	task.Size = ""
	if isErr || json.Unmarshal([]byte(text), &task) != nil || task.Size != "M" || !strings.Contains(text, `"next_action": "go"`) {
		t.Fatalf("a null next_action with a size kept the next action: %v %s", isErr, text)
	}
	if text, isErr = call("triage_task", map[string]any{"id": task.ID, "size": nil, "expected_revision": task.Revision, "idempotency_key": "sz-null-only"}); !isErr {
		t.Fatalf("a triage naming only a null size: %s", text)
	}
	text, isErr = call("triage_task", map[string]any{"id": task.ID, "size": "", "expected_revision": task.Revision, "idempotency_key": "sz-clear"})
	if isErr || strings.Contains(text, `"size"`) {
		t.Fatalf("clear: %v %s", isErr, text)
	}
}

// project_repository reads the project's repository under the caller's own
// grant: the granted user reads it, and a user without a grant is refused
// with the hub's answer.
func TestMCPProjectRepository(t *testing.T) {
	f := newHub(t)
	req := httptest.NewRequest("PUT", "/v1/projects/alpha/repository", strings.NewReader(`{"kind":"gitea","url":"https://forge.example.org:3000/team/alpha.git"}`))
	req.Header.Set("Authorization", "Bearer "+f.env)
	rec := httptest.NewRecorder()
	f.h.ServeHTTP(rec, req)
	if rec.Code != 200 {
		t.Fatalf("set the repository: %d %s", rec.Code, rec.Body)
	}
	text, isErr := toolText(f.rpc(t, f.alice, "tools/call", map[string]any{"name": "project_repository", "arguments": map[string]any{"project": "alpha"}}))
	if isErr || !strings.Contains(text, `"host": "forge.example.org:3000"`) || !strings.Contains(text, `"access": "write"`) {
		t.Fatalf("granted read: %v %s", isErr, text)
	}
	text, isErr = toolText(f.rpc(t, f.stranger, "tools/call", map[string]any{"name": "project_repository", "arguments": map[string]any{"project": "alpha"}}))
	if !isErr || strings.Contains(text, "forge.example.org") {
		t.Fatalf("read without a grant: %v %s", isErr, text)
	}
	text, isErr = toolText(f.rpc(t, f.alice, "tools/call", map[string]any{"name": "project_repository", "arguments": map[string]any{"project": "beta"}}))
	if !isErr {
		t.Fatalf("read of an ungranted project: %s", text)
	}
}

// project_review_gates reads the project's review gates under the caller's
// own grant: not set reads as not_set with its note, a set record reads as
// set, a user without a grant is refused, and the tool has no write.
func TestMCPProjectReviewGates(t *testing.T) {
	f := newHub(t)
	call := func(bearer string, args map[string]any) (string, bool) {
		return toolText(f.rpc(t, bearer, "tools/call", map[string]any{"name": "project_review_gates", "arguments": args}))
	}
	text, isErr := call(f.alice, map[string]any{"project": "alpha"})
	if isErr || !strings.Contains(text, `"status": "not_set"`) || !strings.Contains(text, "never read it as") || !strings.Contains(text, `"review_gates": null`) {
		t.Fatalf("not set: %v %s", isErr, text)
	}
	req := httptest.NewRequest("PUT", "/v1/projects/alpha/review-gates", strings.NewReader(`{"external_review":"none"}`))
	req.Header.Set("Authorization", "Bearer "+f.env)
	rec := httptest.NewRecorder()
	f.h.ServeHTTP(rec, req)
	if rec.Code != 200 {
		t.Fatalf("set the review gates: %d %s", rec.Code, rec.Body)
	}
	text, isErr = call(f.alice, map[string]any{"project": "alpha"})
	if isErr || !strings.Contains(text, `"status": "set"`) || !strings.Contains(text, `"external_review": "none"`) {
		t.Fatalf("granted read: %v %s", isErr, text)
	}
	text, isErr = call(f.stranger, map[string]any{"project": "alpha"})
	if !isErr || strings.Contains(text, "external_review") {
		t.Fatalf("read without a grant: %v %s", isErr, text)
	}
	if text, isErr = call(f.alice, map[string]any{"project": "beta"}); !isErr {
		t.Fatalf("read of an ungranted project: %s", text)
	}
	// The tool takes only the project: a value in the arguments is not a write.
	text, isErr = call(f.alice, map[string]any{"project": "alpha", "external_review": "required", "external_reviewer": "x"})
	if !isErr && !strings.Contains(text, `"external_review": "none"`) {
		t.Fatalf("arguments changed the record: %s", text)
	}
	text, _ = call(f.alice, map[string]any{"project": "alpha"})
	if !strings.Contains(text, `"external_review": "none"`) {
		t.Fatalf("the record changed through MCP: %s", text)
	}
	// The scope owners: not set, none named and named, each as the hub holds
	// it. A call with a list in its arguments is refused and changes nothing.
	list := func(args map[string]any) string {
		t.Helper()
		text, isErr := call(f.alice, args)
		var v struct {
			ScopeOwners struct {
				Status   string          `json:"status"`
				Accounts json.RawMessage `json:"accounts"`
			} `json:"scope_owners"`
		}
		if isErr || json.Unmarshal([]byte(text), &v) != nil {
			t.Fatalf("scope owners: %v %s", isErr, text)
		}
		return v.ScopeOwners.Status + " " + strings.Join(strings.Fields(string(v.ScopeOwners.Accounts)), "")
	}
	put := func(path, body string) {
		t.Helper()
		req := httptest.NewRequest("PUT", path, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+f.env)
		rec := httptest.NewRecorder()
		f.h.ServeHTTP(rec, req)
		if rec.Code != 200 {
			t.Fatalf("%s: %d %s", body, rec.Code, rec.Body)
		}
	}
	alpha := map[string]any{"project": "alpha"}
	if got := list(alpha); got != "not_set null" {
		t.Fatalf("not set: %s", got)
	}
	put("/v1/projects/alpha/repository", `{"kind":"github","url":"https://github.com/example/alpha.git"}`)
	for body, want := range map[string]string{`{"scope_owners":[]}`: "set []", `{"scope_owners":["alice","Bob"]}`: `set ["alice","Bob"]`} {
		put("/v1/projects/alpha/review-gates", body)
		if got := list(alpha); got != want {
			t.Fatalf("%s reads as %s", body, got)
		}
		for field, v := range map[string]any{"scope_owners": []string{"mallory"}, "clear_scope_owners": true} {
			if text, isErr := call(f.alice, map[string]any{"project": "alpha", field: v}); !isErr || !strings.Contains(text, `unknown field "`+field+`"`) {
				t.Fatalf("a call with %s: %v %s", field, isErr, text)
			}
		}
		if got := list(alpha); got != want {
			t.Fatalf("a refused call changed the list to %s", got)
		}
	}
}

// No tool of the server writes the review gates or the scope owners: no
// tool that calls the hub's project routes sends such a write, and none
// takes a list.
func TestNoToolWritesTheReviewGates(t *testing.T) {
	calls := 0
	record := func(_ context.Context, method, path string, _ map[string]string, _ []byte) (int, []byte, error) {
		calls++
		if method != http.MethodGet && strings.Contains(path, "review-gates") || strings.Contains(path, "/meta/") {
			t.Errorf("%s %s", method, path)
		}
		return 200, []byte(`{}`), nil
	}
	fields := map[string]any{"project": "alpha", "id": "01a17718-4ca9-7000-8000-000000000001", "title": "t", "state": "READY",
		"expected_revision": 1, "idempotency_key": "k", "body": "b"}
	args, _ := json.Marshal(fields)
	fields["scope_owners"] = []string{"mallory"}
	withList, _ := json.Marshal(fields)
	for _, name := range ToolNames() {
		if !isTaskTool(name) {
			continue
		}
		s := &srv{project: "alpha", tasks: record}
		s.taskTool(context.Background(), name, args)
		sent := calls
		if _, err := s.taskTool(context.Background(), name, withList); err == nil || calls != sent {
			t.Errorf("%s took a list of scope owners: %v", name, err)
		}
	}
	if calls < 10 {
		t.Fatalf("only %d requests were sent: the tools were not exercised", calls)
	}
}

// required_capability travels through create_task and update_task as a
// field of the content: set, read back, refused when malformed, and
// cleared by an update that omits it.
func TestMCPTaskRequiredCapability(t *testing.T) {
	f := newHub(t)
	call := func(name string, args map[string]any) (string, bool) {
		return toolText(f.rpc(t, f.alice, "tools/call", map[string]any{"name": name, "arguments": args}))
	}
	text, isErr := call("create_task", map[string]any{"project": "alpha", "title": "needs x", "state": "READY",
		"required_capability": "ops: network-x", "idempotency_key": "cap-c"})
	var task struct {
		ID                 string `json:"id"`
		Revision           int64  `json:"revision"`
		RequiredCapability string `json:"required_capability"`
	}
	if isErr || json.Unmarshal([]byte(text), &task) != nil || task.RequiredCapability != "ops: network-x" {
		t.Fatalf("create_task: %v %s", isErr, text)
	}
	text, isErr = call("get_task", map[string]any{"id": task.ID})
	var read struct {
		RequiredCapability string `json:"required_capability"`
	}
	if isErr || json.Unmarshal([]byte(text), &read) != nil || read.RequiredCapability != "ops: network-x" {
		t.Fatalf("get_task: %v %s", isErr, text)
	}
	if text, isErr = call("update_task", map[string]any{"id": task.ID, "title": "needs x", "state": "READY",
		"required_capability": "network-x", "expected_revision": task.Revision, "idempotency_key": "cap-bad"}); !isErr || !strings.Contains(text, "required_capability") {
		t.Fatalf("a malformed capability: %v %s", isErr, text)
	}
	if text, isErr = call("update_task", map[string]any{"id": task.ID, "title": "needs x", "state": "READY",
		"expected_revision": task.Revision, "idempotency_key": "cap-clear"}); isErr || strings.Contains(text, "required_capability") {
		t.Fatalf("an update without the field keeps it: %v %s", isErr, text)
	}
}

// The task tools refuse an http or insecure hub entry before anything is
// sent, and say so; the pinned https entry beside them works.
func TestTaskCallerRefusesAnUntrustedHubEntry(t *testing.T) {
	var hits atomic.Int32
	count := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.Write([]byte(`{"tasks":[]}`))
	})
	plain := httptest.NewServer(count)
	defer plain.Close()
	secure := hubtest.NewServer(count)
	defer secure.Close()
	root, dir := t.TempDir(), t.TempDir()
	if err := adapter.SaveHubs(root, map[string]*adapter.HubConfig{
		"plain":  {URL: plain.URL, Token: "checkpoint", TaskToken: "aimem_user_alice"},
		"loose":  {URL: secure.URL, Insecure: true, Token: "checkpoint", TaskToken: "aimem_user_alice"},
		"pinned": {URL: secure.URL, Pin: hubtest.Pin(secure), Token: "checkpoint", TaskToken: "aimem_user_alice"},
	}, "pinned"); err != nil {
		t.Fatal(err)
	}
	callFor := func(name string) (TaskCallFunc, error) {
		raw, _ := json.Marshal(map[string]string{"project": "alpha", "hub": name})
		if err := os.WriteFile(filepath.Join(dir, ".aimem.json"), raw, 0600); err != nil {
			t.Fatal(err)
		}
		return taskCallerIn(dir, root)
	}
	for _, name := range []string{"plain", "loose"} {
		_, err := callFor(name)
		if !errors.Is(err, adapter.ErrUntrustedHub) || !strings.Contains(err.Error(), "nothing was sent") || strings.Contains(err.Error(), "aimem_user_alice") {
			t.Fatalf("%s: %v", name, err)
		}
	}
	if hits.Load() != 0 {
		t.Fatalf("a refused entry received %d requests", hits.Load())
	}
	call, err := callFor("pinned")
	if err != nil {
		t.Fatal(err)
	}
	if status, _, err := call(context.Background(), "GET", "/v1/projects/alpha/tasks", nil, nil); err != nil || status != 200 || hits.Load() != 1 {
		t.Fatalf("pinned: %d %v, %d requests", status, err, hits.Load())
	}
}

// The hub's readability refusal reaches the agent whole: the tool result is
// the hub's error text, unchanged, for a comment, a create and an update.
func TestTaskToolsPassTheReadabilityRefusalThrough(t *testing.T) {
	f := newHub(t)
	ts := hubtest.NewServer(f.h)
	defer ts.Close()
	root := t.TempDir()
	if err := adapter.SaveHubs(root, map[string]*adapter.HubConfig{"home": {URL: ts.URL, Pin: hubtest.Pin(ts), Token: "checkpoint", TaskToken: f.alice}}, "home"); err != nil {
		t.Fatal(err)
	}
	s := &srv{project: "alpha", taskSetup: func() (TaskCallFunc, error) { return taskCallerIn(root, root) }}
	text, isErr := callTool(t, s, "create_task", map[string]any{"title": "Ship the fix", "idempotency_key": "ok"})
	if isErr {
		t.Fatal(text)
	}
	var task struct {
		ID string `json:"id"`
	}
	json.Unmarshal([]byte(text), &task)
	for _, c := range []struct {
		tool  string
		args  map[string]any
		field string
	}{
		{"add_task_comment", map[string]any{"id": task.ID, "body": "CI409 SUCCESS99s", "idempotency_key": "c1"}, "body"},
		{"create_task", map[string]any{"title": "Ship", "objective": "Checkpoint74files", "idempotency_key": "c2"}, "objective"},
		{"update_task", map[string]any{"id": task.ID, "title": "Ship the fix", "state": "BLOCKED", "blocker": "BLOCKEDr4", "expected_revision": 1, "idempotency_key": "c3"}, "blocker"},
	} {
		text, isErr := callTool(t, s, c.tool, c.args)
		want := "error: unreadable_text: " + c.field + ": the text is not readable prose ("
		if !isErr || !strings.HasPrefix(text, want) || !strings.Contains(text, writingrule.RuleSection) || !strings.Contains(text, "Decided by the filter alone. Next: Separate the words") {
			t.Errorf("%s: %v %q; want the hub's refusal verbatim", c.tool, isErr, text)
		}
	}
}

// A task call the hub refuses (HTTP 401) with the per-hub credential is an
// error that names the token from its record, the hub it is stored for and
// the step that replaces it; the secret appears nowhere.
func TestTaskCallerNamesARefusedHubCredential(t *testing.T) {
	ts := hubtest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "bearer authentication required", http.StatusUnauthorized)
	}))
	defer ts.Close()
	root, dir := t.TempDir(), t.TempDir()
	secret := "aimem_user_" + strings.Repeat("b", 64)
	if err := adapter.SaveHubs(root, map[string]*adapter.HubConfig{"home": {URL: ts.URL, Pin: hubtest.Pin(ts), Token: "checkpoint-secret", TaskToken: secret,
		TaskTokenMeta: &adapter.TokenMeta{Label: "laptop", Scope: "user", ExpiresAt: "2026-10-01T00:00:00Z"}}}, "home"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".aimem.json"), []byte(`{"project":"alpha"}`), 0600); err != nil {
		t.Fatal(err)
	}
	call, err := taskCallerIn(dir, root)
	if err != nil {
		t.Fatal(err)
	}
	status, _, err := call(context.Background(), "GET", "/v1/projects/alpha/tasks", nil, nil)
	if status != http.StatusUnauthorized || err == nil {
		t.Fatalf("refusal: %d %v", status, err)
	}
	for _, want := range []string{`task credential "laptop" (scope user, expires 2026-10-01T00:00:00Z) stored for hub home`, "aimem access token-issue-user", "aimem hub task-token home --token-file FILE"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("%q lacks %q", err, want)
		}
	}
	if strings.Contains(err.Error(), secret) {
		t.Fatalf("the refusal carries the secret: %v", err)
	}
}
