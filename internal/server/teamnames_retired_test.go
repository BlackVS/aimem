package server

// A team.names request held on its body across its peer's retirement
// (task 01a28f33): the overlap is real. The request passes the gate, the
// test makes the state while the body is held, then sends the body.

import (
	"database/sql"
	"encoding/json"
	"io"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"aimem/internal/access"
)

type tnRoute struct {
	name, method, tail string
	ensure             bool
}

var tnRoutes = []tnRoute{
	{"ensure", "PUT", "", true},
	{"disable", "POST", "/disable", false},
	{"give", "PUT", "/rights/hub:lead.core", false},
	{"withdraw", "DELETE", "/rights/hub:kept.core", false},
}

// held starts a request with bearer whose body arrives only when release is
// called, and returns once a team.names handler holds it.
func (g *teamNamesRig) held(t *testing.T, method, path, bearer string) (release func(body string) identityResp) {
	t.Helper()
	at := make(chan struct{}, 1)
	teamNamesHeldHook = func(r *http.Request) {
		if r.Header.Get("Authorization") == "Bearer "+bearer {
			select {
			case at <- struct{}{}:
			default:
			}
		}
	}
	t.Cleanup(func() { teamNamesHeldHook = nil })
	pr, pw := io.Pipe()
	// A case that fails while the request is held still ends it, before the
	// rig's server closes and waits for its handlers.
	t.Cleanup(func() { pw.CloseWithError(io.ErrUnexpectedEOF) })
	req, err := http.NewRequest(method, g.tls.URL+path, pr)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+bearer)
	req.Header.Set(identityVersionHeader, "1")
	done := make(chan identityResp, 1)
	go func() {
		resp, err := g.tls.Client().Do(req)
		if err != nil {
			done <- identityResp{status: -1, body: []byte(err.Error())}
			return
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		done <- identityResp{resp.StatusCode, b, resp.Header}
	}()
	select {
	case <-at:
	case r := <-done:
		t.Fatalf("answered before it was held: %d %s", r.status, r.body)
	}
	return func(body string) identityResp {
		io.WriteString(pw, body)
		pw.Close()
		r := <-done
		g.keep(r.body)
		return r
	}
}

func (g *teamNamesRig) accessSQL(t *testing.T) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", filepath.Join(g.s.reg.Root(), "access.db")+"?_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return db
}

// tnSnapshot is everything a team.names write could change, for the names given.
func (g *teamNamesRig) tnSnapshot(t *testing.T, names ...string) string {
	t.Helper()
	var b strings.Builder
	b.Write(g.admin(t, "GET", "/v1/hub/names", "").body)
	for _, n := range names {
		for _, tail := range []string{"", "/rights", "/events"} {
			r := g.admin(t, "GET", "/v1/hub/names/"+n+tail, "")
			b.WriteString(n + tail + " ")
			b.Write(r.body)
		}
	}
	return b.String()
}

func (g *teamNamesRig) retirePeer(t *testing.T) {
	t.Helper()
	if r := g.admin(t, "PUT", "/v1/identity/peers/aicrew-example", `{"disabled":true}`); r.status != 200 {
		t.Fatalf("disable the peer: %d %s", r.status, r.body)
	}
	if r := g.admin(t, "POST", "/v1/identity/peers/aicrew-example/retirement", ""); r.status != 200 {
		t.Fatalf("retire: %d %s", r.status, r.body)
	}
}

// successor registers a replacement under the same service id, which
// registers the same team and ensures the same agent as nova.core, with a
// right for hub:kept.core.
func (g *teamNamesRig) successor(t *testing.T) {
	t.Helper()
	g.registerPeer(t, "aicrew-example")
	_, g.peer = g.issueList(t, "aicrew-example", []string{access.PeerOperationRedeem, access.PeerOperationTeamRegister, access.PeerOperationTeamNames})
	if r := g.call(t, g.tls, "PUT", "/v1/identity/peers/aicrew-example/team-registrations/"+teamA, g.peer, v1, `{"team_name":"Core"}`, true); r.status != 200 {
		t.Fatalf("the successor's team.register: %d %s", r.status, r.body)
	}
	red := g.redemption(t, g.alice, "c-succ")
	if v := nameView(t, g.ensure(t, g.peer, teamA, tnAgent, red, "nova")); v.Name != "nova.core" || !v.Created {
		t.Fatalf("the successor's ensure: %+v", v)
	}
	if r := g.act(t, "PUT", "/rights/hub:kept.core", tnAgent); r.status != 200 {
		t.Fatalf("the successor's right: %d %s", r.status, r.body)
	}
}

func TestTeamNamesHeldAcrossRetirement(t *testing.T) {
	type row struct {
		name      string
		make      func(t *testing.T, g *teamNamesRig, heldID string)
		codes     [4]string // per tnRoutes; "" is the route's success
		successor bool
	}
	setOps := func(t *testing.T, g *teamNamesRig, id string) {
		r := g.admin(t, "PUT", "/v1/identity/peers/aicrew-example/credentials/"+id+"/operations", `{"operations":["identity.redeem","team.register"]}`)
		if r.status != 200 {
			t.Fatalf("set operations: %d %s", r.status, r.body)
		}
	}
	rows := []row{
		{"peer disabled", func(t *testing.T, g *teamNamesRig, _ string) {
			if r := g.admin(t, "PUT", "/v1/identity/peers/aicrew-example", `{"disabled":true}`); r.status != 200 {
				t.Fatalf("disable: %d %s", r.status, r.body)
			}
		}, [4]string{"peer_unauthenticated", "peer_unauthenticated", "peer_unauthenticated", "peer_unauthenticated"}, false},
		{"retired, no successor", func(t *testing.T, g *teamNamesRig, _ string) { g.retirePeer(t) },
			[4]string{"not_found", "peer_unauthenticated", "not_found", "peer_unauthenticated"}, false},
		{"retired, a successor of the same ids", func(t *testing.T, g *teamNamesRig, _ string) { g.retirePeer(t); g.successor(t) },
			[4]string{"redemption_unknown", "peer_unauthenticated", "peer_unauthenticated", "peer_unauthenticated"}, true},
		{"credential revoked", func(t *testing.T, g *teamNamesRig, id string) {
			if r := g.admin(t, "DELETE", "/v1/identity/peers/aicrew-example/credentials/"+id, ""); r.status != 200 && r.status != 204 {
				t.Fatalf("revoke: %d %s", r.status, r.body)
			}
		}, [4]string{"peer_unauthenticated", "peer_unauthenticated", "peer_unauthenticated", "peer_unauthenticated"}, false},
		{"credential expired", func(t *testing.T, g *teamNamesRig, id string) {
			if _, err := g.accessSQL(t).Exec("UPDATE identity_peer_credentials SET expires_at=? WHERE id=?", time.Now().Add(-time.Minute).Unix(), id); err != nil {
				t.Fatal(err)
			}
		}, [4]string{"peer_unauthenticated", "peer_unauthenticated", "peer_unauthenticated", "peer_unauthenticated"}, false},
		{"team.names off the list", setOps,
			[4]string{"peer_unauthenticated", "peer_unauthenticated", "peer_unauthenticated", "peer_unauthenticated"}, false},
		{"peer disabled and enabled again", func(t *testing.T, g *teamNamesRig, _ string) {
			for _, d := range []string{"true", "false"} {
				if r := g.admin(t, "PUT", "/v1/identity/peers/aicrew-example", `{"disabled":`+d+`}`); r.status != 200 {
					t.Fatalf("disabled=%s: %d %s", d, r.status, r.body)
				}
			}
		}, [4]string{}, false},
	}
	for _, rw := range rows {
		for i, rt := range tnRoutes {
			for _, failAudit := range []bool{false, true} {
				code := rw.codes[i]
				if failAudit && code == "" {
					continue
				}
				name := rw.name + "/" + rt.name
				if failAudit {
					name += "/audit write fails"
				}
				t.Run(name, func(t *testing.T) {
					g := newTeamNamesRig(t)
					heldID, held := g.issueList(t, "aicrew-example", []string{access.PeerOperationRedeem, access.PeerOperationTeamRegister, access.PeerOperationTeamNames})
					nameView(t, g.ensure(t, g.peer, teamA, tnAgent, g.redemption(t, g.alice, "c-0"), "sol"))
					if r := g.act(t, "PUT", "/rights/hub:kept.core", tnAgent); r.status != 200 {
						t.Fatalf("a right: %d %s", r.status, r.body)
					}
					body := "{}"
					if rt.ensure {
						b, _ := json.Marshal(map[string]string{"redemption_id": g.redemption(t, g.alice, "c-held"), "label": "sol", "client": "codex", "role": "a worker"})
						body = string(b)
					}
					release := g.held(t, rt.method, memberPath("aicrew-example", teamA, tnAgent, rt.tail), held)
					rw.make(t, g, heldID)
					db := g.accessSQL(t)
					if failAudit {
						if _, err := db.Exec(`CREATE TRIGGER test_no_refusal_audit BEFORE INSERT ON audit WHEN NEW.action LIKE 'team.names.refused.%' BEGIN SELECT RAISE(ABORT, 'refused by the test'); END`); err != nil {
							t.Fatal(err)
						}
					}
					names := []string{"sol.core"}
					if rw.successor {
						names = append(names, "nova.core")
					}
					before := g.tnSnapshot(t, names...)
					r := release(body)
					if code == "" {
						if r.status != 200 {
							t.Fatalf("answered %d %s, want success", r.status, r.body)
						}
						return
					}
					if r.code() != code {
						t.Fatalf("answered %d %s, want %s", r.status, r.body, code)
					}
					if strings.Contains(string(r.body), "nova") || strings.Contains(string(r.body), heldID) {
						t.Fatalf("the refusal names the successor or the credential: %s", r.body)
					}
					if after := g.tnSnapshot(t, names...); after != before {
						t.Fatalf("a refused request wrote:\nbefore %s\nafter  %s", before, after)
					}
					var actor, subject string
					err := db.QueryRow("SELECT actor, subject FROM audit WHERE action=? ORDER BY at DESC, id DESC LIMIT 1", "team.names.refused."+code).Scan(&actor, &subject)
					if failAudit {
						if err != sql.ErrNoRows {
							t.Fatalf("an audit row stands although its write failed: %v %s", err, subject)
						}
						if !strings.Contains(g.logs.String(), "team operation audit") {
							t.Fatal("the failed audit write is not logged")
						}
						return
					}
					if err != nil || actor != "peer:aicrew-example" || !strings.Contains(subject, "credential="+heldID) {
						t.Fatalf("audit: %v actor=%q subject=%q", err, actor, subject)
					}
				})
			}
		}
	}
}
