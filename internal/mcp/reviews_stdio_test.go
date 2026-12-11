package mcp

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
)

const reviewsStdioTeam = "0190a1b2-c3d4-7e5f-8a9b-0c1d2e3f4a5c"

// The review record tools on the stdio facade (01a263fc, the architect's
// decision (b)): a personal session lists them only when the hub answered
// holds_roles at its start, also for a project the hub does not know; by
// name they are served to every session, and the hub decides: a user
// without a role is refused the write and served the read its grant allows.
func TestStdioReviewToolsListedForARoleHolder(t *testing.T) {
	g := newReviewHolderRig(t)
	alice, bob := g.userToken(t, g.f.aliceID, "alice-user"), g.userToken(t, g.f.bobID, "bob-user")
	for _, c := range []struct {
		name, token, project string
		want                 bool
	}{
		{"holder", alice, "alpha", true},
		{"holder, a project the hub does not know", alice, "ghost", true},
		{"no role", bob, "alpha", false},
	} {
		if add, list := listsReviews(t, g.session(t, c.token, c.project)); add != c.want || list != c.want {
			t.Errorf("%s: add_task_review %v, list_task_reviews %v, want %v", c.name, add, list, c.want)
		}
	}

	holder, plain := g.session(t, alice, "alpha"), g.session(t, bob, "alpha")
	ctx := context.Background()
	text, err := holder.taskTool(ctx, "create_task", []byte(`{"title":"reviewed work","objective":"carry a record","idempotency_key":"rv-create"}`))
	if err != nil {
		t.Fatal(err)
	}
	var task struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal([]byte(text), &task); err != nil || task.ID == "" {
		t.Fatalf("create_task: %v %s", err, text)
	}
	args := func(key string) []byte {
		b, _ := json.Marshal(map[string]any{"id": task.ID, "pull_request": "https://forge.example/o/r/pull/7",
			"head": strings.Repeat("ab", 20), "verdict": "READY_FOR_HUMAN_MERGE", "level": "high", "body": "Reviewed.", "idempotency_key": key})
		return b
	}
	if text, err := holder.taskTool(ctx, addReviewTool, args("rv-1")); err != nil || !strings.Contains(text, `"team_id": "`+reviewsStdioTeam+`"`) {
		t.Fatalf("the holder's write: %v %s", err, text)
	}
	if _, err := plain.taskTool(ctx, addReviewTool, args("rv-2")); err == nil || !strings.Contains(err.Error(), "not_a_team_member") {
		t.Fatalf("a write by name without a role: %v", err)
	}
	text, err = plain.taskTool(ctx, listReviewsTool, []byte(`{"id":"`+task.ID+`"}`))
	if err != nil || strings.Count(text, `"task_sequence"`) != 1 {
		t.Fatalf("a read by name without a role: %v %s", err, text)
	}
}
