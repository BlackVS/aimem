package installer

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// shellPart is install.sh's lines after the line that matches from, up to
// the next one that matches to.
func shellPart(t *testing.T, script, from, to string) string {
	t.Helper()
	lines := strings.Split(script, "\n")
	i := slices.IndexFunc(lines, regexp.MustCompile(from).MatchString)
	if i < 0 {
		t.Fatalf("install.sh has no line %q", from)
	}
	n := slices.IndexFunc(lines[i+1:], regexp.MustCompile(to).MatchString)
	if n < 0 {
		t.Fatalf("install.sh has no line %q after %q", to, from)
	}
	return strings.Join(lines[i+1:i+1+n], "\n") + "\n"
}

// install.sh's Codex hooks, as TestPowerShellCodexHooks checks install.ps1's:
// the same entries, once each, beside the person's own, and an uninstall
// that leaves only those.
func TestShellCodexHooks(t *testing.T) {
	shellOnly(t)
	if _, err := exec.LookPath("jq"); err != nil {
		t.Skip("no jq")
	}
	script := read(t, "install.sh")
	var consts []string
	for _, l := range strings.Split(script, "\n") {
		if regexp.MustCompile(`^CODEX_(SUBMIT|DELIVER|WAITER)_CMD=`).MatchString(l) {
			consts = append(consts, l)
		}
	}
	if len(consts) != 3 {
		t.Fatalf("install.sh's Codex commands: %q", consts)
	}
	head := "set -euo pipefail\nsay() { :; }\n" + strings.Join(consts, "\n") + "\n" + extract(t, "install.sh", "claude-hooks") +
		shellPart(t, script, `^# END claude-hooks`, `^# service_kind prints`)
	install := head + "run() {\nlocal codex_hooks=\"$CODEX_HOME_DIR/hooks.json\"\n" +
		shellPart(t, script, `^  local codex_hooks="\$CODEX_HOME_DIR/hooks.json"`, `^  # MCP recall facade`) + "}\nrun\n"
	uninstall := head + shellPart(t, script, `^  remove_claude_hooks "\$CLAUDE_SETTINGS"`, `^  if command -v codex`)

	home := t.TempDir()
	hooks := filepath.Join(home, "hooks.json")
	own := `{"hooks": {"Stop": [{"hooks": [{"type": "command", "command": "aimem waiter --mine"}]}], "PostToolUse": [{"hooks": [{"type": "command", "command": "audit aimem deliver", "timeout": 7}]}]}}`
	if err := os.WriteFile(hooks, []byte(own), 0o600); err != nil {
		t.Fatal(err)
	}
	run := func(name, body string) string {
		t.Helper()
		cmd := exec.Command("bash", "-c", body)
		cmd.Env = append(withoutAimemEnv(), "CODEX_HOME_DIR="+home)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%s: %v\n%s", name, err, out)
		}
		b, err := os.ReadFile(hooks)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	first := run("install", install)
	got := codexCommands(t, hooks)
	want := map[string][]string{
		"SessionStart":     {"aimem deliver"},
		"UserPromptSubmit": {"aimem deliver"},
		"Stop":             {"aimem waiter --mine", "aimem submit-codex", "aimem deliver", "aimem waiter async 86400"},
		"PreCompact":       {"aimem submit-codex"},
		"PostToolUse":      {"audit aimem deliver 7s no status", "aimem deliver 5s no status"},
		"SessionEnd":       {"aimem deliver |||", "aimem waiter |||"},
	}
	for ev, w := range want {
		if !slices.Equal(got[ev], w) {
			t.Errorf("%s after the install: %q, want %q", ev, got[ev], w)
		}
	}
	if len(got) != len(want) {
		t.Errorf("events after the install: %v", got)
	}
	if again := run("install", install); again != first {
		t.Errorf("a second install changed the file:\n%s\n---\n%s", first, again)
	}
	removed := run("uninstall", uninstall)
	if got := codexCommands(t, hooks); len(got) != 2 || !slices.Equal(got["PostToolUse"], []string{"audit aimem deliver 7s no status"}) || !slices.Equal(got["Stop"], []string{"aimem waiter --mine"}) {
		t.Errorf("after the uninstall: %v", got)
	}
	if again := run("uninstall", uninstall); again != removed {
		t.Errorf("a second uninstall changed the file:\n%s\n---\n%s", removed, again)
	}
}
