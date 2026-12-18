package server

import (
	"bytes"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"aimem/internal/access"
	"aimem/internal/msgstore"
)

// hubKey and hubKey2 are name keys the tests send; no answer, log line,
// record or file byte may hold either.
const (
	hubNameKey  = "aimem-name-key-AAECAwQFBgcICQoLDA0ODxAREhMUFRYXGBkaGxwdHh8"
	hubNameKey2 = "aimem-name-key-ZGVmZ2hpamtsbW5vcHFyc3R1dnd4eXp7fH1-f4CBgoM"
)

// hubRig is the identity rig with the credentials the hub names table
// names: the administrator (env), the owner Alice's user token, another
// user Bob's, Alice's read-only and project-scoped tokens, a revoked token
// of Alice, a legacy writer token and a peer credential.
type hubRig struct {
	*identityRig
	bob, readOnly, revoked, writer, peer string
}

func newHubRig(t *testing.T) *hubRig {
	t.Helper()
	g := &hubRig{identityRig: newIdentityRig(t)}
	db, err := g.s.openAccess(false)
	if err != nil {
		t.Fatal(err)
	}
	bob, err := db.CreateUser("admin", "Bob")
	if err != nil {
		t.Fatal(err)
	}
	if _, g.bob, err = db.IssueScoped("admin", bob.ID, "bob", access.ScopeUser, "", time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if _, g.readOnly, err = db.IssueScoped("admin", g.aliceID, "ro", access.ScopeReadOnly, "", time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	tok, secret, err := db.IssueScoped("admin", g.aliceID, "gone", access.ScopeUser, "", time.Now().Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Revoke("admin", tok.ID); err != nil {
		t.Fatal(err)
	}
	g.revoked = secret
	g.writer = strings.Repeat("ab", 32)
	if err := SaveTokens(g.s.reg.Root(), []TokenEntry{{Name: "ci", Role: "writer", SHA256: HashToken(g.writer)}}); err != nil {
		t.Fatal(err)
	}
	g.registerPeer(t, "aicrew-example")
	g.peer, _ = g.issueCredential(t, "aicrew-example", time.Now().Add(time.Hour))
	g.secrets = append(g.secrets, g.bob, g.readOnly, g.revoked, g.writer, g.peer, hubNameKey, hubNameKey2, msgstore.Digest(hubNameKey), msgstore.Digest(hubNameKey2))
	return g
}

func (g *hubRig) do(t *testing.T, method, path, bearer, body string) identityResp {
	t.Helper()
	return g.call(t, g.tls, method, path, bearer, nil, body, true)
}

func (g *hubRig) mustDo(t *testing.T, method, path, bearer, body string, want int) []byte {
	t.Helper()
	r := g.do(t, method, path, bearer, body)
	if r.status != want {
		t.Fatalf("%s %s: %d %s, want %d", method, path, r.status, r.body, want)
	}
	return r.body
}

// registered registers w1 for Alice and sets hubNameKey as its key.
func (g *hubRig) registered(t *testing.T) {
	t.Helper()
	g.mustDo(t, "POST", "/v1/hub/names", g.env, `{"name":"w1","owner":"Alice","client":"codex","role":"the worker"}`, 201)
	g.mustDo(t, "PUT", "/v1/hub/names/w1/key", g.alice, `{"key_digest":"`+msgstore.Digest(hubNameKey)+`"}`, 200)
}

// hubRoutes is every hub names route with a body that the route accepts
// from its rightful credential.
func hubRoutes() [][3]string {
	return [][3]string{
		{"GET", "/v1/hub/names", ""},
		{"POST", "/v1/hub/names", `{"name":"w2","owner":"Alice","client":"codex","role":"r"}`},
		{"GET", "/v1/hub/names/w1", ""},
		{"GET", "/v1/hub/names/w1/events", ""},
		{"PUT", "/v1/hub/names/w1/state", `{"state":"disabled"}`},
		{"PUT", "/v1/hub/names/w1/key", `{"key_digest":"` + msgstore.Digest(hubNameKey2) + `"}`},
		{"DELETE", "/v1/hub/names/w1/key", ""},
		{"POST", "/v1/hub/names/w1/claim", `{"key":"` + hubNameKey + `","session":"s1"}`},
		{"POST", "/v1/hub/names/w1/release", `{"key":"` + hubNameKey + `","session":"s1"}`},
		{"GET", "/v1/hub/rights", ""},
		{"GET", "/v1/hub/names/w1/rights", ""},
		{"PUT", "/v1/hub/names/w1/rights/x", ""},
		{"DELETE", "/v1/hub/names/w1/rights/x", ""},
	}
}

// TestHubNamesRequireTLS sends every route over the plain listener, with
// the administrator's and the owner's credentials, and over the unix
// socket's handler: each is refused with tls_required, and no hub.db
// appears.
func TestHubNamesRequireTLS(t *testing.T) {
	g := newHubRig(t)
	local := g.s.LocalHandler()
	for _, rt := range hubRoutes() {
		for _, bearer := range []string{g.env, g.alice} {
			r := g.call(t, g.plain, rt[0], rt[1], bearer, nil, rt[2], true)
			if r.status != 403 || r.code() != "tls_required" {
				t.Errorf("%s %s over plain HTTP: %d %s", rt[0], rt[1], r.status, r.body)
			}
		}
		w := httptest.NewRecorder()
		local.ServeHTTP(w, httptest.NewRequest(rt[0], rt[1], strings.NewReader(rt[2])))
		if w.Code != 403 || !strings.Contains(w.Body.String(), `"tls_required"`) {
			t.Errorf("%s %s over the socket: %d %s", rt[0], rt[1], w.Code, w.Body)
		}
	}
	if _, err := os.Lstat(msgstore.HubPath(g.s.reg.Root())); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("hub.db exists after refused requests: %v", err)
	}
	g.assertNoSecretLeak(t)
}

// TestHubNamesReadsCreateNothing: on a root that never had a hub name, a
// list is empty and every other route but register answers the unknown
// name, and hub.db is not created.
func TestHubNamesReadsCreateNothing(t *testing.T) {
	g := newHubRig(t)
	for _, rt := range hubRoutes() {
		if rt[0] == "POST" && rt[1] == "/v1/hub/names" {
			continue
		}
		bearer := g.alice
		if strings.HasSuffix(rt[1], "/state") {
			bearer = g.env
		}
		r := g.do(t, rt[0], rt[1], bearer, rt[2])
		want := 404
		if rt[1] == "/v1/hub/rights" {
			want = 200
			if !strings.Contains(string(r.body), `"rights":[]`) {
				t.Errorf("rights on a fresh root: %s", r.body)
			}
		}
		if rt[1] == "/v1/hub/names" {
			want = 200
			if !strings.Contains(string(r.body), `"names":[]`) {
				t.Errorf("list on a fresh root: %s", r.body)
			}
		}
		if r.status != want {
			t.Errorf("%s %s on a fresh root: %d %s, want %d", rt[0], rt[1], r.status, r.body, want)
		}
	}
	if _, err := os.Lstat(msgstore.HubPath(g.s.reg.Root())); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("a read created hub.db: %v", err)
	}
	g.mustDo(t, "POST", "/v1/hub/names", g.env, `{"name":"w1","owner":"Alice","client":"codex","role":"r"}`, 201)
	if _, err := os.Lstat(msgstore.HubPath(g.s.reg.Root())); err != nil {
		t.Fatalf("register did not create hub.db: %v", err)
	}
}

// TestHubNamesCredentialsByAction is the credential-by-action table over
// TLS: each route with each credential kind. The answers the store gives
// to an allowed credential are its own table (msgstore's hub tests); here
// a credential is allowed (2xx) or refused, with the refusal's code.
func TestHubNamesCredentialsByAction(t *testing.T) {
	type cred struct{ label, bearer string }
	allow := map[string]map[string]bool{ // route -> credential labels that succeed
		"GET /v1/hub/names":             {"admin": true, "owner": true, "other": true},
		"POST /v1/hub/names":            {"admin": true},
		"GET /v1/hub/names/w1":          {"admin": true, "owner": true},
		"GET /v1/hub/names/w1/events":   {"admin": true, "owner": true},
		"PUT /v1/hub/names/w1/state":    {"admin": true},
		"PUT /v1/hub/names/w1/key":      {"owner": true},
		"DELETE /v1/hub/names/w1/key":   {"admin": true, "owner": true},
		"POST /v1/hub/names/w1/claim":   {"owner": true},
		"POST /v1/hub/names/w1/release": {"owner": true},
		// The rights between owners (H4, Table 1 of the task's comment 924).
		"GET /v1/hub/rights":               {"admin": true, "owner": true, "other": true},
		"GET /v1/hub/names/w1/rights":      {"admin": true, "owner": true},
		"PUT /v1/hub/names/w1/rights/x":    {"owner": true},
		"DELETE /v1/hub/names/w1/rights/x": {"admin": true, "owner": true},
	}
	for _, rt := range hubRoutes() {
		key := rt[0] + " " + rt[1]
		g := newHubRig(t)
		creds := []cred{{"admin", g.env}, {"owner", g.alice}, {"other", g.bob}, {"read-only", g.readOnly},
			{"project", g.project}, {"peer", g.peer}, {"writer", g.writer}, {"revoked", g.revoked}, {"none", ""}}
		for _, c := range creds {
			t.Run(key+"/"+c.label, func(t *testing.T) {
				g.registered(t)
				defer func() {
					// A fresh store for the next credential: close, remove,
					// and let the next request open it again.
					g.s.closeHubNames()
					os.Remove(msgstore.HubPath(g.s.reg.Root()))
					g.s.hubMu.Lock()
					g.s.hubDB, g.s.hubClosed = nil, false
					g.s.hubMu.Unlock()
				}()
				if strings.HasSuffix(rt[1], "/release") {
					g.mustDo(t, "POST", "/v1/hub/names/w1/claim", g.alice, `{"key":"`+hubNameKey+`","session":"s1"}`, 200)
				}
				r := g.do(t, rt[0], rt[1], c.bearer, rt[2])
				if allow[key][c.label] {
					if r.status < 200 || r.status > 299 {
						t.Fatalf("refused: %d %s", r.status, r.body)
					}
					if c.label == "other" && rt[1] == "/v1/hub/names" && !strings.Contains(string(r.body), `"names":[]`) {
						t.Fatalf("another user listed a name: %s", r.body)
					}
					if c.label == "other" && rt[1] == "/v1/hub/rights" && !strings.Contains(string(r.body), `"rights":[]`) {
						t.Fatalf("another user listed a right: %s", r.body)
					}
					return
				}
				switch c.label {
				case "none", "revoked":
					if r.status != 401 {
						t.Fatalf("got %d %s, want 401", r.status, r.body)
					}
				case "read-only", "project", "writer":
					if r.status != 403 || r.code() != "credential_refused" {
						t.Fatalf("got %d %s, want 403 credential_refused", r.status, r.body)
					}
				case "peer":
					// The bearer gate refuses a peer credential off its
					// operations' routes before any handler runs.
					if r.status != 401 && r.status != 403 {
						t.Fatalf("got %d %s, want a refusal", r.status, r.body)
					}
				case "admin":
					if r.status != 403 || r.code() != "owner_only" {
						t.Fatalf("got %d %s, want 403 owner_only", r.status, r.body)
					}
				case "owner", "other":
					switch {
					case rt[0] == "POST" && rt[1] == "/v1/hub/names", strings.HasSuffix(rt[1], "/state"):
						if r.status != 403 || r.code() != "admin_only" {
							t.Fatalf("got %d %s, want 403 admin_only", r.status, r.body)
						}
					default:
						// Another user's token: the unknown name's answer,
						// the same text as for a name nobody registered.
						if r.status != 404 || !strings.Contains(string(r.body), "no hub name w1 is registered for you") {
							t.Fatalf("got %d %s, want the unknown name's 404", r.status, r.body)
						}
						u := g.do(t, rt[0], strings.Replace(rt[1], "/w1", "/w9", 1), c.bearer, rt[2])
						if u.status != 404 || strings.ReplaceAll(string(u.body), "w9", "w1") != string(r.body) {
							t.Fatalf("an unregistered name answers %d %s, another's %d %s", u.status, u.body, r.status, r.body)
						}
					}
				}
			})
		}
	}
}

// TestHubNamesRegisterOwner: the owner is an active hub user, by ID or by
// name; an unknown or disabled user is refused, and the stored owner is
// the user's ID.
func TestHubNamesRegisterOwner(t *testing.T) {
	g := newHubRig(t)
	var n msgstore.Name
	json.Unmarshal(g.mustDo(t, "POST", "/v1/hub/names", g.env, `{"name":"w1","owner":"`+g.aliceID+`","client":"codex","role":"r"}`, 201), &n)
	if n.Owner != g.aliceID || n.Registry != "hub" || n.Address != "hub:w1" || n.HasKey {
		t.Fatalf("by ID: %+v", n)
	}
	json.Unmarshal(g.mustDo(t, "POST", "/v1/hub/names", g.env, `{"name":"w2","owner":"Alice","client":"codex","role":"r"}`, 201), &n)
	if n.Owner != g.aliceID {
		t.Fatalf("by name: %+v", n)
	}
	for _, owner := range []string{"", "Nobody", "alice", " Alice"} {
		r := g.do(t, "POST", "/v1/hub/names", g.env, `{"name":"w3","owner":"`+owner+`","client":"codex","role":"r"}`)
		if r.status != 400 {
			t.Fatalf("owner %q: %d %s", owner, r.status, r.body)
		}
	}
	db, _ := g.s.openAccess(false)
	bobID := ""
	snap, _ := db.Snapshot()
	for _, u := range snap.Users {
		if u.Name == "Bob" {
			bobID = u.ID
		}
	}
	if err := db.SetUser("admin", bobID, "Bob", true); err != nil {
		t.Fatal(err)
	}
	if r := g.do(t, "POST", "/v1/hub/names", g.env, `{"name":"w3","owner":"Bob","client":"codex","role":"r"}`); r.status != 400 || !strings.Contains(string(r.body), "disabled") {
		t.Fatalf("a disabled owner: %d %s", r.status, r.body)
	}
	g.mustDo(t, "POST", "/v1/hub/names", g.env, `{"name":"w1","owner":"Alice","client":"codex","role":"r"}`, 409)
}

// TestHubNamesOwnerByName: user names are not unique on a hub. A name one
// user has is taken; a name several users have is refused with the advice
// to give the ID, also when only one of them is enabled; an exact ID comes
// before a user whose name is that ID.
func TestHubNamesOwnerByName(t *testing.T) {
	g := newHubRig(t)
	db, err := g.s.openAccess(false)
	if err != nil {
		t.Fatal(err)
	}
	twinA, _ := db.CreateUser("admin", "Twin")
	twinB, _ := db.CreateUser("admin", "Twin")
	goneA, _ := db.CreateUser("admin", "Gone")
	goneB, _ := db.CreateUser("admin", "Gone")
	if err := db.SetUser("admin", goneA.ID, "Gone", true); err != nil {
		t.Fatal(err)
	}
	mimic, err := db.CreateUser("admin", twinA.ID)
	if err != nil {
		t.Fatal(err)
	}
	register := func(name, owner string) identityResp {
		return g.do(t, "POST", "/v1/hub/names", g.env, `{"name":"`+name+`","owner":"`+owner+`","client":"codex","role":"r"}`)
	}
	for label, owner := range map[string]string{"two enabled": "Twin", "one of two disabled": "Gone"} {
		r := register("w1", owner)
		if r.status != 400 || !strings.Contains(string(r.body), "2 hub users are named") || !strings.Contains(string(r.body), "user ID") {
			t.Fatalf("%s: %d %s", label, r.status, r.body)
		}
	}
	var n msgstore.Name
	for owner, want := range map[string]string{twinA.ID: twinA.ID, twinB.ID: twinB.ID, goneB.ID: goneB.ID, mimic.ID: mimic.ID} {
		json.Unmarshal(g.mustDo(t, "POST", "/v1/hub/names", g.env, `{"name":"n`+strings.ReplaceAll(want[len(want)-8:], "-", "")+`","owner":"`+owner+`","client":"codex","role":"r"}`, 201), &n)
		if n.Owner != want {
			t.Fatalf("owner %s registered for %s", owner, n.Owner)
		}
	}
	if r := register("w2", goneA.ID); r.status != 400 || !strings.Contains(string(r.body), "disabled") {
		t.Fatalf("a disabled owner by ID: %d %s", r.status, r.body)
	}
	if r := register("w2", "Nobody"); r.status != 400 || !strings.Contains(string(r.body), "no hub user") {
		t.Fatalf("no such user: %d %s", r.status, r.body)
	}
}

// TestHubNamesRefusedRegisterCreatesNothing: a register refused for its
// name, client, role or owner, on a root without hub.db, leaves no hub.db.
func TestHubNamesRefusedRegisterCreatesNothing(t *testing.T) {
	g := newHubRig(t)
	for label, body := range map[string]string{
		"name":   `{"name":"W1","owner":"Alice","client":"codex","role":"r"}`,
		"client": `{"name":"w1","owner":"Alice","client":"vim","role":"r"}`,
		"role":   `{"name":"w1","owner":"Alice","client":"codex","role":"two\nlines"}`,
		"owner":  `{"name":"w1","owner":"Nobody","client":"codex","role":"r"}`,
		"body":   `{"name":"w1","owner":"Alice","client":"codex","role":"r","x":1}`,
	} {
		if r := g.do(t, "POST", "/v1/hub/names", g.env, body); r.status != 400 {
			t.Fatalf("%s: %d %s", label, r.status, r.body)
		}
		if _, err := os.Stat(msgstore.HubPath(g.s.reg.Root())); err == nil {
			t.Fatalf("a register refused for its %s created hub.db", label)
		}
	}
	// Anything after the object but white space gets the body's one fixed
	// sentence, and creates nothing.
	const good = `{"name":"w1","owner":"Alice","client":"codex","role":"r"}`
	for label, tail := range map[string]string{
		"a closing bracket": "]",
		"a closing brace":   "}",
		"a second object":   `{"name":"w2"}`,
		"the object again":  good,
		"plain text":        " trailing",
		"a comma":           ",",
		"a NUL":             "\x00",
	} {
		r := g.do(t, "POST", "/v1/hub/names", g.env, good+tail)
		if r.status != 400 || !strings.Contains(string(r.body), "the request body is not a JSON object of this route's fields") {
			t.Fatalf("%s after the object: %d %s", label, r.status, r.body)
		}
		if _, err := os.Stat(msgstore.HubPath(g.s.reg.Root())); err == nil {
			t.Fatalf("a body with %s after the object created hub.db", label)
		}
	}
	if r := g.do(t, "POST", "/v1/hub/names", g.env, good+" \r\n\t "); r.status != 201 {
		t.Fatalf("white space after the object: %d %s", r.status, r.body)
	}
}

// TestHubNamesClaimOverTLS runs a name's life over the wire: key, claim,
// a second session refused and then taking over, the old holder refused,
// release, and the five events that end a claim each seen once.
func TestHubNamesClaimOverTLS(t *testing.T) {
	g := newHubRig(t)
	g.registered(t)
	claim := func(key, session string, takeOver bool) identityResp {
		b, _ := json.Marshal(map[string]any{"key": key, "session": session, "take_over": takeOver})
		return g.do(t, "POST", "/v1/hub/names/w1/claim", g.alice, string(b))
	}
	var n msgstore.Name
	r := claim(hubNameKey, "s1", false)
	json.Unmarshal(r.body, &n)
	if r.status != 200 || n.Holder != "s1" || n.Claim != 1 {
		t.Fatalf("claim: %d %s", r.status, r.body)
	}
	if r := claim(hubNameKey, "s2", false); r.status != 409 {
		t.Fatalf("a second session: %d %s", r.status, r.body)
	}
	r = claim(hubNameKey, "s2", true)
	json.Unmarshal(r.body, &n)
	if r.status != 200 || n.Holder != "s2" || n.Claim != 2 {
		t.Fatalf("take-over: %d %s", r.status, r.body)
	}
	if r := g.do(t, "POST", "/v1/hub/names/w1/release", g.alice, `{"key":"`+hubNameKey+`","session":"s1"}`); r.status != 403 {
		t.Fatalf("the old holder's release: %d %s", r.status, r.body)
	}
	for _, k := range []string{hubNameKey2, "", strings.ToUpper(hubNameKey)} {
		if r := claim(k, "s3", true); r.status != 403 || !strings.Contains(string(r.body), "the key does not match the hub name w1") {
			t.Fatalf("key %q: %d %s", k, r.status, r.body)
		}
	}
	g.mustDo(t, "POST", "/v1/hub/names/w1/release", g.alice, `{"key":"`+hubNameKey+`","session":"s2"}`, 200)
	if r := claim(hubNameKey, "s2", false); r.status != 200 || !strings.Contains(string(r.body), `"claim_generation":2`) {
		t.Fatalf("the releasing session's take-back: %d %s", r.status, r.body)
	}
	// A key set again ends the claim, and the old key no longer claims.
	g.mustDo(t, "PUT", "/v1/hub/names/w1/key", g.alice, `{"key_digest":"`+msgstore.Digest(hubNameKey2)+`"}`, 200)
	if r := claim(hubNameKey, "s2", false); r.status != 403 {
		t.Fatalf("the old key after a set: %d %s", r.status, r.body)
	}
	g.mustDo(t, "POST", "/v1/hub/names/w1/claim", g.alice, `{"key":"`+hubNameKey2+`","session":"s2"}`, 200)
	// A disable ends it; an enable does not restore it.
	g.mustDo(t, "PUT", "/v1/hub/names/w1/state", g.env, `{"state":"disabled"}`, 200)
	if r := g.do(t, "POST", "/v1/hub/names/w1/claim", g.alice, `{"key":"`+hubNameKey2+`","session":"s2"}`); r.status != 403 || !strings.Contains(string(r.body), "disabled") {
		t.Fatalf("a claim while disabled: %d %s", r.status, r.body)
	}
	if r := g.do(t, "PUT", "/v1/hub/names/w1/key", g.alice, `{"key_digest":"`+msgstore.Digest(hubNameKey)+`"}`); r.status != 403 {
		t.Fatalf("a key set while disabled: %d %s", r.status, r.body)
	}
	g.mustDo(t, "PUT", "/v1/hub/names/w1/state", g.env, `{"state":"active"}`, 200)
	json.Unmarshal(g.mustDo(t, "GET", "/v1/hub/names/w1", g.alice, "", 200), &n)
	if n.Holder != "" {
		t.Fatalf("enable restored the claim: %+v", n)
	}
	// The administrator's revoke ends it, and nothing claims until a key
	// is set again.
	g.mustDo(t, "POST", "/v1/hub/names/w1/claim", g.alice, `{"key":"`+hubNameKey2+`","session":"s2"}`, 200)
	g.mustDo(t, "DELETE", "/v1/hub/names/w1/key", g.env, "", 200)
	if r := g.do(t, "POST", "/v1/hub/names/w1/claim", g.alice, `{"key":"`+hubNameKey2+`","session":"s2"}`); r.status != 403 || !strings.Contains(string(r.body), "has no key") {
		t.Fatalf("a claim after a revoke: %d %s", r.status, r.body)
	}
	// A restart keeps nothing but the store: the claim is the store's.
	g.mustDo(t, "PUT", "/v1/hub/names/w1/key", g.alice, `{"key_digest":"`+msgstore.Digest(hubNameKey)+`"}`, 200)
	g.mustDo(t, "POST", "/v1/hub/names/w1/claim", g.alice, `{"key":"`+hubNameKey+`","session":"s4"}`, 200)
	if err := g.s.closeHubNames(); err != nil {
		t.Fatal(err)
	}
	g.s.hubMu.Lock()
	g.s.hubDB, g.s.hubClosed = nil, false
	g.s.hubMu.Unlock()
	json.Unmarshal(g.mustDo(t, "GET", "/v1/hub/names/w1", g.alice, "", 200), &n)
	if n.Holder != "s4" {
		t.Fatalf("the claim did not survive the store's reopening: %+v", n)
	}
	var ev struct {
		Events []msgstore.Event `json:"events"`
	}
	json.Unmarshal(g.mustDo(t, "GET", "/v1/hub/names/w1/events", g.env, "", 200), &ev)
	actions := []string{}
	for _, e := range ev.Events {
		actions = append(actions, e.Action)
		if e.Action == "registered" && e.Actor != "admin env" {
			t.Fatalf("the register's actor is %q", e.Actor)
		}
	}
	for _, want := range []string{"registered", "key_reissued", "claimed", "claim_refused", "taken_over", "released", "disabled", "enabled", "key_revoked"} {
		if !strings.Contains(strings.Join(actions, ","), want) {
			t.Fatalf("history %v lacks %s", actions, want)
		}
	}
	g.assertNoSecretLeak(t)
}

// TestHubNamesBodiesNeverEchoAKey sends bodies that hold a key where the
// decoder fails on it: the answer is one fixed sentence.
func TestHubNamesBodiesNeverEchoAKey(t *testing.T) {
	g := newHubRig(t)
	g.registered(t)
	for _, body := range []string{
		`{"key":` + hubNameKey + `,"session":"s1"}`,
		`{"key":"` + hubNameKey + `","session":"s1","extra":"` + hubNameKey + `"}`,
		`{"key":"` + hubNameKey + `","session":1}`,
		`{"key":"` + hubNameKey + `","session":"s1"}{"key":"` + hubNameKey + `"}`,
		`{"` + hubNameKey + `":1}`,
		`["` + hubNameKey + `"]`,
		hubNameKey,
		`{"key":"` + hubNameKey + strings.Repeat("x", 20000) + `","session":"s1"}`,
	} {
		r := g.do(t, "POST", "/v1/hub/names/w1/claim", g.alice, body)
		if r.status != 400 || !strings.Contains(string(r.body), "the request body is not a JSON object of this route's fields") {
			t.Fatalf("body %.40q: %d %s", body, r.status, r.body)
		}
	}
	// A session that holds the key, in each spelling, is refused on claim
	// and on release with one fixed text, before anything is recorded; the
	// held claim and the history do not change.
	rest := strings.TrimPrefix(hubNameKey, msgstore.KeyPrefix)
	g.mustDo(t, "POST", "/v1/hub/names/w1/claim", g.alice, `{"key":"`+hubNameKey+`","session":"s0"}`, 200)
	before := g.mustDo(t, "GET", "/v1/hub/names/w1/events", g.alice, "", 200)
	for label, session := range map[string]string{
		"the key":                   hubNameKey,
		"the key inside":            "s-" + hubNameKey + "-x",
		"the prefix in capitals":    strings.ToUpper(msgstore.KeyPrefix) + "abc",
		"the random part":           rest,
		"the random part inside":    "ses_" + rest + "_1",
		"another key's random part": strings.TrimPrefix(hubNameKey2, msgstore.KeyPrefix),
		"the stored digest":         msgstore.Digest(hubNameKey),
		"the digest in capitals":    strings.ToUpper(msgstore.Digest(hubNameKey)),
		"the digest inside":         "s-" + msgstore.Digest(hubNameKey) + "-1",
	} {
		key := hubNameKey
		if label == "another key's random part" {
			key = hubNameKey2
		}
		for _, route := range []string{"claim", "release"} {
			r := g.do(t, "POST", "/v1/hub/names/w1/"+route, g.alice, `{"key":"`+key+`","session":"`+session+`"}`)
			if r.status != 400 || !strings.Contains(string(r.body), "a session id must not hold a name key") || strings.Contains(string(r.body), rest) || strings.Contains(strings.ToLower(string(r.body)), msgstore.Digest(hubNameKey)) {
				t.Fatalf("%s on %s: %d %s", label, route, r.status, r.body)
			}
		}
	}
	// The stored key's random part is refused even when the request sends
	// another key, so a wrong key does not carry the right one into a
	// refusal's record.
	if r := g.do(t, "POST", "/v1/hub/names/w1/claim", g.alice, `{"key":"`+hubNameKey2+`","session":"x`+rest+`"}`); r.status != 400 || !strings.Contains(string(r.body), "a session id must not hold a name key") {
		t.Fatalf("the stored key's random part with another key: %d %s", r.status, r.body)
	}
	if after := g.mustDo(t, "GET", "/v1/hub/names/w1/events", g.alice, "", 200); string(after) != string(before) {
		t.Fatalf("a refused session changed the history:\n%s\n%s", before, after)
	}
	var held msgstore.Name
	json.Unmarshal(g.mustDo(t, "GET", "/v1/hub/names/w1", g.alice, "", 200), &held)
	if held.Holder != "s0" {
		t.Fatalf("a refused session moved the claim: %+v", held)
	}
	g.mustDo(t, "POST", "/v1/hub/names/w1/release", g.alice, `{"key":"`+hubNameKey+`","session":"s0"}`, 200)
	if r := g.do(t, "POST", "/v1/hub/names/w1/claim", g.alice, `{"key":"`+hubNameKey+`","session":"`+hubNameKey+`!"}`); r.status != 400 || strings.Contains(string(r.body), "aimem-name-key") {
		t.Fatalf("a key as the session: %d %s", r.status, r.body)
	}
	g.assertNoSecretLeak(t)
}

// TestHubNamesKeyNotInFileOrPanicTrace claims with a known key, forces a
// panic inside the claim's write, and scans the server's error log, the
// service log and hub.db's bytes for the key.
func TestHubNamesKeyNotInFileOrPanicTrace(t *testing.T) {
	g := newHubRig(t)
	var errLog bytes.Buffer
	srv := httptest.NewUnstartedServer(g.s.TCPHandler(g.env, nil))
	srv.Config.ErrorLog = log.New(&errLog, "", 0)
	srv.StartTLS()
	defer srv.Close()
	g.tls = srv
	g.registered(t)
	g.mustDo(t, "POST", "/v1/hub/names/w1/claim", g.alice, `{"key":"`+hubNameKey+`","session":"s1"}`, 200)
	db, _ := g.s.hubNameStore(httptest.NewRecorder(), false)
	db.FaultForTests(func(at string) error {
		if at == "claim" {
			panic("forced in the claim")
		}
		return nil
	})
	req, _ := http.NewRequest("POST", srv.URL+"/v1/hub/names/w1/claim", strings.NewReader(`{"key":"`+hubNameKey+`","session":"s2","take_over":true}`))
	req.Header.Set("Authorization", "Bearer "+g.alice)
	if resp, err := srv.Client().Do(req); err == nil {
		resp.Body.Close()
	}
	db.FaultForTests(nil)
	trace := errLog.String()
	if !strings.Contains(trace, "forced in the claim") || !strings.Contains(trace, "HubClaim") {
		t.Fatalf("no panic trace was logged: %q", trace)
	}
	for _, text := range []string{trace, g.logs.String()} {
		if strings.Contains(text, hubNameKey) {
			t.Fatal("a log holds the key")
		}
		if strings.Contains(text, msgstore.HandlePrefix) {
			t.Fatal("a log holds a claim handle")
		}
	}
	g.s.closeHubNames()
	raw, err := os.ReadFile(msgstore.HubPath(g.s.reg.Root()))
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(raw, []byte(hubNameKey)) {
		t.Fatal("hub.db holds the key")
	}
}

// TestServerCloseClosesHubNames: Close shuts the store of hub names beside
// the messages store. A request after it is refused, and both files can be
// removed, which Windows allows only once no handle holds them.
func TestServerCloseClosesHubNames(t *testing.T) {
	g := newHubRig(t)
	g.registered(t)
	w := httptest.NewRecorder()
	if _, ok := g.s.messages(w); !ok {
		t.Fatalf("messages store: %s", w.Body)
	}
	if err := g.s.Close(); err != nil {
		t.Fatal(err)
	}
	if r := g.do(t, "GET", "/v1/hub/names", g.env, ""); r.status != 503 {
		t.Fatalf("a request after Close: %d %s", r.status, r.body)
	}
	for _, path := range []string{msgstore.HubPath(g.s.reg.Root()), msgstore.Dir(g.s.reg.Root()) + string(os.PathSeparator) + "messages.db"} {
		if err := os.Remove(path); err != nil {
			t.Fatalf("%s is still held after Close: %v", path, err)
		}
	}
}

// TestHubClaimAnswersItsHandleOnce: the claim route's answer carries the
// claim's handle (part H2a), a new one at every successful claim, the
// holding session's repeated claim included. No other answer of the hub
// names routes, and no log line, holds one.
func TestHubClaimAnswersItsHandleOnce(t *testing.T) {
	g := newHubRig(t)
	g.registered(t)
	claim := func(session string, takeOver bool) string {
		t.Helper()
		b, _ := json.Marshal(map[string]any{"key": hubNameKey, "session": session, "take_over": takeOver})
		var n struct {
			Handle string `json:"handle"`
			Holder string `json:"holder"`
		}
		json.Unmarshal(g.mustDo(t, "POST", "/v1/hub/names/w1/claim", g.alice, string(b), 200), &n)
		if !strings.HasPrefix(n.Handle, msgstore.HandlePrefix) || n.Holder != session {
			t.Fatalf("the claim's answer: %+v", n)
		}
		return n.Handle
	}
	handles := []string{claim("s1", false), claim("s1", false), claim("s2", true)}
	g.mustDo(t, "POST", "/v1/hub/names/w1/release", g.alice, `{"key":"`+hubNameKey+`","session":"s2"}`, 200)
	handles = append(handles, claim("s2", false))
	seen := map[string]bool{}
	for _, h := range handles {
		if seen[h] {
			t.Fatalf("a handle was answered twice: %v", handles)
		}
		seen[h] = true
	}
	for _, read := range []struct{ path, bearer string }{
		{"/v1/hub/names/w1", g.alice},
		{"/v1/hub/names/w1", g.env},
		{"/v1/hub/names", g.alice},
		{"/v1/hub/names/w1/events", g.env},
	} {
		if body := string(g.mustDo(t, "GET", read.path, read.bearer, "", 200)); strings.Contains(body, msgstore.HandlePrefix) || strings.Contains(body, `"handle"`) {
			t.Fatalf("%s answers a handle: %s", read.path, body)
		}
	}
	for _, session := range []string{msgstore.HandlePrefix + "1", strings.ToUpper(msgstore.HandlePrefix), handles[3]} {
		for _, route := range []string{"claim", "release"} {
			r := g.do(t, "POST", "/v1/hub/names/w1/"+route, g.alice, `{"key":"`+hubNameKey+`","session":"`+session+`","take_over":true}`)
			if route == "release" {
				r = g.do(t, "POST", "/v1/hub/names/w1/release", g.alice, `{"key":"`+hubNameKey+`","session":"`+session+`"}`)
			}
			if r.status != 400 || !strings.Contains(string(r.body), "a session id must not hold a claim handle") || strings.Contains(string(r.body), strings.TrimPrefix(handles[3], msgstore.HandlePrefix)) {
				t.Fatalf("session %q on %s: %d %s", session, route, r.status, r.body)
			}
		}
	}
	if strings.Contains(g.logs.String(), msgstore.HandlePrefix) {
		t.Fatal("the service log holds a handle")
	}
	g.assertNoSecretLeak(t)
}

// TestHubNameSpelledLikeAConversation: a hub name spelled like a
// conversation is refused in the hub's spelling by register and by claim,
// the claim also on a root without hub.db (unknownHubName), and creates
// nothing.
func TestHubNameSpelledLikeAConversation(t *testing.T) {
	g := newHubRig(t)
	check := func(label string, r identityResp) {
		t.Helper()
		if r.status != 400 || !strings.Contains(string(r.body), "(hub:c12)") || strings.Contains(string(r.body), "local") {
			t.Fatalf("%s: %d %s", label, r.status, r.body)
		}
	}
	claim := `{"key":"` + hubNameKey + `","session":"s1"}`
	check("claim without hub.db", g.do(t, "POST", "/v1/hub/names/c12/claim", g.alice, claim))
	check("register without hub.db", g.do(t, "POST", "/v1/hub/names", g.env, `{"name":"c12","owner":"Alice","client":"codex","role":"r"}`))
	if _, err := os.Stat(msgstore.HubPath(g.s.reg.Root())); err == nil {
		t.Fatal("a refused name created hub.db")
	}
	g.mustDo(t, "POST", "/v1/hub/names", g.env, `{"name":"w1","owner":"Alice","client":"codex","role":"r"}`, 201)
	check("register with hub.db", g.do(t, "POST", "/v1/hub/names", g.env, `{"name":"c12","owner":"Alice","client":"codex","role":"r"}`))
	check("claim with hub.db", g.do(t, "POST", "/v1/hub/names/c12/claim", g.alice, claim))
}
