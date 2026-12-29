package process

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"
)

// roleSet is a valid set but for its templates, given as kind -> file.
func roleSet(templates map[string]string) *Bundle {
	m := Manifest{Version: 1, Handbook: "p/h.md", Templates: map[string]string{}}
	b := &Bundle{Version: 1, Manifest: "p/m.json", Files: map[string][]byte{"p/h.md": []byte("rules\n")}}
	for kind, body := range templates {
		m.Templates[kind] = "p/" + kind + ".json"
		b.Files["p/"+kind+".json"] = []byte(body)
	}
	b.Files["p/m.json"], _ = json.Marshal(m)
	return b
}

func roleFile(name, reportsTo string, text ...string) string {
	b, _ := json.Marshal(map[string]any{"version": 1, "role": name, "reports_to": reportsTo, "text": text})
	return string(b)
}

// store is what the hub does with a set that arrives: the set's own check,
// then the roles'.
func store(b *Bundle) error {
	if err := b.Validate(); err != nil {
		return err
	}
	return b.CheckRoles()
}

// roleChain is n roles, r00 to the last, each reporting to the next; the
// last reports to end.
func roleChain(n int, end string) map[string]string {
	out := map[string]string{}
	for i := range n {
		name, to := fmt.Sprintf("r%02d", i), fmt.Sprintf("r%02d", i+1)
		if i == n-1 {
			to = end
		}
		out["role-"+name] = roleFile(name, to, "x")
	}
	return out
}

// What the check decides, by the row numbers of the table in the pull request
// that added it. want "" is accepted.
func TestRoleFiles(t *testing.T) {
	one := func(kind, body string) map[string]string { return map[string]string{kind: body} }
	raw := func(fields string) map[string]string { return one("role-a", "{"+fields+"}") }
	text := func(lines ...string) map[string]string { return one("role-a", roleFile("a", "", lines...)) }
	n32, n33 := strings.Repeat("n", 32), strings.Repeat("n", 33)
	const missing = `reports_to is missing; write "" for a role that answers to the person`
	const noPerson = "reports_to never reaches a role that answers to the person: "
	for _, c := range []struct {
		name string
		set  map[string]string
		want string
	}{
		{"1 no role", one("task", `{"title":""}`), ""},
		{"1 the kinds role and roles", map[string]string{"role": `{"any":1}`, "roles": `[]`}, ""},
		{"2 empty name", one("role-", roleFile("", "", "x")), `the name after "role-" is empty`},
		{"3 32 characters", one("role-"+n32, roleFile(n32, "", "x")), ""},
		{"3 33 characters", one("role-"+n33, roleFile(n33, "", "x")), "the name is 33 characters, more than 32"},
		{"4 begins with a dash", one("role--x", roleFile("-x", "", "x")), "role file role--x: the name must begin with a letter or a digit"},
		{"4 begins with a dot", one("role-..", roleFile("..", "", "x")), "must begin with a letter or a digit"},
		{"4 begins with an underscore", one("role-_x", roleFile("_x", "", "x")), "must begin with a letter or a digit"},
		{"4 dot, underscore and dash inside", one("role-a.b_c-9", roleFile("a.b_c-9", "", "x")), ""},
		{"5 uppercase", one("role-A", roleFile("A", "", "x")), `template kind "role-A" is not a plain name`},
		{"5 a space", one("role-a b", roleFile("a b", "", "x")), "is not a plain name"},
		{"5 not ASCII", one("role-é", roleFile("é", "", "x")), "is not a plain name"},
		{"5 a kind of 65", one("role-"+strings.Repeat("n", 60), "{}"), "is not a plain name"},
		{"6 not JSON", one("role-a", "role a"), "template role-a is not valid JSON"},
		{"6 an empty file", one("role-a", ""), "template role-a is not valid JSON"},
		{"6 a byte order mark", one("role-a", "\ufeff"+roleFile("a", "", "x")), "template role-a is not valid JSON"},
		{"6 data after the object", one("role-a", roleFile("a", "", "x")+"{}"), "template role-a is not valid JSON"},
		{"7 not UTF-8", raw(`"version":1,"role":"a","reports_to":"","text":["` + "\xff" + `"]`), "the file is not UTF-8"},
		{"8 unknown field", raw(`"version":1,"role":"a","reports_to":"","text":["x"],"leads":[]`), `not a role file: unknown field "leads"`},
		{"8 text is a string", raw(`"version":1,"role":"a","reports_to":"","text":"x"`), "not a role file: text cannot be a JSON string"},
		{"8 a line is a number", raw(`"version":1,"role":"a","reports_to":"","text":[1]`), "not a role file: text cannot be a JSON number"},
		{"8 version is a string", raw(`"version":"1","role":"a","reports_to":"","text":["x"]`), "not a role file: version cannot be a JSON string"},
		{"8 version is 1.0", raw(`"version":1.0,"role":"a","reports_to":"","text":["x"]`), "not a role file: version cannot be a JSON number 1.0"},
		{"8 an array", one("role-a", "[]"), "not a role file: the file cannot be a JSON array"},
		{"8 a string", one("role-a", `"x"`), "not a role file: the file cannot be a JSON string"},
		{"9 version absent", raw(`"role":"a","reports_to":"","text":["x"]`), "version 0 is not supported (want 1)"},
		{"9 version null", raw(`"version":null,"role":"a","reports_to":"","text":["x"]`), "version 0 is not supported"},
		{"9 version 0", raw(`"version":0,"role":"a","reports_to":"","text":["x"]`), "version 0 is not supported"},
		{"9 version 2", raw(`"version":2,"role":"a","reports_to":"","text":["x"]`), "version 2 is not supported"},
		{"9 the file is null", one("role-a", "null"), "version 0 is not supported"},
		{"10 role absent", raw(`"version":1,"reports_to":"","text":["x"]`), `the file says role ""`},
		{"10 role in another case", one("role-a", roleFile("A", "", "x")), `the file says role "A"`},
		{"10 another role", one("role-a", roleFile("b", "", "x")), `the file says role "b"`},
		{"10 the whole kind", one("role-a", roleFile("role-a", "", "x")), `the file says role "role-a"`},
		{"11 answers to the person", text("x"), ""},
		{"11 two that answer to the person", map[string]string{"role-a": roleFile("a", "", "x"), "role-b": roleFile("b", "", "x")}, ""},
		{"12 reports_to absent", raw(`"version":1,"role":"a","text":["x"]`), missing},
		{"12 reports_to null", raw(`"version":1,"role":"a","reports_to":null,"text":["x"]`), missing},
		{"13 a role of the set", map[string]string{"role-a": roleFile("a", "b", "x"), "role-b": roleFile("b", "", "x")}, ""},
		{"14 a role the set lacks", map[string]string{"role-a": roleFile("a", "c", "x"), "role-b": roleFile("b", "", "x")}, `reports_to "c" is not a role of this set (roles: a, b)`},
		{"14 a space", one("role-a", roleFile("a", " ", "x")), `reports_to " " is not a role`},
		{"14 another case", map[string]string{"role-a": roleFile("a", "B", "x"), "role-b": roleFile("b", "", "x")}, `reports_to "B" is not a role`},
		{"14 the whole kind", map[string]string{"role-a": roleFile("a", "role-b", "x"), "role-b": roleFile("b", "", "x")}, `reports_to "role-b" is not a role`},
		{"14 more roles than are listed", roleChain(10, "zz"), `reports_to "zz" is not a role of this set (roles: r00, r01, r02, r03, r04, r05, r06, r07 and 2 more)`},
		{"15 itself", one("role-a", roleFile("a", "a", "x")), noPerson + "a -> a"},
		{"15 a ring of two", map[string]string{"role-a": roleFile("a", "b", "x"), "role-b": roleFile("b", "a", "x")}, noPerson + "a -> b -> a"},
		{"15 a ring of three", roleChain(3, "r00"), noPerson + "r00 -> r01 -> r02 -> r00"},
		{"15 a ring met from outside", map[string]string{"role-a": roleFile("a", "b", "x"), "role-b": roleFile("b", "c", "x"), "role-c": roleFile("c", "b", "x")}, "role file role-a: " + noPerson + "a -> b -> c -> b"},
		{"15 a ring beside a good role", map[string]string{"role-a": roleFile("a", "", "x"), "role-b": roleFile("b", "b", "x")}, "role file role-b: " + noPerson + "b -> b"},
		{"15 the longest chain a set can hold", roleChain(MaxSetFiles-2, ""), ""},
		{"15 the longest ring", roleChain(MaxSetFiles-2, "r00"), noPerson + "r00 -> r01 -> r02 -> r03 -> r04 -> r05 -> r06 -> r07 and 55 more"},
		{"15 one role over the set's bound", roleChain(MaxSetFiles-1, ""), "the manifest names 65 files, more than 64"},
		{"16 text absent", raw(`"version":1,"role":"a","reports_to":""`), "the text is empty"},
		{"16 text null", raw(`"version":1,"role":"a","reports_to":"","text":null`), "the text is empty"},
		{"16 no lines", raw(`"version":1,"role":"a","reports_to":"","text":[]`), "the text is empty"},
		{"16 empty lines", text("", ""), "the text is empty"},
		{"16 spaces, a no-break one too", text("  ", "\u00a0"), "the text is empty"},
		{"17 a blank line among others", text("x", "", "y"), ""},
		{"17 a null line, counted as one byte", raw(`"version":1,"role":"a","reports_to":"","text":[null,"` + strings.Repeat("x", 1398) + `"]`), ""},
		{"17 a null line, one byte over", raw(`"version":1,"role":"a","reports_to":"","text":[null,"` + strings.Repeat("x", 1399) + `"]`), "the text is 1401 bytes"},
		{"18 1400 bytes", text(strings.Repeat("x", 699), strings.Repeat("y", 699)), ""},
		{"18 1401 bytes", text(strings.Repeat("x", 699), strings.Repeat("y", 700)), "the text is 1401 bytes with its line breaks, more than 1400"},
		{"18 1400 bytes in two-byte letters", text(strings.Repeat("é", 699) + "x"), ""},
		{"18 1401 bytes in two-byte letters", text(strings.Repeat("é", 700)), "the text is 1401 bytes"},
		{"19 an escape counts as its character", raw(`"version":1,"role":"a","reports_to":"","text":["` + strings.Repeat(`\u0061`, 1399) + `"]`), ""},
		{"20 the file saved with CRLF", raw("\r\n\"version\":1,\r\n\"role\":\"a\",\r\n\"reports_to\":\"\",\r\n\"text\":[\r\n\"" + strings.Repeat("x", 1399) + "\"]\r\n"), ""},
		{"21 a line break in a line", text("x", "y\nz"), "line 2 of the text holds a control character; one entry is one line"},
		{"21 a carriage return at a line's end", text("x\r"), "line 1 of the text holds a control character"},
		{"21 a tab", text("x\ty"), "line 1 of the text holds a control character"},
		{"21 an escape character", text("x\x1b[2Jy"), "line 1 of the text holds a control character"},
		{"22 a role only this set has", map[string]string{
			"role-architect": roleFile("architect", "", "x"), "role-worker": roleFile("worker", "architect", "x"), "role-reviewer": roleFile("reviewer", "architect", "x")}, ""},
		{"a second file is checked too", map[string]string{"role-a": roleFile("a", "", "x"), "role-b": roleFile("b", "", "")}, "role file role-b: the text is empty"},
	} {
		t.Run(c.name, func(t *testing.T) {
			err := store(roleSet(c.set))
			switch {
			case c.want == "" && err != nil:
				t.Fatalf("refused: %v", err)
			case c.want != "" && (err == nil || !strings.Contains(err.Error(), c.want)):
				t.Fatalf("got %v, want %q", err, c.want)
			}
		})
	}
}

// One file under two kinds can be the role of only one of them.
func TestRoleFileNamedByTwoKinds(t *testing.T) {
	b := roleSet(map[string]string{"role-a": roleFile("a", "", "x")})
	b.Files["p/m.json"] = []byte(`{"version":1,"handbook":"p/h.md","templates":{"role-a":"p/role-a.json","role-b":"p/role-a.json"}}`)
	if err := store(b); err == nil || !strings.Contains(err.Error(), `role file role-b: the file says role "a"`) {
		t.Fatal(err)
	}
}

// A refusal repeats a file's value bounded, cut between characters, with
// control characters as escapes, and tells the project what to do.
func TestRoleRefusalRepeatsValuesSafely(t *testing.T) {
	x := func(n int) string { return strings.Repeat("x", n) }
	refusal := func(body string) string {
		t.Helper()
		err := store(roleSet(map[string]string{"role-a": body}))
		if err == nil {
			t.Fatalf("accepted: %s", body)
		}
		if !strings.HasSuffix(err.Error(), `(a template whose kind begins with "role-" is read as a role file; one that is not meant as a role file needs another kind in the manifest)`) {
			t.Fatalf("the refusal does not say what to do: %v", err)
		}
		return err.Error()
	}
	for _, c := range []struct{ name, value, want string }{
		{"64 bytes", x(64), `"` + x(64) + `"`},
		{"65 bytes", x(65), `"` + x(64) + `"...`},
		{"a two-byte letter that ends at the edge", x(62) + "é", `"` + x(62) + `é"`},
		{"a two-byte letter across the edge", x(63) + "é", `"` + x(63) + `"...`},
		{"an escape sequence", "\x1b[31mred", `"\x1b[31mred"`},
		{"an escape sequence in a value that is cut", "\x1b[31m" + x(65), `"\x1b[31m` + x(59) + `"...`},
		{"a line break", "b\nrole file ok", `"b\nrole file ok"`},
		{"a direction override", "b\u202ea", `"b\u202ea"`},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got := refusal(roleFile(c.value, "", "x")); !strings.Contains(got, "the file says role "+c.want+" (") {
				t.Errorf("role: %s", got)
			}
			if got := refusal(roleFile("a", c.value, "x")); !strings.Contains(got, "reports_to "+c.want+" is not a role") {
				t.Errorf("reports_to: %s", got)
			}
		})
	}
	// The decoder's words: `unknown field "` is 15 bytes, so the name's part
	// ends at 185.
	field := func(name string) string {
		k, _ := json.Marshal(name)
		return `{"version":1,` + string(k) + `:1}`
	}
	for _, c := range []struct{ name, field, want string }{
		{"200 bytes", x(184), `unknown field "` + x(184) + `" (`},
		{"201 bytes", x(185), `unknown field "` + x(185) + `... (`},
		{"a two-byte letter across the edge", x(184) + "é", `unknown field "` + x(184) + `... (`},
		{"an escape sequence", "\x1b[31m", `unknown field "\x1b[31m" (`},
	} {
		t.Run("decoder: "+c.name, func(t *testing.T) {
			if got := refusal(field(c.field)); !strings.Contains(got, "not a role file: "+c.want) {
				t.Errorf("%s", got)
			}
		})
	}
	if got := refusal(`{"version":1.` + strings.Repeat("1", 5000) + `}`); len(got) > 500 {
		t.Errorf("a long number makes a refusal of %d bytes", len(got))
	}
}

// What a key given twice, or in another case beside the exact one, is read
// as: the later one wins, whatever its case. The checks see the value that
// every reader of Roles gets.
func TestRoleFileKeyInAnotherCase(t *testing.T) {
	read := func(fields string) (map[string]Role, error) {
		return Roles(map[string]json.RawMessage{
			"role-a": json.RawMessage(`{"version":1,` + fields + `,"text":["x"]}`),
			"role-b": json.RawMessage(roleFile("b", "", "x")),
		})
	}
	for _, c := range []struct{ fields, reportsTo, refused string }{
		{`"role":"a","reports_to":"b","Reports_To":""`, "", ""},
		{`"role":"a","Reports_To":"","reports_to":"b"`, "b", ""},
		{`"role":"a","Reports_To":"b"`, "b", ""},
		{`"role":"a","reports_to":"","reports_to":"b"`, "b", ""},
		{`"role":"a","Role":"c","reports_to":""`, "", `the file says role "c"`},
		{`"Role":"c","role":"a","reports_to":""`, "", ""},
	} {
		roles, err := read(c.fields)
		if c.refused != "" {
			if err == nil || !strings.Contains(err.Error(), c.refused) {
				t.Errorf("%s: %v", c.fields, err)
			}
		} else if err != nil || roles["a"].ReportsTo != c.reportsTo {
			t.Errorf("%s: %+v %v", c.fields, roles["a"], err)
		}
	}
}

// aimem's own set holds both roles, and they pass the check.
func TestReferenceSetRoles(t *testing.T) {
	const dir = "../../"
	raw, err := os.ReadFile(dir + "processes/aimem/manifest.json")
	if err != nil {
		t.Fatal(err)
	}
	m, err := ParseManifest(raw)
	if err != nil {
		t.Fatal(err)
	}
	b := &Bundle{Version: 1, Manifest: "processes/aimem/manifest.json", Files: map[string][]byte{"processes/aimem/manifest.json": raw}}
	for _, p := range m.files() {
		if b.Files[p], err = os.ReadFile(dir + p); err != nil {
			t.Fatal(err)
		}
	}
	if err := store(b); err != nil {
		t.Fatal(err)
	}
	set, err := b.Set(Ref{Manifest: b.Manifest})
	if err != nil {
		t.Fatal(err)
	}
	roles, err := Roles(set.Templates)
	if err != nil || len(roles) != 2 || roles["architect"].ReportsTo != "" || roles["worker"].ReportsTo != "architect" {
		t.Fatalf("%+v %v", roles, err)
	}
}
