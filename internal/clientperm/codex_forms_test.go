package clientperm

import (
	"regexp"
	"strings"
	"testing"

	"github.com/BurntSushi/toml"
)

// The forms of config.toml around aimem's server, by what aimem does to
// them. Each cell has one of two outcomes, and no third:
//
//   - ok: exactly aimem's lines are added (allow) or removed (revoke), and
//     every other line stays byte for byte. On the header path, blank
//     separator lines aimem added may stay;
//   - refused: an error, the file unchanged, and the record as it was (a
//     refused revoke still owns its tools, so a later revoke finds them).
//
// The columns: allow on the row's file; revoke after the row's edit; and
// revoke after the row's edit plus a reformat that drops aimem's comment
// line, as Codex's own writer may, which leaves only the header path.
// "none" in a revoke column: allow wrote nothing, and revoke has nothing
// to remove.
func TestCodexForms(t *testing.T) {
	crlf := strings.ReplaceAll(codexPerson, "\n", "\r\n")
	same := func(s string) string { return s }
	insertBefore := func(anchor, text string) func(string) string {
		return func(s string) string { return strings.Replace(s, anchor, text+anchor, 1) }
	}
	sendBlock := "[mcp_servers.aimem.tools.send]\napproval_mode = \"approve\"\n"
	rows := []struct {
		name                    string
		before                  string
		edit                    func(string) string
		allow, revoke, reformat string
	}{
		{"tools absent", codexPerson, same, "ok", "ok", "ok"},
		{"tools inline and empty", "[mcp_servers.aimem]\ncommand = \"aimem\"\ntools = {}\n", same, "refused", "none", "none"},
		{"tools inline", "[mcp_servers.aimem]\ncommand = \"aimem\"\ntools = { other = { approval_mode = \"prompt\" } }\n", same, "refused", "none", "none"},
		{"tools by dotted keys", "[mcp_servers.aimem]\ncommand = \"aimem\"\ntools.other.approval_mode = \"prompt\"\n", same, "refused", "none", "none"},
		{"the person's tables as aimem writes them", codexPerson + "\n" + sendBlock + "\n[mcp_servers.aimem.tools.find]\napproval_mode = \"approve\"\n", same, "ok", "none", "none"},
		{"a header in another form", codexPerson, func(s string) string {
			return strings.Replace(s, "[mcp_servers.aimem.tools.send]", `[ mcp_servers.aimem.tools."send" ] # mine`, 1)
		}, "ok", "ok", "ok"},
		{"a person's comment before aimem's tables", codexPerson, insertBefore(codexComment, "# mine\n"), "ok", "ok", "ok"},
		{"a person's comment and table between aimem's tables", codexPerson,
			insertBefore("[mcp_servers.aimem.tools.find]", "# work profile\n[profiles.work]\nmodel = \"o3\"\n\n"), "ok", "ok", "ok"},
		{"a person's comment after aimem's tables", codexPerson, func(s string) string { return s + "# end\n" }, "ok", "ok", "ok"},
		{"a person's key in the first table", codexPerson, func(s string) string {
			return strings.Replace(s, sendBlock, sendBlock+"note = \"mine\"\n", 1)
		}, "ok", "refused", "refused"},
		{"a person's key in the last table", codexPerson, func(s string) string { return s + "enabled = false\n" }, "ok", "refused", "refused"},
		{"other quoting of the value", codexPerson, func(s string) string { return strings.ReplaceAll(s, `"approve"`, `'approve'`) }, "ok", "ok", "ok"},
		{"a table set to another mode", codexPerson, func(s string) string {
			return strings.Replace(s, sendBlock, "[mcp_servers.aimem.tools.send]\napproval_mode = \"prompt\"\n", 1)
		}, "ok", "ok", "ok"},
		{"CRLF", crlf, same, "ok", "ok", "ok"},
		{"no final newline", strings.TrimSuffix(codexPerson, "\n"), same, "ok", "ok", "ok"},
		{"a BOM", "\xef\xbb\xbf" + codexPerson, same, "ok", "ok", "ok"},
		{"the person's own table for send", codexPerson + "\n" + sendBlock, same, "ok", "ok", "ok"},
		{"a BOM directly before aimem's header", "\xef\xbb\xbf" + codexPerson[strings.Index(codexPerson, "[mcp_servers.aimem]"):], same, "ok", "ok", "ok"},
		{"a BOM directly before aimem's tables, moved to the top", "\xef\xbb\xbf" + codexPerson[strings.Index(codexPerson, "[mcp_servers.aimem]"):], func(s string) string {
			s = strings.TrimPrefix(s, "\xef\xbb\xbf")
			at := strings.Index(s, codexComment)
			return "\xef\xbb\xbf" + s[at:] + "\n" + strings.TrimRight(s[:at], "\n") + "\n"
		}, "ok", "ok", "ok"},
		{"the person's server-wide approval beside aimem's tables", codexPerson, insertBefore("args = [\"mcp\"]", "default_tools_approval_mode = \"approve\"\n"), "ok", "ok", "ok"},
	}
	for _, r := range rows {
		t.Run(r.name+"/allow", func(t *testing.T) {
			p := scratch(t)
			put(t, p.CodexConfig, []byte(r.before))
			_, err := Allow(p, "codex", now)
			got := string(read(t, p.CodexConfig))
			switch r.allow {
			case "refused":
				s, _ := State(p, "codex")
				if err == nil || got != r.before || s.Answer != "" {
					t.Fatalf("want refused: %v, answer %q\n%s", err, s.Answer, got)
				}
			case "ok":
				if err != nil {
					t.Fatal(err)
				}
				prefix := r.before
				if !strings.HasSuffix(prefix, "\n") {
					prefix += "\n"
				}
				if !strings.HasPrefix(got, prefix) {
					t.Fatalf("allow changed the person's bytes:\n%q", got)
				}
				for _, l := range strings.SplitAfter(got[len(prefix):], "\n") {
					if l = strings.TrimRight(l, "\r\n"); l != "" && l != codexComment && l != codexTable("send") &&
						l != codexTable("find") && l != `approval_mode = "approve"` {
						t.Fatalf("allow added a line that is not aimem's: %q", l)
					}
				}
			}
		})
		for _, col := range []struct {
			name, want string
			reformat   bool
		}{{"revoke", r.revoke, false}, {"revoke after a reformat", r.reformat, true}} {
			t.Run(r.name+"/"+col.name, func(t *testing.T) {
				p := scratch(t)
				put(t, p.CodexConfig, []byte(r.before))
				Allow(p, "codex", now)
				file := r.edit(string(read(t, p.CodexConfig)))
				if col.reformat {
					file = strings.Replace(strings.Replace(file, codexComment+"\r\n", "", 1), codexComment+"\n", "", 1)
				}
				put(t, p.CodexConfig, []byte(file))
				before, _ := State(p, "codex")
				owned := map[string]bool{}
				for _, ts := range before.Tools {
					owned[ts.Tool] = ts.State == StateAimem || ts.State == StateBoth
				}
				_, err := Revoke(p, "codex", now)
				got := string(read(t, p.CodexConfig))
				after, _ := State(p, "codex")
				switch col.want {
				case "refused":
					if err == nil || got != file || after.Answer != "yes" || !after.ByAimem() {
						t.Fatalf("want refused with the record kept: %v, %+v\n%s", err, after, got)
					}
				case "none":
					if err != nil || got != file {
						t.Fatalf("want no change: %v\n%s", err, got)
					}
				case "ok":
					if err != nil {
						t.Fatal(err)
					}
					if after.ByAimem() {
						t.Fatalf("aimem's approval stayed: %+v", after)
					}
					removedOnlyAimems(t, file, got, owned)
				}
			})
		}
	}
}

// removedOnlyAimems checks, independently of the code under test, that
// after is before with whole lines removed, and that every removed line is
// aimem's: blank, aimem's comment, a header of a table aimem owned, or a
// line that sets approval_mode to approve; and that every aimem-owned
// table's header is gone.
func removedOnlyAimems(t *testing.T, before, after string, owned map[string]bool) {
	t.Helper()
	header := regexp.MustCompile(`^\s*\[\s*([^\[\]#]+?)\s*\]\s*(#.*)?$`)
	key := func(l string) string {
		m := header.FindStringSubmatch(l)
		if m == nil {
			return ""
		}
		k := strings.NewReplacer(" ", "", `"`, "", "'", "").Replace(m[1])
		return k
	}
	aimems := func(l string) bool {
		l = strings.TrimRight(l, "\r\n")
		if strings.TrimSpace(l) == "" || l == codexComment {
			return true
		}
		for tool, mine := range owned {
			if mine && key(l) == "mcp_servers.aimem.tools."+tool {
				return true
			}
		}
		var kv map[string]any
		_, err := toml.Decode(l, &kv)
		return err == nil && len(kv) == 1 && kv["approval_mode"] == "approve"
	}
	// The byte-order mark is not part of a line: it stays exactly where the
	// file had one.
	const bom = "\xef\xbb\xbf"
	if strings.HasPrefix(before, bom) != strings.HasPrefix(after, bom) {
		t.Fatalf("revoke changed the byte-order mark: %q", after)
	}
	before, after = strings.TrimPrefix(before, bom), strings.TrimPrefix(after, bom)
	b := strings.SplitAfter(before, "\n")
	a := strings.SplitAfter(after, "\n")
	j := 0
	for _, l := range b {
		if l == "" {
			continue
		}
		if j < len(a) && (l == a[j] || (j == len(a)-1 && strings.TrimRight(l, "\r\n") == a[j])) {
			j++
			continue
		}
		if !aimems(l) {
			t.Fatalf("revoke removed a line that is not aimem's: %q\n--- after:\n%s", l, after)
		}
	}
	for ; j < len(a); j++ {
		if a[j] != "" {
			t.Fatalf("revoke changed or added %q\n--- after:\n%s", a[j], after)
		}
	}
	if strings.Contains(after, codexComment) {
		t.Fatalf("aimem's comment stayed:\n%s", after)
	}
	for _, l := range a {
		for tool, mine := range owned {
			if mine && key(l) == "mcp_servers.aimem.tools."+tool {
				t.Fatalf("aimem's table for %s stayed:\n%s", tool, after)
			}
		}
	}
}
