package clientperm

import (
	"bytes"
	"strings"
	"testing"

	"github.com/BurntSushi/toml"
)

// codexAllowed writes codexPerson (or before), allows, and returns the
// file aimem wrote.
func codexAllowed(t *testing.T, p Paths, before string) string {
	t.Helper()
	put(t, p.CodexConfig, []byte(before))
	if _, err := Allow(p, "codex", now); err != nil {
		t.Fatal(err)
	}
	return string(read(t, p.CodexConfig))
}

// codexRefused checks a revoke that must change nothing and keep the
// record: the approvals stay aimem's, so a later revoke still finds them.
func codexRefused(t *testing.T, p Paths, file string) {
	t.Helper()
	_, err := Revoke(p, "codex", now)
	if err == nil || !strings.Contains(err.Error(), "remove them by hand") {
		t.Fatalf("revoke: %v, want a refusal", err)
	}
	if got := string(read(t, p.CodexConfig)); got != file {
		t.Fatalf("a refused revoke changed the file:\n%s", got)
	}
	s, _ := State(p, "codex")
	if s.Answer != "yes" || !s.ByAimem() {
		t.Fatalf("a refused revoke dropped the record: %+v", s)
	}
}

func codexRevoked(t *testing.T, p Paths) string {
	t.Helper()
	if _, err := Revoke(p, "codex", now); err != nil {
		t.Fatal(err)
	}
	s, _ := State(p, "codex")
	got := string(read(t, p.CodexConfig))
	if states(t, s) != allNotSet {
		t.Fatalf("after revoke: %s\n%s", states(t, s), got)
	}
	if !strings.Contains(got, "[mcp_servers.other.tools.write]") {
		t.Fatalf("revoke removed the person's table of another server:\n%s", got)
	}
	return got
}

// A key a person added to aimem's last table must not move into the table
// above when the block is cut out: the revoke is refused.
func TestCodexRevokeRefusesAnExtendedLastTable(t *testing.T) {
	p := scratch(t)
	file := codexAllowed(t, p, codexPerson) + "enabled = false\n"
	put(t, p.CodexConfig, []byte(file))
	codexRefused(t, p, file)
	var cfg map[string]any
	if _, err := toml.Decode(string(read(t, p.CodexConfig)), &cfg); err != nil {
		t.Fatal(err)
	}
	server := cfg["mcp_servers"].(map[string]any)["aimem"].(map[string]any)
	find, _ := codexToolTable(server, "find")
	if _, moved := server["enabled"]; moved || find["enabled"] != false {
		t.Fatalf("the person's key is not where they wrote it: %v", server)
	}
}

// The same for the first table.
func TestCodexRevokeRefusesAnExtendedFirstTable(t *testing.T) {
	p := scratch(t)
	file := strings.Replace(codexAllowed(t, p, codexPerson), "[mcp_servers.aimem.tools.send]\napproval_mode = \"approve\"\n",
		"[mcp_servers.aimem.tools.send]\napproval_mode = \"approve\"\nnote = \"mine\"\n", 1)
	put(t, p.CodexConfig, []byte(file))
	codexRefused(t, p, file)
}

// A person's multi-line string that looks like aimem's table comes back
// byte for byte.
func TestCodexRevokeKeepsALookAlikeString(t *testing.T) {
	p := scratch(t)
	before := "notes = \"\"\"\n[mcp_servers.aimem.tools.send]\napproval_mode = \"approve\"\n[next example]\n\"\"\"\n" + codexPerson
	codexAllowed(t, p, before)
	if got := codexRevoked(t, p); got != before {
		t.Fatalf("revoke changed the person's bytes:\n%s", got)
	}
}

// Codex or a person may rewrite the value in single quotes, the header in
// another form, or drop aimem's comment: revoke still removes the tables.
func TestCodexRevokeAfterAnotherForm(t *testing.T) {
	for name, rewrite := range map[string]func(string) string{
		"single quotes": func(s string) string { return strings.ReplaceAll(s, `"approve"`, `'approve'`) },
		"header form": func(s string) string {
			return strings.Replace(s, "[mcp_servers.aimem.tools.send]", `[ mcp_servers.aimem.tools."send" ] # mine`, 1)
		},
		"no comment, wider spaces": func(s string) string {
			s = strings.ReplaceAll(s, codexComment+"\n", "")
			return strings.ReplaceAll(s, `approval_mode = "approve"`, `approval_mode =  "approve"`)
		},
	} {
		t.Run(name, func(t *testing.T) {
			p := scratch(t)
			put(t, p.CodexConfig, []byte(rewrite(codexAllowed(t, p, codexPerson))))
			got := codexRevoked(t, p)
			if strings.Contains(got, "tools.send") || strings.Contains(got, "tools.find") || strings.Contains(got, codexComment) {
				t.Fatalf("an aimem table or its comment stayed:\n%s", got)
			}
		})
	}
}

// A table in a form revoke cannot find by its header (here the tools
// written as inline tables) is refused, never recorded as no while the
// approval is still active.
func TestCodexRevokeRefusesAFormItCannotFind(t *testing.T) {
	p := scratch(t)
	codexAllowed(t, p, codexPerson)
	file := codexPerson + "\n[mcp_servers.aimem.tools]\nsend = { approval_mode = \"approve\" }\nfind = { approval_mode = \"approve\" }\n"
	put(t, p.CodexConfig, []byte(file))
	codexRefused(t, p, file)
}

// A table a person set to another mode is theirs: revoke leaves it and
// removes the other.
func TestCodexRevokeLeavesAModeThePersonChanged(t *testing.T) {
	p := scratch(t)
	file := strings.Replace(codexAllowed(t, p, codexPerson), "[mcp_servers.aimem.tools.send]\napproval_mode = \"approve\"",
		"[mcp_servers.aimem.tools.send]\napproval_mode = \"prompt\"", 1)
	put(t, p.CodexConfig, []byte(file))
	if _, err := Revoke(p, "codex", now); err != nil {
		t.Fatal(err)
	}
	got := string(read(t, p.CodexConfig))
	if !strings.Contains(got, "approval_mode = \"prompt\"") || strings.Contains(got, "tools.find") {
		t.Fatalf("after revoke:\n%s", got)
	}
}

// The check both edits rest on: a key moved to another table, or a changed
// string, is not "the same but for aimem's tables".
func TestCodexSameBut(t *testing.T) {
	base := "[mcp_servers.aimem]\ncommand = \"aimem\"\n"
	with := base + "\n[mcp_servers.aimem.tools.find]\napproval_mode = \"approve\"\n"
	for _, c := range []struct {
		name          string
		before, after string
		want          bool
	}{
		{"exactly the table removed", with, base, true},
		{"a key moved to the server", with + "enabled = false\n", base + "enabled = false\n", false},
		{"a string changed", "s = \"a\"\n" + with, "s = \"b\"\n" + base, false},
		{"an unparsable result", with, base + "[x", false},
	} {
		if got := codexSameBut([]byte(c.before), []byte(c.after), []string{"find"}); got != c.want {
			t.Errorf("%s: %v, want %v", c.name, got, c.want)
		}
	}
	if !bytes.Contains([]byte(with), []byte("tools.find")) {
		t.Fatal("fixture")
	}
}

// A look-alike in a person's string after aimem's tables, once the block
// no longer matches: the header removal would cut the string, and the
// parsed comparison refuses it.
func TestCodexRevokeRefusesToCutAString(t *testing.T) {
	p := scratch(t)
	file := strings.ReplaceAll(codexAllowed(t, p, codexPerson), `"approve"`, `'approve'`) +
		"\n[mcp_servers.other2]\nnotes = \"\"\"\n[mcp_servers.aimem.tools.find]\napproval_mode = \"approve\"\n[end]\n\"\"\"\n"
	put(t, p.CodexConfig, []byte(file))
	codexRefused(t, p, file)
}
