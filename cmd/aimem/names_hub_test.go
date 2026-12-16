package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"aimem/internal/access"
	"aimem/internal/msgstore"
)

// hubNamesRig is the identity CLI rig with a hub user, Alice, whose user
// token is stored for a configured hub "h1" in the client's state root, as
// `aimem hub task-token` stores it.
type hubNamesRig struct {
	*identityCLIRig
	root, aliceID, alice, bob string
}

func newHubNamesRig(t *testing.T, wrap func(http.Handler) http.Handler) *hubNamesRig {
	t.Helper()
	g := &hubNamesRig{identityCLIRig: newIdentityCLIRig(t, wrap), root: t.TempDir()}
	db, err := access.Open(g.reg.Root())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	u, err := db.CreateUser("admin", "Alice")
	if err != nil {
		t.Fatal(err)
	}
	g.aliceID = u.ID
	if _, g.alice, err = db.IssueScoped("admin", u.ID, "agent", access.ScopeUser, "", time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	b, err := db.CreateUser("admin", "Bob")
	if err != nil {
		t.Fatal(err)
	}
	if _, g.bob, err = db.IssueScoped("admin", b.ID, "agent", access.ScopeUser, "", time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	g.configure(t, g.ts.URL, g.alice)
	return g
}

// configure writes the client's hub list: one hub h1 at url with the hub
// user token and the rig's CA.
func (g *hubNamesRig) configure(t *testing.T, url, token string) {
	t.Helper()
	raw, _ := json.Marshal(map[string]any{
		"hubs":    map[string]any{"h1": map[string]any{"url": url, "token": "writer-not-used", "task_token": token, "ca_file": g.caFile}},
		"default": "h1",
	})
	if err := os.WriteFile(filepath.Join(g.root, "hub.json"), raw, 0o600); err != nil {
		t.Fatal(err)
	}
}

func (g *hubNamesRig) env() (namesEnv, *bytes.Buffer) {
	var out bytes.Buffer
	return namesEnv{root: g.root, dir: g.dir, getenv: func(string) string { return "" }, out: &out}, &out
}

// admin runs a names hub command with the administrator's flags.
func (g *hubNamesRig) admin(t *testing.T, args ...string) (string, error) {
	t.Helper()
	full := append(append([]string{}, args...), "--hub", g.ts.URL, "--admin-token-file", g.tokenFile, "--hub-ca-file", g.caFile)
	return g.owner(t, full...)
}

// owner runs a names hub command with the configured hub's user token.
func (g *hubNamesRig) owner(t *testing.T, args ...string) (string, error) {
	t.Helper()
	env, out := g.env()
	err := namesHub(args, env)
	g.outputs = append(g.outputs, out.String())
	if err != nil {
		g.outputs = append(g.outputs, err.Error())
	}
	return out.String(), err
}

func (g *hubNamesRig) adminOK(t *testing.T, args ...string) string {
	t.Helper()
	out, err := g.admin(t, args...)
	if err != nil {
		t.Fatalf("%v: %v\n%s", args, err, out)
	}
	return out
}

func (g *hubNamesRig) ownerOK(t *testing.T, args ...string) string {
	t.Helper()
	out, err := g.owner(t, args...)
	if err != nil {
		t.Fatalf("%v: %v\n%s", args, err, out)
	}
	return out
}

// claimWith claims w1 for a session with key, straight over TLS with
// Alice's token, as part H3's client will.
func (g *hubNamesRig) claimWith(t *testing.T, key, session string) int {
	t.Helper()
	body, _ := json.Marshal(map[string]any{"key": key, "session": session, "take_over": true})
	req, _ := http.NewRequest("POST", g.ts.URL+"/v1/hub/names/w1/claim", bytes.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+g.alice)
	resp, err := g.ts.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	return resp.StatusCode
}

func readKey(t *testing.T, path string) string {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(string(raw))
}

// TestNamesHubCommands runs the commands in the order an operator does:
// register (administrator), key (owner), list and show, a second key,
// disable, a refused key, enable, revoke-key.
func TestNamesHubCommands(t *testing.T) {
	g := newHubNamesRig(t, nil)
	out := g.adminOK(t, "register", "w1", "--owner", "Alice", "--client", "codex", "--role", "the worker")
	if !strings.Contains(out, "registered hub:w1 for the hub user "+g.aliceID) || !strings.Contains(out, "aimem names hub key w1") {
		t.Fatalf("register printed %q", out)
	}
	out = g.ownerOK(t, "key", "w1")
	path := filepath.Join(msgstore.KeysDir(g.root), "hub", "w1.key")
	if !strings.Contains(out, "key file: "+path) {
		t.Fatalf("key printed %q", out)
	}
	key := readKey(t, path)
	if !msgstore.ValidKey(key) {
		t.Fatalf("the key file does not hold a key")
	}
	if fi, err := os.Stat(path); err != nil || (fi.Mode().Perm()&0o077 != 0 && os.PathSeparator == '/') {
		t.Fatalf("key file mode: %v %v", fi, err)
	}
	if code := g.claimWith(t, key, "s1"); code != 200 {
		t.Fatalf("a claim with the written key: %d", code)
	}
	out = g.ownerOK(t, "list")
	if !strings.Contains(out, "hub:w1") || !strings.Contains(out, "gen 1") || !strings.Contains(out, "since ") {
		t.Fatalf("list printed %q", out)
	}
	out = g.ownerOK(t, "show", "hub:w1")
	for _, want := range []string{"owner:   " + g.aliceID, "registered", "key_reissued", "claimed"} {
		if !strings.Contains(out, want) {
			t.Fatalf("show lacks %q: %q", want, out)
		}
	}
	// A second key replaces the file, ends the claim, and the old key no
	// longer claims.
	g.ownerOK(t, "key", "w1")
	key2 := readKey(t, path)
	if key2 == key {
		t.Fatal("the second key is the first")
	}
	if code := g.claimWith(t, key, "s1"); code != 403 {
		t.Fatalf("the old key after a second key: %d", code)
	}
	// A refused key set leaves the file that was there.
	g.adminOK(t, "disable", "w1")
	if _, err := g.owner(t, "key", "w1"); err == nil || !strings.Contains(err.Error(), "disabled") {
		t.Fatalf("key while disabled: %v", err)
	}
	if readKey(t, path) != key2 {
		t.Fatal("a refused key set changed the key file")
	}
	if matches, _ := filepath.Glob(path + ".*.tmp"); len(matches) != 0 {
		t.Fatalf("a refused key set left %v", matches)
	}
	g.adminOK(t, "enable", "w1")
	out = g.adminOK(t, "revoke-key", "w1")
	if !strings.Contains(out, "hub:w1 has no key") {
		t.Fatalf("revoke-key printed %q", out)
	}
	if code := g.claimWith(t, key2, "s1"); code != 403 {
		t.Fatalf("a claim after the revoke: %d", code)
	}
	out = g.adminOK(t, "list")
	if !strings.Contains(out, "revoked") {
		t.Fatalf("admin list printed %q", out)
	}
	// Bob reads nothing of Alice's.
	g.configure(t, g.ts.URL, g.bob)
	if out := g.ownerOK(t, "list"); !strings.Contains(out, "no hub names") {
		t.Fatalf("Bob's list printed %q", out)
	}
	if _, err := g.owner(t, "key", "w1"); err == nil || !strings.Contains(err.Error(), "no hub name w1 is registered for you") {
		t.Fatalf("Bob's key: %v", err)
	}
	for _, text := range g.outputs {
		for _, secret := range []string{key, key2, msgstore.Digest(key), msgstore.Digest(key2), g.alice, g.bob, identityAdminToken} {
			if strings.Contains(text, secret) {
				t.Fatalf("an output repeats a secret: %q", text)
			}
		}
	}
}

// TestNamesHubRefusesBeforeAnyRequest: a wrong credential for the command,
// a plain http hub and a misplaced flag are refused before a request.
func TestNamesHubRefusesBeforeAnyRequest(t *testing.T) {
	g := newHubNamesRig(t, nil)
	cases := map[string]func() error{
		"register without the admin file": func() error {
			_, err := g.owner(t, "register", "w1", "--owner", "Alice", "--client", "codex", "--role", "r")
			return err
		},
		"disable without the admin file": func() error { _, err := g.owner(t, "disable", "w1"); return err },
		"key with the admin file":        func() error { _, err := g.admin(t, "key", "w1"); return err },
		"key with --owner":               func() error { _, err := g.owner(t, "key", "w1", "--owner", "Alice"); return err },
		"a local address":                func() error { _, err := g.owner(t, "key", "local:w1"); return err },
		"a name in capitals":             func() error { _, err := g.owner(t, "key", "W1"); return err },
		"admin over plain http": func() error {
			_, err := g.owner(t, "list", "--hub", strings.Replace(g.ts.URL, "https", "http", 1), "--admin-token-file", g.tokenFile)
			return err
		},
		"owner hub over plain http": func() error {
			g.configure(t, strings.Replace(g.ts.URL, "https", "http", 1), g.alice)
			defer g.configure(t, g.ts.URL, g.alice)
			_, err := g.owner(t, "key", "w1")
			return err
		},
		"owner hub without a user token": func() error {
			g.configure(t, g.ts.URL, "")
			defer g.configure(t, g.ts.URL, g.alice)
			_, err := g.owner(t, "list")
			return err
		},
		"an unknown hub name": func() error { _, err := g.owner(t, "list", "--hub", "nosuch"); return err },
	}
	for label, run := range cases {
		before := g.requests.Load()
		if err := run(); err == nil {
			t.Errorf("%s: accepted", label)
		}
		if n := g.requests.Load() - before; n != 0 {
			t.Errorf("%s: %d requests reached the hub", label, n)
		}
	}
	if _, err := os.Stat(filepath.Join(msgstore.KeysDir(g.root), "hub", "w1.key")); err == nil {
		t.Fatal("a refused command wrote a key file")
	}
}

// TestNamesHubOnAnOlderHub: a hub of a release without the hub names
// routes, as its gate answers them: the administrator gets its mux's plain
// 404, a user token its gate's 403 for a route it does not know. Both read
// as an older hub, once, and nothing is written.
func TestNamesHubOnAnOlderHub(t *testing.T) {
	older := func(h http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if !strings.HasPrefix(r.URL.Path, "/v1/hub/") {
				h.ServeHTTP(w, r)
				return
			}
			if r.Header.Get("Authorization") == "Bearer "+identityAdminToken {
				http.NotFound(w, r)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusForbidden)
			w.Write([]byte(`{"error":"ordinary token is not authorized for this endpoint"}` + "\n"))
		})
	}
	g := newHubNamesRig(t, older)
	for label, run := range map[string]func() (string, error){
		"admin register": func() (string, error) {
			return g.admin(t, "register", "w1", "--owner", "Alice", "--client", "codex", "--role", "r")
		},
		"admin list": func() (string, error) { return g.admin(t, "list") },
		"owner key":  func() (string, error) { return g.owner(t, "key", "w1") },
		"owner list": func() (string, error) { return g.owner(t, "list") },
	} {
		if _, err := run(); err == nil || err.Error() != errNoHubChannel.Error() {
			t.Errorf("%s: %v", label, err)
		}
	}
	if _, err := os.Stat(filepath.Join(msgstore.KeysDir(g.root), "hub", "w1.key")); err == nil {
		t.Fatal("a key file was written for an older hub")
	}
}
