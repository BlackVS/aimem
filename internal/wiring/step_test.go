package wiring

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func stepFinding(t *testing.T, r Report) Finding {
	t.Helper()
	for _, f := range r.Findings {
		if strings.Contains(f.Detail, "Claude Code message step") {
			return f
		}
	}
	t.Fatalf("no step finding: %+v", r.Findings)
	return Finding{}
}

// The delivery after a tool call: one entry at PostToolBatch, after a
// person's own hooks there, also where one only mentions aimem's command; a
// second run changes no byte.
func TestStepEntry(t *testing.T) {
	withClaudeVersion(t, StepFloor)
	const lint = `{"hooks":[{"type":"command","command":"lint"}]}`
	const wrapped = `{"hooks":[{"type":"command","command":"audit 'aimem deliver'"}]}`
	for own, count := range map[string]int{"": 1, lint: 2, lint + "," + wrapped: 3} {
		dir := t.TempDir()
		path := filepath.Join(dir, ".claude", "settings.json")
		write(t, path, `{"hooks":{"PostToolBatch":[`+own+`]}}`)
		if f := stepFinding(t, Check(dir, Options{})); f.Level != "warn" || f.Repaired || !strings.HasSuffix(f.Detail, "step hook missing at PostToolBatch") {
			t.Fatalf("a report-only run: %+v", f)
		}
		if f := stepFinding(t, Check(dir, Options{Repair: true})); f.Level != "ok" || !f.Repaired || !strings.HasSuffix(f.Detail, "step hook added at PostToolBatch") {
			t.Fatalf("%+v", f)
		}
		first := read(t, path)
		var s struct {
			Hooks map[string][]struct {
				Hooks []map[string]any `json:"hooks"`
			} `json:"hooks"`
		}
		if err := json.Unmarshal([]byte(first), &s); err != nil {
			t.Fatal(err)
		}
		at := s.Hooks["PostToolBatch"]
		if len(at) != count {
			t.Fatalf("%d entries, want %d: %s", len(at), count, first)
		}
		if h := at[count-1].Hooks[0]; len(h) != 3 || h["type"] != "command" || h["command"] != guardedDeliverCommand || h["timeout"] != float64(5) {
			t.Fatalf("the entry: %v", h)
		}
		if strings.Contains(own, "lint") && at[0].Hooks[0]["command"] != "lint" {
			t.Fatalf("a person's hook moved: %s", first)
		}
		if len(s.Hooks["PostToolUse"]) != 0 {
			t.Fatal("an entry after each single call too")
		}
		if f := stepFinding(t, Check(dir, Options{Repair: true})); f.Level != "ok" || f.Repaired || read(t, path) != first {
			t.Fatalf("a second run: %+v", f)
		}
	}
}

// Below the version the event was observed on, or with none readable, the
// entry is not written and the report says why; the other hooks are.
func TestStepFloor(t *testing.T) {
	for _, c := range []struct {
		version, want string
		added         bool
	}{
		{"", "`claude` is not on PATH or its version cannot be read; the step was observed on Claude Code 2.1.358", false},
		{"2.1.357", "Claude Code 2.1.357 is older than 2.1.358, the version the step was observed on", false},
		{"2.0.999", "older than 2.1.358", false},
		{"2.1.358", "added at", true},
		{"2.1.1000", "added at", true},
		{"2.2", "added at", true},
	} {
		withClaudeVersion(t, c.version)
		dir := t.TempDir()
		f := stepFinding(t, Check(dir, Options{Repair: true}))
		if !strings.Contains(f.Detail, c.want) || f.Repaired != c.added || (f.Level == "warn") == c.added {
			t.Fatalf("%q: %+v", c.version, f)
		}
		b, err := os.ReadFile(filepath.Join(dir, ".claude", "settings.json"))
		if err != nil || strings.Contains(string(b), "PostToolBatch") != c.added || !strings.Contains(string(b), "UserPromptSubmit") {
			t.Fatalf("%q: %v %s", c.version, err, b)
		}
	}
	// An entry already there stays, whatever the version.
	withClaudeVersion(t, StepFloor)
	dir := t.TempDir()
	Check(dir, Options{Repair: true})
	withClaudeVersion(t, "2.1.300")
	if f := stepFinding(t, Check(dir, Options{Repair: true})); f.Level != "ok" || f.Repaired {
		t.Fatalf("with an older client later: %+v", f)
	}
}
