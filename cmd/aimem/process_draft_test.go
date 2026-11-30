package main

import (
	"bufio"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"aimem/internal/adapter"
	"aimem/internal/hubtest"
	"aimem/internal/procview"
	"aimem/internal/procview/procviewtest"
	"aimem/internal/taskcred"
)

// boundCheckout is a checkout of project alpha bound to the stand-in hub
// with a project-local task credential.
func boundCheckout(t *testing.T, h *procviewtest.Hub) (dir, state string) {
	t.Helper()
	hub := hubtest.NewServer(h)
	t.Cleanup(hub.Close)
	dir, state = t.TempDir(), t.TempDir()
	if err := adapter.SaveHubs(state, map[string]*adapter.HubConfig{"hub": {URL: hub.URL, Pin: hubtest.Pin(hub), Token: "checkpoint"}}, "hub"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".aimem.json"), []byte(`{"project":"alpha"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := taskcred.Set(context.Background(), dir, state, "aimem_user_"+strings.Repeat("f", 64)); err != nil {
		t.Fatal(err)
	}
	return dir, state
}

// numbersOf drops the time of the run, the one field two runs differ in.
func numbersOf(t *testing.T, raw string) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal([]byte(raw), &m); err != nil {
		t.Fatalf("not JSON: %v\n%s", err, raw)
	}
	delete(m, "generated_at")
	return m
}

// The MCP tool process_numbers, through the real `aimem mcp` server, and
// `aimem process draft --json` give equal numbers for the same goal and
// window: both run the one reader.
func TestProcessNumbersToolAndDraftAgree(t *testing.T) {
	dir, state := boundCheckout(t, procviewtest.Example())
	window := map[string]any{"goal": "goal", "since": "2026-12-01T09:00:00Z", "until": "2026-12-02T12:00:00Z"}

	var in strings.Builder
	in.WriteString(`{"jsonrpc":"2.0","id":0,"method":"tools/list"}` + "\n")
	for i, args := range []map[string]any{window, {"window": "x"}} {
		b, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": i + 1, "method": "tools/call",
			"params": map[string]any{"name": "process_numbers", "arguments": args}})
		in.Write(append(b, '\n'))
	}
	stdout, stderr, err := runAimem(t, dir, state, in.String(), "mcp")
	if err != nil {
		t.Fatalf("aimem mcp: %v\n%s", err, stderr)
	}
	results := map[int]map[string]any{}
	sc := bufio.NewScanner(strings.NewReader(stdout))
	sc.Buffer(make([]byte, 4<<20), 4<<20)
	for sc.Scan() {
		var msg struct {
			ID     int            `json:"id"`
			Result map[string]any `json:"result"`
		}
		if err := json.Unmarshal(sc.Bytes(), &msg); err != nil {
			t.Fatalf("not JSON-RPC: %q", sc.Text())
		}
		results[msg.ID] = msg.Result
	}
	var names []string
	for _, tl := range results[0]["tools"].([]any) {
		names = append(names, tl.(map[string]any)["name"].(string))
	}
	if !slices.Contains(names, "process_numbers") {
		t.Fatalf("process_numbers not listed in a bound checkout: %v", names)
	}
	text := func(id int) (string, bool) {
		content, _ := results[id]["content"].([]any)
		if len(content) == 0 {
			t.Fatalf("call %d: no content: %v", id, results[id])
		}
		isErr, _ := results[id]["isError"].(bool)
		return content[0].(map[string]any)["text"].(string), isErr
	}
	tool, isErr := text(1)
	if isErr {
		t.Fatalf("process_numbers: %s", tool)
	}
	if msg, isErr := text(2); !isErr || !strings.Contains(msg, `unknown field "window"`) {
		t.Errorf("an unknown argument: %v %q", isErr, msg)
	}

	draft, stderr, err := runAimem(t, dir, state, "", "process", "draft", "--json", "--goal", "goal",
		"--since", "2026-12-01T09:00:00Z", "--until", "2026-12-02T12:00:00Z")
	if err != nil {
		t.Fatalf("aimem process draft: %v\n%s", err, stderr)
	}
	a, b := numbersOf(t, tool), numbersOf(t, draft)
	if !reflect.DeepEqual(a, b) {
		t.Fatalf("the tool and the command disagree:\ntool:  %s\ndraft: %s", tool, draft)
	}
	if next, _ := a["next_task"].(map[string]any); next["id"] != "P3" {
		t.Errorf("next task %v, want P3: the numbers are the example's", a["next_task"])
	}

	// The text form carries the same numbers.
	md, stderr, err := runAimem(t, dir, state, "", "process", "draft", "--goal", "goal",
		"--since", "2026-12-01T09:00:00Z", "--until", "2026-12-02T12:00:00Z")
	if err != nil {
		t.Fatalf("aimem process draft: %v\n%s", err, stderr)
	}
	for _, want := range []string{
		"2. **The distance:** 2 of 3 mandatory features open",
		"the task the tiers give is P3 (path)",
		"taken urgent 0, path 2, next 0, support 0, undecided 0; closed urgent 0, path 2, next 0, support 1, undecided 1",
		"Support in 2026-W49: 2 DONE against 3 path DONE, 0.67 support per path task; the budget of one for three allows 1.00",
		"cancelled C1 (not counted)",
	} {
		if !strings.Contains(md, want) {
			t.Errorf("draft text lacks %q:\n%s", want, md)
		}
	}
}

// A read that fails fails the command: the read is named, no numbers are
// printed.
func TestProcessDraftFailsWhole(t *testing.T) {
	h := procviewtest.Example()
	h.Fail = "/v1/tasks/D3/history"
	dir, state := boundCheckout(t, h)
	stdout, stderr, err := runAimem(t, dir, state, "", "process", "draft", "--json", "--since", "2026-12-01T09:00:00Z", "--until", "2026-12-02T12:00:00Z")
	if err == nil || strings.TrimSpace(stdout) != "" || !strings.Contains(stderr, "read GET /v1/tasks/D3/history") || !strings.Contains(stderr, "no numbers were returned") {
		t.Fatalf("want a failure naming the read and no output; err %v\nstdout %q\nstderr %q", err, stdout, stderr)
	}
}

// Without an open goal the tool and the command still agree, and the draft
// says that no goal is open and lists the tasks in the plain order.
func TestProcessNumbersNoGoalAgree(t *testing.T) {
	h := procviewtest.Example()
	h.Epics = h.Epics[:1]
	dir, state := boundCheckout(t, h)
	args := map[string]any{"until": "2026-12-02T12:00:00Z"}
	b, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/call",
		"params": map[string]any{"name": "process_numbers", "arguments": args}})
	stdout, stderr, err := runAimem(t, dir, state, string(b)+"\n", "mcp")
	if err != nil {
		t.Fatalf("aimem mcp: %v\n%s", err, stderr)
	}
	var msg struct {
		Result struct {
			Content []struct {
				Text string `json:"text"`
			} `json:"content"`
			IsError bool `json:"isError"`
		} `json:"result"`
	}
	if err := json.Unmarshal([]byte(strings.TrimSpace(stdout)), &msg); err != nil || len(msg.Result.Content) == 0 || msg.Result.IsError {
		t.Fatalf("process_numbers: %v %s", err, stdout)
	}
	draft, stderr, err := runAimem(t, dir, state, "", "process", "draft", "--json", "--until", "2026-12-02T12:00:00Z")
	if err != nil {
		t.Fatalf("aimem process draft: %v\n%s", err, stderr)
	}
	a, d := numbersOf(t, msg.Result.Content[0].Text), numbersOf(t, draft)
	if !reflect.DeepEqual(a, d) {
		t.Fatalf("the tool and the command disagree:\ntool:  %s\ndraft: %s", msg.Result.Content[0].Text, draft)
	}
	if a["goal"] != nil || a["no_goal"] == "" {
		t.Errorf("goal %v no_goal %v", a["goal"], a["no_goal"])
	}
	md, stderr, err := runAimem(t, dir, state, "", "process", "draft", "--until", "2026-12-02T12:00:00Z")
	if err != nil {
		t.Fatalf("aimem process draft: %v\n%s", err, stderr)
	}
	for _, want := range []string{
		"1. **The goal:** no goal is open in this project",
		"2. **The distance:** not computed without a goal.",
		"the next task in the plain order is N1",
		"4. **The picks:** taken 1; closed 4 (no tiers without a goal).",
		"Open tasks in the plain order (12):",
	} {
		if !strings.Contains(md, want) {
			t.Errorf("draft text lacks %q:\n%s", want, md)
		}
	}
}

// The draft's distance line names the features ready to close and, once
// no mandatory feature is unfinished, the goal line with the optional
// features still to move, finish or cancel.
func TestDraftReadyAndGoalLine(t *testing.T) {
	n := &procview.Numbers{Goal: &procview.Goal{ID: "G", Title: "the goal"}, Distance: &procview.Distance{
		MandatoryTotal: 2, OptionalTotal: 1, OptionalOpenCount: 1,
		ReadyToClose: []procview.FeatureRef{{ID: "F3", State: "BACKLOG"}},
		GoalReady:    procview.GoalReadyLine, UnfinishedOptional: []procview.FeatureRef{{ID: "F3", State: "BACKLOG"}},
	}, NextNote: "none"}
	text := draftText(n)
	for _, want := range []string{"Ready to close, once their checks are read: F3.", procview.GoalReadyLine + "; unfinished optional features to move, finish or cancel first: F3 (BACKLOG)."} {
		if !strings.Contains(text, want) {
			t.Errorf("the draft lacks %q:\n%s", want, text)
		}
	}
	n.Distance.ReadyToClose, n.Distance.GoalReady, n.Distance.UnfinishedOptional = nil, "", nil
	if text := draftText(n); strings.Contains(text, "Ready to close") || strings.Contains(text, "goal ready") {
		t.Errorf("neither line without the marks:\n%s", text)
	}
}
