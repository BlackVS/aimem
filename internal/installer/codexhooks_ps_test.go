package installer

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// codexSection is the lines of install.ps1's function fn from the line
// that names the Codex hooks file up to the line that matches end.
func codexSection(t *testing.T, script, fn string, end *regexp.Regexp) string {
	t.Helper()
	lines := strings.Split(script, "\n")
	i := slices.IndexFunc(lines, func(l string) bool { return strings.HasPrefix(l, "function "+fn+" ") })
	if i < 0 {
		t.Fatalf("install.ps1 has no %s", fn)
	}
	from, to := -1, -1
	for j := i + 1; j < len(lines); j++ {
		if from < 0 && strings.TrimSpace(lines[j]) == "$codexHooks = Join-Path $CodexHome 'hooks.json'" {
			from = j
		}
		if from >= 0 && end.MatchString(lines[j]) {
			to = j
			break
		}
	}
	if from < 0 || to < 0 {
		t.Fatalf("install.ps1's %s has no Codex hooks section", fn)
	}
	return strings.Join(lines[from:to], "\n") + "\n"
}

// codexCommands is the commands of a Codex hooks.json, by event.
func codexCommands(t *testing.T, path string) map[string][]string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var f struct {
		Hooks map[string][]struct {
			Hooks []struct {
				Command string `json:"command"`
				Timeout int    `json:"timeout"`
				Async   bool   `json:"async"`
				Status  string `json:"statusMessage"`
			} `json:"hooks"`
		} `json:"hooks"`
	}
	if err := json.Unmarshal(b, &f); err != nil {
		t.Fatalf("%s: %v", path, err)
	}
	out := map[string][]string{}
	for ev, groups := range f.Hooks {
		for _, g := range groups {
			for _, h := range g.Hooks {
				c := h.Command
				if ev == "SessionEnd" {
					c += " " + strings.Repeat("|", h.Timeout) // the timeout, readable in a failure
				}
				if ev == "PostToolUse" {
					c += " " + strconv.Itoa(h.Timeout) + "s"
					if h.Status == "" {
						c += " no status"
					}
				}
				if h.Async {
					c += " async " + strconv.Itoa(h.Timeout)
				}
				out[ev] = append(out[ev], c)
			}
		}
	}
	return out
}

// install.ps1's Codex hooks: the delivery's entries, and the waiter's, an
// async one at Stop that arms it and one at a session's end that removes
// the turn state the delivery writes. A second install changes nothing, and
// the uninstall, run twice, leaves only the person's own entries.
func TestPowerShellCodexHooks(t *testing.T) {
	ps := powerShell(t)
	script := read(t, "install.ps1")
	var consts []string
	for _, l := range strings.Split(script, "\n") {
		if regexp.MustCompile(`^\$Codex(Submit|Deliver|Waiter)Cmd = `).MatchString(l) {
			consts = append(consts, l)
		}
	}
	if len(consts) != 3 {
		t.Fatalf("install.ps1's Codex commands: %q", consts)
	}
	head := "$ErrorActionPreference = 'Stop'\nfunction Say($m) {}\n$CodexHome = $env:AIMEM_CODEX_HOME\n" +
		strings.Join(consts, "\n") + "\n" + extract(t, "install.ps1", "json-io")
	install := head + codexSection(t, script, "Install-User", regexp.MustCompile(`^\s+# MCP recall facade`))
	uninstall := head + codexSection(t, script, "Uninstall-User", regexp.MustCompile(`^\s+if \(Get-Command codex`))

	dir := t.TempDir()
	home := filepath.Join(dir, "codex-home")
	hooks := filepath.Join(home, "hooks.json")
	if err := os.MkdirAll(home, 0o700); err != nil {
		t.Fatal(err)
	}
	own := `{"hooks": {"Stop": [{"hooks": [{"type": "command", "command": "aimem waiter --mine"}]}], "SessionEnd": [{"hooks": [{"type": "command", "command": "my-own-hook"}]}]}}`
	if err := os.WriteFile(hooks, []byte(own), 0o600); err != nil {
		t.Fatal(err)
	}
	env := append(withoutAimemEnv(), "AIMEM_CODEX_HOME="+home)
	run := func(name, body string) []byte {
		t.Helper()
		file := filepath.Join(dir, name+".ps1")
		if err := os.WriteFile(file, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		if out, err := runPowerShell(t, ps, dir, env, file); err != nil {
			t.Fatalf("%s: %v\n%s", name, err, out)
		}
		b, _ := os.ReadFile(hooks)
		return b
	}

	first := run("install", install)
	got := codexCommands(t, hooks)
	want := map[string][]string{
		"SessionStart":     {"aimem deliver"},
		"UserPromptSubmit": {"aimem deliver"},
		"Stop":             {"aimem waiter --mine", "aimem submit-codex", "aimem deliver", "aimem waiter async 86400"},
		"PreCompact":       {"aimem submit-codex"},
		"PostToolUse":      {"aimem deliver 5s no status"},
		"SessionEnd":       {"my-own-hook ", "aimem deliver |||", "aimem waiter |||"},
	}
	for ev, w := range want {
		if !slices.Equal(got[ev], w) {
			t.Errorf("%s after the install: %q, want %q", ev, got[ev], w)
		}
	}
	if len(got) != len(want) {
		t.Errorf("events after the install: %v", got)
	}
	if again := run("install", install); string(again) != string(first) {
		t.Errorf("a second install changed the file:\n%s\n---\n%s", first, again)
	}

	removed := run("uninstall", uninstall)
	if got := codexCommands(t, hooks); len(got) != 2 || !slices.Equal(got["SessionEnd"], []string{"my-own-hook "}) || !slices.Equal(got["Stop"], []string{"aimem waiter --mine"}) {
		t.Errorf("after the uninstall: %v", got)
	}
	if again := run("uninstall", uninstall); string(again) != string(removed) {
		t.Errorf("a second uninstall changed the file:\n%s\n---\n%s", removed, again)
	}
}
