package wiring

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func write(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func read(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func findingsByFile(r Report) map[string][]Finding {
	m := map[string][]Finding{}
	for _, f := range r.Findings {
		m[f.File] = append(m[f.File], f)
	}
	return m
}

func TestEmptyCheckoutIsWiredAndIdempotent(t *testing.T) {
	dir := t.TempDir()
	r := Check(dir, Options{Repair: true})
	if r.Failed() {
		t.Fatalf("%+v", r.Findings)
	}
	repaired := 0
	for _, f := range r.Findings {
		if f.Repaired {
			repaired++
		}
	}
	if repaired != 9 { // handoff, two handoff hooks, the delivery hooks, the step hook, the waiter hooks, .mcp.json, two opencode entries
		t.Fatalf("repaired %d: %+v", repaired, r.Findings)
	}
	// The written files have the installers' shapes, no BOM, a trailing newline.
	mcp := read(t, filepath.Join(dir, ".mcp.json"))
	if !strings.HasSuffix(mcp, "\n") || strings.HasPrefix(mcp, "\xef\xbb\xbf") {
		t.Fatalf("mcp.json framing: %q", mcp)
	}
	var m struct {
		Servers map[string]struct {
			Command string   `json:"command"`
			Args    []string `json:"args"`
		} `json:"mcpServers"`
	}
	if json.Unmarshal([]byte(mcp), &m) != nil || m.Servers["aimem"].Command != "aimem" || len(m.Servers["aimem"].Args) != 1 || m.Servers["aimem"].Args[0] != "mcp" {
		t.Fatalf("mcp.json: %s", mcp)
	}
	oc := read(t, filepath.Join(dir, "opencode.json"))
	if !strings.Contains(oc, `"$schema": "https://opencode.ai/config.json"`) || !strings.Contains(oc, `"docs/SESSION-STATE.md"`) || !strings.Contains(oc, `"enabled": true`) {
		t.Fatalf("opencode.json: %s", oc)
	}
	for f, client := range map[string]string{".claude/settings.json": "Claude Code", ".codex/hooks.json": "Codex"} {
		s := read(t, filepath.Join(dir, f))
		if !strings.Contains(s, `"command": "`+handoffHookCommand(client)+`"`) || !strings.Contains(s, `"SessionStart"`) {
			t.Fatalf("%s: %s", f, s)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, "docs", "SESSION-STATE.md")); err != nil {
		t.Fatal(err)
	}
	// A second run finds everything present and rewrites nothing.
	before := read(t, filepath.Join(dir, "opencode.json"))
	r = Check(dir, Options{Repair: true})
	for _, f := range r.Findings {
		if f.Repaired || f.Level != "ok" {
			t.Fatalf("second run: %+v", f)
		}
	}
	if read(t, filepath.Join(dir, "opencode.json")) != before {
		t.Fatal("idempotent run rewrote opencode.json")
	}
}

func TestInstallerShapesAndForeignKeysSurvive(t *testing.T) {
	dir := t.TempDir()
	// install.sh's shell-guarded hook spelling, plus a foreign hook and setting.
	write(t, filepath.Join(dir, ".claude", "settings.json"), `{
  "permissions": {"allow": ["Bash(go test:*)"]},
  "hooks": {
    "SessionStart": [
      {"hooks": [{"type": "command", "command": "command -v aimem >/dev/null 2>&1 && aimem session-start || true", "timeout": 10, "statusMessage": "Loading session handoff"}]},
      {"hooks": [{"type": "command", "command": "echo other"}]}
    ],
    "PreToolUse": [{"matcher": "Bash", "hooks": [{"type": "command", "command": "lint"}]}]
  }
}`)
	// A BOM-prefixed .mcp.json with another server, and an opencode.json
	// with a foreign instruction and a foreign mcp entry, missing aimem.
	write(t, filepath.Join(dir, ".mcp.json"), "\xef\xbb\xbf"+`{"mcpServers": {"other": {"command": "x", "args": ["y"], "env": {"K": "V"}}}}`)
	write(t, filepath.Join(dir, "opencode.json"), `{"$schema": "https://opencode.ai/config.json", "instructions": ["AGENTS.md"], "mcp": {"other": {"type": "remote", "url": "https://example.invalid"}}, "theme": "dark"}`)
	write(t, filepath.Join(dir, "docs", "SESSION-STATE.md"), "# x\n")
	r := Check(dir, Options{Repair: true})
	if r.Failed() {
		t.Fatalf("%+v", r.Findings)
	}
	by := findingsByFile(r)
	if f := by[".claude/settings.json"]; len(f) != 4 || f[0].Repaired || slices.ContainsFunc(f, func(f Finding) bool { return f.Level != "ok" }) || !f[1].Repaired || !f[2].Repaired || !f[3].Repaired {
		t.Fatalf("claude settings: %+v", f)
	}
	s := read(t, filepath.Join(dir, ".claude", "settings.json"))
	if !strings.Contains(s, "Bash(go test:*)") || !strings.Contains(s, "echo other") || !strings.Contains(s, "PreToolUse") {
		t.Fatalf("settings rewritten: %s", s)
	}
	mcp := read(t, filepath.Join(dir, ".mcp.json"))
	if strings.HasPrefix(mcp, "\xef\xbb\xbf") || !strings.Contains(mcp, `"other"`) || !strings.Contains(mcp, `"K": "V"`) || !strings.Contains(mcp, `"aimem"`) {
		t.Fatalf("mcp.json: %s", mcp)
	}
	oc := read(t, filepath.Join(dir, "opencode.json"))
	if !strings.Contains(oc, `"AGENTS.md"`) || !strings.Contains(oc, `"docs/SESSION-STATE.md"`) || !strings.Contains(oc, `"other"`) || !strings.Contains(oc, `"theme": "dark"`) || !strings.Contains(oc, `"enabled": true`) {
		t.Fatalf("opencode.json: %s", oc)
	}
	if f := by["opencode.json"]; len(f) != 2 || !f[0].Repaired || !f[1].Repaired {
		t.Fatalf("opencode findings: %+v", f)
	}
}

func TestDifferentEntriesAreReportedNotReplaced(t *testing.T) {
	dir := t.TempDir()
	write(t, filepath.Join(dir, ".mcp.json"), `{"mcpServers": {"aimem": {"command": "/opt/aimem", "args": ["mcp", "--verbose"]}}}`)
	write(t, filepath.Join(dir, "opencode.json"), `{"instructions": ["docs/SESSION-STATE.md"], "mcp": {"aimem": {"type": "local", "command": ["aimem", "mcp"], "enabled": false}}}`)
	before := read(t, filepath.Join(dir, ".mcp.json"))
	r := Check(dir, Options{Repair: true})
	by := findingsByFile(r)
	if f := by[".mcp.json"]; len(f) != 1 || f[0].Level != "warn" || !strings.Contains(f[0].Detail, "differs") {
		t.Fatalf("%+v", f)
	}
	if read(t, filepath.Join(dir, ".mcp.json")) != before {
		t.Fatal("differing entry was rewritten")
	}
	if f := by["opencode.json"]; len(f) != 2 || f[1].Level != "warn" || !strings.Contains(f[1].Detail, "differs") {
		t.Fatalf("%+v", f)
	}
}

func TestInvalidJSONIsNeverOverwritten(t *testing.T) {
	dir := t.TempDir()
	write(t, filepath.Join(dir, ".mcp.json"), `{"mcpServers": `)
	write(t, filepath.Join(dir, ".claude", "settings.json"), `["not", "an", "object"]`)
	write(t, filepath.Join(dir, "opencode.json"), `{"instructions": "not-an-array"}`)
	r := Check(dir, Options{Repair: true})
	by := findingsByFile(r)
	for _, f := range []string{".mcp.json", ".claude/settings.json", "opencode.json"} {
		fs := by[f]
		want := 1
		if f == ".claude/settings.json" {
			want = 4 // the handoff hook, the delivery hooks, the step hook and the waiter hooks
		}
		if len(fs) != want || slices.ContainsFunc(fs, func(f Finding) bool { return f.Level != "fail" }) {
			t.Fatalf("%s: %+v", f, fs)
		}
	}
	if read(t, filepath.Join(dir, ".mcp.json")) != `{"mcpServers": ` {
		t.Fatal("invalid file was rewritten")
	}
	if !r.Failed() {
		t.Fatal("invalid files must fail the check")
	}
}

func TestProjectStopHooksBlockUnlessAllowed(t *testing.T) {
	dir := t.TempDir()
	write(t, filepath.Join(dir, ".codex", "hooks.json"), `{"hooks": {"Stop": [{"hooks": [{"type": "command", "command": "aimem submit-codex"}]}], "SessionStart": [{"hooks": [{"type": "command", "command": "aimem session-start"}]}]}}`)
	r := Check(dir, Options{Repair: false})
	by := findingsByFile(r)
	f := by[".codex/hooks.json"]
	if len(f) != 2 || f[0].Level != "fail" || !strings.Contains(f[0].Detail, "Stop") || f[1].Level != "ok" {
		t.Fatalf("%+v", f)
	}
	if !r.Failed() {
		t.Fatal("must fail")
	}
	r = Check(dir, Options{Repair: false, AllowProjectStopHooks: true})
	if r.Failed() || findingsByFile(r)[".codex/hooks.json"][0].Level != "warn" {
		t.Fatalf("%+v", r.Findings)
	}
}

func TestEmptyStopHookArraysDoNotBlock(t *testing.T) {
	for _, body := range []string{`{"hooks":{"Stop":[ ]}}`, "{\"hooks\":{\"Stop\":[\n  \n],\"PreCompact\":null,\"StopFailure\":[]}}"} {
		dir := t.TempDir()
		write(t, filepath.Join(dir, ".claude", "settings.json"), body)
		r := Check(dir, Options{Repair: false})
		if r.Failed() {
			t.Fatalf("%q blocked: %+v", body, r.Findings)
		}
		for _, f := range findingsByFile(r)[".claude/settings.json"] {
			if strings.Contains(f.Detail, "journal") {
				t.Fatalf("%q: %+v", body, f)
			}
		}
	}
}

func TestTypeMismatchesAreDrift(t *testing.T) {
	dir := t.TempDir()
	write(t, filepath.Join(dir, ".mcp.json"), `{"mcpServers": {"aimem": {"command": "aimem", "args": "[mcp]"}}}`)
	write(t, filepath.Join(dir, "opencode.json"), `{"instructions": ["docs/SESSION-STATE.md"], "mcp": {"aimem": {"type": "local", "command": ["aimem", "mcp"], "enabled": "true"}}}`)
	r := Check(dir, Options{Repair: true})
	by := findingsByFile(r)
	if f := by[".mcp.json"]; len(f) != 1 || f[0].Level != "warn" || !strings.Contains(f[0].Detail, "differs") {
		t.Fatalf("string args accepted: %+v", f)
	}
	if f := by["opencode.json"]; len(f) != 2 || f[1].Level != "warn" || !strings.Contains(f[1].Detail, "differs") {
		t.Fatalf("string enabled accepted: %+v", f)
	}
}

func TestOpenCodeInvalidMCPLeavesFileAndClaimsNoRepair(t *testing.T) {
	dir := t.TempDir()
	write(t, filepath.Join(dir, "opencode.json"), `{"mcp": []}`)
	r := Check(dir, Options{Repair: true})
	f := findingsByFile(r)["opencode.json"]
	if len(f) != 1 || f[0].Level != "fail" || f[0].Repaired {
		t.Fatalf("%+v", f)
	}
	if read(t, filepath.Join(dir, "opencode.json")) != `{"mcp": []}` {
		t.Fatal("invalid file was rewritten")
	}
}

func TestNoRepairOnlyReports(t *testing.T) {
	dir := t.TempDir()
	r := Check(dir, Options{Repair: false})
	if r.Failed() {
		t.Fatalf("%+v", r.Findings)
	}
	for _, f := range r.Findings {
		if f.Level != "warn" || f.Repaired {
			t.Fatalf("%+v", f)
		}
	}
	entries, _ := os.ReadDir(dir)
	if len(entries) != 0 {
		t.Fatalf("no-repair wrote files: %v", entries)
	}
}

func TestSkillReportPerClientRequiresSkillMD(t *testing.T) {
	dir, home := t.TempDir(), t.TempDir()
	// A directory without SKILL.md does not count; one with it does.
	if err := os.MkdirAll(filepath.Join(dir, ".claude", "skills", "oh-code-review"), 0o755); err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(home, ".agents", "skills", "oh-code-review", "SKILL.md"), "---\nname: oh-code-review\n---\n")
	clients := []Client{{Name: "claude"}, {Name: "codex"}, {Name: "opencode"}}
	got := skillReport(dir, home, clients, []string{"oh-code-review", "Bad Name"})
	want := map[string]bool{"oh-code-review/claude": false, "oh-code-review/codex": true, "oh-code-review/opencode": false, "Bad Name/claude": false, "Bad Name/codex": false, "Bad Name/opencode": false}
	if len(got) != len(want) {
		t.Fatalf("%+v", got)
	}
	for _, s := range got {
		if (s.Path != "") != want[s.Skill+"/"+s.Client] {
			t.Fatalf("%+v", s)
		}
		if s.Path == "" && s.Fix == "" {
			t.Fatalf("missing fix: %+v", s)
		}
	}
}

// Every spelling a project may already carry counts as the handoff hook for
// both clients: a repairing run reports it present and adds no second hook.
func TestBothHookSpellingsSatisfy(t *testing.T) {
	for _, cmd := range []string{sessionStartCommand, guardedSessionStartCommand, "cat docs/SESSION-STATE.md"} {
		for _, f := range []string{".claude/settings.json", ".codex/hooks.json"} {
			dir := t.TempDir()
			hooks := `{"hooks": {"SessionStart": [{"hooks": [{"type": "command", "command": ` + jsonString(cmd) + `}]}]}}`
			if f == ".claude/settings.json" {
				// with the delivery, step and waiter hooks, so that only the handoff hook is in question
				deliver := `{"hooks": [{"type": "command", "command": ` + jsonString(guardedDeliverCommand) + `}]}`
				waiter := `{"hooks": [{"type": "command", "command": ` + jsonString(guardedWaiterCommand) + `}]}`
				hooks = `{"hooks": {"SessionStart": [{"hooks": [{"type": "command", "command": ` + jsonString(cmd) + `}]}, ` + deliver + `, ` + waiter + `],` +
					` "UserPromptSubmit": [` + deliver + `], "Stop": [` + deliver + `, ` + waiter + `], "SessionEnd": [` + waiter + `, ` + deliver + `], "PostToolBatch": [` + deliver + `]}}`
			}
			write(t, filepath.Join(dir, f), hooks)
			r := Check(dir, Options{Repair: true})
			if got := findingsByFile(r)[f]; len(got) != 1+3*b2i(f == ".claude/settings.json") || slices.ContainsFunc(got, func(f Finding) bool { return f.Level != "ok" || f.Repaired }) {
				t.Fatalf("%s %q: %+v", f, cmd, got)
			}
			if after := read(t, filepath.Join(dir, f)); after != hooks {
				t.Fatalf("%s %q rewritten:\n%s", f, cmd, after)
			}
		}
	}
}

// Claude Code runs hooks through sh everywhere, Codex without a shell.
func TestHandoffHookCommandPerClient(t *testing.T) {
	if got := handoffHookCommand("Claude Code"); got != guardedSessionStartCommand {
		t.Errorf("Claude Code: %q", got)
	}
	if got := handoffHookCommand("Codex"); got != sessionStartCommand {
		t.Errorf("Codex: %q", got)
	}
}

func jsonString(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}

func b2i(b bool) int {
	if b {
		return 1
	}
	return 0
}

// A checkout wired by an earlier release has the delivery at three points
// and the waiter at Stop and SessionEnd: a repairing run adds the
// delivery's SessionEnd entry beside the waiter's, which it keeps, and a
// second run changes nothing.
func TestDeliverHookAddedAtSessionEnd(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, ".claude", "settings.json")
	deliver := `{"hooks": [{"type": "command", "command": ` + jsonString(guardedDeliverCommand) + `, "timeout": 10}]}`
	waiter := `{"hooks": [{"type": "command", "command": ` + jsonString(guardedWaiterCommand) + `}]}`
	write(t, path, `{"hooks": {"SessionStart": [`+deliver+`], "UserPromptSubmit": [`+deliver+`], "Stop": [`+deliver+`, `+waiter+`], "SessionEnd": [`+waiter+`]}}`)
	if f := checkDeliverHooks(dir, path, true); f.Level != "ok" || !f.Repaired || !strings.Contains(f.Detail, "SessionEnd") || strings.Contains(f.Detail, "Stop") {
		t.Fatalf("repair: %+v", f)
	}
	var got struct {
		Hooks map[string][]hookEntry `json:"hooks"`
	}
	first := read(t, path)
	if err := json.Unmarshal([]byte(first), &got); err != nil {
		t.Fatal(err)
	}
	end := got.Hooks["SessionEnd"]
	if len(end) != 2 || !isWaiterEntry(end[0]) || !isDeliverEntry(end[1]) {
		t.Fatalf("SessionEnd: %+v", end)
	}
	if f := checkDeliverHooks(dir, path, true); f.Repaired || read(t, path) != first {
		t.Fatalf("second run: %+v", f)
	}
}

// The message delivery hook (docs/DESIGN-agent-messaging.md, section 5):
// a repairing run adds it at its four points once, a second run changes
// nothing, a check-only run reports it missing, and its Stop entry is not
// a journaling hook, while a journaling Stop hook beside it still is.
func TestDeliverHooks(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, ".claude", "settings.json")
	write(t, path, `{"hooks": {"UserPromptSubmit": [{"hooks": [{"type": "command", "command": "echo mine"}]}]}}`)
	if f := checkDeliverHooks(dir, path, false); f.Level != "warn" || f.Repaired || !strings.Contains(f.Detail, "SessionStart, UserPromptSubmit, Stop, SessionEnd") {
		t.Fatalf("check only: %+v", f)
	}
	if strings.Contains(read(t, path), "aimem deliver") {
		t.Fatal("a check-only run wrote")
	}
	if f := checkDeliverHooks(dir, path, true); f.Level != "ok" || !f.Repaired {
		t.Fatalf("repair: %+v", f)
	}
	first := read(t, path)
	if strings.Count(first, guardedDeliverCommand) != 4 || !strings.Contains(first, "echo mine") {
		t.Fatalf("written:\n%s", first)
	}
	if f := checkDeliverHooks(dir, path, true); f.Level != "ok" || f.Repaired {
		t.Fatalf("second run: %+v", f)
	}
	if read(t, path) != first {
		t.Fatal("a second run rewrote the file")
	}
	r := Check(dir, Options{Repair: false})
	for _, f := range findingsByFile(r)[".claude/settings.json"] {
		if strings.Contains(f.Detail, "journal every turn twice") {
			t.Fatalf("the delivery's Stop entry counted as a journaling hook: %+v", f)
		}
	}
	write(t, path, strings.Replace(first, `"Stop": [`, `"Stop": [{"hooks": [{"type": "command", "command": "aimem submit-claude"}]}, `, 1))
	r = Check(dir, Options{Repair: false})
	found := false
	for _, f := range findingsByFile(r)[".claude/settings.json"] {
		found = found || (f.Level == "fail" && strings.Contains(f.Detail, "Stop hook(s) would journal every turn twice"))
	}
	if !found {
		t.Fatalf("a journaling Stop hook beside the delivery's was not refused: %+v", r.Findings)
	}
}

// The exemption from the project-level journaling-hook check holds only
// for what the wiring itself writes, and only under Stop.
func TestDeliverExemptionIsExact(t *testing.T) {
	g := guardedDeliverCommand
	hook := func(typ, cmd string) string {
		return `{"type": ` + jsonString(typ) + `, "command": ` + jsonString(cmd) + `}`
	}
	for _, c := range []struct {
		name    string
		event   string
		entry   string
		refused bool
	}{
		{"the command the wiring writes", "Stop", `{"hooks": [` + hook("command", g) + `]}`, false},
		{"the bare command", "Stop", `{"hooks": [` + hook("command", "aimem deliver") + `]}`, true},
		{"other arguments", "Stop", `{"hooks": [` + hook("command", strings.Replace(g, "aimem deliver", "aimem deliver --x", 1)) + `]}`, true},
		{"a path-prefixed binary", "Stop", `{"hooks": [` + hook("command", "/usr/local/bin/aimem deliver") + `]}`, true},
		{"a quoted binary", "Stop", `{"hooks": [` + hook("command", `"aimem" deliver`) + `]}`, true},
		{"chained with ;", "Stop", `{"hooks": [` + hook("command", g+"; aimem submit-claude") + `]}`, true},
		{"chained with &&", "Stop", `{"hooks": [` + hook("command", g+" && aimem submit-claude") + `]}`, true},
		{"piped", "Stop", `{"hooks": [` + hook("command", g+" | aimem submit-claude") + `]}`, true},
		{"a newline", "Stop", `{"hooks": [` + hook("command", g+"\naimem submit-claude") + `]}`, true},
		{"a second hook in the entry", "Stop", `{"hooks": [` + hook("command", g) + `, ` + hook("command", "aimem submit-claude") + `]}`, true},
		{"another type", "Stop", `{"hooks": [` + hook("prompt", g) + `]}`, true},
		{"under StopFailure", "StopFailure", `{"hooks": [` + hook("command", g) + `]}`, true},
		{"under PreCompact", "PreCompact", `{"hooks": [` + hook("command", g) + `]}`, true},
	} {
		dir := t.TempDir()
		write(t, filepath.Join(dir, ".claude", "settings.json"), `{"hooks": {"`+c.event+`": [`+c.entry+`]}}`)
		r := Check(dir, Options{Repair: false})
		refused := false
		for _, f := range findingsByFile(r)[".claude/settings.json"] {
			refused = refused || (f.Level == "fail" && strings.Contains(f.Detail, "would journal every turn twice"))
		}
		if refused != c.refused {
			t.Errorf("%s: refused = %v, want %v", c.name, refused, c.refused)
		}
	}
	// The check looks only at Stop, StopFailure and PreCompact: the
	// delivery's entries under SessionStart and UserPromptSubmit are never
	// journaling hooks, in any spelling.
	dir := t.TempDir()
	write(t, filepath.Join(dir, ".claude", "settings.json"), `{"hooks": {"SessionStart": [{"hooks": [`+hook("command", "aimem deliver; x")+`]}], "UserPromptSubmit": [{"hooks": [`+hook("command", "x")+`]}]}}`)
	for _, f := range findingsByFile(Check(dir, Options{Repair: false}))[".claude/settings.json"] {
		if strings.Contains(f.Detail, "journal every turn twice") {
			t.Fatalf("%+v", f)
		}
	}
}
