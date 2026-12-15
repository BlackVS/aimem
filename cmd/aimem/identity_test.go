package main

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"io"
	"log/slog"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"aimem/internal/introspect"
	"aimem/internal/introspect/introspecttest"
	"aimem/internal/privatefile"
	"aimem/internal/server"
	"aimem/internal/store"
)

const identityAdminToken = "env-admin-secret-for-identity-cli-tests"

// identityCLIRig is a real hub behind httptest's TLS server, driven through
// server.TCPHandler (the gate ListenTCP serves), plus the operator's files.
type identityCLIRig struct {
	s         *server.Server
	reg       *store.Registry
	ts        *httptest.Server
	caFile    string
	pin       string
	tokenFile string
	dir       string
	requests  atomic.Int64
	outputs   []string
}

func newIdentityCLIRig(t *testing.T, wrap func(http.Handler) http.Handler) *identityCLIRig {
	t.Helper()
	reg, err := store.NewRegistry(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { reg.Close() })
	s := server.New(reg, slog.New(slog.NewTextHandler(io.Discard, nil)))
	t.Cleanup(func() { s.Close() })
	g := &identityCLIRig{s: s, reg: reg, dir: filepath.Join(t.TempDir(), hostileDirName())}
	if err := os.Mkdir(g.dir, 0o700); err != nil {
		t.Fatal(err)
	}
	var h http.Handler = s.TCPHandler(identityAdminToken, nil)
	if wrap != nil {
		h = wrap(h)
	}
	counted := h
	g.ts = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		g.requests.Add(1)
		counted.ServeHTTP(w, r)
	}))
	t.Cleanup(g.ts.Close)
	g.caFile = filepath.Join(g.dir, "hub-ca.pem")
	if err := os.WriteFile(g.caFile, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: g.ts.Certificate().Raw}), 0o644); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(g.ts.Certificate().RawSubjectPublicKeyInfo)
	g.pin = "sha256-" + base64.StdEncoding.EncodeToString(sum[:])
	g.tokenFile = filepath.Join(g.dir, "admin.token")
	f, err := privatefile.Create(g.tokenFile)
	if err != nil {
		t.Fatal(err)
	}
	f.WriteString(identityAdminToken + "\n")
	f.Close()
	return g
}

// run executes one identity command with the rig's hub flags (CA trust)
// appended, and records its output and error text for the leak scan.
func (g *identityCLIRig) run(t *testing.T, args ...string) (string, error) {
	t.Helper()
	full := append(append([]string{}, args...), "--hub", g.ts.URL, "--admin-token-file", g.tokenFile, "--hub-ca-file", g.caFile)
	return g.runRaw(t, full...)
}

func (g *identityCLIRig) runRaw(t *testing.T, args ...string) (string, error) {
	t.Helper()
	var out bytes.Buffer
	err := runIdentity(args, &out)
	g.outputs = append(g.outputs, out.String())
	if err != nil {
		g.outputs = append(g.outputs, err.Error())
	}
	return out.String(), err
}

func (g *identityCLIRig) mustRun(t *testing.T, args ...string) string {
	t.Helper()
	out, err := g.run(t, args...)
	if err != nil {
		t.Fatalf("%v: %v\n%s", args, err, out)
	}
	return out
}

func (g *identityCLIRig) register(t *testing.T) {
	t.Helper()
	g.mustRun(t, "peer", "register", "aicrew-example", "--endpoint", "https://aicrew.example/v1/crew/introspect", "--peer-trust-dns")
}

func (g *identityCLIRig) secretPath(name string) string { return filepath.Join(g.dir, name) }

// creds lists the peer's credentials as "id state" lines.
func (g *identityCLIRig) creds(t *testing.T) []string {
	t.Helper()
	out := g.mustRun(t, "cred", "list", "aicrew-example")
	var lines []string
	for _, l := range strings.Split(out, "\n") {
		if f := strings.Fields(l); len(f) >= 2 && len(f[0]) > 30 {
			lines = append(lines, f[0]+" "+f[1])
		}
	}
	return lines
}

// assertNoSecrets: neither the admin bearer nor any peer bearer ever appears
// in anything the CLI printed or returned.
func (g *identityCLIRig) assertNoSecrets(t *testing.T) {
	t.Helper()
	for _, o := range g.outputs {
		if strings.Contains(o, identityAdminToken) || strings.Contains(o, "aimem_peer_") {
			t.Errorf("CLI output leaks a secret: %.120q", o)
		}
	}
}

func TestIdentityCLIHubTrust(t *testing.T) {
	g := newIdentityCLIRig(t, nil)
	if out, err := g.run(t, "peer", "list"); err != nil || !strings.Contains(out, "no identity peer") {
		t.Fatalf("CA-file trust: %v %s", err, out)
	}
	if out, err := g.runRaw(t, "peer", "list", "--hub", g.ts.URL, "--admin-token-file", g.tokenFile, "--hub-pin", g.pin); err != nil {
		t.Fatalf("pin trust: %v %s", err, out)
	}
	// httptest serves every TLS server with one built-in certificate, so a
	// different CA and pin come from a freshly generated certificate.
	otherCert := newSelfSignedCert(t)
	otherCA := filepath.Join(g.dir, "other-ca.pem")
	os.WriteFile(otherCA, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: otherCert.Raw}), 0o644)
	otherSum := sha256.Sum256(otherCert.RawSubjectPublicKeyInfo)
	otherPin := "sha256-" + base64.StdEncoding.EncodeToString(otherSum[:])
	plain := httptest.NewServer(http.NotFoundHandler())
	defer plain.Close()
	before := g.requests.Load()
	for name, args := range map[string][]string{
		"system roots only":    {"--hub", g.ts.URL, "--admin-token-file", g.tokenFile},
		"wrong CA":             {"--hub", g.ts.URL, "--admin-token-file", g.tokenFile, "--hub-ca-file", otherCA},
		"wrong pin":            {"--hub", g.ts.URL, "--admin-token-file", g.tokenFile, "--hub-pin", otherPin},
		"malformed pin":        {"--hub", g.ts.URL, "--admin-token-file", g.tokenFile, "--hub-pin", "sha256-short"},
		"both CA and pin":      {"--hub", g.ts.URL, "--admin-token-file", g.tokenFile, "--hub-ca-file", g.caFile, "--hub-pin", g.pin},
		"plain http URL":       {"--hub", strings.Replace(g.ts.URL, "https", "http", 1), "--admin-token-file", g.tokenFile, "--hub-ca-file", g.caFile},
		"https to plain port":  {"--hub", strings.Replace(plain.URL, "http", "https", 1), "--admin-token-file", g.tokenFile, "--hub-ca-file", g.caFile},
		"missing hub":          {"--admin-token-file", g.tokenFile, "--hub-ca-file", g.caFile},
		"hub with a path":      {"--hub", g.ts.URL + "/elsewhere", "--admin-token-file", g.tokenFile, "--hub-ca-file", g.caFile},
		"insecure flag exists": {"--hub", g.ts.URL, "--admin-token-file", g.tokenFile, "--insecure"},
	} {
		if out, err := g.runRaw(t, append([]string{"peer", "list"}, args...)...); err == nil {
			t.Errorf("%s: accepted\n%s", name, out)
		}
	}
	if got := g.requests.Load() - before; got != 0 {
		t.Errorf("%d requests reached the hub through refused trust settings", got)
	}
	g.assertNoSecrets(t)
}

func TestIdentityCLIAdminTokenFile(t *testing.T) {
	g := newIdentityCLIRig(t, nil)
	loose := g.secretPath("loose.token")
	os.WriteFile(loose, []byte(identityAdminToken+"\n"), 0o600)
	if err := privatefile.Expose(loose); err != nil {
		t.Fatal(err)
	}
	empty := g.secretPath("empty.token")
	f, _ := privatefile.Create(empty)
	f.Close()
	two := g.secretPath("two.token")
	f, _ = privatefile.Create(two)
	f.WriteString("one two\n")
	f.Close()
	before := g.requests.Load()
	for name, args := range map[string][]string{
		"no token file":       {"--hub", g.ts.URL, "--hub-ca-file", g.caFile},
		"missing token file":  {"--hub", g.ts.URL, "--hub-ca-file", g.caFile, "--admin-token-file", g.secretPath("nope")},
		"readable by others":  {"--hub", g.ts.URL, "--hub-ca-file", g.caFile, "--admin-token-file", loose},
		"empty token file":    {"--hub", g.ts.URL, "--hub-ca-file", g.caFile, "--admin-token-file", empty},
		"two words":           {"--hub", g.ts.URL, "--hub-ca-file", g.caFile, "--admin-token-file", two},
		"token as a argument": {"--hub", g.ts.URL, "--hub-ca-file", g.caFile, "--admin-token", identityAdminToken},
	} {
		if out, err := g.runRaw(t, append([]string{"peer", "list"}, args...)...); err == nil {
			t.Errorf("%s: accepted\n%s", name, out)
		}
	}
	if got := g.requests.Load() - before; got != 0 {
		t.Errorf("%d requests sent without an acceptable token file", got)
	}
	// There is no environment fallback.
	t.Setenv("AIMEM_HTTP_TOKEN", identityAdminToken)
	if _, err := g.runRaw(t, "peer", "list", "--hub", g.ts.URL, "--hub-ca-file", g.caFile); err == nil ||
		!strings.Contains(err.Error(), "--admin-token-file is required") {
		t.Errorf("the admin token must come from --admin-token-file only: %v", err)
	}
	// A wrong token is the hub's refusal, shown without the token.
	wrong := g.secretPath("wrong.token")
	f, _ = privatefile.Create(wrong)
	f.WriteString("not-the-admin-token\n")
	f.Close()
	if _, err := g.runRaw(t, "peer", "list", "--hub", g.ts.URL, "--hub-ca-file", g.caFile, "--admin-token-file", wrong); err == nil || !strings.Contains(err.Error(), "401") {
		t.Errorf("wrong token: %v", err)
	}
	g.assertNoSecrets(t)
}

func TestIdentityCLIPeerLifecycle(t *testing.T) {
	g := newIdentityCLIRig(t, nil)
	for name, args := range map[string][]string{
		"no trust":   {"peer", "register", "aicrew-example", "--endpoint", "https://aicrew.example/x"},
		"both trust": {"peer", "register", "aicrew-example", "--endpoint", "https://aicrew.example/x", "--peer-trust-dns", "--peer-trust-pin", "sha256-x"},
	} {
		if _, err := g.run(t, args...); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	g.register(t)
	out := g.mustRun(t, "peer", "list")
	if !strings.Contains(out, "aicrew-example  enabled") || !strings.Contains(out, "ca_dns aicrew.example") || !strings.Contains(out, "not operational") {
		t.Errorf("peer list: %s", out)
	}
	pin := "sha256-" + base64.StdEncoding.EncodeToString(make([]byte, 32))
	if _, err := g.run(t, "peer", "register", "aicrew-second", "--endpoint", "https://aicrew.example/x", "--peer-trust-pin", pin); err == nil ||
		!strings.Contains(err.Error(), "another active") {
		t.Errorf("second active peer: %v", err)
	}
	g.mustRun(t, "peer", "disable", "aicrew-example")
	if out := g.mustRun(t, "peer", "list"); !strings.Contains(out, "aicrew-example  disabled") {
		t.Errorf("after disable: %s", out)
	}
	g.mustRun(t, "peer", "enable", "aicrew-example")
	if out := g.mustRun(t, "peer", "list"); !strings.Contains(out, "aicrew-example  enabled") {
		t.Errorf("after enable: %s", out)
	}
	if _, err := g.run(t, "peer", "retire", "aicrew-example"); err == nil || !strings.Contains(err.Error(), "disable it before retiring") {
		t.Errorf("retire of an enabled peer: %v", err)
	}
	g.mustRun(t, "peer", "disable", "aicrew-example")
	if out := g.mustRun(t, "peer", "retire", "aicrew-example"); !strings.Contains(out, "identity peer aicrew-example retired; removed credentials=0 team_profiles=0 team_grants=0 receipts=0 redemptions=0") {
		t.Errorf("retire: %s", out)
	}
	if out := g.mustRun(t, "peer", "list"); strings.Contains(out, "aicrew-example") {
		t.Errorf("after retire: %s", out)
	}
	g.register(t)
	g.assertNoSecrets(t)
}

func TestIdentityCLIIssueDeliversOnlyToTheSecretFile(t *testing.T) {
	g := newIdentityCLIRig(t, nil)
	g.register(t)
	path := g.secretPath("peer.secret")
	out := g.mustRun(t, "cred", "issue", "aicrew-example", "--expires", "90d", "--secret-file", path)
	if !strings.Contains(out, "issued credential") || !strings.Contains(out, path) {
		t.Errorf("issue output: %s", out)
	}
	if err := privatefile.Check(path); err != nil {
		t.Errorf("secret file is not private: %v", err)
	}
	raw, err := os.ReadFile(path)
	secret := strings.TrimSpace(string(raw))
	if err != nil || !strings.HasPrefix(secret, "aimem_peer_") {
		t.Fatalf("secret file content: %v", err)
	}
	// The delivered bearer is a live peer credential: the redemption route
	// gets past the gate (400 for the empty body, not 401).
	req, _ := http.NewRequest("POST", g.ts.URL+"/v1/identity/peers/aicrew-example/redemptions", strings.NewReader("{}"))
	req.Header.Set("Authorization", "Bearer "+secret)
	req.Header.Set("X-Aimem-Identity-Version", "1")
	resp, err := g.ts.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode == http.StatusUnauthorized {
		t.Error("the delivered bearer does not authenticate")
	}
	if got := g.creds(t); len(got) != 1 || !strings.HasSuffix(got[0], "active") {
		t.Fatalf("credentials after issue: %v", got)
	}

	// The destination is checked before issuing: an existing file and a
	// missing directory are refused with nothing issued or overwritten.
	existing := g.secretPath("existing.secret")
	os.WriteFile(existing, []byte("keep me"), 0o600)
	for name, p := range map[string]string{"existing file": existing, "missing directory": filepath.Join(g.dir, "no-such-dir", "s")} {
		if _, err := g.run(t, "cred", "issue", "aicrew-example", "--expires", "90d", "--secret-file", p); err == nil || !strings.Contains(err.Error(), "nothing was issued") {
			t.Errorf("%s: %v", name, err)
		}
	}
	if b, _ := os.ReadFile(existing); string(b) != "keep me" {
		t.Error("an existing file was overwritten")
	}
	if got := g.creds(t); len(got) != 1 {
		t.Fatalf("a refused destination still issued a credential: %v", got)
	}
	// A hub refusal leaves no reserved file behind.
	if _, err := g.run(t, "cred", "issue", "aicrew-unknown", "--expires", "90d", "--secret-file", g.secretPath("refused.secret")); err == nil {
		t.Error("issue for an unknown peer succeeded")
	}
	if _, err := os.Stat(g.secretPath("refused.secret")); !errors.Is(err, os.ErrNotExist) {
		t.Error("the reserved secret file survived a refusal")
	}
	g.assertNoSecrets(t)
}

func TestIdentityCLIConfirmedButUndeliverableIsRevoked(t *testing.T) {
	g := newIdentityCLIRig(t, nil)
	g.register(t)
	saved := deliverSecret
	deliverSecret = func(*os.File, string) error { return errors.New("disk full") }
	defer func() { deliverSecret = saved }()
	path := g.secretPath("lost.secret")
	_, err := g.run(t, "cred", "issue", "aicrew-example", "--expires", "90d", "--secret-file", path)
	if err == nil || !strings.Contains(err.Error(), "has been revoked") {
		t.Fatalf("undeliverable credential: %v", err)
	}
	if got := g.creds(t); len(got) != 1 || !strings.HasSuffix(got[0], "revoked") {
		t.Fatalf("the undeliverable credential is not revoked: %v", got)
	}
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Error("the secret file survived an undeliverable issue")
	}
	g.assertNoSecrets(t)
}

func TestIdentityCLIRevokeFailureIsReported(t *testing.T) {
	failDelete := func(h http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodDelete {
				http.Error(w, "unavailable", http.StatusServiceUnavailable)
				return
			}
			h.ServeHTTP(w, r)
		})
	}
	g := newIdentityCLIRig(t, failDelete)
	g.register(t)
	saved := deliverSecret
	deliverSecret = func(*os.File, string) error { return errors.New("disk full") }
	defer func() { deliverSecret = saved }()
	_, err := g.run(t, "cred", "issue", "aicrew-example", "--expires", "90d", "--secret-file", g.secretPath("s"))
	got := g.creds(t)
	if err == nil || !strings.Contains(err.Error(), "revoking it FAILED") || len(got) != 1 ||
		!strings.Contains(err.Error(), "aimem identity cred revoke --peer aicrew-example --credential "+strings.Fields(got[0])[0]) {
		t.Fatalf("revoke failure: %v (%v)", err, got)
	}
	g.assertNoSecrets(t)
}

func TestIdentityCLIUnknownOutcomeNeverGuesses(t *testing.T) {
	// The hub commits the credential, then the connection drops before any
	// answer reaches the CLI. A credential issued earlier must never be named.
	var drop atomic.Bool
	var issueRequests atomic.Int64
	dropAfterIssue := func(h http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if drop.Load() && r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/credentials") {
				issueRequests.Add(1)
				h.ServeHTTP(httptest.NewRecorder(), r)
				if conn, _, err := w.(http.Hijacker).Hijack(); err == nil {
					conn.Close()
				}
				return
			}
			h.ServeHTTP(w, r)
		})
	}
	g := newIdentityCLIRig(t, dropAfterIssue)
	g.register(t)
	g.mustRun(t, "cred", "issue", "aicrew-example", "--expires", "90d", "--secret-file", g.secretPath("earlier.secret"))
	earlier := strings.Fields(g.creds(t)[0])[0]
	drop.Store(true)
	path := g.secretPath("unknown.secret")
	out, err := g.run(t, "cred", "issue", "aicrew-example", "--expires", "90d", "--secret-file", path)
	drop.Store(false)
	if n := issueRequests.Load(); n != 1 {
		t.Errorf("an unknown outcome sent %d issue requests; it must never reissue", n)
	}
	got := g.creds(t)
	if err == nil || len(got) != 2 || !strings.HasSuffix(got[0], "active") || !strings.HasSuffix(got[1], "active") {
		t.Fatalf("unknown outcome: %v, credentials %v", err, got)
	}
	var id string
	for _, c := range got {
		if f := strings.Fields(c)[0]; f != earlier {
			id = f
		}
	}
	if !strings.Contains(out, "unknown") || !strings.Contains(out, "nothing was reissued and nothing was revoked") ||
		!strings.Contains(out, "aimem identity cred revoke --peer aicrew-example --credential "+id) {
		t.Errorf("unknown-outcome guidance: %s", out)
	}
	if strings.Contains(out, earlier) {
		t.Errorf("a credential that existed before the request was named as a candidate: %s", out)
	}
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Error("the secret file survived an unknown outcome")
	}

	// A 5xx without any credential created names no candidates.
	g2 := newIdentityCLIRig(t, func(h http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/credentials") {
				http.Error(w, "busy", http.StatusBadGateway)
				return
			}
			h.ServeHTTP(w, r)
		})
	})
	g2.register(t)
	out, err = g2.run(t, "cred", "issue", "aicrew-example", "--expires", "90d", "--secret-file", g2.secretPath("s"))
	if err == nil || !strings.Contains(out, "safe to issue again") || len(g2.creds(t)) != 0 {
		t.Errorf("5xx outcome: %v %s", err, out)
	}
	g.assertNoSecrets(t)
	g2.assertNoSecrets(t)
}

func TestIdentityCLIRotationAndRevoke(t *testing.T) {
	g := newIdentityCLIRig(t, nil)
	g.register(t)
	if _, err := g.run(t, "cred", "rotate", "aicrew-example", "--expires", "30d", "--secret-file", g.secretPath("r0")); err == nil ||
		!strings.Contains(err.Error(), "no active credential") {
		t.Errorf("rotate with none active: %v", err)
	}
	g.mustRun(t, "cred", "issue", "aicrew-example", "--expires", "30d", "--secret-file", g.secretPath("first"))
	oldID := strings.Fields(g.creds(t)[0])[0]
	out := g.mustRun(t, "cred", "rotate", "aicrew-example", "--expires", "30d", "--secret-file", g.secretPath("second"))
	if !strings.Contains(out, "aimem identity cred revoke --peer aicrew-example --credential "+oldID) {
		t.Errorf("rotate does not name the explicit revoke: %s", out)
	}
	got := g.creds(t)
	if len(got) != 2 || !strings.HasSuffix(got[0], "active") || !strings.HasSuffix(got[1], "active") {
		t.Fatalf("rotate must leave both active until the operator revokes: %v", got)
	}
	third := g.secretPath("third")
	if _, err := g.run(t, "cred", "rotate", "aicrew-example", "--expires", "30d", "--secret-file", third); err == nil ||
		!strings.Contains(err.Error(), "two active") {
		t.Errorf("rotate with two active: %v", err)
	}
	if _, err := os.Stat(third); !errors.Is(err, os.ErrNotExist) || len(g.creds(t)) != 2 {
		t.Error("a refused rotation issued or kept a secret file")
	}
	if _, err := g.run(t, "cred", "revoke", "aicrew-other", oldID); err == nil || !strings.Contains(err.Error(), "404") {
		t.Errorf("revoke under the wrong peer: %v", err)
	}
	g.mustRun(t, "cred", "revoke", "aicrew-example", oldID)
	active := 0
	for _, c := range g.creds(t) {
		if strings.HasSuffix(c, "active") {
			active++
		}
	}
	if active != 1 {
		t.Errorf("after revoking the old credential: %v", g.creds(t))
	}
	g.assertNoSecrets(t)
}

// TestIdentityCLIScrubsAnEchoedAdminToken: even a hub that echoes the
// presented bearer in a refusal cannot make the CLI print it.
func TestIdentityCLIScrubsAnEchoedAdminToken(t *testing.T) {
	echo := func(http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.Error(w, `{"error":"rejected `+r.Header.Get("Authorization")+`"}`, http.StatusForbidden)
		})
	}
	g := newIdentityCLIRig(t, echo)
	_, err := g.run(t, "peer", "list")
	if err == nil || !strings.Contains(err.Error(), "[admin token]") {
		t.Fatalf("echoed token not scrubbed: %v", err)
	}
	g.assertNoSecrets(t)
}

func TestIdentityCLIUsage(t *testing.T) {
	var out bytes.Buffer
	for _, args := range [][]string{nil, {"peer"}, {"cred", "issue"}, {"cred", "frob", "x"}, {"cred", "revoke", "only-one"}} {
		if err := runIdentity(args, &out); err == nil || !strings.Contains(err.Error(), "usage: aimem identity") {
			t.Errorf("%v: %v", args, err)
		}
	}
	if _, err := parseIdentityExpiry("0d", time.Now()); err == nil {
		t.Error("zero-day expiry accepted")
	}
	// 213504 days overflow a time.Duration and would wrap to minutes.
	if _, err := parseIdentityExpiry("213504d", time.Now()); err == nil {
		t.Error("an overflowing day count was accepted")
	}
	if _, err := parseIdentityExpiry("106751d", time.Now()); err != nil {
		t.Errorf("the largest day count a time.Duration holds was refused: %v", err)
	}
}

// newSelfSignedCert makes a CA certificate unrelated to httptest's built-in
// one, valid for the same loopback address.
func newSelfSignedCert(t *testing.T) *x509.Certificate {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(42), Subject: pkix.Name{CommonName: "other test CA"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign | x509.KeyUsageDigitalSignature,
		IPAddresses: []net.IP{net.ParseIP("127.0.0.1")},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	return cert
}

// hostileDirName is a directory name that a naively quoted command would
// break on in this platform's operator shell.
func hostileDirName() string {
	if runtime.GOOS == "windows" {
		return "operator $HOME 'files' & `x"
	}
	return "operator \"files\" $HOME 'x' `id`"
}

// printedLines returns every "aimem identity ..." command line in text, from
// the command to the end of its line.
func printedLines(text string) []string {
	var lines []string
	for _, line := range strings.Split(text, "\n") {
		if i := strings.Index(line, "aimem identity "); i >= 0 {
			lines = append(lines, line[i:])
		}
	}
	return lines
}

// shellParse runs one printed command line through the platform's real
// operator shell (PowerShell on Windows, sh elsewhere) with aimem replaced by
// a function that emits its arguments, and returns them exactly as the shell
// would pass them to the real command.
func shellParse(t *testing.T, line string) []string {
	t.Helper()
	var cmd *exec.Cmd
	if runtime.GOOS == "windows" {
		cmd = exec.Command("powershell", "-NoProfile", "-NonInteractive", "-Command", "-")
		cmd.Stdin = strings.NewReader("function aimem { [Console]::Out.Write(($args -join [char]0)) }\n" + line + "\n")
	} else {
		cmd = exec.Command("sh", "-c", "aimem() { printf '%s\\0' \"$@\"; }\n"+line)
	}
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("the shell rejected the printed command %q: %v", line, err)
	}
	return append([]string{"aimem"}, strings.Split(strings.TrimSuffix(string(out), "\x00"), "\x00")...)
}

// runPrinted runs a command the CLI printed exactly as printed: no hub flags
// are added, so it must carry them itself.
func (g *identityCLIRig) runPrinted(t *testing.T, cmd []string) error {
	t.Helper()
	if len(cmd) < 3 || cmd[0] != "aimem" || cmd[1] != "identity" {
		t.Fatalf("not an aimem identity command: %q", cmd)
	}
	_, err := g.runRaw(t, cmd[2:]...)
	return err
}

// TestIdentityCLIPrintedRecoveryCommandsRun: every revoke command the CLI
// prints (unknown outcome, failed automatic revoke, rotation) runs as printed,
// with the hub URL, the token file path and the trust option, but no secret.
func TestIdentityCLIPrintedRecoveryCommandsRun(t *testing.T) {
	var drop, failDelete atomic.Bool
	wrap := func(h http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch {
			case drop.Load() && r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/credentials"):
				h.ServeHTTP(httptest.NewRecorder(), r)
				if conn, _, err := w.(http.Hijacker).Hijack(); err == nil {
					conn.Close()
				}
			case failDelete.Load() && r.Method == http.MethodDelete:
				http.Error(w, "unavailable", http.StatusServiceUnavailable)
			default:
				h.ServeHTTP(w, r)
			}
		})
	}
	g := newIdentityCLIRig(t, wrap)
	g.register(t)
	revoked := func(id string) bool {
		for _, c := range g.creds(t) {
			if strings.HasPrefix(c, id+" ") {
				return strings.HasSuffix(c, "revoked")
			}
		}
		t.Fatalf("credential %s not listed", id)
		return false
	}

	// Unknown outcome: the printed revoke removes the undelivered credential.
	drop.Store(true)
	out, _ := g.run(t, "cred", "issue", "aicrew-example", "--expires", "30d", "--output", g.secretPath("u.secret"))
	drop.Store(false)
	lines := printedLines(out)
	if len(lines) != 1 {
		t.Fatalf("unknown outcome printed %q from:\n%s", lines, out)
	}
	args := shellParse(t, lines[0])
	want := []string{"aimem", "identity", "cred", "revoke", "--peer", "aicrew-example", "--credential", args[7],
		"--hub", g.ts.URL, "--admin-token-file", g.tokenFile, "--hub-ca-file", g.caFile}
	if strings.Join(args, "\x00") != strings.Join(want, "\x00") {
		t.Fatalf("the shell parsed the printed command as\n%q\nwant\n%q", args, want)
	}
	id := args[7]
	if err := g.runPrinted(t, args); err != nil || !revoked(id) {
		t.Fatalf("printed unknown-outcome revoke: %v", err)
	}

	// Failed automatic revoke: the printed command works once the hub does.
	saved := deliverSecret
	deliverSecret = func(*os.File, string) error { return errors.New("disk full") }
	failDelete.Store(true)
	_, err := g.run(t, "cred", "issue", "aicrew-example", "--expires", "30d", "--output", g.secretPath("f.secret"))
	failDelete.Store(false)
	deliverSecret = saved
	if err == nil {
		t.Fatal("undeliverable issue succeeded")
	}
	lines = printedLines(err.Error())
	if len(lines) != 1 {
		t.Fatalf("revoke failure printed %q", lines)
	}
	args = shellParse(t, lines[0])
	id = args[7]
	if revoked(id) {
		t.Fatal("the failed automatic revoke took effect")
	}
	if err := g.runPrinted(t, args); err != nil || !revoked(id) {
		t.Fatalf("printed revoke after a failed automatic revoke: %v", err)
	}

	// Rotation: the printed revoke retires the old credential.
	g.mustRun(t, "cred", "issue", "aicrew-example", "--expires", "30d", "--output", g.secretPath("first.secret"))
	out = g.mustRun(t, "cred", "rotate", "aicrew-example", "--expires", "30d", "--output", g.secretPath("second.secret"))
	lines = printedLines(out)
	if len(lines) != 1 {
		t.Fatalf("rotation printed %q", lines)
	}
	args = shellParse(t, lines[0])
	id = args[7]
	if err := g.runPrinted(t, args); err != nil || !revoked(id) {
		t.Fatalf("printed rotation revoke: %v", err)
	}
	g.assertNoSecrets(t)
}

// TestIdentityCLIUnknownOutcomeIgnoresTheLocalClock: a new, unrevoked
// credential is a candidate even when its expiry is already past by this
// machine's clock, as when the hub's clock runs behind.
func TestIdentityCLIUnknownOutcomeIgnoresTheLocalClock(t *testing.T) {
	var drop atomic.Bool
	skew := func(h http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if drop.Load() && r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/credentials") {
				h.ServeHTTP(httptest.NewRecorder(), r)
				if conn, _, err := w.(http.Hijacker).Hijack(); err == nil {
					conn.Close()
				}
				return
			}
			if r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/credentials") {
				// Report every expiry as already past by the client's clock.
				rec := httptest.NewRecorder()
				h.ServeHTTP(rec, r)
				var body map[string][]map[string]any
				json.Unmarshal(rec.Body.Bytes(), &body)
				for _, c := range body["credentials"] {
					c["expires_at"] = time.Now().Add(-5 * time.Minute).UTC().Format(time.RFC3339)
				}
				w.Header().Set("Content-Type", "application/json")
				json.NewEncoder(w).Encode(body)
				return
			}
			h.ServeHTTP(w, r)
		})
	}
	g := newIdentityCLIRig(t, skew)
	g.register(t)
	drop.Store(true)
	out, err := g.run(t, "cred", "issue", "aicrew-example", "--expires", "30d", "--secret-file", g.secretPath("s"))
	drop.Store(false)
	if err == nil || strings.Contains(out, "safe to issue again") || len(printedLines(out)) != 1 {
		t.Fatalf("a new unrevoked credential was dropped by the local clock: %v\n%s", err, out)
	}
	g.assertNoSecrets(t)
}

// TestShellArgQuoting pins both quoting forms on every platform; the
// real-shell round trip above runs each form under its own shell.
func TestShellArgQuoting(t *testing.T) {
	for _, c := range []struct {
		in, posix, pwsh string
	}{
		{"plain-word_1.2", "plain-word_1.2", "plain-word_1.2"},
		{`C:\x`, `'C:\x'`, `C:\x`},
		{"a b", "'a b'", "'a b'"},
		{"$HOME", "'$HOME'", "'$HOME'"},
		{`say "hi"`, `'say "hi"'`, `'say "hi"'`},
		{"it's", `'it'\''s'`, "'it''s'"},
		{"`id`", "'`id`'", "'`id`'"},
		{"a\u2019b", "'a\u2019b'", "'a\u2019\u2019b'"},
		{"", "''", "''"},
	} {
		if got := shellArg(c.in, false); got != c.posix {
			t.Errorf("POSIX %q: %s, want %s", c.in, got, c.posix)
		}
		if got := shellArg(c.in, true); got != c.pwsh {
			t.Errorf("PowerShell %q: %s, want %s", c.in, got, c.pwsh)
		}
	}
}

// TestIdentityCLIPeerCheck registers a fake aicrew as the peer and runs the
// operator's end-to-end check through the hub.
func TestIdentityCLIPeerCheck(t *testing.T) {
	g := newIdentityCLIRig(t, nil)
	hub := ""
	f := introspecttest.New(t, "aicrew-example", "")
	f.SetAnswer(func(w http.ResponseWriter, got introspecttest.Request) {
		hub = got.HubID
		introspecttest.WriteJSON(w, introspecttest.InactiveReply(got.Nonce))
	})
	credFile := filepath.Join(g.dir, "introspection.token")
	fh, err := privatefile.Create(credFile)
	if err != nil {
		t.Fatal(err)
	}
	const bearer = "aicrew_introspect_TESTSECRET_cli"
	fh.WriteString(bearer + "\n")
	fh.Close()

	// Before the hub has a credential file, registration says so.
	g.s.SetIntrospectionClient(&introspect.Client{RootCAs: f.CA.Pool, Budget: introspecttest.Budget})
	out := g.mustRun(t, "peer", "register", "aicrew-example", "--endpoint", f.Endpoint(), "--peer-trust-pin", f.Pin)
	if !strings.Contains(out, "introspection not operational yet") || !strings.Contains(out, "peer check aicrew-example") {
		t.Fatalf("register output: %s", out)
	}
	_, err = g.run(t, "peer", "check", "aicrew-example")
	if err == nil || !strings.Contains(err.Error(), "not_configured") || !strings.Contains(err.Error(), "AIMEM_INTROSPECTION_TOKEN_FILE") {
		t.Fatalf("check without a credential file: %v", err)
	}
	if f.Calls() != 0 {
		t.Fatal("the peer was called without a credential")
	}

	g.s.SetIntrospectionClient(&introspect.Client{TokenFile: credFile, RootCAs: f.CA.Pool, Budget: introspecttest.Budget})
	if out := g.mustRun(t, "peer", "list"); !strings.Contains(out, "(operational)") {
		t.Fatalf("peer list: %s", out)
	}
	if out := g.mustRun(t, "peer", "check", "aicrew-example"); !strings.Contains(out, "introspection works") {
		t.Fatalf("healthy check: %s", out)
	}
	if f.Calls() != 1 || hub == "" || f.Last().Header.Get("Authorization") != "Bearer "+bearer {
		t.Fatalf("the peer saw %d calls for hub %q", f.Calls(), hub)
	}
	f.SetAnswer(func(w http.ResponseWriter, got introspecttest.Request) {
		introspecttest.WriteJSON(w, introspecttest.ActiveReply(got.Nonce, "aicrew-example", got.HubID))
	})
	if _, err := g.run(t, "peer", "check", "aicrew-example"); err == nil || !strings.Contains(err.Error(), "unexpected_active") {
		t.Fatalf("peer answering active: %v", err)
	}
	f.SetAnswer(func(w http.ResponseWriter, got introspecttest.Request) {
		introspecttest.WriteJSON(w, introspecttest.InactiveReply("n-00000000000000000000000000000000"))
	})
	if _, err := g.run(t, "peer", "check", "aicrew-example"); err == nil || !strings.Contains(err.Error(), "nonce_mismatch") {
		t.Fatalf("peer answering another nonce: %v", err)
	}
	if _, err := g.run(t, "peer", "check", "unknown-peer"); err == nil || !strings.Contains(err.Error(), "404") {
		t.Fatalf("unknown peer: %v", err)
	}
	for _, o := range g.outputs {
		if strings.Contains(o, bearer) || strings.Contains(o, "acs1_") {
			t.Fatalf("the CLI printed a secret: %q", o)
		}
	}
	g.assertNoSecrets(t)
}

// TestIdentityCLITeamProfiles drives every team command through a real TLS
// hub and checks the listing, the revoke forms and the refusals.
func TestIdentityCLITeamProfiles(t *testing.T) {
	g := newIdentityCLIRig(t, nil)
	if _, err := g.run(t, "team", "create", "aicrew-example", "team-1"); err == nil || !strings.Contains(err.Error(), "404") {
		t.Fatalf("team for an unregistered peer: %v", err)
	}
	g.register(t)
	for _, p := range []string{"alpha", "beta"} {
		if _, err := g.reg.Open(p); err != nil {
			t.Fatal(err)
		}
	}
	if out := g.mustRun(t, "team", "create", "aicrew-example", "team-1"); !strings.Contains(out, "team profile team-1 created") {
		t.Fatalf("create: %s", out)
	}
	if _, err := g.run(t, "team", "create", "aicrew-example", "team-1"); err == nil || !strings.Contains(err.Error(), "409") {
		t.Fatalf("duplicate: %v", err)
	}
	if out := g.mustRun(t, "team", "grant", "aicrew-example", "team-1", "alpha"); !strings.Contains(out, "project alpha (instance ") {
		t.Fatalf("grant: %s", out)
	}
	instance, err := g.reg.ExistingProjectAccessID("alpha")
	if err != nil || instance == "" {
		t.Fatal(err)
	}
	out := g.mustRun(t, "team", "list", "aicrew-example")
	if !strings.Contains(out, "team-1  enabled") || !strings.Contains(out, "grant alpha  instance "+instance) {
		t.Fatalf("list: %s", out)
	}
	if out := g.mustRun(t, "team", "revoke", "aicrew-example", "team-1", "beta"); !strings.Contains(out, "holds no grant") {
		t.Fatalf("revoke of a never-granted project: %s", out)
	}
	if out := g.mustRun(t, "team", "revoke", "aicrew-example", "team-1", "alpha"); !strings.Contains(out, "project alpha revoked") {
		t.Fatalf("revoke: %s", out)
	}
	g.mustRun(t, "team", "grant", "aicrew-example", "team-1", "alpha")
	if out := g.mustRun(t, "team", "revoke", "aicrew-example", "team-1", "--instance", instance); !strings.Contains(out, "instance "+instance+" revoked") {
		t.Fatalf("revoke by instance: %s", out)
	}
	if out := g.mustRun(t, "team", "grants", "aicrew-example", "team-1"); !strings.Contains(out, "no project grants") {
		t.Fatalf("grants after revoking: %s", out)
	}
	if out := g.mustRun(t, "team", "disable", "aicrew-example", "team-1"); !strings.Contains(out, "disabled") {
		t.Fatalf("disable: %s", out)
	}
	if out := g.mustRun(t, "team", "list", "aicrew-example"); !strings.Contains(out, "team-1  disabled") {
		t.Fatalf("list after disable: %s", out)
	}
	g.mustRun(t, "team", "enable", "aicrew-example", "team-1")
	before := g.requests.Load()
	for _, args := range [][]string{
		{"team", "revoke", "aicrew-example", "team-1"},
		{"team", "revoke", "aicrew-example", "team-1", "alpha", "--instance", instance},
		{"team", "grant", "aicrew-example", "team-1"},
	} {
		if _, err := g.run(t, args...); err == nil {
			t.Errorf("%v was accepted", args)
		}
	}
	if g.requests.Load() != before {
		t.Fatal("a malformed command reached the hub")
	}
	if _, err := g.run(t, "team", "grant", "aicrew-example", "team-1", "missing"); err == nil || !strings.Contains(err.Error(), "404") {
		t.Fatalf("grant of an unknown project: %v", err)
	}
	// "." and ".." are refused as team IDs, by the CLI before any request.
	before = g.requests.Load()
	for _, team := range []string{".", ".."} {
		if _, err := g.run(t, "team", "create", "aicrew-example", team); err == nil || !strings.Contains(err.Error(), "cannot be") {
			t.Fatalf("team ID %q: %v", team, err)
		}
	}
	if g.requests.Load() != before {
		t.Fatal("a dot-only team ID reached the hub")
	}
	g.assertNoSecrets(t)
}

// A credential permits one --operation: reservation.read issues aicrew's
// read-scope credential, the list names each credential's operation, and
// rotate counts only the named operation's credentials.
func TestIdentityCLICredentialOperation(t *testing.T) {
	g := newIdentityCLIRig(t, nil)
	g.register(t)
	if _, err := g.run(t, "cred", "issue", "aicrew-example", "--expires", "30d", "--secret-file", g.secretPath("bad"),
		"--operation", "reservation.write"); err == nil || !strings.Contains(err.Error(), "--operation") {
		t.Fatalf("an unknown operation: %v", err)
	}
	if _, err := os.Stat(g.secretPath("bad")); !os.IsNotExist(err) {
		t.Fatal("a refused issue created the secret file")
	}
	out := g.mustRun(t, "cred", "issue", "aicrew-example", "--expires", "30d", "--secret-file", g.secretPath("read"), "--operation", "reservation.read")
	if !strings.Contains(out, "(reservation.read)") {
		t.Fatalf("issue output: %s", out)
	}
	// A redemption credential is not a read credential to rotate.
	g.mustRun(t, "cred", "issue", "aicrew-example", "--expires", "30d", "--secret-file", g.secretPath("redeem"))
	g.mustRun(t, "cred", "rotate", "aicrew-example", "--expires", "30d", "--secret-file", g.secretPath("read2"), "--operation", "reservation.read")
	if _, err := g.run(t, "cred", "rotate", "aicrew-example", "--expires", "30d", "--secret-file", g.secretPath("read3"),
		"--operation", "reservation.read"); err == nil || !strings.Contains(err.Error(), "two active credentials for reservation.read") {
		t.Fatalf("a third read credential: %v", err)
	}
	list := g.mustRun(t, "cred", "list", "aicrew-example")
	if strings.Count(list, "reservation.read") != 2 || strings.Count(list, "identity.redeem") != 1 {
		t.Fatalf("list: %s", list)
	}
	g.assertNoSecrets(t)
}

// The admin token passed where --admin-token-file wants a path is refused
// before any read or request, by the check the --token-file commands share
// (checkTokenPath), and never repeated. A missing path keeps the message
// that names it; an existing file with a token-like name is read.
func TestIdentityCLIAdminTokenFileRefusesATokenWithoutQuotingIt(t *testing.T) {
	g := newIdentityCLIRig(t, nil)
	t.Chdir(t.TempDir())
	before := g.requests.Load()
	for _, tok := range []string{
		"aimem_user_" + strings.Repeat("a", 64),
		"aimem_peer_" + strings.Repeat("b", 64),
		strings.Repeat("c0", 32), // a writer token
		strings.Repeat("d1", 24), // the installer's env token
	} {
		_, err := g.runRaw(t, "peer", "list", "--hub", g.ts.URL, "--hub-ca-file", g.caFile, "--admin-token-file", tok)
		if !errors.Is(err, errTokenAsPath) || !strings.HasPrefix(err.Error(), "--admin-token-file takes the path of a file") ||
			strings.Contains(err.Error(), tok) || strings.Contains(err.Error(), tok[:16]) {
			t.Errorf("a %d-character token: %v", len(tok), err)
		}
	}
	if got := g.requests.Load() - before; got != 0 {
		t.Errorf("%d requests sent with a token in place of the file", got)
	}
	missing := g.secretPath("absent.token")
	if _, err := g.runRaw(t, "peer", "list", "--hub", g.ts.URL, "--hub-ca-file", g.caFile, "--admin-token-file", missing); err == nil ||
		errors.Is(err, errTokenAsPath) || !strings.Contains(err.Error(), missing) {
		t.Errorf("a missing path: %v", err)
	}
	named := strings.Repeat("e2", 32)
	f, err := privatefile.Create(named)
	if err != nil {
		t.Fatal(err)
	}
	f.WriteString(identityAdminToken + "\n")
	f.Close()
	if out, err := g.runRaw(t, "peer", "list", "--hub", g.ts.URL, "--hub-ca-file", g.caFile, "--admin-token-file", named); err != nil {
		t.Errorf("an existing token-named file: %v\n%s", err, out)
	}
	g.assertNoSecrets(t)
}

// --operation takes a comma list: one credential for several operations,
// listed as its list; cred operations replaces the list of an active
// credential with the bearer unchanged; cred rotate matches the list as a
// set; a malformed list never reaches the hub.
func TestIdentityCLICredentialOperationList(t *testing.T) {
	g := newIdentityCLIRig(t, nil)
	g.register(t)
	before := g.requests.Load()
	for _, bad := range []string{"", "identity.redeem,", "identity.redeem, team.read", "Team.Read", "team.read,team.read"} {
		if _, err := g.run(t, "cred", "issue", "aicrew-example", "--expires", "30d", "--output", g.secretPath("bad"), "--operation", bad); err == nil {
			t.Errorf("issue --operation %q was accepted", bad)
		}
		if _, err := g.run(t, "cred", "operations", "--peer", "aicrew-example", "--credential", "01a27602-0000-7000-8000-000000000001", "--operation", bad); err == nil {
			t.Errorf("operations --operation %q was accepted", bad)
		}
	}
	if _, err := g.run(t, "cred", "operations", "--peer", "aicrew-example", "--credential", "01a27602-0000-7000-8000-000000000001"); err == nil ||
		!strings.Contains(err.Error(), "needs --operation") {
		t.Errorf("operations without --operation: %v", err)
	}
	if got := g.requests.Load() - before; got != 0 {
		t.Fatalf("%d requests sent for refused lists", got)
	}
	out := g.mustRun(t, "cred", "issue", "aicrew-example", "--expires", "30d", "--output", g.secretPath("one"), "--operation", "team.read,identity.redeem,board.read")
	if !strings.Contains(out, "(identity.redeem,team.read,board.read)") {
		t.Fatalf("issue output: %s", out)
	}
	id := strings.Fields(strings.SplitN(out, "issued credential ", 2)[1])[0]
	list := g.mustRun(t, "cred", "list", "aicrew-example")
	if !strings.Contains(list, id) || !strings.Contains(list, "identity.redeem,team.read,board.read") {
		t.Fatalf("list: %s", list)
	}
	out = g.mustRun(t, "cred", "operations", "--peer", "aicrew-example", "--credential", id, "--operation", "identity.redeem,task.read")
	if !strings.Contains(out, "operations identity.redeem,team.read,board.read -> identity.redeem,task.read; the bearer is unchanged") {
		t.Fatalf("operations output: %s", out)
	}
	// Rotation finds the credential by its list in any order, and only by
	// its whole list.
	if _, err := g.run(t, "cred", "rotate", "aicrew-example", "--expires", "30d", "--output", g.secretPath("partial"), "--operation", "task.read"); err == nil ||
		!strings.Contains(err.Error(), "no active credential") {
		t.Fatalf("rotate by a part of the list: %v", err)
	}
	out = g.mustRun(t, "cred", "rotate", "aicrew-example", "--expires", "30d", "--output", g.secretPath("two"), "--operation", "task.read,identity.redeem")
	if !strings.Contains(out, "(identity.redeem,task.read)") || !strings.Contains(out, "--credential "+id) {
		t.Fatalf("rotate output: %s", out)
	}
	g.assertNoSecrets(t)
}

// cred operations says the list was not changed only on an answer of the
// hub that refuses the change; a lost answer, or a 5xx one, leaves the
// outcome unknown, and the operator is sent to cred list.
func TestIdentityCLICredentialOperationsUnknownOutcome(t *testing.T) {
	var mode atomic.Value
	mode.Store("")
	g := newIdentityCLIRig(t, func(h http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method != "PUT" || !strings.HasSuffix(r.URL.Path, "/operations") {
				h.ServeHTTP(w, r)
				return
			}
			switch mode.Load() {
			case "lost":
				// The hub commits the change; its answer never arrives.
				h.ServeHTTP(httptest.NewRecorder(), r)
				conn, _, err := w.(http.Hijacker).Hijack()
				if err != nil {
					t.Error(err)
					return
				}
				conn.Close()
			case "gateway":
				http.Error(w, "bad gateway", http.StatusBadGateway)
			default:
				h.ServeHTTP(w, r)
			}
		})
	})
	g.register(t)
	out := g.mustRun(t, "cred", "issue", "aicrew-example", "--expires", "30d", "--output", g.secretPath("one"), "--operation", "team.read")
	id := strings.Fields(strings.SplitN(out, "issued credential ", 2)[1])[0]

	mode.Store("lost")
	_, err := g.run(t, "cred", "operations", "--peer", "aicrew-example", "--credential", id, "--operation", "team.read,task.read")
	if err == nil || !strings.Contains(err.Error(), "whether the list changed is unknown") || !strings.Contains(err.Error(), "cred list aicrew-example") ||
		strings.Contains(err.Error(), "was not changed") {
		t.Fatalf("a lost answer: %v", err)
	}
	mode.Store("")
	if list := g.mustRun(t, "cred", "list", "aicrew-example"); !strings.Contains(list, "team.read,task.read") {
		t.Fatalf("the change the hub committed is not listed: %s", list)
	}

	mode.Store("gateway")
	if _, err := g.run(t, "cred", "operations", "--peer", "aicrew-example", "--credential", id, "--operation", "team.read"); err == nil ||
		!strings.Contains(err.Error(), "whether the list changed is unknown") || strings.Contains(err.Error(), "was not changed") {
		t.Fatalf("a gateway's 502: %v", err)
	}

	mode.Store("")
	if _, err := g.run(t, "cred", "operations", "--peer", "aicrew-example", "--credential", "01a27602-0000-7000-8000-00000000dead", "--operation", "team.read"); err == nil ||
		!strings.Contains(err.Error(), "the list was not changed") {
		t.Fatalf("the hub's refusal of an unknown credential: %v", err)
	}
	g.assertNoSecrets(t)
}
