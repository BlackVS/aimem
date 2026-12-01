package server

import (
	"path/filepath"
	"slices"
	"testing"

	"aimem/internal/uuidv7"
)

// The comment change routes are admin routes: neither an ordinary token's
// surface nor a team conversation's, and refused to both on the wire.
func TestCommentAdminRoutesOutsideTeamAndOrdinary(t *testing.T) {
	t.Setenv("AIMEM_ENV_FILE", filepath.Join(t.TempDir(), "env"))
	g := newTeamRig(t)
	for _, pat := range []string{"/v1/admin/comments/{id}", "/v1/admin/comments/{id}/change"} {
		found := false
		for _, rt := range g.s.Routes() {
			if rt.Pattern == pat {
				found = true
				if !rt.Admin {
					t.Fatalf("%s is not marked admin", pat)
				}
			}
		}
		if !found {
			t.Fatalf("%s is not registered", pat)
		}
	}
	for _, k := range []string{"GET /v1/admin/comments/{id}", "POST /v1/admin/comments/{id}/change"} {
		if ordinaryRoutes[k] || slices.Contains(teamRoutes, k) {
			t.Fatalf("%s is reachable by an ordinary token or a team conversation", k)
		}
	}
	id := uuidv7.New()
	h := validHandle(t)
	g.secrets = append(g.secrets, h)
	for _, c := range []struct{ method, path, body string }{
		{"GET", "/v1/admin/comments/" + id, ""},
		{"POST", "/v1/admin/comments/" + id + "/change", `{"form":"redacted"}`},
	} {
		if r := g.call(t, g.tls, c.method, c.path, g.alice, nil, c.body, true); r.status != 403 {
			t.Errorf("%s %s, an ordinary token: %d %s", c.method, c.path, r.status, r.body)
		}
		if r := g.call(t, g.tls, c.method, c.path, g.alice, teamHeader(h), c.body, true); r.status != 403 {
			t.Errorf("%s %s, a team conversation: %d %s", c.method, c.path, r.status, r.body)
		}
		if r := g.call(t, g.tls, c.method, c.path, g.env, nil, c.body, true); r.status != 404 {
			t.Errorf("%s %s, the hub token on an unknown id: %d %s", c.method, c.path, r.status, r.body)
		}
	}
}
