package main

// One test per row of the table of task 01a27946 (comments 890 and 891):
// the state of the output directory and of the hub's credentials when
// `peer provision` starts, and what it writes, keeps, revokes and prints.

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
)

var fullList = strings.Join(provisionOperations, ",")

// issueLegacy issues the per-operation credentials an earlier release's
// provision did, into dir under their old names, and returns their IDs.
func (g *identityCLIRig) issueLegacy(t *testing.T, dir string) []string {
	t.Helper()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, f := range legacyProvisionFiles {
		g.mustRun(t, "cred", "issue", "aicrew-example", "--operation", f.operation, "--expires", "90d", "--output", filepath.Join(dir, f.name))
	}
	var ids []string
	for _, c := range g.credsOf(t, "aicrew-example") {
		ids = append(ids, strings.Fields(c)[0])
	}
	return ids
}

// activeWhole lists the IDs of the active credentials with the whole list.
func (g *identityCLIRig) activeWhole(t *testing.T) []string {
	t.Helper()
	var ids []string
	for _, c := range g.credsOf(t, "aicrew-example") {
		if f := strings.Fields(c); f[1] == "active" && f[2] == fullList {
			ids = append(ids, f[0])
		}
	}
	return ids
}

// noLegacyFiles fails when dir holds any per-operation file.
func noLegacyFiles(t *testing.T, dir string) {
	t.Helper()
	for _, f := range legacyProvisionFiles {
		if _, err := os.Lstat(filepath.Join(dir, f.name)); err == nil {
			t.Errorf("%s exists in %s", f.name, dir)
		}
	}
}

// Rows 1, 5 and 13: a fresh directory gets one credential listing every
// operation and the hub ID, and no per-operation file; the printed next
// step says that the team service needs the release that reads the file.
// A rerun keeps the file and issues nothing; a kept file whose credential
// the hub no longer holds active is named.
func TestProvisionRowFreshAndRerun(t *testing.T) {
	g := newIdentityCLIRig(t, nil)
	dir := filepath.Join(g.dir, "aicrew-creds") // created by the command
	out, err := g.provision(t, "aicrew-example", dir)
	if err != nil {
		t.Fatalf("provision: %v\n%s", err, out)
	}
	hub := hubIDOf(t, g)
	file := readCredFile(t, dir)
	creds := g.credsOf(t, "aicrew-example")
	if len(creds) != 1 || !strings.HasSuffix(creds[0], " active "+fullList) {
		t.Fatalf("want one active credential listing %s, got %v", fullList, creds)
	}
	if !strings.Contains(out, "identity peer aicrew-example registered") || linesWith(out, "issued credential "+strings.Fields(creds[0])[0]+" ("+fullList+") into "+filepath.Join(dir, provisionFile)) != 1 ||
		!strings.Contains(out, "hub ID "+hub+"\n") || !strings.Contains(out, "it needs a release that reads "+provisionFile+", and an older one refuses this directory") ||
		strings.Contains(out, "single-operation") || strings.Contains(out, "other active credentials") {
		t.Errorf("provision output:\n%s", out)
	}
	noLegacyFiles(t, dir) // row 13
	if entries, _ := os.ReadDir(dir); len(entries) != 2 {
		t.Errorf("the directory holds %v, want the credential file and the hub ID", entries)
	}

	out, err = g.provision(t, "aicrew-example", dir)
	if err != nil || !strings.Contains(out, "already registered with this endpoint and trust") || !strings.Contains(out, "nothing was issued") ||
		linesWith(out, "kept "+filepath.Join(dir, provisionFile)) != 1 || strings.Contains(out, "warning") || !strings.Contains(out, "next: ") {
		t.Fatalf("rerun: %v\n%s", err, out)
	}
	if readCredFile(t, dir) != file || len(g.credsOf(t, "aicrew-example")) != 1 {
		t.Error("the rerun changed the file or issued a credential")
	}

	g.mustRun(t, "cred", "revoke", "--peer", "aicrew-example", "--credential", strings.Fields(creds[0])[0])
	if out, err := g.provision(t, "aicrew-example", dir); err != nil || linesWith(out, "warning: ") != 1 ||
		!strings.Contains(out, "warning: aicrew-example has no active credential listing every operation on the hub") {
		t.Errorf("rerun with a revoked kept credential: %v\n%s", err, out)
	}

	// A different endpoint for the registered peer is refused.
	before := readFiles(t, dir)
	if out, err := g.run(t, "peer", "provision", "aicrew-example", "--endpoint", "https://other.example/v1/crew/introspect",
		"--peer-trust-dns", "--output-dir", dir); err == nil || !strings.Contains(err.Error(), "not the ones given; nothing changed") {
		t.Errorf("provision with another endpoint: %v\n%s", err, out)
	}
	if after := readFiles(t, dir); len(after) != len(before) || after[provisionFile] != before[provisionFile] {
		t.Error("the refused provision changed the directory")
	}
	g.assertNoSecrets(t)
}

// Row 2: a fresh directory on a hub whose peer has the single-operation
// credentials of an earlier provisioning: one new file, nothing revoked,
// and the old credentials listed once with the next step.
func TestProvisionRowFreshDirectoryOnAProvisionedHub(t *testing.T) {
	g := newIdentityCLIRig(t, nil)
	g.register(t)
	old := g.issueLegacy(t, filepath.Join(g.dir, "old-creds"))
	dir := filepath.Join(g.dir, "new-creds")
	out, err := g.provision(t, "aicrew-example", dir)
	if err != nil {
		t.Fatalf("provision: %v\n%s", err, out)
	}
	readCredFile(t, dir)
	noLegacyFiles(t, dir)
	if !strings.Contains(out, "aicrew-example still has 7 active single-operation credentials; nothing revoked them. An earlier provisioning issued them, or another use still holds one") {
		t.Errorf("provision output:\n%s", out)
	}
	for _, id := range old {
		if !strings.Contains(out, "--credential "+id) {
			t.Errorf("the output does not name %s:\n%s", id, out)
		}
	}
	if strings.Contains(out, "per-operation files in") {
		t.Errorf("a fresh directory is reported as holding old files:\n%s", out)
	}
	active := 0
	for _, c := range g.credsOf(t, "aicrew-example") {
		if strings.Fields(c)[1] == "active" {
			active++
		}
	}
	if active != len(old)+1 {
		t.Errorf("%d active credentials, want the %d old ones and the new one", active, len(old))
	}
	g.assertNoSecrets(t)
}

// Rows 3 and 6: the upgrade of a directory an earlier release provisioned.
// The new file is written beside the old ones, which are not read, changed
// or revoked; both are named. A rerun issues nothing and says the same.
func TestProvisionRowUpgradeOfAnOldDirectory(t *testing.T) {
	g := newIdentityCLIRig(t, nil)
	g.register(t)
	dir := filepath.Join(g.dir, "aicrew-creds")
	old := g.issueLegacy(t, dir)
	before := readFiles(t, dir)
	out, err := g.provision(t, "aicrew-example", dir)
	if err != nil {
		t.Fatalf("provision: %v\n%s", err, out)
	}
	file := readCredFile(t, dir)
	after := readFiles(t, dir)
	for name, content := range before {
		if after[name] != content {
			t.Errorf("%s changed", name)
		}
	}
	if len(after) != len(before)+2 { // the credential file and the hub ID
		t.Errorf("files before %d, after %d", len(before), len(after))
	}
	if !strings.Contains(out, "the per-operation files in "+dir+" (aimem-redeem.token, ") || !strings.Contains(out, "are not read once the team service uses "+provisionFile+"; delete them after that") ||
		!strings.Contains(out, "still has 7 active single-operation credentials") ||
		!strings.Contains(out, "with a release that reads "+provisionFile+"; an older one keeps using the per-operation files") || strings.Contains(out, "refuses this directory") {
		t.Errorf("provision output:\n%s", out)
	}
	for _, c := range g.credsOf(t, "aicrew-example") {
		if f := strings.Fields(c); slices.Contains(old, f[0]) && f[1] != "active" {
			t.Errorf("an old credential is %s", f[1])
		}
	}

	out, err = g.provision(t, "aicrew-example", dir)
	if err != nil || !strings.Contains(out, "nothing was issued") || !strings.Contains(out, "per-operation files in "+dir) ||
		!strings.Contains(out, "still has 7 active single-operation credentials") {
		t.Fatalf("rerun: %v\n%s", err, out)
	}
	if readCredFile(t, dir) != file || len(g.activeWhole(t)) != 1 {
		t.Error("the rerun changed the file or issued a credential")
	}
	g.assertNoSecrets(t)
}

// Rows 4, 7 and 12: a directory a new peer cannot take, refused after the
// peer list alone, with nothing registered, issued or written.
func TestProvisionRowRefusedDirectories(t *testing.T) {
	for _, c := range []struct {
		name, want string
		seed       func(t *testing.T, dir string)
	}{
		{"old files, no such peer", "holds the per-operation credential files of an earlier provisioning (aimem-read.token), but aicrew-example is not registered; move them away first; nothing changed",
			func(t *testing.T, dir string) {
				writeFile(t, filepath.Join(dir, "aimem-read.token"), "an older credential\n")
			}},
		{"the new file, no such peer", "already holds a credential and is never overwritten, but aicrew-example is not registered",
			func(t *testing.T, dir string) {
				writeFile(t, filepath.Join(dir, provisionFile), "an older credential\n")
			}},
		{"an old name is a directory, no such peer", "holds the per-operation credential files of an earlier provisioning (aimem-read.token), but aicrew-example is not registered",
			func(t *testing.T, dir string) {
				if err := os.Mkdir(filepath.Join(dir, "aimem-read.token"), 0o700); err != nil {
					t.Fatal(err)
				}
			}},
		{"the new file is a directory", "is not a regular file; nothing changed",
			func(t *testing.T, dir string) {
				if err := os.Mkdir(filepath.Join(dir, provisionFile), 0o700); err != nil {
					t.Fatal(err)
				}
			}},
	} {
		t.Run(c.name, func(t *testing.T) {
			g := newIdentityCLIRig(t, nil)
			dir := filepath.Join(g.dir, "creds")
			if err := os.Mkdir(dir, 0o700); err != nil {
				t.Fatal(err)
			}
			c.seed(t, dir)
			seeded := readDirNames(t, dir)
			before := g.requests.Load()
			if out, err := g.provision(t, "aicrew-example", dir); err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("provision: %v\n%s", err, out)
			}
			if n := g.requests.Load() - before; n != 1 {
				t.Errorf("the refused provision made %d hub requests, want 1 (the peer list)", n)
			}
			if got := readDirNames(t, dir); !slices.Equal(got, seeded) {
				t.Errorf("the directory holds %v, want %v", got, seeded)
			}
			if out := g.mustRun(t, "peer", "list"); !strings.Contains(out, "no identity peer") {
				t.Errorf("the refused provision registered a peer:\n%s", out)
			}
			g.assertNoSecrets(t)
		})
	}
}

// Row 8: an empty file, which an interrupted run leaves when it reserved
// the file and never wrote it, is not a credential: it is replaced.
func TestProvisionRowEmptyFileIsReplaced(t *testing.T) {
	g := newIdentityCLIRig(t, nil)
	dir := filepath.Join(g.dir, "creds")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(dir, provisionFile), "")
	if out, err := g.provision(t, "aicrew-example", dir); err != nil || !strings.Contains(out, "issued credential ") {
		t.Fatalf("provision over an empty file: %v\n%s", err, out)
	}
	readCredFile(t, dir)
	if n := len(g.activeWhole(t)); n != 1 {
		t.Errorf("%d active credentials with the whole list, want 1", n)
	}
	g.assertNoSecrets(t)
}

// cutAfterIssue answers the next issue request with a gateway error after
// the hub has issued, as a run cut after its request and before it wrote
// the bearer sees it.
func cutAfterIssue(cut *atomic.Bool) func(http.Handler) http.Handler {
	return func(h http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/credentials") && cut.CompareAndSwap(true, false) {
				rec := httptest.NewRecorder()
				h.ServeHTTP(rec, r)
				io.Copy(io.Discard, rec.Body)
				http.Error(w, "bad gateway", http.StatusBadGateway)
				return
			}
			h.ServeHTTP(w, r)
		})
	}
}

// Row 9: a run cut after the issue request leaves an active credential
// nobody holds and no file. The rerun issues the file's credential and
// names the other one with its revoke command; nothing is revoked.
func TestProvisionRowInterruptedAfterTheIssue(t *testing.T) {
	var cut atomic.Bool
	g := newIdentityCLIRig(t, cutAfterIssue(&cut))
	dir := filepath.Join(g.dir, "creds")
	cut.Store(true)
	out, err := g.provision(t, "aicrew-example", dir)
	if err == nil || !strings.Contains(out, "the outcome of the issue request is unknown") {
		t.Fatalf("the cut run: %v\n%s", err, out)
	}
	if _, err := os.Lstat(filepath.Join(dir, provisionFile)); !os.IsNotExist(err) {
		t.Fatalf("the cut run left %s: %v", provisionFile, err)
	}
	undelivered := g.activeWhole(t)
	if len(undelivered) != 1 {
		t.Fatalf("after the cut run: %v", g.credsOf(t, "aicrew-example"))
	}
	out, err = g.provision(t, "aicrew-example", dir)
	if err != nil {
		t.Fatalf("rerun: %v\n%s", err, out)
	}
	readCredFile(t, dir)
	if !strings.Contains(out, "has other active credentials listing every operation") ||
		!strings.Contains(out, "cred revoke --peer aicrew-example --credential "+undelivered[0]) {
		t.Errorf("rerun output:\n%s", out)
	}
	if n := len(g.activeWhole(t)); n != 2 {
		t.Errorf("%d active credentials with the whole list, want 2 (nothing revoked)", n)
	}
	g.assertNoSecrets(t)
}

// Row 14 (found while writing the tests): the hub allows two active
// credentials per operation. An upgrade with the old credentials still
// active, cut after its issue, fills every operation, so the rerun is
// refused before the hub changes, with the credentials to choose from;
// once the undelivered one is revoked the rerun completes.
func TestProvisionRowEveryOperationFull(t *testing.T) {
	var cut atomic.Bool
	g := newIdentityCLIRig(t, cutAfterIssue(&cut))
	g.register(t)
	dir := filepath.Join(g.dir, "aicrew-creds")
	old := g.issueLegacy(t, dir)
	cut.Store(true)
	if out, err := g.provision(t, "aicrew-example", dir); err == nil {
		t.Fatalf("the cut run succeeded:\n%s", out)
	}
	undelivered := g.activeWhole(t)
	if len(undelivered) != 1 {
		t.Fatalf("after the cut run: %v", g.credsOf(t, "aicrew-example"))
	}
	credsBefore := g.credsOf(t, "aicrew-example")
	filesBefore := readDirNames(t, dir)
	_, err := g.provision(t, "aicrew-example", dir)
	// The full operations are those of the earlier files: team.names has
	// none, so one of its credentials is still allowed.
	var full []string
	for _, f := range legacyProvisionFiles {
		full = append(full, f.operation)
	}
	if err == nil || !strings.Contains(err.Error(), "already has two active credentials for "+strings.Join(full, ", ")+", the most the hub allows") ||
		!strings.Contains(err.Error(), "nothing changed") || !strings.Contains(err.Error(), "--credential "+undelivered[0]) {
		t.Fatalf("rerun with every operation full: %v", err)
	}
	for _, id := range old {
		if !strings.Contains(err.Error(), "--credential "+id) {
			t.Errorf("the refusal does not name the revoke command of %s: %v", id, err)
		}
	}
	if got := g.credsOf(t, "aicrew-example"); !slices.Equal(got, credsBefore) {
		t.Errorf("the refused rerun changed the credentials")
	}
	if got := readDirNames(t, dir); !slices.Equal(got, filesBefore) {
		t.Errorf("the refused rerun left %v, want %v", got, filesBefore)
	}
	g.mustRun(t, "cred", "revoke", "--peer", "aicrew-example", "--credential", undelivered[0])
	if out, err := g.provision(t, "aicrew-example", dir); err != nil || !strings.Contains(out, "issued credential ") {
		t.Fatalf("rerun after the revoke: %v\n%s", err, out)
	}
	readCredFile(t, dir)
	g.assertNoSecrets(t)
}

// Row 10: a run cut after the bearer was written and before the hub ID:
// the rerun issues nothing and writes the hub ID.
func TestProvisionRowInterruptedBeforeTheHubID(t *testing.T) {
	g := newIdentityCLIRig(t, nil)
	dir := filepath.Join(g.dir, "creds")
	if out, err := g.provision(t, "aicrew-example", dir); err != nil {
		t.Fatalf("provision: %v\n%s", err, out)
	}
	file := readCredFile(t, dir)
	idFile := filepath.Join(dir, provisionHubIDFile)
	if err := os.Remove(idFile); err != nil {
		t.Fatal(err)
	}
	out, err := g.provision(t, "aicrew-example", dir)
	if err != nil || !strings.Contains(out, "nothing was issued") || !strings.Contains(out, "wrote the hub ID into "+idFile) {
		t.Fatalf("rerun: %v\n%s", err, out)
	}
	if b, _ := os.ReadFile(idFile); string(b) != hubIDOf(t, g)+"\n" {
		t.Errorf("%s holds %q", provisionHubIDFile, b)
	}
	if readCredFile(t, dir) != file || len(g.credsOf(t, "aicrew-example")) != 1 {
		t.Error("the rerun changed the file or issued a credential")
	}
	g.assertNoSecrets(t)
}

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func readDirNames(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	return names
}

// Row 4 with --replace: the old peer's directory, which holds its
// per-operation files, is not taken by the peer that replaces it; nothing
// is disabled, registered or written.
func TestProvisionRowReplaceIntoTheOldDirectory(t *testing.T) {
	g := newIdentityCLIRig(t, nil)
	g.register(t)
	dir := filepath.Join(g.dir, "aicrew-creds")
	g.issueLegacy(t, dir)
	seeded := readDirNames(t, dir)
	_, err := g.provision(t, "aicrew-renamed", dir, "--replace", "aicrew-example")
	if err == nil || !strings.Contains(err.Error(), "per-operation credential files of an earlier provisioning") || !strings.Contains(err.Error(), "aicrew-renamed is not registered") {
		t.Fatalf("provision --replace into the old directory: %v", err)
	}
	if out := g.mustRun(t, "peer", "list"); !strings.Contains(out, "aicrew-example  enabled") || strings.Contains(out, "aicrew-renamed") {
		t.Errorf("the refused provision changed the peers:\n%s", out)
	}
	if got := readDirNames(t, dir); !slices.Equal(got, seeded) {
		t.Errorf("the directory holds %v, want %v", got, seeded)
	}
	g.assertNoSecrets(t)
}

// Row 4 when an old name cannot be inspected: only a missing name is
// absent, so an inspection that fails for any other reason refuses before
// the hub changes, for a peer this run would register (--replace) and for
// a registered one alike, and leaves no reserved file.
func TestProvisionRowOldNameCannotBeInspected(t *testing.T) {
	for _, c := range []struct {
		name    string
		service string
		args    []string
	}{
		{"replace", "aicrew-renamed", []string{"--replace", "aicrew-example"}},
		{"registered", "aicrew-example", nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			g := newIdentityCLIRig(t, nil)
			g.register(t)
			dir := filepath.Join(g.dir, "aicrew-creds")
			if err := os.Mkdir(dir, 0o700); err != nil {
				t.Fatal(err)
			}
			broken := filepath.Join(dir, legacyProvisionFiles[3].name)
			real := provisionLstat
			provisionLstat = func(p string) (os.FileInfo, error) {
				if p == broken {
					return nil, &os.PathError{Op: "lstat", Path: p, Err: errors.New("input/output error")}
				}
				return real(p)
			}
			t.Cleanup(func() { provisionLstat = real })
			credsBefore := g.credsOf(t, "aicrew-example")
			before := g.requests.Load()
			_, err := g.provision(t, c.service, dir, c.args...)
			if err == nil || !strings.Contains(err.Error(), broken+" cannot be inspected") || !strings.Contains(err.Error(), "nothing changed") {
				t.Fatalf("provision with an old name that cannot be inspected: %v", err)
			}
			if n := g.requests.Load() - before; n != 1 {
				t.Errorf("the refused provision made %d hub requests, want 1 (the peer list)", n)
			}
			if out := g.mustRun(t, "peer", "list"); !strings.Contains(out, "aicrew-example  enabled") || strings.Contains(out, "aicrew-renamed") {
				t.Errorf("the refused provision changed the peers:\n%s", out)
			}
			if got := g.credsOf(t, "aicrew-example"); !slices.Equal(got, credsBefore) {
				t.Errorf("the refused provision changed the credentials")
			}
			if got := readDirNames(t, dir); len(got) != 0 {
				t.Errorf("the refused provision left %v", got)
			}
			g.assertNoSecrets(t)
		})
	}
}

// A hub of a release before credential lists refuses the list's issue
// body. Provision then issues nothing and leaves no file; after the hub's
// upgrade the same command completes.
func TestProvisionAgainstAHubWithoutLists(t *testing.T) {
	var old atomic.Bool
	old.Store(true)
	g := newIdentityCLIRig(t, func(h http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if old.Load() && r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/credentials") {
				b, _ := io.ReadAll(r.Body)
				if strings.Contains(string(b), `"operations"`) {
					http.Error(w, `{"error":"body must be {\"expires_at\": RFC 3339 time, \"operation\": one of identity.redeem, reservation.read}"}`, http.StatusBadRequest)
					return
				}
				r.Body = io.NopCloser(strings.NewReader(string(b)))
			}
			h.ServeHTTP(w, r)
		})
	})
	dir := filepath.Join(g.dir, "creds")
	out, err := g.provision(t, "aicrew-example", dir)
	if err == nil || !strings.Contains(err.Error(), "nothing was issued") {
		t.Fatalf("provision against an older hub: %v\n%s", err, out)
	}
	if _, err := os.Lstat(filepath.Join(dir, provisionFile)); !os.IsNotExist(err) {
		t.Fatalf("the refused issue left %s: %v", provisionFile, err)
	}
	if n := len(g.credsOf(t, "aicrew-example")); n != 0 {
		t.Fatalf("%d credentials after the refused issue", n)
	}
	old.Store(false)
	if out, err := g.provision(t, "aicrew-example", dir); err != nil || !strings.Contains(out, "issued credential ") {
		t.Fatalf("provision after the hub's upgrade: %v\n%s", err, out)
	}
	readCredFile(t, dir)
	g.assertNoSecrets(t)
}
