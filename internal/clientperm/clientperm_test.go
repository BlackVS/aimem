package clientperm

import (
	"bytes"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

var now = time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)

func scratch(t *testing.T) Paths {
	dir := t.TempDir()
	return Paths{
		ClaudeSettings: filepath.Join(dir, "claude", "settings.json"),
		CodexConfig:    filepath.Join(dir, "codex", "config.toml"),
		Record:         filepath.Join(dir, "state", "client-permissions.json"),
	}
}

// put writes content to path; absent (nil) leaves it missing.
func put(t *testing.T, path string, content []byte) {
	t.Helper()
	if content == nil {
		return
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, content, 0o644); err != nil {
		t.Fatal(err)
	}
}

// read is the file's bytes, nil when it does not exist.
func read(t *testing.T, path string) []byte {
	t.Helper()
	b, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func states(t *testing.T, s ClientState) string {
	t.Helper()
	var out []string
	for _, x := range s.Tools {
		out = append(out, x.Tool+"="+x.State)
	}
	return strings.Join(out, ",")
}

const (
	allAimem   = "send=" + StateAimem + ",find=" + StateAimem
	allOwn     = "send=" + StateOwn + ",find=" + StateOwn
	allNotSet  = "send=" + StateNotSet + ",find=" + StateNotSet
	sendOwnWin = "send=" + StateOwnWin + ",find=" + StateAimem
)

// A person's Claude Code settings in the layout Claude Code writes, with
// rules of their own beside the ones aimem adds.
const claudePerson = `{
  "model": "opus",
  "permissions": {
    "allow": [
      "Bash(git status)",
      "mcp__other__tool"
    ],
    "deny": [
      "WebFetch"
    ],
    "defaultMode": "auto"
  },
  "hooks": {
    "Stop": []
  }
}
`

// TestClaudeFileStates is rule C's table for Claude Code: each state of
// the settings file, through allow then revoke. Where the result says
// "same", the bytes after revoke equal the bytes before allow.
func TestClaudeFileStates(t *testing.T) {
	for _, c := range []struct {
		name       string
		before     []byte
		readOnly   bool
		allowErr   string // a refused allow leaves the file byte-identical
		afterAllow string // tool states after allow
		wroteBytes bool   // allow changed the file
	}{
		{name: "absent", before: nil, afterAllow: allAimem, wroteBytes: true},
		{name: "empty", before: []byte{}, afterAllow: allAimem, wroteBytes: true},
		{name: "valid without permissions", before: []byte("{\n  \"model\": \"opus\"\n}\n"), afterAllow: allAimem, wroteBytes: true},
		{name: "person's rules beside", before: []byte(claudePerson), afterAllow: allAimem, wroteBytes: true},
		{name: "four-space indent, CRLF, no final newline", before: []byte("{\r\n    \"permissions\": {\r\n        \"allow\": [\r\n            \"Read\"\r\n        ]\r\n    }\r\n}"), afterAllow: allAimem, wroteBytes: true},
		{name: "person's same entries", before: []byte("{\n  \"permissions\": {\n    \"allow\": [\n      \"mcp__aimem__send\",\n      \"mcp__aimem__find\"\n    ]\n  }\n}\n"), afterAllow: allOwn},
		{name: "person's server-wide entry", before: []byte("{\n  \"permissions\": {\n    \"allow\": [\n      \"mcp__aimem__*\"\n    ]\n  }\n}\n"), afterAllow: allOwn},
		{name: "person's deny of send", before: []byte("{\n  \"permissions\": {\n    \"deny\": [\n      \"mcp__aimem__send\"\n    ]\n  }\n}\n"), afterAllow: sendOwnWin, wroteBytes: true},
		{name: "unparsable", before: []byte("{\"permissions\": "), allowErr: "not a JSON object"},
		{name: "not an object", before: []byte("[1]\n"), allowErr: "not a JSON object"},
		{name: "not UTF-8", before: []byte("{\n  \"note\": \"caf\xe9\"\n}\n"), allowErr: "is not UTF-8 text; left untouched"},
		{name: "allow is not a list", before: []byte("{\"permissions\": {\"allow\": \"mcp__aimem__send\"}}\n"), allowErr: "permissions.allow is not a list"},
		{name: "read-only", before: []byte("{\n  \"model\": \"opus\"\n}\n"), readOnly: true, allowErr: "is read-only; left untouched"},
	} {
		t.Run(c.name, func(t *testing.T) {
			p := scratch(t)
			put(t, p.ClaudeSettings, c.before)
			if c.readOnly {
				if err := os.Chmod(p.ClaudeSettings, 0o444); err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { os.Chmod(p.ClaudeSettings, 0o644) })
			}
			s, err := Allow(p, "claude", now)
			if c.allowErr != "" {
				if err == nil || !strings.Contains(err.Error(), c.allowErr) {
					t.Fatalf("allow: %v, want %q", err, c.allowErr)
				}
				if got := read(t, p.ClaudeSettings); !bytes.Equal(got, c.before) {
					t.Fatalf("a refused allow changed the file:\n%s", got)
				}
				if rec, _ := ReadRecord(p.Record); rec.Clients["claude"] != nil {
					t.Fatalf("a refused allow left a record: %+v", rec.Clients["claude"])
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if got := states(t, s); got != c.afterAllow {
				t.Fatalf("after allow: %s, want %s", got, c.afterAllow)
			}
			after := read(t, p.ClaudeSettings)
			if changed := !bytes.Equal(after, c.before); changed != c.wroteBytes {
				t.Fatalf("allow changed the file: %v, want %v:\n%s", changed, c.wroteBytes, after)
			}
			keepsPerson(t, c.before, after)
			// allow is idempotent: a second run writes nothing.
			if _, err := Allow(p, "claude", now); err != nil {
				t.Fatal(err)
			}
			if again := read(t, p.ClaudeSettings); !bytes.Equal(again, after) {
				t.Fatalf("a second allow changed the file:\n%s", again)
			}
			s, err = Revoke(p, "claude", now)
			if err != nil {
				t.Fatal(err)
			}
			got := read(t, p.ClaudeSettings)
			if c.name == "four-space indent, CRLF, no final newline" {
				// Its layout is kept; the bytes are the same.
			}
			if !bytes.Equal(got, c.before) {
				t.Fatalf("revoke did not give back the file:\n%q\nwant\n%q", got, c.before)
			}
			if s.ByAimem() || s.Answer != "no" {
				t.Fatalf("after revoke: %+v", s)
			}
		})
	}
}

// keepsPerson checks that every rule string of before is still in after.
func keepsPerson(t *testing.T, before, after []byte) {
	t.Helper()
	if len(bytes.TrimSpace(before)) == 0 {
		return
	}
	var b, a map[string]any
	if json.Unmarshal(before, &b) != nil {
		return
	}
	if err := json.Unmarshal(after, &a); err != nil {
		t.Fatalf("allow wrote a file that does not parse: %v", err)
	}
	for k := range b {
		if _, ok := a[k]; !ok {
			t.Fatalf("allow dropped the key %q", k)
		}
	}
	bp, _ := b["permissions"].(map[string]any)
	ap, _ := a["permissions"].(map[string]any)
	for kind, l := range bp {
		list, ok := l.([]any)
		if !ok {
			continue
		}
		for _, r := range list {
			if !strings.Contains(string(after), r.(string)) {
				t.Fatalf("allow dropped the person's %s rule %v", kind, r)
			}
		}
		if _, ok := ap[kind]; !ok {
			t.Fatalf("allow dropped permissions.%s", kind)
		}
	}
}

// A person's same entry, added before aimem's allow, is theirs: revoke
// leaves it, and one added after allow is left too.
func TestClaudeRevokeKeepsAPersonsEntry(t *testing.T) {
	p := scratch(t)
	put(t, p.ClaudeSettings, []byte("{\n  \"permissions\": {\n    \"allow\": [\n      \"mcp__aimem__find\"\n    ]\n  }\n}\n"))
	s, err := Allow(p, "claude", now)
	if err != nil {
		t.Fatal(err)
	}
	if got := states(t, s); got != "send="+StateAimem+",find="+StateOwn {
		t.Fatalf("after allow: %s", got)
	}
	if _, err := Revoke(p, "claude", now); err != nil {
		t.Fatal(err)
	}
	s, _ = State(p, "claude")
	if got := states(t, s); got != "send="+StateNotSet+",find="+StateOwn {
		t.Fatalf("after revoke: %s", got)
	}
}

// codexServerTable is aimem's server as `codex mcp add` writes it, with a
// person's other server and settings around it.
const codexPerson = `model = "gpt-5"
approval_policy = "on-request"

[mcp_servers.aimem]
command = "aimem"
args = ["mcp"]

[mcp_servers.other]
command = "other"

[mcp_servers.other.tools.write]
approval_mode = "approve"
`

// TestCodexFileStates is rule C's table for Codex's config.toml.
func TestCodexFileStates(t *testing.T) {
	for _, c := range []struct {
		name       string
		before     []byte
		readOnly   bool
		allowErr   string
		afterAllow string
		wroteBytes bool
	}{
		{name: "absent", before: nil, allowErr: "aimem's MCP server is not registered"},
		{name: "empty", before: []byte{}, allowErr: "is not registered"},
		{name: "without aimem's server", before: []byte("model = \"gpt-5\"\n"), allowErr: "is not registered"},
		{name: "valid without the tables", before: []byte(codexPerson), afterAllow: allAimem, wroteBytes: true},
		{name: "no final newline", before: []byte("[mcp_servers.aimem]\ncommand = \"aimem\""), afterAllow: allAimem, wroteBytes: true},
		{name: "CRLF", before: []byte("[mcp_servers.aimem]\r\ncommand = \"aimem\"\r\nargs = [\"mcp\"]\r\n"), afterAllow: allAimem, wroteBytes: true},
		{name: "person's same tables", before: []byte(codexPerson + "\n[mcp_servers.aimem.tools.send]\napproval_mode = \"approve\"\n\n[mcp_servers.aimem.tools.find]\napproval_mode = \"approve\"\n"), afterAllow: allOwn},
		{name: "0.17.0's hand-added server default", before: []byte("[mcp_servers.aimem]\ncommand = \"aimem\"\nargs = [\"mcp\"]\ndefault_tools_approval_mode = \"approve\"\n"), afterAllow: allOwn},
		{name: "person's prompt for send", before: []byte(codexPerson + "\n[mcp_servers.aimem.tools.send]\napproval_mode = \"prompt\"\n"), afterAllow: sendOwnWin, wroteBytes: true},
		{name: "server as an inline table", before: []byte("[mcp_servers]\naimem = { command = \"aimem\", args = [\"mcp\"] }\n"), allowErr: "cannot be added"},
		{name: "unparsable", before: []byte("[mcp_servers.aimem\ncommand = \"aimem\"\n"), allowErr: "does not parse"},
		{name: "read-only", before: []byte(codexPerson), readOnly: true, allowErr: "is read-only; left untouched"},
	} {
		t.Run(c.name, func(t *testing.T) {
			p := scratch(t)
			put(t, p.CodexConfig, c.before)
			if c.readOnly {
				if err := os.Chmod(p.CodexConfig, 0o444); err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { os.Chmod(p.CodexConfig, 0o644) })
			}
			s, err := Allow(p, "codex", now)
			if c.allowErr != "" {
				if err == nil || !strings.Contains(err.Error(), c.allowErr) {
					t.Fatalf("allow: %v, want %q", err, c.allowErr)
				}
				if got := read(t, p.CodexConfig); !bytes.Equal(got, c.before) {
					t.Fatalf("a refused allow changed the file:\n%s", got)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if got := states(t, s); got != c.afterAllow {
				t.Fatalf("after allow: %s, want %s", got, c.afterAllow)
			}
			after := read(t, p.CodexConfig)
			if changed := !bytes.Equal(after, c.before); changed != c.wroteBytes {
				t.Fatalf("allow changed the file: %v, want %v:\n%s", changed, c.wroteBytes, after)
			}
			// Every byte outside aimem's tables is kept: the file before is
			// a prefix of the file after.
			if !bytes.HasPrefix(after, c.before) {
				t.Fatalf("allow changed bytes outside its tables:\n%s", after)
			}
			if _, err := Allow(p, "codex", now); err != nil {
				t.Fatal(err)
			}
			if again := read(t, p.CodexConfig); !bytes.Equal(again, after) {
				t.Fatalf("a second allow changed the file:\n%s", again)
			}
			if _, err := Revoke(p, "codex", now); err != nil {
				t.Fatal(err)
			}
			if got := read(t, p.CodexConfig); !bytes.Equal(got, c.before) {
				t.Fatalf("revoke did not give back the file:\n%q\nwant\n%q", got, c.before)
			}
		})
	}
}

// Codex's own writer may reformat config.toml after aimem wrote it: revoke
// still removes aimem's tables, and only them.
func TestCodexRevokeAfterTheFileWasRewritten(t *testing.T) {
	p := scratch(t)
	put(t, p.CodexConfig, []byte(codexPerson))
	if _, err := Allow(p, "codex", now); err != nil {
		t.Fatal(err)
	}
	rewritten := strings.ReplaceAll(string(read(t, p.CodexConfig)), codexComment+"\n", "")
	rewritten = strings.ReplaceAll(rewritten, "approval_mode = \"approve\"", "approval_mode =  \"approve\"")
	put(t, p.CodexConfig, []byte(rewritten))
	if _, err := Revoke(p, "codex", now); err != nil {
		t.Fatal(err)
	}
	s, _ := State(p, "codex")
	if got := states(t, s); got != allNotSet {
		t.Fatalf("after revoke: %s\n%s", got, read(t, p.CodexConfig))
	}
	if !strings.Contains(string(read(t, p.CodexConfig)), "[mcp_servers.other.tools.write]") {
		t.Fatal("revoke removed the person's table of another server")
	}
}

// A table aimem wrote that a person then extended is theirs to keep.
func TestCodexRevokeKeepsAnExtendedTable(t *testing.T) {
	p := scratch(t)
	put(t, p.CodexConfig, []byte(codexPerson))
	if _, err := Allow(p, "codex", now); err != nil {
		t.Fatal(err)
	}
	extended := strings.Replace(string(read(t, p.CodexConfig)), "[mcp_servers.aimem.tools.send]\napproval_mode = \"approve\"\n",
		"[mcp_servers.aimem.tools.send]\napproval_mode = \"approve\"\nnote = \"mine\"\n", 1)
	put(t, p.CodexConfig, []byte(extended))
	if _, err := Revoke(p, "codex", now); err != nil {
		t.Fatal(err)
	}
	got := string(read(t, p.CodexConfig))
	if !strings.Contains(got, "note = \"mine\"") || strings.Contains(got, "[mcp_servers.aimem.tools.find]") {
		t.Fatalf("after revoke:\n%s", got)
	}
}

func TestDeclineChangesNoFile(t *testing.T) {
	p := scratch(t)
	put(t, p.ClaudeSettings, []byte(claudePerson))
	if err := Decline(p, "claude", now); err != nil {
		t.Fatal(err)
	}
	if got := read(t, p.ClaudeSettings); string(got) != claudePerson {
		t.Fatalf("decline changed the file:\n%s", got)
	}
	s, _ := State(p, "claude")
	if s.Answer != "no" || states(t, s) != allNotSet {
		t.Fatalf("after decline: %+v", s)
	}
}

func TestOpenCodeIsNeverWritten(t *testing.T) {
	p := scratch(t)
	s, err := Allow(p, "opencode", now)
	if err != nil || s.Note == "" || len(s.Tools) != 0 {
		t.Fatalf("%+v %v", s, err)
	}
	if read(t, p.Record) != nil {
		t.Fatal("allow opencode wrote a record")
	}
}

// A record that does not parse stops every change: aimem cannot know what
// it wrote.
func TestABrokenRecordStopsChanges(t *testing.T) {
	p := scratch(t)
	put(t, p.ClaudeSettings, []byte(claudePerson))
	put(t, p.Record, []byte("{"))
	if _, err := Allow(p, "claude", now); err == nil {
		t.Fatal("allow ran over a broken record")
	}
	if got := read(t, p.ClaudeSettings); string(got) != claudePerson {
		t.Fatal("the file changed")
	}
}

// A file write that fails after the record was written puts the record
// back, so the record never names entries that are not in the file.
func TestAFailedWriteRestoresTheRecord(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("a directory's write permission is not enforced on Windows")
	}
	p := scratch(t)
	put(t, p.ClaudeSettings, []byte(claudePerson))
	dir := filepath.Dir(p.ClaudeSettings)
	os.Chmod(dir, 0o555)
	t.Cleanup(func() { os.Chmod(dir, 0o755) })
	if os.WriteFile(filepath.Join(dir, "probe"), nil, 0o644) == nil {
		t.Skip("running as a user who writes into a read-only directory")
	}
	if _, err := Allow(p, "claude", now); err == nil {
		t.Fatal("allow succeeded into a read-only directory")
	}
	rec, err := ReadRecord(p.Record)
	if err != nil || rec.Clients["claude"] != nil {
		t.Fatalf("the record after a failed write: %+v %v", rec.Clients["claude"], err)
	}
}

// A settings file that is a link (dotfiles kept in a repository) stays a
// link: the change is written where it leads.
func TestALinkedSettingsFileStaysALink(t *testing.T) {
	p := scratch(t)
	real := filepath.Join(filepath.Dir(p.Record), "dotfiles", "settings.json")
	put(t, real, []byte(claudePerson))
	os.MkdirAll(filepath.Dir(p.ClaudeSettings), 0o755)
	if err := os.Symlink(real, p.ClaudeSettings); err != nil {
		t.Skipf("no symlinks here: %v", err)
	}
	if _, err := Allow(p, "claude", now); err != nil {
		t.Fatal(err)
	}
	fi, err := os.Lstat(p.ClaudeSettings)
	if err != nil || fi.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("the link was replaced: %v %v", fi.Mode(), err)
	}
	if !strings.Contains(string(read(t, real)), "mcp__aimem__send") {
		t.Fatal("the change did not reach the link's target")
	}
	if _, err := Revoke(p, "claude", now); err != nil {
		t.Fatal(err)
	}
	if got := read(t, real); string(got) != claudePerson {
		t.Fatalf("revoke did not give back the target:\n%s", got)
	}
}

// Forget drops the answer only; the client's file is not touched.
func TestForgetDropsOnlyTheAnswer(t *testing.T) {
	p := scratch(t)
	put(t, p.ClaudeSettings, []byte(claudePerson))
	if _, err := Revoke(p, "claude", now); err != nil {
		t.Fatal(err)
	}
	if err := Forget(p, "claude"); err != nil {
		t.Fatal(err)
	}
	s, _ := State(p, "claude")
	if s.Answer != "" || string(read(t, p.ClaudeSettings)) != claudePerson {
		t.Fatalf("after forget: %+v", s)
	}
}
