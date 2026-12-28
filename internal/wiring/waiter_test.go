package wiring

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func withClaudeVersion(t *testing.T, v string) {
	t.Helper()
	old := ClaudeVersion
	ClaudeVersion = func() string { return v }
	t.Cleanup(func() { ClaudeVersion = old })
}

func waiterFinding(t *testing.T, r Report) Finding {
	t.Helper()
	for _, f := range r.Findings {
		if strings.Contains(f.Detail, "message waiter") {
			return f
		}
	}
	t.Fatalf("no waiter finding: %+v", r.Findings)
	return Finding{}
}

// The entries as written: SessionStart and Stop in the background with
// asyncRewake and a day's timeout, SessionEnd plain; a second run changes
// no byte; and the entries' Stop is not a project-level journal hook.
func TestWaiterEntries(t *testing.T) {
	withClaudeVersion(t, WaiterFloor)
	dir := t.TempDir()
	r := Check(dir, Options{Repair: true})
	if f := waiterFinding(t, r); f.Level != "ok" || !f.Repaired || !strings.Contains(f.Detail, "added at SessionStart, Stop, SessionEnd") {
		t.Fatalf("%+v", f)
	}
	path := filepath.Join(dir, ".claude", "settings.json")
	first := read(t, path)
	var s struct {
		Hooks map[string][]struct {
			Hooks []map[string]any `json:"hooks"`
		} `json:"hooks"`
	}
	if err := json.Unmarshal([]byte(first), &s); err != nil {
		t.Fatal(err)
	}
	for _, ev := range []string{"SessionStart", "Stop", "SessionEnd"} {
		n := 0
		for _, e := range s.Hooks[ev] {
			if len(e.Hooks) == 1 && e.Hooks[0]["command"] == guardedWaiterCommand {
				n++
				h := e.Hooks[0]
				arming := ev != "SessionEnd"
				if h["type"] != "command" || (h["asyncRewake"] == true) != arming || (h["timeout"] == float64(86400)) != arming || len(h) != map[bool]int{true: 4, false: 2}[arming] {
					t.Fatalf("%s entry: %v", ev, h)
				}
			}
		}
		if n != 1 {
			t.Fatalf("%s: %d waiter entries", ev, n)
		}
	}
	for ev, entries := range s.Hooks {
		for _, e := range entries {
			for _, h := range e.Hooks {
				if h["command"] == guardedWaiterCommand && ev != "SessionStart" && ev != "Stop" && ev != "SessionEnd" {
					t.Fatalf("a waiter entry at %s", ev)
				}
			}
		}
	}
	r = Check(dir, Options{Repair: true})
	if f := waiterFinding(t, r); f.Level != "ok" || f.Repaired {
		t.Fatalf("second run: %+v", f)
	}
	if read(t, path) != first {
		t.Fatal("the second run changed settings.json")
	}
	// Without --allow-project-stop-hooks the waiter's Stop entry, like the
	// delivery's, is no journal hook.
	if r := Check(dir, Options{}); r.Failed() {
		t.Fatalf("a project-level Stop hook reported: %+v", r.Findings)
	}
}

// A project wired by an earlier release gets the start's entry, once.
func TestWaiterEntryAddedAtTheStart(t *testing.T) {
	withClaudeVersion(t, WaiterFloor)
	dir := t.TempDir()
	path := filepath.Join(dir, ".claude", "settings.json")
	stop, _ := json.Marshal(waiterEntry("Stop"))
	end, _ := json.Marshal(waiterEntry("SessionEnd"))
	write(t, path, `{"hooks":{"Stop":[`+string(stop)+`],"SessionEnd":[`+string(end)+`]}}`)
	if WaiterAtStart(dir) {
		t.Fatal("an entry at the start was read")
	}
	if f := waiterFinding(t, Check(dir, Options{Repair: true})); !strings.HasSuffix(f.Detail, "added at SessionStart") {
		t.Fatalf("%+v", f)
	}
	if !WaiterAtStart(dir) || strings.Count(read(t, path), "exec aimem waiter; exit 0") != 3 {
		t.Fatalf("%s", read(t, path))
	}
}

// The start's entry counts only when every one runs in the background.
func TestWaiterAtStart(t *testing.T) {
	entry := func(more string) string {
		c, _ := json.Marshal(guardedWaiterCommand)
		return `{"hooks":[{"type":"command","command":` + string(c) + more + `}]}`
	}
	bg, plain := entry(`,"asyncRewake":true`), entry("")
	for _, c := range []struct {
		label, settings string
		want            bool
	}{
		{"in the background", `{"hooks":{"SessionStart":[` + bg + `]}}`, true},
		{"beside another command", `{"hooks":{"SessionStart":[{"hooks":[{"type":"command","command":"x"}]},` + bg + `]}}`, true},
		{"plain", `{"hooks":{"SessionStart":[` + plain + `]}}`, false},
		{"both", `{"hooks":{"SessionStart":[` + bg + `,` + plain + `]}}`, false},
		{"asyncRewake false", `{"hooks":{"SessionStart":[` + entry(`,"asyncRewake":false`) + `]}}`, false},
		{"another event", `{"hooks":{"Stop":[` + bg + `]}}`, false},
		{"no hooks", `{}`, false},
		{"not JSON", `x`, false},
		{"another form", `{"hooks":{"SessionStart":{}}}`, false},
	} {
		dir := t.TempDir()
		write(t, filepath.Join(dir, ".claude", "settings.json"), c.settings)
		if got := WaiterAtStart(dir); got != c.want {
			t.Errorf("%s: %v", c.label, got)
		}
	}
	if WaiterAtStart(t.TempDir()) {
		t.Error("no settings.json: true")
	}
}

// Below the floor, or with no readable version, nothing is written and
// the report names the floor as the version the waiter was observed on.
func TestWaiterFloor(t *testing.T) {
	for _, c := range []struct {
		version, want string
		added         bool
	}{
		{"", "`claude` is not on PATH or its version cannot be read; the waiter was observed on Claude Code 2.1.286", false},
		{"2.1.285", "Claude Code 2.1.285 is older than 2.1.286, the version the waiter was observed on", false},
		{"2.0.999", "older than 2.1.286", false},
		{"1.9", "older than 2.1.286", false},
		{"2.1.286", "added", true},
		{"2.1.337", "added", true},
		{"2.2", "added", true},
		{"10.0.0", "added", true},
	} {
		withClaudeVersion(t, c.version)
		dir := t.TempDir()
		f := waiterFinding(t, Check(dir, Options{Repair: true}))
		if !strings.Contains(f.Detail, c.want) || f.Repaired != c.added || (f.Level == "warn") == c.added {
			t.Fatalf("%q: %+v", c.version, f)
		}
		if got := strings.Contains(read(t, filepath.Join(dir, ".claude", "settings.json")), "aimem waiter"); got != c.added {
			t.Fatalf("%q: written %v", c.version, got)
		}
	}
}

// A report-only run names what is missing and writes nothing.
func TestWaiterCheckOnly(t *testing.T) {
	withClaudeVersion(t, WaiterFloor)
	dir := t.TempDir()
	f := waiterFinding(t, Check(dir, Options{}))
	if f.Level != "warn" || f.Repaired || !strings.Contains(f.Detail, "missing at SessionStart, Stop, SessionEnd") {
		t.Fatalf("%+v", f)
	}
	if _, err := os.Stat(filepath.Join(dir, ".claude", "settings.json")); !os.IsNotExist(err) {
		t.Fatalf("a report-only run wrote settings.json: %v", err)
	}
}

// Only aimem's exact command counts: a person's command that mentions the
// waiter is theirs, and aimem's entry is added beside it.
func TestWaiterExactCommand(t *testing.T) {
	withClaudeVersion(t, WaiterFloor)
	dir := t.TempDir()
	own := `{"hooks": {"Stop": [{"hooks": [{"type": "command", "command": "timeout 5 aimem waiter"}]}]}}`
	write(t, filepath.Join(dir, ".claude", "settings.json"), own)
	f := waiterFinding(t, Check(dir, Options{Repair: true, AllowProjectStopHooks: true}))
	if !f.Repaired || !strings.Contains(f.Detail, "added at SessionStart, Stop, SessionEnd") {
		t.Fatalf("%+v", f)
	}
	after := read(t, filepath.Join(dir, ".claude", "settings.json"))
	if !strings.Contains(after, "timeout 5 aimem waiter") || strings.Count(after, guardedWaiterCommand) != 3 {
		t.Fatalf("%s", after)
	}
}
