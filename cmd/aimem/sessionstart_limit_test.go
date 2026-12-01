package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"aimem/internal/process"
)

// The session-start text and the client's limit (task 01a231cf-e2cc): a
// client keeps only a preview of a longer text, so the text stays within
// sessionStartLimit, and the head that points at the process comes first.

func limitTestSet() *process.Set {
	return &process.Set{Ref: process.Ref{Name: "aimem v9.9.9", Commit: strings.Repeat("ab", 20), Manifest: "processes/aimem/manifest.json"}}
}

// filled returns lines of the given marker up to exactly n bytes, the last
// line being last.
func filled(marker, last string, n int) string {
	var b strings.Builder
	line := marker + " " + strings.Repeat("x", 60) + "\n"
	for b.Len()+len(line)+len(last)+1 <= n {
		b.WriteString(line)
	}
	b.WriteString(strings.Repeat("y", n-b.Len()-len(last)-1))
	b.WriteString(last + "\n")
	return b.String()
}

// head is the text a client shows of a longer one: its first
// sessionHeadLimit characters.
func headOf(s string) string {
	r := []rune(s)
	return string(r[:min(len(r), sessionHeadLimit)])
}

func TestSessionStartFullBudgetPointerForm(t *testing.T) {
	set := limitTestSet()
	proc := filled("PROCESS-LINE", "PROCESS-LAST", process.DefaultBudgetBytes)
	handoff := filled("HANDOFF-LINE", "HANDOFF-LAST", handoffInjectLimit)
	if len(proc) != process.DefaultBudgetBytes || len(handoff) != handoffInjectLimit {
		t.Fatalf("fixture sizes %d %d", len(proc), len(handoff))
	}
	out := sessionParts{handoffPath: "docs/SESSION-STATE.md", handoff: handoff, hasHandoff: true,
		process: proc, set: set, unit: true, tail: writingNotice + environmentNotice}.context()
	if n := contextChars(out); n > sessionStartLimit {
		t.Fatalf("session-start text is %d characters, over the limit of %d", n, sessionStartLimit)
	}
	head := headOf(out)
	for _, want := range []string{set.Ref.Name, set.Ref.Commit, "process_context tool with no arguments",
		"`aimem process show --full`", "Take no task and change no file before you have read it."} {
		if !strings.Contains(head, want) {
			t.Errorf("the first %d characters lack %q:\n%s", sessionHeadLimit, want, head)
		}
	}
	if strings.Contains(out, "PROCESS-LINE") {
		t.Error("the pointer form carries process text")
	}
	if !strings.Contains(out, "HANDOFF-LAST") || strings.Contains(out, "only its first") {
		t.Error("the handoff at its own bound is not whole in the pointer form")
	}
	if !strings.Contains(out, writingNotice) || !strings.Contains(out, environmentNotice) {
		t.Error("the fixed notices are missing")
	}
}

func TestSessionStartWholeFormWhenItFits(t *testing.T) {
	set := limitTestSet()
	out := sessionParts{handoffPath: "docs/SESSION-STATE.md", handoff: filled("HANDOFF-LINE", "HANDOFF-LAST", 1500), hasHandoff: true,
		process: filled("PROCESS-LINE", "PROCESS-LAST", 3000), set: set, unit: true, tail: writingNotice + environmentNotice}.context()
	if !strings.HasPrefix(out, "aimem: this project's selected process is "+set.Ref.Name) {
		t.Errorf("the whole form does not open with the head:\n%.300s", out)
	}
	if !strings.Contains(headOf(out), "It is in full below") {
		t.Error("the whole form's head does not say the process follows")
	}
	if !strings.Contains(out, "PROCESS-LAST") || !strings.Contains(out, "HANDOFF-LAST") {
		t.Error("the whole form lacks the process or the handoff")
	}
	if strings.Index(out, "HANDOFF-LAST") > strings.Index(out, "PROCESS-LINE") {
		t.Error("the handoff does not come before the process")
	}
	if contextChars(out) > sessionStartLimit {
		t.Errorf("%d characters, over the limit", contextChars(out))
	}
}

// Notices that leave too little room cut the handoff, with its note naming
// the file; the text still fits and opens with the head.
func TestSessionStartPointerFormCutsTheHandoff(t *testing.T) {
	set := limitTestSet()
	out := sessionParts{handoffPath: "docs/SESSION-STATE.md", handoff: filled("HANDOFF-LINE", "HANDOFF-LAST", handoffInjectLimit), hasHandoff: true,
		extra: "\n\n" + strings.Repeat("ф", 2500), process: filled("PROCESS-LINE", "PROCESS-LAST", 20480), set: set, unit: true,
		tail: writingNotice + environmentNotice}.context()
	if n := contextChars(out); n > sessionStartLimit {
		t.Fatalf("%d characters, over the limit of %d", n, sessionStartLimit)
	}
	if !strings.Contains(out, "docs/SESSION-STATE.md is 8192 bytes") || strings.Contains(out, "HANDOFF-LAST") {
		t.Errorf("the handoff is not cut with its note:\n%s", out[len(out)-1500:])
	}
	if !strings.Contains(headOf(out), "process_context tool") {
		t.Error("the head is not first")
	}
}

// Without a selected process the text is as before: the handoff first, no
// head, and a notice of the process's state where there is one.
func TestSessionStartWithoutASet(t *testing.T) {
	out := sessionParts{handoffPath: "docs/SESSION-STATE.md", handoff: "the handoff\n", hasHandoff: true,
		process: "Tasks (Kanban) are OFF for project p.", tail: writingNotice}.context()
	if !strings.HasPrefix(out, "Canonical session handoff (docs/SESSION-STATE.md)") || strings.Contains(out, "selected process is") {
		t.Errorf("without a set:\n%s", out)
	}
	if !strings.Contains(out, "--- Process context") {
		t.Error("the process notice is missing")
	}
}

// A unit over its budget comes back as a notice with its set: the head is
// the pointer's, never "in full below", and the notice stays.
func TestSessionStartOverBudgetUnitIsAPointer(t *testing.T) {
	notice := processUnavailable + "process bootstrap is 30000 bytes, over the manifest's budget of 20480: not injected"
	out := sessionParts{handoffPath: "docs/SESSION-STATE.md", handoff: "the handoff\n", hasHandoff: true,
		process: notice, set: limitTestSet(), tail: writingNotice}.context()
	if strings.Contains(out, "It is in full below") || !strings.Contains(headOf(out), "process_context tool") {
		t.Errorf("an over-budget unit does not give the pointer head:\n%.600s", out)
	}
	if !strings.Contains(out, notice) || !strings.Contains(out, "the handoff") {
		t.Error("the notice or the handoff is missing")
	}
}

func TestContextCharsCountsUTF16Units(t *testing.T) {
	if got := contextChars("aф😀"); got != 4 {
		t.Errorf("contextChars = %d, want 4 (1 + 1 + 2)", got)
	}
}

// processUnavailable is the start of processctx's over-budget notice; the
// session-start head depends on it.
func TestProcessUnavailableMatchesProcessctx(t *testing.T) {
	src, err := os.ReadFile(filepath.Join("..", "..", "internal", "processctx", "processctx.go"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(src), `return "`+processUnavailable+`" + err.Error(), r.Set`) {
		t.Errorf("processctx no longer starts its over-budget notice with %q", processUnavailable)
	}
}
