package server

import (
	"encoding/json"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"aimem/internal/access"
	"aimem/internal/introspect"
	"aimem/internal/uuidv7"
)

// issueList issues one credential for a list of operations over the admin
// route and returns its ID and bearer.
func (g *identityRig) issueList(t *testing.T, service string, ops []string) (string, string) {
	t.Helper()
	b, _ := json.Marshal(map[string]any{"expires_at": time.Now().Add(time.Hour).UTC().Format(time.RFC3339), "operations": ops})
	r := g.call(t, g.tls, "POST", "/v1/identity/peers/"+service+"/credentials", g.env, nil, string(b), false)
	if r.status != 201 {
		t.Fatalf("issue %v for %s: %d %s", ops, service, r.status, r.body)
	}
	var out struct {
		Credential peerCredentialView `json:"credential"`
		Secret     string             `json:"secret"`
	}
	if err := json.Unmarshal(r.body, &out); err != nil || !slices.Equal(out.Credential.Operations, ops) {
		t.Fatalf("issued %+v: %v", out.Credential, err)
	}
	g.secrets = append(g.secrets, out.Secret)
	return out.Credential.ID, out.Secret
}

// listCreds reads a peer's credentials as the admin list shows them.
func (g *identityRig) listCreds(t *testing.T, service string) []peerCredentialView {
	t.Helper()
	r := g.call(t, g.tls, "GET", "/v1/identity/peers/"+service+"/credentials", g.env, nil, "", true)
	var out struct {
		Credentials []peerCredentialView `json:"credentials"`
	}
	if r.status != 200 || json.Unmarshal(r.body, &out) != nil {
		t.Fatalf("list credentials: %d %s", r.status, r.body)
	}
	return out.Credentials
}

// peerRouteFill gives every pattern variable a value; the path's service is
// the one the caller names.
func peerRouteFill(service string) *strings.Replacer {
	return strings.NewReplacer("{p}", "alpha", "{id}", uuidv7.New(), "{c}", uuidv7.New(), "{s}", "s1", "{key}", "about",
		"{name}", "RUNBOOK", "{instance}", "x", "{kind}", "user", "{g}", "g", "{u}", "u", "{id...}", "x", "{$}", "",
		"{e}", uuidv7.New(), "{team}", "t", "{attempt}", "a", "{task}", uuidv7.New(), "{c...}", "x",
		"{service_id}", service, "{credential_id}", uuidv7.New(), "{task_id}", uuidv7.New(), "{operation}", "update",
		"{team_id}", uuidv7.New(), "{project}", "alpha", "{user_id}", uuidv7.New(), "{bundle_id}", uuidv7.New(),
		"{proof_digest}", "p1_"+strings.Repeat("A", 43), "{request_key_digest}", "k1_"+strings.Repeat("A", 43))
}

// sweepList presents one bearer on every route of the table, with the path
// naming service, and checks each answer against criterion 1's table: a
// peer route whose operation is on want is served past the credential
// checks; any other peer route answers refusal on it; every route that is
// not a peer route refuses the bearer as before.
func (g *identityRig) sweepList(t *testing.T, name, bearer, service string, want []string, refusal string, refusalStatus int) {
	t.Helper()
	fill := peerRouteFill(service)
	public := g.s.publicGETs()
	for _, rt := range g.s.Routes() {
		path := fill.Replace(rt.Pattern)
		if path == "" {
			path = "/"
		}
		if public[path] != nil || rt.Method+" "+rt.Pattern == enrollRedeemPattern {
			continue
		}
		op := peerRouteOperation(httptest.NewRequest(rt.Method, path, nil))
		headers := v1
		if op == access.PeerOperationReservationRead {
			headers = readV1
		}
		r := g.call(t, g.tls, rt.Method, path, bearer, headers, "{}", true)
		label := name + ": " + rt.Method + " " + rt.Pattern
		switch {
		case op != "" && slices.Contains(want, op):
			// Served: whatever the handler answers, it is not a refusal
			// of the credential.
			if r.status == 401 || slices.Contains([]string{"peer_forbidden", "peer_unauthenticated", "credential_scope_forbidden", "invalid_credential"}, r.code()) {
				t.Errorf("%s refused a credential listing %s: %d %s", label, op, r.status, r.body)
			}
		case op != "":
			if r.status != refusalStatus || r.code() != refusal {
				t.Errorf("%s: want %d %s, got %d %s", label, refusalStatus, refusal, r.status, r.body)
			}
		case rt.Method+" "+rt.Pattern == identityProofPattern:
			want := "credential_scope_forbidden"
			if refusal == "peer_unauthenticated" {
				want = "invalid_credential"
			}
			if r.code() != want {
				t.Errorf("%s: want %s, got %d %s", label, want, r.status, r.body)
			}
		case refusal == "peer_unauthenticated":
			if r.status != 401 {
				t.Errorf("%s with a dead peer credential: %d %s", label, r.status, r.body)
			}
		case strings.Contains(rt.Pattern, "/reservation") && !strings.HasPrefix(rt.Pattern, recoveryNamespace):
			if r.status != 401 || r.code() != "invalid_credential" {
				t.Errorf("%s reachable with a peer credential: %d %s", label, r.status, r.body)
			}
		default:
			if r.status != 403 {
				t.Errorf("%s reachable with a peer credential: %d %s", label, r.status, r.body)
			}
		}
	}
	g.mcpMu.Lock()
	hits := g.mcpHits
	g.mcpMu.Unlock()
	if hits != 0 {
		t.Fatalf("%s reached the MCP dispatcher %d times", name, hits)
	}
}

// TestPeerCredentialListTable is criterion 1's table over the wire: every
// route, crossed with a credential listing every operation, one listing
// some (columns A and B), another peer's (C), a revoked one (D) and old
// single-operation ones (E and F).
func TestPeerCredentialListTable(t *testing.T) {
	g := newIdentityRig(t)
	g.registerPeer(t, "aicrew-example")
	_, all := g.issueList(t, "aicrew-example", access.PeerOperations)
	g.sweepList(t, "every operation", all, "aicrew-example", access.PeerOperations, "peer_forbidden", 403)

	some := []string{access.PeerOperationRedeem, access.PeerOperationReservationRead, access.PeerOperationTeamRead, access.PeerOperationBoardRead}
	_, part := g.issueList(t, "aicrew-example", some)
	g.sweepList(t, "some operations", part, "aicrew-example", some, "peer_forbidden", 403)

	for _, op := range []string{access.PeerOperationTeamRegister, access.PeerOperationReviewRead} {
		_, single := g.issueCredentialFor(t, "aicrew-example", op, time.Now().Add(time.Hour))
		g.sweepList(t, "single "+op, single, "aicrew-example", []string{op}, "peer_forbidden", 403)
	}

	// A hub has one active peer: the other peer is registered after this
	// one is disabled, and its credential names this peer's path.
	g.disablePeer(t, "aicrew-example")
	g.registerPeer(t, "aicrew-other")
	_, other := g.issueList(t, "aicrew-other", access.PeerOperations)
	g.sweepList(t, "another peer's", other, "aicrew-example", nil, "peer_forbidden", 403)

	id, dead := g.issueList(t, "aicrew-other", []string{access.PeerOperationTeamRead, access.PeerOperationTaskRead})
	if r := g.call(t, g.tls, "DELETE", "/v1/identity/peers/aicrew-other/credentials/"+id, g.env, nil, "", true); r.status != 200 {
		t.Fatalf("revoke: %d %s", r.status, r.body)
	}
	g.sweepList(t, "revoked", dead, "aicrew-other", nil, "peer_unauthenticated", 401)
	// A disabled peer's credential is dead too, its whole list.
	g.sweepList(t, "a disabled peer's", all, "aicrew-example", nil, "peer_unauthenticated", 401)
	g.assertNoSecretLeak(t)
}

func (g *identityRig) disablePeer(t *testing.T, service string) {
	t.Helper()
	if r := g.call(t, g.tls, "PUT", "/v1/identity/peers/"+service, g.env, nil, `{"disabled":true}`, true); r.status != 200 {
		t.Fatalf("disable %s: %d %s", service, r.status, r.body)
	}
}

// TestPeerCredentialManagementByCaller is the management routes crossed
// with the caller (the architect's addition A): only the admin credential
// issues, lists, changes or revokes, and no peer credential reads or
// changes any credential's list, its own included.
func TestPeerCredentialManagementByCaller(t *testing.T) {
	g := newIdentityRig(t)
	g.registerPeer(t, "aicrew-example")
	id, own := g.issueList(t, "aicrew-example", access.PeerOperations)
	handle, err := introspect.NewHandle()
	if err != nil {
		t.Fatal(err)
	}
	base := "/v1/identity/peers/aicrew-example/credentials"
	issue := `{"expires_at":"` + time.Now().Add(time.Hour).UTC().Format(time.RFC3339) + `","operations":["task.read"]}`
	routes := []struct{ method, path, body string }{
		{"GET", base, ""},
		{"POST", base, issue},
		{"PUT", base + "/" + id + "/operations", `{"operations":["task.read"]}`},
		{"DELETE", base + "/" + id, ""},
	}
	type caller struct {
		name    string
		bearer  string
		headers map[string]string
		status  int
		code    string
	}
	try := func(callers []caller) {
		t.Helper()
		for _, rt := range routes {
			for _, c := range callers {
				r := g.call(t, g.tls, rt.method, rt.path, c.bearer, c.headers, rt.body, true)
				if r.status != c.status || (c.code != "" && r.code() != c.code) {
					t.Errorf("%s %s by %s: want %d %s, got %d %s", rt.method, rt.path, c.name, c.status, c.code, r.status, r.body)
				}
			}
		}
		creds := g.listCreds(t, "aicrew-example")
		if len(creds) != 1 || creds[0].Revoked || !slices.Equal(creds[0].Operations, access.PeerOperations) || creds[0].Operation != "" {
			t.Fatalf("after the refused calls: %+v", creds)
		}
	}
	try([]caller{
		{"ordinary user token", g.alice, nil, 403, ""},
		{"project token", g.project, nil, 403, ""},
		{"team conversation", g.alice, map[string]string{teamContextHeader: handle}, 403, "team_operation_unsupported"},
		{"its own peer credential", own, nil, 403, ""},
		{"no credential", "", nil, 401, ""},
	})
	// The admin credential changes the list; the change holds on the very
	// next request with the same bearer.
	r := g.call(t, g.tls, "PUT", base+"/"+id+"/operations", g.env, nil, `{"operations":["task.read","identity.redeem"]}`, true)
	var changed struct {
		Before []string `json:"operations_before"`
		After  []string `json:"operations"`
	}
	if r.status != 200 || json.Unmarshal(r.body, &changed) != nil || !slices.Equal(changed.Before, access.PeerOperations) ||
		!slices.Equal(changed.After, []string{access.PeerOperationRedeem, access.PeerOperationTaskRead}) {
		t.Fatalf("admin change: %d %s", r.status, r.body)
	}
	fill := peerRouteFill("aicrew-example")
	if r := g.call(t, g.tls, "GET", fill.Replace("/v1/identity/peers/{service_id}/team-reads"), own, v1, "", true); r.status != 403 || r.code() != "peer_forbidden" {
		t.Errorf("team.read after it left the list: %d %s", r.status, r.body)
	}
	if r := g.call(t, g.tls, "GET", fill.Replace("/v1/identity/peers/{service_id}/task-reads/{project}/{task_id}"), own, v1, "", true); r.code() == "peer_forbidden" || r.status == 401 {
		t.Errorf("task.read on the new list: %d %s", r.status, r.body)
	}
	if r := g.call(t, g.tls, "PUT", base+"/"+id+"/operations", g.env, nil, `{"operations":`+mustJSON(access.PeerOperations)+`}`, true); r.status != 200 {
		t.Fatalf("admin change back: %d %s", r.status, r.body)
	}
	// Another peer's credential, which can only be active once this peer
	// is disabled, is refused on this peer's management routes as well;
	// and the admin cannot reach its credential through this peer's path.
	g.disablePeer(t, "aicrew-example")
	g.registerPeer(t, "aicrew-other")
	otherID, other := g.issueList(t, "aicrew-other", access.PeerOperations)
	try([]caller{{"another peer's credential", other, nil, 403, ""}})
	if r := g.call(t, g.tls, "PUT", base+"/"+otherID+"/operations", g.env, nil, `{"operations":["task.read"]}`, true); r.status != 404 {
		t.Errorf("another peer's credential under this peer's path: %d %s", r.status, r.body)
	}
	if r := g.call(t, g.tls, "PUT", "/v1/identity/peers/aicrew-other/credentials/"+otherID+"/operations", other, nil, `{"operations":["task.read"]}`, true); r.status != 403 {
		t.Errorf("a peer changing its own list with its own bearer: %d %s", r.status, r.body)
	}
	if got := g.listCreds(t, "aicrew-other")[0].Operations; !slices.Equal(got, access.PeerOperations) {
		t.Errorf("the other peer's list changed: %v", got)
	}
	g.assertNoSecretLeak(t)
}

func mustJSON(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return string(b)
}

// TestPeerCredentialIssueAndChangeInputs holds the operator inputs of the
// table: every malformed list is refused with nothing issued or changed, an
// unknown name is never repeated back, and the limit counts per operation.
func TestPeerCredentialIssueAndChangeInputs(t *testing.T) {
	g := newIdentityRig(t)
	g.registerPeer(t, "aicrew-example")
	id, _ := g.issueList(t, "aicrew-example", []string{access.PeerOperationTeamRead})
	exp := `"expires_at":"` + time.Now().Add(time.Hour).UTC().Format(time.RFC3339) + `"`
	secretName := "x-" + strings.Repeat("s", 300)
	bad := map[string]string{
		"empty list":      `[]`,
		"null list":       `null`,
		"unknown name":    `["` + secretName + `"]`,
		"other case":      `["Team.Read"]`,
		"padded name":     `[" team.read"]`,
		"empty entry":     `["team.read",""]`,
		"comma in a name": `["team.read,task.read"]`,
		"repeated name":   `["task.read","task.read"]`,
		"not a list":      `"task.read"`,
	}
	base := "/v1/identity/peers/aicrew-example/credentials"
	for name, list := range bad {
		for _, call := range []struct{ method, path, body string }{
			{"POST", base, `{` + exp + `,"operations":` + list + `}`},
			{"PUT", base + "/" + id + "/operations", `{"operations":` + list + `}`},
		} {
			if name == "null list" && call.method == "POST" {
				continue // no list at all: identity.redeem, as before
			}
			r := g.call(t, g.tls, call.method, call.path, g.env, nil, call.body, true)
			if r.status != 400 {
				t.Errorf("%s %s: %d %s", call.method, name, r.status, r.body)
			}
			if strings.Contains(string(r.body), secretName[:40]) {
				t.Errorf("%s %s repeats the unknown name: %.200s", call.method, name, r.body)
			}
		}
	}
	// Both forms given with a value: 400, nothing issued. An empty operation
	// is as absent, as before this change: with a list it is that list,
	// and with a null or absent list it is the default, identity.redeem.
	if r := g.call(t, g.tls, "POST", base, g.env, nil, `{`+exp+`,"operations":["task.read"],"operation":"task.read"}`, true); r.status != 400 {
		t.Errorf("both operations and operation: %d %s", r.status, r.body)
	}
	creds := g.listCreds(t, "aicrew-example")
	if len(creds) != 1 || !slices.Equal(creds[0].Operations, []string{access.PeerOperationTeamRead}) || creds[0].Operation != access.PeerOperationTeamRead {
		t.Fatalf("after the refused inputs: %+v", creds)
	}
	for _, c := range []struct {
		name, body string
		want       []string
	}{
		{"empty operation with a list", `{` + exp + `,"operation":"","operations":["board.read"]}`, []string{access.PeerOperationBoardRead}},
		{"empty operation with a null list", `{` + exp + `,"operation":"","operations":null}`, []string{access.PeerOperationRedeem}},
		{"empty operation and no list", `{` + exp + `,"operation":""}`, []string{access.PeerOperationRedeem}},
	} {
		r := g.call(t, g.tls, "POST", base, g.env, nil, c.body, false)
		var out struct {
			Credential peerCredentialView `json:"credential"`
			Secret     string             `json:"secret"`
		}
		if r.status != 201 || json.Unmarshal(r.body, &out) != nil || !slices.Equal(out.Credential.Operations, c.want) {
			t.Fatalf("%s: %d, issued %v, want %v", c.name, r.status, out.Credential.Operations, c.want)
		}
		g.secrets = append(g.secrets, out.Secret)
		if r := g.call(t, g.tls, "DELETE", base+"/"+out.Credential.ID, g.env, nil, "", true); r.status != 200 {
			t.Fatalf("revoke after %s: %d", c.name, r.status)
		}
	}
	// Two active credentials list team.read: a third list holding it is
	// refused, and so is a change that adds it to another credential; a
	// change of one of the two keeps its own slot.
	g.issueList(t, "aicrew-example", []string{access.PeerOperationTeamRead, access.PeerOperationBoardRead})
	if r := g.call(t, g.tls, "POST", base, g.env, nil, `{`+exp+`,"operations":["task.read","team.read"]}`, true); r.status != 409 {
		t.Errorf("a third credential listing team.read: %d %s", r.status, r.body)
	}
	third, _ := g.issueList(t, "aicrew-example", []string{access.PeerOperationTaskRead})
	if r := g.call(t, g.tls, "PUT", base+"/"+third+"/operations", g.env, nil, `{"operations":["task.read","team.read"]}`, true); r.status != 409 {
		t.Errorf("a change adding a third team.read: %d %s", r.status, r.body)
	}
	if r := g.call(t, g.tls, "PUT", base+"/"+id+"/operations", g.env, nil, `{"operations":["team.read","review.read"]}`, true); r.status != 200 {
		t.Errorf("a change keeping its own team.read: %d %s", r.status, r.body)
	}
	// A revoked or unknown credential's list does not change.
	if r := g.call(t, g.tls, "DELETE", base+"/"+third, g.env, nil, "", true); r.status != 200 {
		t.Fatal(r.status)
	}
	for _, target := range []string{third, uuidv7.New()} {
		if r := g.call(t, g.tls, "PUT", base+"/"+target+"/operations", g.env, nil, `{"operations":["identity.redeem"]}`, true); r.status != 404 {
			t.Errorf("change of a revoked or unknown credential: %d %s", r.status, r.body)
		}
	}
	// A disabled peer's active credential: refused as issue refuses, its
	// list unchanged, so nothing widened takes effect at re-enable.
	g.disablePeer(t, "aicrew-example")
	if r := g.call(t, g.tls, "PUT", base+"/"+id+"/operations", g.env, nil, `{"operations":["identity.redeem"]}`, true); r.status != 400 || !strings.Contains(string(r.body), "identity peer is disabled") {
		t.Errorf("change of a disabled peer's credential: %d %s", r.status, r.body)
	}
	for _, c := range g.listCreds(t, "aicrew-example") {
		if c.ID == id && !slices.Equal(c.Operations, []string{access.PeerOperationTeamRead, access.PeerOperationReviewRead}) {
			t.Errorf("a disabled peer's list changed: %v", c.Operations)
		}
	}
}

// TestPeerReadBudgetPerOperation: one credential listing two reads gets each
// read the budget a credential of that read alone has, so the team service
// is refused no sooner than with one credential per read.
func TestPeerReadBudgetPerOperation(t *testing.T) {
	g := newIdentityRig(t)
	g.registerPeer(t, "aicrew-example")
	_, bearer := g.issueList(t, "aicrew-example", []string{access.PeerOperationReservationRead, access.PeerOperationTeamRead})
	fill := peerRouteFill("aicrew-example")
	hold := fill.Replace("/v1/identity/peers/{service_id}/reservations/{task_id}")
	for i := range readScopePerMinute {
		if r := g.call(t, g.tls, "GET", hold, bearer, readV1, "", false); r.status != 200 {
			t.Fatalf("read %d: %d %s", i+1, r.status, r.body)
		}
	}
	if r := g.call(t, g.tls, "GET", hold, bearer, readV1, "", false); r.code() != "rate_limited" {
		t.Fatalf("read past the budget: %d %s", r.status, r.body)
	}
	if r := g.call(t, g.tls, "GET", fill.Replace("/v1/identity/peers/{service_id}/team-reads"), bearer, v1, "", false); r.code() == "rate_limited" {
		t.Fatalf("team.read shared reservation.read's budget: %d %s", r.status, r.body)
	}
}

// TestPeerCredentialIssueSpellingsMatchTheSchema: the spellings the issue
// body's schema describes are judged by the schema itself as the handler
// judges them. An empty operation and a null operations list are valid and
// taken as absent; both forms with a value are invalid and refused with 400.
func TestPeerCredentialIssueSpellingsMatchTheSchema(t *testing.T) {
	var spec struct {
		Paths map[string]map[string]struct {
			RequestBody struct {
				Content map[string]struct {
					Schema map[string]any `json:"schema"`
				} `json:"content"`
			} `json:"requestBody"`
		} `json:"paths"`
	}
	if err := json.Unmarshal(openAPISpec, &spec); err != nil {
		t.Fatal(err)
	}
	schema := spec.Paths["/v1/identity/peers/{service_id}/credentials"]["post"].RequestBody.Content["application/json"].Schema
	exp := `"expires_at":"` + time.Now().Add(time.Hour).UTC().Format(time.RFC3339) + `"`
	refused := []string{
		`{` + exp + `,"operations":["task.read"],"operation":"review.read"}`,
		`{` + exp + `,"operations":["review.read"],"operation":"review.read"}`,
		`{` + exp + `,"operations":[],"operation":"review.read"}`,
	}
	for _, body := range refused {
		if schemaValid(t, schema, body) {
			t.Errorf("the schema takes a body the handler refuses: %s", body)
		}
	}
	accepted := []string{
		`{` + exp + `,"operation":"","operations":["board.read"]}`,
		`{` + exp + `,"operations":null,"operation":"task.read"}`,
	}
	for _, body := range accepted {
		if !schemaValid(t, schema, body) {
			t.Errorf("the schema refuses a body the handler takes: %s", body)
		}
	}
	g := newIdentityRig(t)
	g.registerPeer(t, "aicrew-example")
	base := "/v1/identity/peers/aicrew-example/credentials"
	for _, c := range []struct {
		name, body string
		want       []string
	}{
		{"empty operation", `{` + exp + `,"operation":"","operations":["board.read"]}`, []string{access.PeerOperationBoardRead}},
		{"null operations", `{` + exp + `,"operations":null,"operation":"task.read"}`, []string{access.PeerOperationTaskRead}},
	} {
		r := g.call(t, g.tls, "POST", base, g.env, nil, c.body, false)
		var out struct {
			Credential peerCredentialView `json:"credential"`
			Secret     string             `json:"secret"`
		}
		if r.status != 201 || json.Unmarshal(r.body, &out) != nil || !slices.Equal(out.Credential.Operations, c.want) {
			t.Fatalf("%s: %d, issued %v, want %v", c.name, r.status, out.Credential.Operations, c.want)
		}
		g.secrets = append(g.secrets, out.Secret)
	}
	for _, body := range refused {
		r := g.call(t, g.tls, "POST", base, g.env, nil, body, true)
		if r.status != 400 || !strings.Contains(string(r.body), "operations and operation both carry a value") {
			t.Errorf("both forms with a value (%s): %d %s", body, r.status, r.body)
		}
	}
	if n := len(g.listCreds(t, "aicrew-example")); n != 2 {
		t.Errorf("%d credentials after the refused bodies, want 2", n)
	}
}

// schemaValid judges body against an OpenAPI 3.0 schema object, with the
// keywords the issue body uses: type (with nullable), required,
// additionalProperties false, properties, enum, minItems, uniqueItems,
// items, minLength and not. A keyword it does not know fails the test, so a
// later schema change cannot pass unjudged.
func schemaValid(t *testing.T, schema map[string]any, body string) bool {
	t.Helper()
	var v any
	if err := json.Unmarshal([]byte(body), &v); err != nil {
		t.Fatalf("%s: %v", body, err)
	}
	return schemaMatch(t, schema, v)
}

func schemaMatch(t *testing.T, s map[string]any, v any) bool {
	t.Helper()
	if v == nil {
		if _, typed := s["type"]; typed {
			return s["nullable"] == true
		}
	}
	for k, kw := range s {
		ok := true
		switch k {
		case "description", "format", "nullable":
		case "type":
			switch kw {
			case "object":
				_, ok = v.(map[string]any)
			case "array":
				_, ok = v.([]any)
			case "string":
				_, ok = v.(string)
			default:
				t.Fatalf("schemaMatch: type %v", kw)
			}
		case "required":
			m, isObj := v.(map[string]any)
			for _, name := range kw.([]any) {
				if _, has := m[name.(string)]; isObj && !has {
					ok = false
				}
			}
		case "additionalProperties":
			if kw != false {
				t.Fatalf("schemaMatch: additionalProperties %v", kw)
			}
			if m, isObj := v.(map[string]any); isObj {
				props, _ := s["properties"].(map[string]any)
				for name := range m {
					if _, known := props[name]; !known {
						ok = false
					}
				}
			}
		case "properties":
			if m, isObj := v.(map[string]any); isObj {
				for name, sub := range kw.(map[string]any) {
					if pv, has := m[name]; has && !schemaMatch(t, sub.(map[string]any), pv) {
						ok = false
					}
				}
			}
		case "enum":
			ok = slices.Contains(kw.([]any), v)
		case "minItems":
			if a, isArr := v.([]any); isArr {
				ok = len(a) >= int(kw.(float64))
			}
		case "uniqueItems":
			if a, isArr := v.([]any); isArr && kw == true {
				for i := range a {
					if slices.Contains(a[:i], a[i]) {
						ok = false
					}
				}
			}
		case "items":
			if a, isArr := v.([]any); isArr {
				for _, e := range a {
					if !schemaMatch(t, kw.(map[string]any), e) {
						ok = false
					}
				}
			}
		case "minLength":
			if str, isStr := v.(string); isStr {
				ok = len(str) >= int(kw.(float64))
			}
		case "not":
			ok = !schemaMatch(t, kw.(map[string]any), v)
		default:
			t.Fatalf("schemaMatch: keyword %q is not judged", k)
		}
		if !ok {
			return false
		}
	}
	return true
}
