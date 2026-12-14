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

// The table of typed lines (PR description): only y, yes, n, no and a line
// that is empty with nothing removed from it are answers; a terminal's
// complete replies around the letter are removed; anything else, control
// bytes and a reply that swallowed the letter included, is not read.
func TestPermissionsAnswerTable(t *testing.T) {
	for _, c := range []struct {
		name, line string
		want       permReply
	}{
		{"empty", "\n", permNo},
		{"spaces and CR", "  \r\n", permNo},
		{"y", "y\n", permYes},
		{"Y with spaces", " Y \r\n", permYes},
		{"yes", "yes\n", permYes},
		{"YES", "YES\n", permYes},
		{"n", "n\n", permNo},
		{"no", "No\n", permNo},
		{"other text", "maybe\n", permUnread},
		{"yy", "yy\n", permUnread},
		{"nope", "nope\n", permUnread},
		{"y with a period", "y.\n", permUnread},
		{"OSC 11 reply ended by ST, then y", "\x1b]11;rgb:0000/0000/0000\x1b\\y\n", permYes},
		{"OSC 11 reply ended by BEL, then y", "\x1b]11;rgb:0000/0000/0000\x07y\n", permYes},
		{"CPR, then y", "\x1b[24;1Ry\n", permYes},
		{"DA1 reply, then y", "\x1b[?62;22cy\n", permYes},
		{"DA2 reply, then y", "\x1b[>0;276;0cy\n", permYes},
		{"y, then a DA2 reply", "y\x1b[>1;10;0c\n", permYes},
		{"XTVERSION reply (DCS), then y", "\x1bP>|xterm(390)\x1b\\y\n", permYes},
		{"DECRQM reply, then y", "\x1b[?2026;2$yy\n", permYes},
		{"bracketed paste around y", "\x1b[200~y\x1b[201~\n", permYes},
		{"SS3, then n", "\x1bOPn\n", permNo},
		{"DA2 reply, then n", "\x1b[>0;276;0cn\n", permNo},
		{"a reply alone", "\x1b[>0;276;0c\n", permUnread},
		{"a cut CSI that swallowed y", "\x1b[y\n", permUnread},
		{"a cut SS3 that swallowed y", "\x1bOy\n", permUnread},
		{"a cut CSI that swallowed the y of yes", "\x1b[yes\n", permUnread},
		{"a cut OSC reply, then y", "\x1b]11;rgb:0000/0000/0000y\n", permUnread},
		{"a bare ESC, then y", "\x1by\n", permUnread},
		{"NUL, then y", "\x00y\n", permUnread},
		{"ETX, then y", "\x03y\n", permUnread},
		{"DEL, then n", "\x7fn\n", permUnread},
		{"a BOM, then y", "\xef\xbb\xbfy\n", permUnread},
		// The bytes of a fresh login on a test host: the lead byte of a
		// two-byte UTF-8 letter left before the typed y.
		{"a half UTF-8 letter, then y", "\xd0y\n", permUnread},
		{"y, then a half UTF-8 letter", "y\xd0\n", permUnread},
		{"the Cyrillic letter on the y key", "\xd0\xbd\n", permUnread},
		{"the Cyrillic letter on the y key, then y", "\xd0\xbdy\n", permUnread},
		// Only space, CR and LF are trimmed (external review, return 1).
		{"a vertical tab alone", "\v\n", permUnread},
		{"a vertical tab, then y", "\vy\n", permUnread},
		{"a form feed, then y", "\fy\n", permUnread},
		{"a tab, then y", "\ty\n", permUnread},
		{"a no-break space, then y", "\xc2\xa0y\n", permUnread},
		{"NEL, then y", "\xc2\x85y\n", permUnread},
		// SS3 takes a final byte 0x40-0x7E only.
		{"ESC O !, then y", "\x1bO!y\n", permUnread},
		// Only A to Z are lowered: the long s folds to s under EqualFold.
		{"yes with a long s", "ye\xc5\xbf\n", permUnread},
		{"the Kelvin sign", "\xe2\x84\xaa\n", permUnread},
		{"a caret echo of a reply", "^[[>0;276;0cy\n", permUnread},
	} {
		if got := permAnswer(c.line); got != c.want {
			t.Errorf("%s (%q): %d, want %d", c.name, c.line, got, c.want)
		}
	}
}

const permReask2 = "Claude Code: the answer was not read as y, yes, n or no; asked again (2 of 3).\n"
const permReask3 = "Claude Code: the answer was not read as y, yes, n or no; asked again (3 of 3).\n"
const permUnread3 = "Claude Code: the answer was not read as y, yes, n or no 3 times; nothing changed, and the next `aimem permissions setup` at a terminal asks again.\n"

// A line not read as an answer writes nothing and the same question is
// asked again at once; an answer at the second asking is taken as usual,
// an empty line there included.
func TestPermissionsSetupAsksAgain(t *testing.T) {
	w := newPermWorld(t)
	out := w.run(t, true, "\x1b[y\ny\nn\n", "setup")
	if !strings.Contains(out, permReask2) || strings.Contains(out, permReask3) || strings.Count(out, permQuestion("claude")) != 2 ||
		!strings.Contains(w.files(t), "mcp__aimem__send") || strings.Contains(out, "\x1b") {
		t.Fatalf("setup:\n%s", out)
	}

	w = newPermWorld(t)
	out = w.run(t, true, "maybe\n\nn\n", "setup")
	untouched(t, w)
	if rec, _ := os.ReadFile(w.paths.Record); !strings.Contains(out, permReask2) || !strings.Contains(string(rec), "claude") {
		t.Fatalf("an empty line at the second asking was not no:\n%s\n%s", out, rec)
	}
}

// After a third line not read as an answer nothing changes for that
// client, one sentence says so, and the NEXT line belongs to the next
// client's question: four unread lines and a y give the y to Codex, never
// a fourth asking of Claude Code. The next setup asks Claude Code again.
func TestPermissionsSetupThreeUnreadLines(t *testing.T) {
	w := newPermWorld(t)
	out := w.run(t, true, "\x1b[y\nyy\n\xd0y\nmaybe\ny\n", "setup")
	if strings.Count(out, permQuestion("claude")) != 3 || !strings.Contains(out, permReask3) || !strings.Contains(out, permUnread3+permRefused("claude")+"\n") ||
		strings.Contains(out, "(4 of 3)") || strings.Contains(out, "\x1b") || strings.Contains(out, "\xd0") {
		t.Fatalf("setup:\n%s", out)
	}
	// Codex got "maybe" (asked again), then y.
	if f := w.files(t); strings.Contains(f, "mcp__aimem__send") || !strings.Contains(f, "[mcp_servers.aimem.tools.send]") {
		t.Fatalf("files:\n%s", f)
	}
	if rec, _ := os.ReadFile(w.paths.Record); strings.Contains(string(rec), "claude") {
		t.Fatalf("Claude Code's answer was recorded:\n%s", rec)
	}
	if out := w.run(t, true, "n\n", "setup"); !strings.Contains(out, permQuestion("claude")) {
		t.Fatalf("the next setup did not ask again:\n%s", out)
	}
}

// The end of input at a repeated asking is no answer: nothing changes, and
// no later client is asked.
func TestPermissionsSetupInputEndsWhileAskingAgain(t *testing.T) {
	w := newPermWorld(t)
	out := w.run(t, true, "maybe\n", "setup")
	untouched(t, w)
	if !strings.Contains(out, permReask2) || !strings.Contains(out, "Claude Code: no answer; nothing changed.") ||
		!strings.Contains(out, "Codex: not asked, since the question before had no answer; nothing changed.") {
		t.Fatalf("setup:\n%s", out)
	}
	if b, _ := os.ReadFile(w.paths.Record); len(b) != 0 {
		t.Fatalf("recorded:\n%s", b)
	}
}

// A wait that ends at a repeated asking is no answer: the second asking's
// wait is ended by the test, not by the clock, while the reader is still
// open; a line entered after it cannot answer Codex, which is not asked.
func TestPermissionsSetupWaitEndsWhileAskingAgain(t *testing.T) {
	w := newPermWorld(t)
	pr, pw := io.Pipe()
	t.Cleanup(func() { pw.Close() })
	go pw.Write([]byte("maybe\n"))
	ended := make(chan time.Time)
	close(ended)
	waits := 0
	var buf bytes.Buffer
	err := runPermissions([]string{"setup"}, permEnv{
		paths: w.paths, getenv: func(string) string { return "" }, in: pr, out: &buf, terminal: true,
		present: func(string) bool { return true }, now: time.Now, wait: time.Minute,
		after: func(time.Duration) <-chan time.Time {
			if waits++; waits == 1 {
				return nil // the first asking waits for its line
			}
			return ended
		},
	})
	out := buf.String()
	if err != nil || waits != 2 || !strings.Contains(out, permReask2) || !strings.Contains(out, "Claude Code: no answer; nothing changed.") ||
		!strings.Contains(out, "Codex: not asked, since the question before had no answer; nothing changed.") {
		t.Fatalf("%v (%d waits)\n%s", err, waits, out)
	}
	untouched(t, w)
}

// With a person's deny of send, the sentences promise nothing that allow
// cannot do: the third unread line's sentence names no command, and the
// summary offers allow for find alone.
func TestPermissionsSetupUnreadWithADenyOfSend(t *testing.T) {
	w := newPermWorld(t)
	deny := "{\n  \"permissions\": {\n    \"deny\": [\n      \"mcp__aimem__send\"\n    ]\n  }\n}\n"
	os.WriteFile(w.paths.ClaudeSettings, []byte(deny), 0o644)
	out := w.run(t, true, "x\nx\nx\nn\n", "setup")
	if !strings.Contains(out, permUnread3) || !strings.Contains(out, "`aimem permissions allow claude` allows find.") {
		t.Fatalf("setup:\n%s", out)
	}
	for _, l := range strings.Split(out, "\n") {
		if strings.Contains(l, "Claude Code") && strings.Contains(l, "allows send") {
			t.Fatalf("a Claude Code sentence promises send: %s", l)
		}
	}
	if b, _ := os.ReadFile(w.paths.ClaudeSettings); string(b) != deny {
		t.Fatalf("the settings changed:\n%s", b)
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
// A person's rule for send reads "may not be able to", true for a
// deny and for an ask that someone answers.
func TestPermissionsSummaryPerTool(t *testing.T) {
	w := newPermWorld(t)
	os.WriteFile(w.paths.ClaudeSettings, []byte("{\n  \"permissions\": {\n    \"deny\": [\n      \"mcp__aimem__send\"\n    ]\n  }\n}\n"), 0o644)
	out := w.run(t, true, "y\nn\n", "setup")
	for _, want := range []string{"find: allowed by aimem", "send: your own rule applies", "a woken session may not be able to send its reply."} {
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
	unwritableRecord(t, w)
	out, err := w.setup("n\nn\n")
	if err == nil || strings.Count(out, "the answer no could not be recorded") != 2 {
		t.Fatalf("setup: %v\n%s", err, out)
	}
	untouched(t, w)
}

// The failure names the answer that was typed: a yes is never reported as
// "the answer no", and an empty line, which is no, is.
func TestPermissionsSetupFailureNamesTheAnswer(t *testing.T) {
	w := newPermWorld(t)
	unwritableRecord(t, w)
	out, err := w.setup("y\n\n")
	if err == nil || !strings.Contains(out, "Claude Code: the answer yes could not be recorded: ") ||
		!strings.Contains(out, "Codex: the answer no could not be recorded: ") || strings.Count(out, "could not be recorded") != 2 {
		t.Fatalf("setup: %v\n%s", err, out)
	}
}

// setup runs setup at a terminal with input, and returns what it printed.
func (w *permWorld) setup(input string) (string, error) {
	var out bytes.Buffer
	err := runPermissions([]string{"setup"}, permEnv{
		paths: w.paths, getenv: func(string) string { return "" }, in: strings.NewReader(input), out: &out, terminal: true,
		present: func(string) bool { return true }, now: time.Now, wait: time.Minute,
	})
	return out.String(), err
}

// unwritableRecord leaves the record readable but not replaceable.
func unwritableRecord(t *testing.T, w *permWorld) {
	t.Helper()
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
}

// TestPermissionsSummaryCells prints the summary for every pair of tool
// states and checks that each sentence is true in its cell: what it says a
// woken session can do, what it says revoke takes back, and when it offers
// allow.
func TestPermissionsSummaryCells(t *testing.T) {
	states := []string{clientperm.StateAimem, clientperm.StateOwn, clientperm.StateBoth, clientperm.StateNotSet, clientperm.StateOwnWin}
	for _, client := range []string{"claude", "codex"} {
		for _, send := range states {
			for _, find := range states {
				s := clientperm.ClientState{Client: client, Tools: []clientperm.ToolState{
					{Tool: "send", State: send, Detail: "d"}, {Tool: "find", State: find, Detail: "d"},
				}}
				line := permSummary(s)
				allowed := func(st string) bool {
					return st == clientperm.StateAimem || st == clientperm.StateOwn || st == clientperm.StateBoth
				}
				onlyAimem := send == clientperm.StateAimem && find == clientperm.StateAimem
				cell := client + " " + send + " / " + find + ": " + line
				t.Log(cell)
				// Revoke takes the permission back only where aimem's
				// entries are the only ones that allow both tools.
				if strings.Contains(line, "takes it back") != onlyAimem {
					t.Errorf("revoke promise: %s", cell)
				}
				if strings.Contains(line, "revoke") && !onlyAimem && !(send == clientperm.StateBoth && find == clientperm.StateBoth) {
					t.Errorf("names revoke: %s", cell)
				}
				if send == clientperm.StateBoth && find == clientperm.StateBoth && !strings.Contains(line, "yours still allow both") {
					t.Errorf("both: %s", cell)
				}
				can := strings.Contains(line, "may call aimem's send") || strings.Contains(line, "can send its reply")
				cannot := strings.Contains(line, "cannot send its reply") || strings.Contains(line, "may not be able to send")
				if allowed(send) != can || allowed(send) == cannot {
					t.Errorf("send: %s", cell)
				}
				// Only a missing entry is a certain refusal; a person's own
				// rule may ask someone who answers.
				if strings.Contains(line, "cannot send") != (send == clientperm.StateNotSet) {
					t.Errorf("cannot: %s", cell)
				}
				offers := strings.Contains(line, "permissions allow "+client)
				if offers != (send == clientperm.StateNotSet || find == clientperm.StateNotSet) {
					t.Errorf("allow offer: %s", cell)
				}
			}
		}
	}
}

// TestPermissionsQuestionCells reads the question in every cell setup asks
// in (a tool unset): it names only the tools a yes would write, says what a
// yes lets a turn do only for those, and says the other tool stays as it is.
func TestPermissionsQuestionCells(t *testing.T) {
	states := []string{clientperm.StateAimem, clientperm.StateOwn, clientperm.StateBoth, clientperm.StateNotSet, clientperm.StateOwnWin}
	for _, client := range []string{"claude", "codex"} {
		for _, send := range states {
			for _, find := range states {
				if send != clientperm.StateNotSet && find != clientperm.StateNotSet {
					continue // not asked
				}
				s := clientperm.ClientState{Client: client, Tools: []clientperm.ToolState{
					{Tool: "send", State: send, Detail: "d"}, {Tool: "find", State: find, Detail: "d"},
				}}
				q := permQuestionFor(s)
				cell := client + " " + send + " / " + find + ": " + q
				t.Log(cell)
				if send == clientperm.StateNotSet && find == clientperm.StateNotSet {
					if q != permQuestion(client) {
						t.Errorf("both unset: %s", cell)
					}
					continue
				}
				if strings.Contains(q, "send messages") != (send == clientperm.StateNotSet) ||
					strings.Contains(q, "read that name's conversations") != (find == clientperm.StateNotSet) {
					t.Errorf("what yes lets a turn do: %s", cell)
				}
				other, otherState := "find", find
				if send != clientperm.StateNotSet {
					other, otherState = "send", send
				}
				if !strings.Contains(q, "use aimem's "+map[string]string{"send": "find", "find": "send"}[other]+" without asking?") ||
					!strings.Contains(q, other+" is already "+otherState+" and stays so") && !strings.Contains(q, "your own rule for "+other+" stays as it is") {
					t.Errorf("the other tool: %s", cell)
				}
				if strings.Contains(q, "may not be able to send its reply") != (otherState == clientperm.StateOwnWin && other == "send") {
					t.Errorf("reply: %s", cell)
				}
				if strings.Contains(q, "Nothing else is allowed") || !strings.Contains(q, "takes back aimem's entries") {
					t.Errorf("revoke: %s", cell)
				}
			}
		}
	}
}

// With a person's deny of send, every question setup prints asks about find
// alone, and a yes writes find only.
func TestPermissionsSetupQuestionWithADenyOfSend(t *testing.T) {
	w := newPermWorld(t)
	os.WriteFile(w.paths.ClaudeSettings, []byte("{\n  \"permissions\": {\n    \"deny\": [\n      \"mcp__aimem__send\"\n    ]\n  }\n}\n"), 0o644)
	out := w.run(t, true, "maybe\ny\nn\n", "setup")
	if !strings.Contains(out, permReask2) || strings.Count(out, "Claude Code: may a session use aimem's find without asking?") != 2 {
		t.Fatalf("setup:\n%s", out)
	}
	for _, l := range strings.Split(out, "\n") {
		if strings.Contains(l, "Claude Code: may a session") && (strings.Contains(l, "send messages") || strings.Contains(l, "send and find")) {
			t.Fatalf("a question promises send: %s", l)
		}
	}
	b, _ := os.ReadFile(w.paths.ClaudeSettings)
	if !strings.Contains(string(b), "mcp__aimem__find") || strings.Count(string(b), "mcp__aimem__send") != 1 {
		t.Fatalf("settings:\n%s", b)
	}
}

// Where both tools are decided by the person's own rules, setup asks
// nothing for that client and changes nothing.
func TestPermissionsSetupDoesNotAskWhereOwnRulesDecideBoth(t *testing.T) {
	for _, settings := range []string{
		"{\n  \"permissions\": {\n    \"deny\": [\n      \"mcp__aimem__send\",\n      \"mcp__aimem__find\"\n    ]\n  }\n}\n",
		"{\n  \"permissions\": {\n    \"allow\": [\n      \"mcp__aimem__send\"\n    ],\n    \"deny\": [\n      \"mcp__aimem__find\"\n    ]\n  }\n}\n",
		"{\n  \"permissions\": {\n    \"allow\": [\n      \"mcp__aimem__send\",\n      \"mcp__aimem__find\"\n    ]\n  }\n}\n",
	} {
		w := newPermWorld(t)
		os.WriteFile(w.paths.ClaudeSettings, []byte(settings), 0o644)
		out := w.run(t, true, "y\nn\n", "setup")
		if strings.Contains(out, "Claude Code: may a session") || !strings.Contains(out, permQuestion("codex")) {
			t.Fatalf("setup asked Claude Code, or did not reach Codex:\n%s", out)
		}
		if b, _ := os.ReadFile(w.paths.ClaudeSettings); string(b) != settings {
			t.Fatalf("settings changed:\n%s", b)
		}
		if rec, _ := os.ReadFile(w.paths.Record); strings.Contains(string(rec), "claude") {
			t.Fatalf("recorded:\n%s", rec)
		}
	}
}

// aimem's rule beside a person's rule for every aimem tool: both are said,
// the status JSON carries it, and after revoke the person's rule still
// allows the tools.
func TestPermissionsClaudeBothOwners(t *testing.T) {
	for _, own := range []string{"mcp__aimem", "mcp__aimem__*", "mcp__aimem__send"} {
		t.Run(own, func(t *testing.T) {
			w := newPermWorld(t)
			w.run(t, false, "", "allow", "claude")
			raw, _ := os.ReadFile(w.paths.ClaudeSettings)
			body := strings.Replace(string(raw), "\"mcp__aimem__send\",", "\"mcp__aimem__send\",\n      \""+own+"\",", 1)
			if body == string(raw) {
				t.Fatalf("fixture:\n%s", raw)
			}
			os.WriteFile(w.paths.ClaudeSettings, []byte(body), 0o644)
			out := w.run(t, false, "")
			if strings.Contains(out, "takes it back") || !strings.Contains(out, clientperm.StateBoth) {
				t.Fatalf("status:\n%s", out)
			}
			if js := w.run(t, false, "", "--json"); !strings.Contains(js, `"`+clientperm.StateBoth+`"`) {
				t.Fatalf("json:\n%s", js)
			}
			w.run(t, false, "", "revoke", "claude")
			after := w.run(t, false, "", "--json")
			if strings.Contains(after, clientperm.StateAimem) || !strings.Contains(after, clientperm.StateOwn) {
				t.Fatalf("after revoke:\n%s", after)
			}
		})
	}
}

// The same in Codex: a person's server-wide approval beside aimem's tables.
func TestPermissionsCodexBothOwners(t *testing.T) {
	w := newPermWorld(t)
	w.run(t, false, "", "allow", "codex")
	raw, _ := os.ReadFile(w.paths.CodexConfig)
	body := strings.Replace(string(raw), "command = \"aimem\"\n", "command = \"aimem\"\ndefault_tools_approval_mode = \"approve\"\n", 1)
	os.WriteFile(w.paths.CodexConfig, []byte(body), 0o644)
	out := w.run(t, false, "")
	if strings.Contains(out, "takes it back") || strings.Count(out, clientperm.StateBoth) != 2 {
		t.Fatalf("status:\n%s", out)
	}
	if js := w.run(t, false, "", "--json"); !strings.Contains(js, `"`+clientperm.StateBoth+`"`) {
		t.Fatalf("json:\n%s", js)
	}
	w.run(t, false, "", "revoke", "codex")
	if after := w.run(t, false, "", "--json"); strings.Contains(after, clientperm.StateAimem) || !strings.Contains(after, clientperm.StateOwn) {
		t.Fatalf("after revoke:\n%s", after)
	}
}
