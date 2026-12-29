package main

import (
	"strings"
	"testing"
)

func TestRolesLine(t *testing.T) {
	for _, c := range []struct{ name, body, want string }{
		{"not an answer", `{"error":"x"}`, ""},
		{"malformed", `{`, ""},
		{"no roles", `{"user_id":"u","roles":[],"may_take_roles":false}`,
			"\n\naimem: your hub user holds no team role (architect or reviewer)."},
		{"no roles, may take", `{"roles":[],"may_take_roles":true}`,
			"\n\naimem: your hub user holds no team role (architect or reviewer). You may take a role for a time with the MCP tool take_team_role."},
		{"assigned and taken", `{"roles":[{"service_id":"crew","team_id":"t1","team_name":"pilot","role":"architect","source":"assigned"},` +
			`{"service_id":"crew","team_id":"t2","team_name":"","role":"reviewer","source":"taken","until":"2026-12-11T10:00:00+02:00"}]}`,
			"\n\naimem: your team roles on the hub: architect in team \"pilot\" (service crew, team t1); " +
				"reviewer in team \"t2\" (service crew, team t2), taken until 2026-12-11T08:00:00Z."},
	} {
		if got := rolesLine([]byte(c.body)); got != c.want {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
		// The session start drops only the line of a user with no role that may not take one.
		start := c.want
		if c.name == "no roles" {
			start = ""
		}
		if got := startRolesLine([]byte(c.body), false); got != start {
			t.Errorf("start, %s: %q, want %q", c.name, got, start)
		}
	}
}

// The own-roles answer is read whole or refused: one byte past the bound is
// an error, never a cut answer that `aimem roles --json` would print.
func TestRolesAnswerBound(t *testing.T) {
	full := `{"roles":[],"may_take_roles":false,"pad":"` + strings.Repeat("x", maxRolesAnswer-len(`{"roles":[],"may_take_roles":false,"pad":""}`)) + `"}`
	if body, err := rolesAnswer(200, strings.NewReader(full)); err != nil || len(body) != maxRolesAnswer {
		t.Fatalf("an answer of exactly the bound: %d bytes, %v", len(body), err)
	}
	if body, err := rolesAnswer(200, strings.NewReader(full+" ")); err == nil || body != nil || !strings.Contains(err.Error(), "larger than 1048576 bytes") {
		t.Fatalf("one byte past the bound: %d bytes, %v", len(body), err)
	}
	if _, err := rolesAnswer(404, strings.NewReader("404 page not found")); err == nil || !strings.Contains(err.Error(), "does not serve team roles") {
		t.Fatalf("an older hub: %v", err)
	}
}
