package mcp

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
)

// TestFeatureCheckAtDone moves tasks to DONE through update_task on a real
// hub and reads the notice: none while a confirmed task is open or for a
// task on no feature, the feature with its check and the evidence rule at
// its last confirmed task, and the goal notice at the last task of the last
// unfinished mandatory feature, naming the unfinished optional feature.
func TestFeatureCheckAtDone(t *testing.T) {
	f := newHub(t)
	n := 0
	must := func(tool string, args map[string]any) map[string]any {
		t.Helper()
		n++
		args["project"] = "alpha"
		args["idempotency_key"] = fmt.Sprintf("k%d", n)
		text, isErr := toolText(f.rpc(t, f.alice, "tools/call", map[string]any{"name": tool, "arguments": args}))
		var out map[string]any
		if isErr || json.Unmarshal([]byte(text), &out) != nil {
			t.Fatalf("%s %v: %s", tool, args, text)
		}
		return out
	}
	goal := must("create_epic", map[string]any{"title": "the goal"})["id"].(string)
	feature := func(title, mark string, pos int, check string) string {
		link := map[string]any{"goal": goal, "position": pos, "mark": mark}
		if mark == "mandatory" {
			link["ground"] = "check"
		}
		return must("create_task", map[string]any{"title": title, "epic": goal, "acceptance_criteria": check, "feature": link})["id"].(string)
	}
	task := func(title string) string {
		return must("create_task", map[string]any{"title": title, "epic": goal})["id"].(string)
	}
	confirm := func(feature string, tasks ...string) {
		for _, id := range tasks {
			rev := must("get_task", map[string]any{"id": feature})["revision"]
			must("confirm_feature_task", map[string]any{"id": feature, "task": id, "expected_revision": rev})
		}
	}
	done := func(id string, extra map[string]any) map[string]any {
		cur := must("get_task", map[string]any{"id": id})
		args := map[string]any{"id": id, "title": cur["title"], "state": "DONE", "expected_revision": cur["revision"], "epic": goal}
		for k, v := range extra {
			args[k] = v
		}
		return must("update_task", args)
	}
	fa := feature("[feature] A", "mandatory", 1, "A: the page shows the goal")
	fo := feature("[feature] O", "optional", 2, "O: nice to have")
	fb := feature("[feature] B", "mandatory", 3, "B: the command prints it")
	t1, t2, t3, to, t0 := task("a one"), task("a two"), task("b one"), task("o one"), task("on no feature")
	confirm(fa, t1, t2)
	confirm(fb, t3)
	confirm(fo, to)

	for _, id := range []string{t1, t0} {
		if got := done(id, nil); got["feature_check"] != nil || got["feature_check_note"] != nil {
			t.Fatalf("DONE of %s with no feature ready: %v", id, got)
		}
	}

	got := done(t2, nil)
	if got["state"] != "DONE" || got["id"] != t2 {
		t.Fatalf("the write's own answer changed: %v", got)
	}
	notice, _ := got["feature_check"].(map[string]any)
	ready, _ := notice["ready_to_close"].([]any)
	if len(ready) != 1 {
		t.Fatalf("A's last task: want one feature ready, got %v", got)
	}
	r := ready[0].(map[string]any)
	if r["id"] != fa || r["check"] != "A: the page shows the goal" || r["goal"] != goal || r["goal_notice"] != nil {
		t.Fatalf("A ready: %v", r)
	}
	if note, _ := notice["note"].(string); !strings.Contains(note, "evidence_refs") || !strings.Contains(note, "sets no feature DONE") {
		t.Fatalf("the note: %q", note)
	}
	if scope, _ := notice["scope"].(string); !strings.Contains(scope, "task's own project") {
		t.Fatalf("the scope: %q", scope)
	}

	// A goes DONE with its evidence; a feature's own DONE gets no check.
	if got := done(fa, map[string]any{"dependencies": []string{t1, t2}, "evidence_refs": []map[string]any{{"kind": "text", "ref": "checked"}}}); got["feature_check"] != nil || got["feature_check_note"] != nil {
		t.Fatalf("a feature's DONE: %v", got)
	}

	got = done(t3, nil)
	notice, _ = got["feature_check"].(map[string]any)
	ready, _ = notice["ready_to_close"].([]any)
	if len(ready) != 1 {
		t.Fatalf("B's last task: %v", got)
	}
	r = ready[0].(map[string]any)
	opt, _ := r["unfinished_optional"].([]any)
	if r["id"] != fb || r["goal_notice"] != featureCheckGoal || len(opt) != 1 || opt[0] != fo {
		t.Fatalf("B ready as the last mandatory feature: %v", r)
	}
}

// TestFeatureCheckFails leaves the write's answer as it was and adds one
// line when a read of the features fails or the project is over the bound.
func TestFeatureCheckFails(t *testing.T) {
	answer := `{"id": "T", "project": "alpha", "state": "DONE", "revision": 4}`
	failing := func(method, path string, body any, key string) (string, error) {
		return "", errors.New("HTTP 503")
	}
	var out map[string]any
	if err := json.Unmarshal([]byte(withFeatureCheck(failing, answer)), &out); err != nil {
		t.Fatal(err)
	}
	if out["id"] != "T" || out["state"] != "DONE" || out["revision"] != float64(4) {
		t.Fatalf("the write's result: %v", out)
	}
	if line, _ := out["feature_check_note"].(string); !strings.HasPrefix(line, "The feature check could not be made (HTTP 503)") {
		t.Fatalf("the line: %q", line)
	}

	many := func(method, path string, body any, key string) (string, error) {
		if !strings.Contains(path, "kind=feature") {
			return "", errors.New("read past the bound: " + path)
		}
		var rows []string
		for i := range featureCheckLimit + 1 {
			rows = append(rows, fmt.Sprintf(`{"id": "F%d", "state": "BACKLOG"}`, i))
		}
		return `{"tasks": [` + strings.Join(rows, ",") + `]}`, nil
	}
	out = nil
	if err := json.Unmarshal([]byte(withFeatureCheck(many, answer)), &out); err != nil {
		t.Fatal(err)
	}
	if line, _ := out["feature_check_note"].(string); !strings.Contains(line, fmt.Sprintf("more than %d open features", featureCheckLimit)) {
		t.Fatalf("over the bound: %v", out)
	}

	// A goal's features listing cut at the hub's limit is a read that
	// could not be made: the last mandatory feature may be past the cut.
	truncated := func(method, path string, body any, key string) (string, error) {
		switch {
		case strings.Contains(path, "kind=feature"):
			return `{"tasks": [{"id": "F1", "state": "BACKLOG"}]}`, nil
		case strings.HasSuffix(path, "/tasks/F1"):
			return `{"id": "F1", "dependencies": ["T"], "feature": {"goal": "G", "mark": "mandatory"}}`, nil
		default:
			return `{"features": [{"id": "F1", "state": "BACKLOG", "ready_to_close": true, "feature": {"mark": "mandatory"}}], "truncated": true}`, nil
		}
	}
	out = nil
	if err := json.Unmarshal([]byte(withFeatureCheck(truncated, answer)), &out); err != nil {
		t.Fatal(err)
	}
	if line, _ := out["feature_check_note"].(string); !strings.Contains(line, "more features than one read returns") || out["feature_check"] != nil {
		t.Fatalf("a truncated listing: %v", out)
	}

	// Not DONE, or a feature: the answer is returned as it came.
	for _, a := range []string{`{"id": "T", "project": "alpha", "state": "REVIEW"}`, `{"id": "T", "project": "alpha", "state": "DONE", "kind": "feature"}`} {
		if got := withFeatureCheck(failing, a); got != a {
			t.Fatalf("%s: %s", a, got)
		}
	}
}
