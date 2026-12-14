package main

import (
	"net/http"
	"strings"
	"testing"
)

// The administrator's team role commands over the hub's TLS listener.
func TestIdentityCLITeamRoles(t *testing.T) {
	g := newIdentityCLIRig(t, nil)
	g.register(t)
	g.mustRun(t, "team", "create", "--peer", "aicrew-example", "--team-id", "team-1")
	req, _ := http.NewRequest("POST", g.ts.URL+"/v1/access/users", strings.NewReader(`{"name":"pilot-worker"}`))
	req.Header.Set("Authorization", "Bearer "+identityAdminToken)
	resp, err := g.ts.Client().Do(req)
	if err != nil || resp.StatusCode != 200 {
		t.Fatalf("create user: %v %v", resp, err)
	}
	resp.Body.Close()

	team := []string{"--peer", "aicrew-example", "--team-id", "team-1"}
	cmd := func(verb string, extra ...string) []string {
		return append(append([]string{"team", verb}, team...), extra...)
	}
	if out := g.mustRun(t, cmd("roles")...); !strings.Contains(out, "no user holds a team role") {
		t.Fatalf("roles, none: %s", out)
	}
	if out := g.mustRun(t, cmd("role-set", "--user-name", "pilot-worker", "--roles", "reviewer,architect")...); !strings.Contains(out, "roles architect,reviewer (were none)") {
		t.Fatalf("role-set: %s", out)
	}
	out := g.mustRun(t, cmd("roles")...)
	if !strings.Contains(out, "architect pilot-worker (") || !strings.Contains(out, "reviewer  pilot-worker (") || !strings.Contains(out, ", assigned") {
		t.Fatalf("roles: %s", out)
	}
	if out := g.mustRun(t, cmd("role-clear", "--user-name", "pilot-worker")...); !strings.Contains(out, "roles none (were architect,reviewer)") {
		t.Fatalf("role-clear: %s", out)
	}
	// Refused before any request: no user, two users, no roles, a role flag on another command.
	before := g.requests.Load()
	for _, args := range [][]string{
		cmd("role-set", "--roles", "reviewer"),
		cmd("role-set", "--user-name", "a", "--user-id", "b", "--roles", "reviewer"),
		cmd("role-set", "--user-id", "u"),
		cmd("roles", "--user-id", "u"),
		cmd("role-clear", "--user-id", "u", "--roles", "reviewer"),
		cmd("grants", "--roles", "reviewer"),
	} {
		if _, err := g.run(t, args...); err == nil {
			t.Errorf("%v was accepted", args)
		}
	}
	if g.requests.Load() != before {
		t.Fatal("a malformed role command reached the hub")
	}
	// The hub refuses what it does not know.
	if _, err := g.run(t, cmd("role-set", "--user-name", "nobody", "--roles", "reviewer")...); err == nil || !strings.Contains(err.Error(), "unknown user name") {
		t.Fatalf("unknown user: %v", err)
	}
	if _, err := g.run(t, cmd("role-set", "--user-name", "pilot-worker", "--roles", "coordinator")...); err == nil || !strings.Contains(err.Error(), "400") {
		t.Fatalf("unknown role: %v", err)
	}
}

func TestAccessRoleTaking(t *testing.T) {
	for _, c := range []struct {
		args    []string
		path    string
		allowed bool
	}{
		{[]string{"role-taking", "--user-name", "Alice", "--allowed", "on"}, "/v1/access/users/u1/role-taking", true},
		{[]string{"role-taking", "--user-id", "u9", "--allowed", "off"}, "/v1/access/users/u9/role-taking", false},
	} {
		call, err := accessRequest(c.args, testDirectory)
		if err != nil || call.method != "PUT" || call.path != c.path || call.body.(map[string]any)["allowed"] != c.allowed {
			t.Fatalf("%v: %+v %v", c.args, call, err)
		}
	}
	for _, args := range [][]string{
		{"role-taking", "--user-name", "Alice"},
		{"role-taking", "--user-name", "Alice", "--allowed", "yes"},
		{"role-taking", "--group-name", "reviewers", "--allowed", "on"},
		{"role-taking", "--allowed", "on"},
		{"user-add", "--user-name", "X", "--allowed", "on"},
	} {
		if _, err := accessRequest(args, testDirectory); err == nil {
			t.Errorf("%v was accepted", args)
		}
	}
}
