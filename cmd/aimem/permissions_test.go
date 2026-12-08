package main

import (
	"bytes"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"aimem/internal/clientperm"
)

// permWorld is a scratch home: Claude Code's and Codex's user files, the
// record, and which clients count as installed.
type permWorld struct {
	paths   clientperm.Paths
	env     map[string]string
	present map[string]bool
}

const permCodexConfig = "[mcp_servers.aimem]\ncommand = \"aimem\"\nargs = [\"mcp\"]\n"
const permClaudeSettings = "{\n  \"model\": \"opus\"\n}\n"

func newPermWorld(t *testing.T) *permWorld {
	dir := t.TempDir()
	w := &permWorld{
		paths: clientperm.Paths{
			ClaudeSettings: filepath.Join(dir, ".claude", "settings.json"),
			CodexConfig:    filepath.Join(dir, ".codex", "config.toml"),
			Record:         filepath.Join(dir, "state", "client-permissions.json"),
		},
		env:     map[string]string{},
		present: map[string]bool{"claude": true, "codex": true, "opencode": true},
	}
	for path, body := range map[string]string{w.paths.ClaudeSettings: permClaudeSettings, w.paths.CodexConfig: permCodexConfig} {
		os.MkdirAll(filepath.Dir(path), 0o755)
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return w
}

func (w *permWorld) run(t *testing.T, terminal bool, input string, args ...string) string {
	t.Helper()
	var out bytes.Buffer
	err := runPermissions(args, permEnv{
		paths:    w.paths,
		getenv:   func(k string) string { return w.env[k] },
		in:       strings.NewReader(input),
		out:      &out,
		terminal: terminal,
		present:  func(c string) bool { return w.present[c] },
		now:      func() time.Time { return time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC) },
		wait:     time.Minute,
	})
	if err != nil {
		t.Fatalf("aimem permissions %v: %v\n%s", args, err, out.String())
	}
	return out.String()
}

func (w *permWorld) files(t *testing.T) string {
	t.Helper()
	a, _ := os.ReadFile(w.paths.ClaudeSettings)
	b, _ := os.ReadFile(w.paths.CodexConfig)
	return string(a) + "\x00" + string(b)
}

func untouched(t *testing.T, w *permWorld) {
	t.Helper()
	if got := w.files(t); got != permClaudeSettings+"\x00"+permCodexConfig {
		t.Fatalf("a client's file changed:\n%s", got)
	}
}

// Criterion 3's no: the operator answers no (or just Enter) at the
// terminal; the files are byte-identical and each client gets the one
// sentence. The answer is recorded and not asked again.
func TestPermissionsSetupNo(t *testing.T) {
	w := newPermWorld(t)
	out := w.run(t, true, "n\n\n", "setup")
	untouched(t, w)
	for _, c := range []string{"claude", "codex"} {
		if !strings.Contains(out, permQuestion(c)) || !strings.Contains(out, permRefused(c)) {
			t.Fatalf("%s: no question or no sentence:\n%s", c, out)
		}
	}
	if !strings.Contains(out, "OpenCode: aimem writes nothing") || strings.Contains(out, permQuestion("opencode")) {
		t.Fatalf("OpenCode:\n%s", out)
	}
	again := w.run(t, true, "", "setup")
	if strings.Contains(again, "[y/N]") {
		t.Fatalf("a recorded answer was asked again:\n%s", again)
	}
	if !strings.Contains(again, permRefused("claude")) {
		t.Fatalf("the sentence is not repeated:\n%s", again)
	}
	untouched(t, w)
}

// Criterion 3's yes, then the state and revoke (criterion 4).
func TestPermissionsSetupYesThenRevoke(t *testing.T) {
	w := newPermWorld(t)
	out := w.run(t, true, "y\nyes\n", "setup")
	if !strings.Contains(out, "set by aimem") {
		t.Fatalf("setup:\n%s", out)
	}
	files := w.files(t)
	for _, want := range []string{`"mcp__aimem__send"`, `"mcp__aimem__find"`, "[mcp_servers.aimem.tools.send]", "[mcp_servers.aimem.tools.find]"} {
		if !strings.Contains(files, want) {
			t.Fatalf("no %s:\n%s", want, files)
		}
	}
	if strings.Contains(files, "default_tools_approval_mode") {
		t.Fatal("aimem wrote the server-wide approval")
	}
	state := w.run(t, false, "")
	if strings.Count(state, clientperm.StateAimem) != 4 || !strings.Contains(state, "answer: yes") {
		t.Fatalf("state:\n%s", state)
	}
	w.run(t, false, "", "revoke", "all")
	untouched(t, w)
}

// An install with no terminal changes nothing and asks nothing.
func TestPermissionsSetupWithoutATerminal(t *testing.T) {
	w := newPermWorld(t)
	out := w.run(t, false, "y\ny\n", "setup")
	untouched(t, w)
	if strings.Contains(out, "[y/N]") || !strings.Contains(out, permRefused("codex")) {
		t.Fatalf("setup:\n%s", out)
	}
	if b, _ := os.ReadFile(w.paths.Record); len(b) != 0 {
		t.Fatalf("no answer was given, yet one is recorded:\n%s", b)
	}
}

// AIMEM_MESSAGE_TOOLS is the documented option of an install with no
// terminal: it writes for the clients it names and asks nothing.
func TestPermissionsSetupFromTheEnvironment(t *testing.T) {
	w := newPermWorld(t)
	w.env["AIMEM_MESSAGE_TOOLS"] = "codex,opencode"
	out := w.run(t, false, "", "setup")
	if !strings.Contains(w.files(t), "[mcp_servers.aimem.tools.send]") || strings.Contains(w.files(t), "mcp__aimem__send") {
		t.Fatalf("files:\n%s", w.files(t))
	}
	if !strings.Contains(out, permRefused("claude")) {
		t.Fatalf("the unnamed client has no sentence:\n%s", out)
	}

	w = newPermWorld(t)
	w.env["AIMEM_MESSAGE_TOOLS"] = "none"
	w.run(t, true, "y\ny\n", "setup")
	untouched(t, w)
	if again := w.run(t, true, "y\ny\n", "setup"); strings.Contains(again, "[y/N]") {
		t.Fatalf("none was not recorded as the answer:\n%s", again)
	}
}

// Criterion 6: an install over 0.17.0 where the person added Codex's
// server-wide line by hand keeps it and does not ask about Codex.
func TestPermissionsSetupKeepsAHandAddedLine(t *testing.T) {
	w := newPermWorld(t)
	hand := permCodexConfig + "default_tools_approval_mode = \"approve\"\n"
	os.WriteFile(w.paths.CodexConfig, []byte(hand), 0o644)
	out := w.run(t, true, "n\n", "setup")
	if strings.Contains(out, permQuestion("codex")) || !strings.Contains(out, "Codex: a session may call aimem's send and find without asking, by your own entries") {
		t.Fatalf("setup:\n%s", out)
	}
	if b, _ := os.ReadFile(w.paths.CodexConfig); string(b) != hand {
		t.Fatalf("the hand-added line changed:\n%s", b)
	}
}

// A client that is not installed is not asked about.
func TestPermissionsSetupSkipsAbsentClients(t *testing.T) {
	w := newPermWorld(t)
	w.present = map[string]bool{"claude": true}
	out := w.run(t, true, "n\n", "setup")
	if strings.Contains(out, "Codex") || strings.Contains(out, "OpenCode") {
		t.Fatalf("setup:\n%s", out)
	}
}

func TestPermissionsUsageNamesAccess(t *testing.T) {
	if !strings.Contains(permissionsUsage, "not about who may use a hub (that is aimem access)") {
		t.Fatal("the help line does not set the command apart from aimem access")
	}
}

// No answer (the input ends, or nobody answers in time) is not a no: it
// changes nothing and records nothing, so the next install asks again.
func TestPermissionsSetupNoAnswer(t *testing.T) {
	w := newPermWorld(t)
	out := w.run(t, true, "", "setup")
	untouched(t, w)
	if !strings.Contains(out, "Claude Code: no answer; nothing changed.") || !strings.Contains(out, permRefused("codex")) {
		t.Fatalf("setup:\n%s", out)
	}
	if b, _ := os.ReadFile(w.paths.Record); len(b) != 0 {
		t.Fatalf("no answer was recorded as one:\n%s", b)
	}

	// A terminal nobody answers at: the first question gives up after its
	// wait, and no later question is asked, so a line entered late cannot
	// answer a question it was not typed for.
	pr, pw := io.Pipe()
	t.Cleanup(func() { pw.Close() })
	var buf bytes.Buffer
	err := runPermissions([]string{"setup"}, permEnv{
		paths: w.paths, getenv: func(string) string { return "" }, in: pr, out: &buf, terminal: true,
		present: func(string) bool { return true }, now: time.Now, wait: 50 * time.Millisecond,
	})
	got := buf.String()
	if err != nil || strings.Count(got, "[y/N]") != 1 || strings.Count(got, ": no answer; nothing changed.") != 1 ||
		!strings.Contains(got, "Codex: not asked, since the question before had no answer; nothing changed.") {
		t.Fatalf("%v\n%s", err, got)
	}
	untouched(t, w)
}

// A terminal's reply to a query sent at start can land before the
// person's answer on the same line.
func TestPermissionsSetupIgnoresTerminalReplies(t *testing.T) {
	w := newPermWorld(t)
	w.run(t, true, "\x1b]11;rgb:0000/0000/0000\x1b\\\x1b[24;1Ry\nn\n", "setup")
	if !strings.Contains(w.files(t), "mcp__aimem__send") || strings.Contains(w.files(t), "[mcp_servers.aimem.tools.send]") {
		t.Fatalf("the answers were not taken as yes, then no:\n%s", w.files(t))
	}
}

// The uninstall's revoke --forget takes out aimem's entries and the
// recorded answer, so the next install asks again.
func TestPermissionsRevokeForgetAsksAgain(t *testing.T) {
	w := newPermWorld(t)
	w.run(t, true, "y\ny\n", "setup")
	w.run(t, false, "", "revoke", "--forget", "all")
	untouched(t, w)
	if out := w.run(t, true, "n\nn\n", "setup"); !strings.Contains(out, permQuestion("claude")) {
		t.Fatalf("the install after an uninstall did not ask:\n%s", out)
	}
}

// When the two tools differ, the line says each: a yes that wrote find
// beside a person's deny of send does not read "aimem changes nothing",
// and a person's allow of send alone does not read "cannot send".
func TestPermissionsSummaryPerTool(t *testing.T) {
	w := newPermWorld(t)
	os.WriteFile(w.paths.ClaudeSettings, []byte("{\n  \"permissions\": {\n    \"deny\": [\n      \"mcp__aimem__send\"\n    ]\n  }\n}\n"), 0o644)
	out := w.run(t, true, "y\nn\n", "setup")
	for _, want := range []string{"find: allowed by aimem", "send: your own rule applies", "a woken session cannot send its reply."} {
		if !strings.Contains(out, want) {
			t.Fatalf("no %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "Claude Code: your own rules apply") {
		t.Fatalf("the change to find is hidden:\n%s", out)
	}

	w = newPermWorld(t)
	os.WriteFile(w.paths.ClaudeSettings, []byte("{\n  \"permissions\": {\n    \"allow\": [\n      \"mcp__aimem__send\"\n    ]\n  }\n}\n"), 0o644)
	out = w.run(t, true, "n\nn\n", "setup")
	if !strings.Contains(out, "send: allowed by your own entry") || !strings.Contains(out, "a woken session can send its reply") ||
		strings.Contains(out, permRefused("claude")) {
		t.Fatalf("after no, with the person's allow of send:\n%s", out)
	}
}

// A client whose file is refused makes setup fail after every client is
// done, so the installers warn.
func TestPermissionsSetupReportsARefusedFile(t *testing.T) {
	w := newPermWorld(t)
	if err := os.Chmod(w.paths.CodexConfig, 0o444); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(w.paths.CodexConfig, 0o644) })
	w.env["AIMEM_MESSAGE_TOOLS"] = "all"
	var out bytes.Buffer
	err := runPermissions([]string{"setup"}, permEnv{
		paths: w.paths, getenv: func(k string) string { return w.env[k] }, in: strings.NewReader(""), out: &out,
		present: func(string) bool { return true }, now: time.Now, wait: time.Minute,
	})
	if err == nil || !strings.Contains(out.String(), "Claude Code: a session may call") || !strings.Contains(out.String(), "is read-only; left untouched") {
		t.Fatalf("setup: %v\n%s", err, out.String())
	}
}

// The same for a yes at the terminal.
func TestPermissionsSetupReportsARefusedFileAfterYes(t *testing.T) {
	w := newPermWorld(t)
	if err := os.Chmod(w.paths.CodexConfig, 0o444); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(w.paths.CodexConfig, 0o644) })
	var out bytes.Buffer
	err := runPermissions([]string{"setup"}, permEnv{
		paths: w.paths, getenv: func(string) string { return "" }, in: strings.NewReader("n\ny\n"), out: &out, terminal: true,
		present: func(string) bool { return true }, now: time.Now, wait: time.Minute,
	})
	if err == nil || !strings.Contains(out.String(), "is read-only; left untouched") {
		t.Fatalf("setup: %v\n%s", err, out.String())
	}
}

// A person's send beside aimem's find is said per tool, after yes: the
// combined "set by aimem" sentence would promise that revoke takes back
// the person's send.
func TestPermissionsSummaryMixedOwners(t *testing.T) {
	w := newPermWorld(t)
	os.WriteFile(w.paths.ClaudeSettings, []byte("{\n  \"permissions\": {\n    \"allow\": [\n      \"mcp__aimem__send\"\n    ]\n  }\n}\n"), 0o644)
	out := w.run(t, true, "y\nn\n", "setup")
	if !strings.Contains(out, "send: allowed by your own entry") || !strings.Contains(out, "find: allowed by aimem") ||
		strings.Contains(out, "Claude Code: a session may call aimem's send and find without asking (set by aimem") {
		t.Fatalf("setup:\n%s", out)
	}
	if state := w.run(t, false, "", "allow", "claude"); strings.Contains(state, "set by aimem;") {
		t.Fatalf("allow:\n%s", state)
	}
}

// A no that cannot be recorded does not stop setup: every client is
// answered, and setup fails at the end.
func TestPermissionsSetupGoesOnAfterAFailedNo(t *testing.T) {
	w := newPermWorld(t)
	dir := filepath.Dir(w.paths.Record)
	os.MkdirAll(dir, 0o755)
	if err := os.WriteFile(w.paths.Record, []byte("{\"clients\": {}}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	// The record stays readable but cannot be replaced: a read-only file
	// on Windows, a read-only directory elsewhere.
	target := dir
	if runtime.GOOS == "windows" {
		target = w.paths.Record
	}
	if err := os.Chmod(target, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(target, 0o755) })
	if probe := filepath.Join(dir, "probe"); runtime.GOOS != "windows" {
		if f, err := os.Create(probe); err == nil {
			f.Close()
			os.Remove(probe)
			t.Skip("the directory stays writable here (running as root)")
		}
	}
	var out bytes.Buffer
	err := runPermissions([]string{"setup"}, permEnv{
		paths: w.paths, getenv: func(string) string { return "" }, in: strings.NewReader("n\nn\n"), out: &out, terminal: true,
		present: func(string) bool { return true }, now: time.Now, wait: time.Minute,
	})
	if err == nil || strings.Count(out.String(), "the answer no could not be recorded") != 2 {
		t.Fatalf("setup: %v\n%s", err, out.String())
	}
	untouched(t, w)
}
