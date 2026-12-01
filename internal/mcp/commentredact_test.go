package mcp

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"aimem/internal/adapter"
	"aimem/internal/hubtest"
	"aimem/internal/taskcred"
)

// A comment the hub administrator redacted reads as redacted through both
// MCP facades, the hub's and the checkout-bound local one: the line in the
// body and `changed`, with the same id and sequence. The search finds no
// removed word, and neither facade lists a tool that changes a comment.
func TestRedactedCommentThroughBothFacades(t *testing.T) {
	f := newHub(t)
	call := func(token, tool string, args map[string]any) string {
		t.Helper()
		text, isErr := toolText(f.rpc(t, token, "tools/call", map[string]any{"name": tool, "arguments": args}))
		if isErr {
			t.Fatalf("%s: %s", tool, text)
		}
		return text
	}
	var task, comment struct {
		ID       string `json:"id"`
		Sequence int64  `json:"sequence"`
	}
	if err := json.Unmarshal([]byte(call(f.alice, "create_task", map[string]any{"project": "alpha", "title": "neutral", "idempotency_key": "t1"})), &task); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(call(f.alice, "add_task_comment", map[string]any{"id": task.ID, "body": "the snarkhollow figure", "idempotency_key": "c1"})), &comment); err != nil {
		t.Fatal(err)
	}
	if text := call(f.reader, "search_tasks", map[string]any{"project": "alpha", "query": "snarkhollow"}); !strings.Contains(text, task.ID) {
		t.Fatalf("the search does not find the word before the redaction: %s", text)
	}
	r := httptest.NewRequest("POST", "/v1/admin/comments/"+comment.ID+"/change", strings.NewReader(`{"form":"redacted"}`))
	r.Header.Set("Authorization", "Bearer "+f.env)
	w := httptest.NewRecorder()
	f.h.ServeHTTP(w, r)
	if w.Code != 200 {
		t.Fatalf("redact: %d %s", w.Code, w.Body)
	}

	redacted := func(where, text string) {
		t.Helper()
		var c struct {
			ID       string         `json:"id"`
			Sequence int64          `json:"sequence"`
			Body     string         `json:"body"`
			Changed  map[string]any `json:"changed"`
		}
		if err := json.Unmarshal([]byte(text), &c); err != nil {
			t.Fatalf("%s: %v %s", where, err, text)
		}
		if c.ID != comment.ID || c.Sequence != comment.Sequence || !strings.HasPrefix(c.Body, "[redacted by a hub administrator") || c.Changed["form"] != "redacted" {
			t.Fatalf("%s: %+v", where, c)
		}
	}
	redacted("the hub's facade", call(f.reader, "get_task_comment", map[string]any{"task_id": task.ID, "comment_id": comment.ID}))
	if text := call(f.reader, "list_task_comments", map[string]any{"id": task.ID}); strings.Contains(text, "snarkhollow") || !strings.Contains(text, "redacted by a hub administrator") {
		t.Fatalf("the hub's facade lists: %s", text)
	}
	if text := call(f.reader, "search_tasks", map[string]any{"project": "alpha", "query": "snarkhollow"}); strings.Contains(text, task.ID) {
		t.Fatalf("the search finds a removed word: %s", text)
	}

	// The checkout-bound facade reads the same comment through its own
	// project credential.
	ts := hubtest.NewServer(f.h)
	defer ts.Close()
	root, dir := t.TempDir(), t.TempDir()
	if err := adapter.SaveHubs(root, map[string]*adapter.HubConfig{"main": {URL: ts.URL, Pin: hubtest.Pin(ts), Token: f.env}}, "main"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".aimem.json"), []byte(`{"project":"alpha","hub":"main"}`), 0600); err != nil {
		t.Fatal(err)
	}
	if err := taskcred.Set(context.Background(), dir, root, f.alice); err != nil {
		t.Fatal(err)
	}
	local := &srv{project: "alpha", taskSetup: func() (TaskCallFunc, error) { return taskCallerIn(dir, root) }}
	raw, _ := json.Marshal(map[string]any{"task_id": task.ID, "comment_id": comment.ID})
	text, err := local.taskTool(context.Background(), "get_task_comment", raw)
	if err != nil {
		t.Fatal(err)
	}
	redacted("the local facade", text)

	// No tool of either facade changes a comment.
	for _, defs := range [][]map[string]any{taskToolDefs} {
		for _, d := range defs {
			if name := d["name"].(string); strings.Contains(name, "comment") && name != "add_task_comment" && name != "get_task_comment" && name != "list_task_comments" {
				t.Fatalf("a comment tool beyond the three: %s", name)
			}
		}
	}
	list, _ := json.Marshal(f.rpc(t, f.alice, "tools/list", map[string]any{}))
	for _, word := range []string{"redact", "admin/comments", "change_task_comment"} {
		if strings.Contains(string(list), word) {
			t.Fatalf("the hub's facade lists %q", word)
		}
	}
}
