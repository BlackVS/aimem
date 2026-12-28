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
	"aimem/internal/privatefile"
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
	text := strings.TrimSpace(string(raw))
	return text[strings.LastIndex(text, "\n")+1:]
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
	path := g.defaultKey(t, "h1", g.ts.URL, "w1")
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
	if _, err := os.Stat(g.defaultKey(t, "h1", g.ts.URL, "w1")); err == nil {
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
	// show --json writes nothing for a program to read.
	if out, err := g.owner(t, "show", "w1", "--json"); err == nil || err.Error() != errNoHubChannel.Error() || out != "" {
		t.Errorf("owner show --json: %q, %v", out, err)
	}
	if out, err := g.admin(t, "show", "w1", "--json"); err == nil || err.Error() != errNoHubChannel.Error() || out != "" {
		t.Errorf("admin show --json: %q, %v", out, err)
	}
	if _, err := os.Stat(g.defaultKey(t, "h1", g.ts.URL, "w1")); err == nil {
		t.Fatal("a key file was written for an older hub")
	}
}

// TestNamesHubKeyPerHub: one name on two configured hubs has two default
// key files, so a key set on one hub leaves the other's key working.
func TestNamesHubKeyPerHub(t *testing.T) {
	a := newHubNamesRig(t, nil)
	b := newHubNamesRig(t, nil)
	for _, g := range []*hubNamesRig{a, b} {
		g.adminOK(t, "register", "w1", "--owner", "Alice", "--client", "codex", "--role", "r")
	}
	raw, _ := json.Marshal(map[string]any{
		"hubs": map[string]any{
			"h1": map[string]any{"url": a.ts.URL, "token": "writer-not-used", "task_token": a.alice, "ca_file": a.caFile},
			"h2": map[string]any{"url": b.ts.URL, "token": "writer-not-used", "task_token": b.alice, "ca_file": b.caFile},
		},
		"default": "h1",
	})
	if err := os.WriteFile(filepath.Join(a.root, "hub.json"), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	a.ownerOK(t, "key", "w1", "--hub", "h1")
	a.ownerOK(t, "key", "w1", "--hub", "h2")
	p1 := a.defaultKey(t, "h1", a.ts.URL, "w1")
	p2 := a.defaultKey(t, "h2", b.ts.URL, "w1")
	k1, k2 := readKey(t, p1), readKey(t, p2)
	if k1 == k2 {
		t.Fatal("the two hubs share one key")
	}
	if code := a.claimWith(t, k1, "s1"); code != 200 {
		t.Fatalf("hub h1's key after a key set on h2: %d", code)
	}
	if code := b.claimWith(t, k2, "s1"); code != 200 {
		t.Fatalf("hub h2's key: %d", code)
	}
	// Another hub's default file for the same name is not this hub's.
	if _, err := a.owner(t, "key", "w1", "--hub", "h1", "--key-file", p2); err == nil || !strings.Contains(err.Error(), "not the one of hub:w1 on this hub") {
		t.Fatalf("h2's file for h1: %v", err)
	}
	if readKey(t, p2) != k2 {
		t.Fatal("h2's key file changed")
	}
	for _, hub := range []string{"Bad_Hub", "con", "nul", "../x", ""} {
		if _, err := hubDefaultKeyFile(a.root, hub, "https://hub.example", "w1"); err == nil {
			t.Errorf("hub name %q made a default key file", hub)
		}
	}
}

// TestNamesHubKeyEntryRepointed: an entry removed and added again for
// another hub with the same registered name gets another default key file,
// so the key command on the second hub leaves the first hub's key file as
// it was, and that key still claims on the first hub.
func TestNamesHubKeyEntryRepointed(t *testing.T) {
	a := newHubNamesRig(t, nil)
	b := newHubNamesRig(t, nil)
	for _, g := range []*hubNamesRig{a, b} {
		g.adminOK(t, "register", "w1", "--owner", "Alice", "--client", "codex", "--role", "r")
	}
	a.ownerOK(t, "key", "w1", "--hub", "h1")
	first := a.defaultKey(t, "h1", a.ts.URL, "w1")
	k1 := readKey(t, first)
	// The entry h1 now names hub b, as `aimem hub remove h1` and
	// `aimem hub add h1` with b's address leave it.
	raw, _ := json.Marshal(map[string]any{
		"hubs":    map[string]any{"h1": map[string]any{"url": b.ts.URL, "token": "writer-not-used", "task_token": b.alice, "ca_file": b.caFile}},
		"default": "h1",
	})
	if err := os.WriteFile(filepath.Join(a.root, "hub.json"), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	a.ownerOK(t, "key", "w1", "--hub", "h1")
	second := a.defaultKey(t, "h1", b.ts.URL, "w1")
	if samePath(first, second) {
		t.Fatalf("one default key file for two hubs: %s", first)
	}
	if readKey(t, first) != k1 {
		t.Fatal("the first hub's key file changed")
	}
	if code := a.claimWith(t, k1, "s1"); code != 200 {
		t.Fatalf("the first hub's key after the entry was re-pointed: %d", code)
	}
	if code := b.claimWith(t, readKey(t, second), "s1"); code != 200 {
		t.Fatalf("the second hub's key: %d", code)
	}
	if x, y := a.defaultKey(t, "h1", "https://Hub.Example:8443", "w1"), a.defaultKey(t, "h1", "https://hub.example:8443/", "w1"); !samePath(x, y) {
		t.Fatalf("the host's letter case or a path changed the file: %s %s", x, y)
	}
	if x, y := a.defaultKey(t, "h1", "https://hub.example:8443", "w1"), a.defaultKey(t, "h1", "https://hub.example:8444", "w1"); samePath(x, y) {
		t.Fatal("two ports share one file")
	}
}

// TestNamesHubKeyDestinations: a key command replaces nothing that is not
// this name's key on this hub, and refuses before it makes a key or sends
// a request; the file there is left as it was.
func TestNamesHubKeyDestinations(t *testing.T) {
	g := newHubNamesRig(t, nil)
	g.adminOK(t, "register", "w1", "--owner", "Alice", "--client", "codex", "--role", "r")
	g.adminOK(t, "register", "w2", "--owner", "Alice", "--client", "codex", "--role", "r")
	g.ownerOK(t, "key", "w2")
	w2 := g.defaultKey(t, "h1", g.ts.URL, "w2")
	elsewhere := filepath.Join(g.dir, "elsewhere.key")
	writeKeyFile(t, elsewhere, readKey(t, w2))
	local := filepath.Join(msgstore.KeysDir(g.root), "w1.key")
	notKey := filepath.Join(g.dir, "notes.txt")
	dir := filepath.Join(g.dir, "adir")
	os.MkdirAll(dir, 0o700)
	localKey, _ := msgstore.NewKey()
	writeKeyFile(t, local, localKey)
	os.WriteFile(notKey, []byte("my notes\n"), 0o600)
	mdb := filepath.Join(msgstore.Dir(g.root), "messages.db")
	os.MkdirAll(msgstore.Dir(g.root), 0o700)
	os.WriteFile(mdb, []byte("SQLite format 3\x00"), 0o600)
	binding := filepath.Join(msgstore.KeysDir(g.root), "bindings", "x.key")
	cases := map[string]string{
		"another name's default":   w2,
		"another name's key":       elsewhere,
		"a local name's default":   local,
		"an absent local default":  filepath.Join(msgstore.KeysDir(g.root), "w3.key"),
		"a file with no key":       notKey,
		"a directory":              dir,
		"the messages database":    mdb,
		"aimem's bindings":         binding,
		"a temp file name":         filepath.Join(g.dir, "w1.123.tmp"),
		"another hub's default":    g.defaultKey(t, "h2", "https://hub2.example", "w1"),
		"this entry's former hub":  g.defaultKey(t, "h1", "https://former.example", "w1"),
		"the hub keys' own folder": filepath.Join(msgstore.KeysDir(g.root), "hub", "w1.key"),
	}
	link := filepath.Join(g.dir, "link.key")
	if err := os.Symlink(notKey, link); err == nil {
		cases["a symbolic link"] = link
	} else {
		t.Logf("no symbolic link on this system (%v): that cell is held by destination's own tests", err)
	}
	before := map[string][]byte{}
	for _, p := range cases {
		before[p], _ = os.ReadFile(p)
	}
	for label, p := range cases {
		n := g.requests.Load()
		if _, err := g.owner(t, "key", "w1", "--key-file", p); err == nil {
			t.Errorf("%s: accepted", label)
		}
		if g.requests.Load() != n {
			t.Errorf("%s: a request reached the hub", label)
		}
		if got, _ := os.ReadFile(p); string(got) != string(before[p]) {
			t.Errorf("%s: the file changed", label)
		}
	}
	// The name has no key yet: nothing above set one.
	if out := g.adminOK(t, "show", "w1"); !strings.Contains(out, "key:     none") {
		t.Fatalf("a refused key set reached the hub: %s", out)
	}
	// This name's default on this hub is replaced; a new path is written.
	g.ownerOK(t, "key", "w1")
	g.ownerOK(t, "key", "w1")
	g.ownerOK(t, "key", "w1", "--key-file", filepath.Join(g.dir, "fresh.key"))
	if code := g.claimWith(t, readKey(t, filepath.Join(g.dir, "fresh.key")), "s1"); code != 200 {
		t.Fatalf("a claim with the fresh file: %d", code)
	}
}

// writeKeyFile writes key into an owner-only file, as aimem writes one.
func writeKeyFile(t *testing.T, path, key string) {
	t.Helper()
	f, err := privatefile.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	f.WriteString(key + "\n")
	f.Close()
}

// TestNamesHubKeyRenameFails: the hub accepted a new key, and its file could
// not be put in place. The advice names this command and says to give the
// same --hub and --key-file again; it prints no path, so no shell has to
// read one back, and never names the local reissue-key. Following it gives
// a file a session claims with.
func TestNamesHubKeyRenameFails(t *testing.T) {
	g := newHubNamesRig(t, nil)
	g.adminOK(t, "register", "w1", "--owner", "Alice", "--client", "codex", "--role", "r")
	custom := filepath.Join(g.dir, "w1 'hub' $x.key")
	for _, given := range [][]string{nil, {"--hub", "h1"}, {"--key-file", custom}, {"--hub", "h1", "--key-file", custom}} {
		path := g.defaultKey(t, "h1", g.ts.URL, "w1")
		want := "run `aimem names hub key w1` again"
		switch len(given) {
		case 2:
			if given[0] == "--hub" {
				want += ", with the same --hub as this time"
			} else {
				path = custom
				want += ", with the same --key-file as this time"
			}
		case 4:
			path = custom
			want += ", with the same --hub and --key-file as this time"
		}
		os.Remove(path)
		// A directory put at the path after the hub's accept makes the
		// rename fail.
		beforeKeyRename = func() {
			if err := os.MkdirAll(filepath.Join(path, "x"), 0o700); err != nil {
				t.Fatal(err)
			}
		}
		_, err := g.owner(t, append([]string{"key", "w1"}, given...)...)
		beforeKeyRename = func() {}
		if err == nil || !strings.HasSuffix(err.Error(), ": "+want) || strings.Contains(err.Error(), "reissue-key") {
			t.Fatalf("%v: %v", given, err)
		}
		if err := os.RemoveAll(path); err != nil {
			t.Fatal(err)
		}
		// The advised command, as given, issues a key the hub accepts.
		g.ownerOK(t, append([]string{"key", "w1"}, given...)...)
		if code := g.claimWith(t, readKey(t, path), "s1"); code != 200 {
			t.Fatalf("%v: a claim with the advised command's file: %d", given, code)
		}
	}
	t.Cleanup(func() { beforeKeyRename = func() {} })
}

// defaultKey is the default key file of name on the hub entry hub that
// points at url, as the key command derives it.
func (g *hubNamesRig) defaultKey(t *testing.T, hub, url, name string) string {
	t.Helper()
	base, err := hubBase(url)
	if err != nil {
		t.Fatal(err)
	}
	p, err := hubDefaultKeyFile(g.root, hub, base, name)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// claimNamed claims name for a session with key, straight over TLS with
// Alice's token; 200 means the key is the name's working key.
func (g *hubNamesRig) claimNamed(t *testing.T, name, key, session string) int {
	t.Helper()
	body, _ := json.Marshal(map[string]any{"key": key, "session": session, "take_over": true})
	req, _ := http.NewRequest("POST", g.ts.URL+"/v1/hub/names/"+name+"/claim", bytes.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+g.alice)
	resp, err := g.ts.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	return resp.StatusCode
}

// otherRoot is a second state root of the same OS user, configured for the
// same hub, as AIMEM_STATE_DIR selects one.
func (g *hubNamesRig) otherRoot(t *testing.T) *hubNamesRig {
	t.Helper()
	o := &hubNamesRig{identityCLIRig: g.identityCLIRig, root: t.TempDir(), aliceID: g.aliceID, alice: g.alice, bob: g.bob}
	o.configure(t, g.ts.URL, g.alice)
	return o
}

// TestNamesHubKeyFileSaysWhose is the destination table of return 2: the
// file, not its path, tells whose key it holds. `key w2` on hub H writes
// where nothing is, replaces a file that says it holds w2's key on H at
// any path, and refuses everything else before it makes a key or sends a
// request, leaving the file as it was; "kept" means the earlier file still
// claims its own name.
func TestNamesHubKeyFileSaysWhose(t *testing.T) {
	g := newHubNamesRig(t, nil)
	b := newHubNamesRig(t, nil)
	for _, n := range []string{"w1", "w2"} {
		g.adminOK(t, "register", n, "--owner", "Alice", "--client", "codex", "--role", "r")
		b.adminOK(t, "register", n, "--owner", "Alice", "--client", "codex", "--role", "r")
	}
	base, _ := hubBase(g.ts.URL)
	header := hubKeyHeader("w2", base)
	def := g.defaultKey(t, "h1", g.ts.URL, "w2")
	refused := func(label, path string) {
		t.Helper()
		before, _ := os.ReadFile(path)
		n := g.requests.Load()
		_, err := g.owner(t, "key", "w2", "--key-file", path)
		if err == nil || !strings.Contains(err.Error(), path) {
			t.Fatalf("%s: %v", label, err)
		}
		if strings.Contains(err.Error(), "aimem-hub-name-key-file") || strings.Contains(err.Error(), msgstore.KeyPrefix) {
			t.Fatalf("%s: the refusal repeats the file: %v", label, err)
		}
		if g.requests.Load() != n {
			t.Fatalf("%s: a request reached the hub", label)
		}
		if after, _ := os.ReadFile(path); string(after) != string(before) {
			t.Fatalf("%s: the file changed", label)
		}
	}

	// None: written, with the line and the key.
	g.ownerOK(t, "key", "w2")
	raw, _ := os.ReadFile(def)
	if lines := strings.Split(strings.TrimSuffix(string(raw), "\n"), "\n"); len(lines) != 2 || lines[0] != header || !msgstore.ValidKey(lines[1]) {
		t.Fatalf("the written file: %d lines", len(lines))
	}
	// w2 on H, at the default and at a custom path: replaced.
	g.ownerOK(t, "key", "w2")
	custom := filepath.Join(g.dir, "w2-custom.key")
	g.ownerOK(t, "key", "w2", "--key-file", custom)
	g.ownerOK(t, "key", "w2", "--key-file", custom)
	if code := g.claimNamed(t, "w2", readKey(t, custom), "s1"); code != 200 {
		t.Fatalf("w2's replaced custom file: %d", code)
	}
	// w2 on H with its key revoked, and with a key the hub never took (its
	// answer to the last set was lost): replaced.
	g.ownerOK(t, "revoke-key", "w2")
	g.ownerOK(t, "key", "w2", "--key-file", custom)
	stray, _ := msgstore.NewKey()
	os.Remove(custom)
	writeKeyFile(t, custom, header+"\n"+stray)
	g.ownerOK(t, "key", "w2", "--key-file", custom)
	if code := g.claimNamed(t, "w2", readKey(t, custom), "s1"); code != 200 {
		t.Fatalf("w2 after the lost answer: %d", code)
	}

	// w1 on H, put at w2's default by another state root: refused, kept.
	os.Remove(def)
	other := g.otherRoot(t)
	other.ownerOK(t, "key", "w1", "--key-file", def)
	k1 := readKey(t, def)
	n := g.requests.Load()
	if _, err := g.owner(t, "key", "w2"); err == nil || !strings.Contains(err.Error(), "is not a key file of hub:w2 on this hub") {
		t.Fatalf("w1's key at w2's default: %v", err)
	}
	if g.requests.Load() != n || readKey(t, def) != k1 {
		t.Fatal("w1's key at w2's default was touched")
	}
	if code := g.claimNamed(t, "w1", k1, "s1"); code != 200 {
		t.Fatalf("w1's key after the refusal: %d", code)
	}

	// w2 on another hub, at a custom path: refused, kept.
	raw2, _ := json.Marshal(map[string]any{
		"hubs": map[string]any{
			"h1": map[string]any{"url": g.ts.URL, "token": "writer-not-used", "task_token": g.alice, "ca_file": g.caFile},
			"h2": map[string]any{"url": b.ts.URL, "token": "writer-not-used", "task_token": b.alice, "ca_file": b.caFile},
		},
		"default": "h1",
	})
	if err := os.WriteFile(filepath.Join(g.root, "hub.json"), raw2, 0o600); err != nil {
		t.Fatal(err)
	}
	onB := filepath.Join(g.dir, "w2-on-b.key")
	g.ownerOK(t, "key", "w2", "--hub", "h2", "--key-file", onB)
	refused("w2 on another hub", onB)
	if code := b.claimNamed(t, "w2", readKey(t, onB), "s1"); code != 200 {
		t.Fatalf("the other hub's key after the refusal: %d", code)
	}

	// A local name's key file (one word, the local format): refused, kept.
	local := filepath.Join(g.dir, "local.key")
	lk, _ := msgstore.NewKey()
	writeKeyFile(t, local, lk)
	refused("a local name's key file", local)

	// The right line with a key that is not well formed, with more text
	// after it, or in another spelling: refused. So are another name's line
	// and a line for another spelling of the hub's address.
	k, _ := msgstore.NewKey()
	for label, text := range map[string]string{
		"a short key":             header + "\n" + k[:len(k)-1],
		"a key with a line break": header + "\n" + k[:len(k)-3] + "\n\n\n",
		"a third line":            header + "\n" + k + "\nmore",
		"text after the key":      header + "\n" + k + " more",
		"carriage returns":        header + "\r\n" + k + "\r",
		"a space after the line":  header + " \n" + k,
		"the key alone":           k,
		"the line alone":          header,
		"the key before the line": k + "\n" + header,
		"another name's line":     hubKeyHeader("w1", base) + "\n" + k,
		"the address in capitals": hubKeyHeader("w2", strings.ToUpper(base)) + "\n" + k,
		"another hub's address":   hubKeyHeader("w2", "https://hub.example:8443") + "\n" + k,
		"the line in capitals":    strings.ToUpper(header) + "\n" + k,
		"an empty file":           "",
	} {
		p := filepath.Join(g.dir, "odd.key")
		os.Remove(p)
		writeKeyFile(t, p, text)
		refused(label, p)
	}
	// The right file that other local accounts may read is refused too, as
	// a local key file is.
	open := filepath.Join(g.dir, "open.key")
	if err := os.WriteFile(open, []byte(header+"\n"+k+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if privatefile.Check(open) == nil {
		t.Logf("a file written with mode 0644 is private on this system: that cell is held by privatefile's own tests")
	} else {
		refused("a file others may read", open)
	}
}

// TestLocalReissueRefusesAHubKeyFile: a local `reissue-key` reads a key
// file as one word, so it refuses a hub name's key file, given with
// --key-file or named by the checkout's binding, before anything changes;
// the hub key still claims.
func TestLocalReissueRefusesAHubKeyFile(t *testing.T) {
	g := newHubNamesRig(t, nil)
	g.adminOK(t, "register", "w1", "--owner", "Alice", "--client", "codex", "--role", "r")
	hubKey := filepath.Join(g.dir, "hub-w1.key")
	g.ownerOK(t, "key", "w1", "--key-file", hubKey)
	before, _ := os.ReadFile(hubKey)

	w := newNamesWorld(t)
	w.ok("register", "a", "--client", "claude-code", "--role", "a")
	w.refused("does not hold one name key", "reissue-key", "a", "--key-file", hubKey)
	w.ok("bind", "a", "--key-file", hubKey)
	w.refused("does not hold one name key", "reissue-key", "a")

	if after, _ := os.ReadFile(hubKey); string(after) != string(before) {
		t.Fatal("a local reissue changed the hub key file")
	}
	if code := g.claimWith(t, readKey(t, hubKey), "s1"); code != 200 {
		t.Fatalf("the hub key after the local refusals: %d", code)
	}
	// The local name keeps its own key: nothing was reissued.
	w.claims("a", msgstore.DefaultKeyFile(w.root, "a"))
}
