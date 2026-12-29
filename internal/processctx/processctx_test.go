package processctx

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io/fs"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"aimem/internal/adapter"
	"aimem/internal/hubtest"
	"aimem/internal/process"
	"aimem/internal/taskcred"
	"aimem/internal/teamsession"
)

// hangGuard ends a contact that hangs, as internal/process's TestMain does
// for its own; no working path reaches it, and no test here is about a
// timeout.
const hangGuard = 10 * time.Minute

// The fake hubs answer on loopback; on a loaded machine they can answer
// later than the session-start bound, and the fake Git servers' git
// children run slowly too.
func TestMain(m *testing.M) {
	SetTimeoutsForTest(hangGuard)
	process.GitTimeout = hangGuard
	adapter.PushTimeout = hangGuard
	// A team conversation in the caller's environment would put ReadPin in
	// team mode; the tests that want it set it themselves.
	os.Unsetenv(teamsession.EnvVar)
	os.Exit(m.Run())
}

var projectSecret = "aimem_user_" + strings.Repeat("e", 64)

// fakeHub answers the three routes the process context reads. Its behavior
// can change between loads; calls counts every request.
type fakeHub struct {
	mu             sync.Mutex
	identityStatus int  // 0 = 200
	processStatus  int  // 0 = the selection below
	gatewayStatus  int  // when set, every route answers it
	tasksEnabled   bool // identity's tasks_enabled
	ref            *process.Ref
	calls          atomic.Int64
	// noGrant answers identity's task_write false, as a hub does for a
	// user token without a current grant on the project; omitTaskWrite
	// leaves the field out, as for other credentials and older hubs.
	noGrant       bool
	omitTaskWrite bool
	// The stored set: served at /process/set for ref (or, with ?commit=,
	// for the entry of kept with that commit) when set; 404 otherwise, as
	// an older hub answers. setStatus forces another status; setDigest,
	// when set, is what the answer claims the set's digest is.
	set       *process.Bundle
	kept      map[string]*process.Ref
	setStatus int
	setDigest string
	setCut    bool // answer the set with its body cut short, as a dropped connection leaves it
	setCalls  atomic.Int64
	setBodies atomic.Int64 // answers that carried the set's files
	setDrop   bool         // drop the set read's connection without an answer
	// setRefusalBody, with setStatus: "cut" sends a body shorter than its
	// Content-Length, "huge" one over the client's limit.
	setRefusalBody string
	// The If-None-Match of the last set read; the hub answers 304 to the
	// set's own strong ETag, as internal/server's route does.
	setIfNoneMatch string
	// The review gates answer (any JSON value) and a status to force
	// instead; nil answers status not_set.
	reviewGates       any
	reviewGatesStatus int
	reviewGatesCut    bool // the answer's body ends one byte short of its length
	// reviewGatesPad, when set, is the answer's whole length: the object,
	// then white space, with a last byte that is not white space when the
	// length is over the readers' limit (a prefix that parses alone).
	reviewGatesPad int
	// identityShape and processShape spoil those answers, whatever their
	// status: "cut" ends the body one byte short of its declared length,
	// "over" pads it past the readers' limit with a parsing prefix.
	identityShape, processShape string
	bearers                     map[string]bool // every Authorization header received
}

// padded is raw, then white space to n bytes in all; over the readers'
// limit, its last byte is not white space, so only the prefix parses.
func padded(raw []byte, n int) []byte {
	body := append(raw, bytes.Repeat([]byte(" "), n-len(raw))...)
	if n > maxAnswer {
		body[len(body)-1] = 'x'
	}
	return body
}

// writeShaped answers status with v as JSON, spoiled by shape (see
// fakeHub.identityShape).
func writeShaped(w http.ResponseWriter, status int, v any, shape string) {
	raw, _ := json.Marshal(v)
	switch shape {
	case "cut":
		w.Header().Set("Content-Length", strconv.Itoa(len(raw)+1))
	case "over":
		raw = padded(raw, maxAnswer+1)
	}
	w.WriteHeader(status)
	w.Write(raw)
}

func (h *fakeHub) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	h.calls.Add(1)
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.bearers == nil {
		h.bearers = map[string]bool{}
	}
	h.bearers[r.Header.Get("Authorization")] = true
	if h.gatewayStatus != 0 {
		w.WriteHeader(h.gatewayStatus)
		return
	}
	switch {
	case r.URL.Path == "/v1/access/identity":
		if h.identityStatus != 0 {
			writeShaped(w, h.identityStatus, map[string]string{"error": "token revoked"}, h.identityShape)
			return
		}
		answer := map[string]any{"scope": "project", "task_write": !h.noGrant, "tasks_enabled": h.tasksEnabled}
		if h.omitTaskWrite {
			delete(answer, "task_write")
		}
		writeShaped(w, http.StatusOK, answer, h.identityShape)
	case strings.HasSuffix(r.URL.Path, "/review-gates"):
		if h.reviewGatesStatus != 0 {
			w.WriteHeader(h.reviewGatesStatus)
			if h.reviewGatesPad > 0 {
				w.Write(padded([]byte(`{"error":"refused"}`), h.reviewGatesPad))
				return
			}
			json.NewEncoder(w).Encode(map[string]string{"error": "refused"})
			return
		}
		if h.reviewGates == nil {
			json.NewEncoder(w).Encode(map[string]any{"project": "alpha", "status": "not_set", "review_gates": nil, "note": "not set"})
			return
		}
		if h.reviewGatesPad > 0 {
			raw, _ := json.Marshal(h.reviewGates)
			w.Write(padded(raw, h.reviewGatesPad))
			return
		}
		if h.reviewGatesCut {
			// The whole object arrives, and the connection ends before the
			// declared length: the reader sees valid JSON and an error.
			raw, _ := json.Marshal(h.reviewGates)
			w.Header().Set("Content-Length", strconv.Itoa(len(raw)+1))
			w.Write(raw)
			return
		}
		json.NewEncoder(w).Encode(h.reviewGates)
	case strings.HasSuffix(r.URL.Path, "/process/set"):
		h.setCalls.Add(1)
		if h.setDrop {
			dropConn(w)
			return
		}
		switch h.setRefusalBody {
		case "cut": // declares more than it sends; the reader fails
			w.Header().Set("Content-Length", "1000")
			w.WriteHeader(h.setStatus)
			w.Write([]byte(`{"error":"tok`))
			return
		case "huge": // larger than any answer the client reads
			w.WriteHeader(h.setStatus)
			w.Write([]byte(strings.Repeat("x", setBodyMax+1)))
			return
		}
		if h.setStatus != 0 {
			w.WriteHeader(h.setStatus)
			json.NewEncoder(w).Encode(map[string]string{"error": "set route answered " + http.StatusText(h.setStatus)})
			return
		}
		ref := h.ref
		if c := r.URL.Query().Get("commit"); c != "" {
			ref = h.kept[c]
		}
		if h.set == nil || ref == nil {
			w.WriteHeader(http.StatusNotFound)
			json.NewEncoder(w).Encode(map[string]string{"error": "the selection was made before this hub stored sets"})
			return
		}
		digest := h.setDigest
		if digest == "" {
			digest = h.set.Digest()
		}
		h.setIfNoneMatch = r.Header.Get("If-None-Match")
		if h.setIfNoneMatch == `"`+digest+`"` {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		w.Header().Set("ETag", `"`+digest+`"`)
		h.setBodies.Add(1)
		raw, _ := json.Marshal(map[string]any{"project": "alpha",
			"selection": map[string]string{"name": ref.DisplayName(), "commit": ref.Commit, "manifest": ref.Manifest, "digest": digest},
			"set":       h.set})
		if h.setCut {
			raw = raw[:len(raw)*2/3]
		}
		w.Write(raw)
	case strings.HasSuffix(r.URL.Path, "/process"):
		if h.processStatus != 0 {
			writeShaped(w, h.processStatus, map[string]string{"error": "token revoked"}, h.processShape)
			return
		}
		if h.ref == nil {
			writeShaped(w, http.StatusNotFound, map[string]string{"error": "no process reference selected for this project; an admin selects one (aimem process select … on the hub host)"}, h.processShape)
			return
		}
		writeShaped(w, http.StatusOK, map[string]any{"project": "alpha", "current": h.ref}, h.processShape)
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

func (h *fakeHub) change(f func(h *fakeHub)) {
	h.mu.Lock()
	defer h.mu.Unlock()
	f(h)
}

// The selection points at an address nothing listens on: a cache miss can
// only fail, so every set these tests see comes from the exact cache.
var selection = process.Ref{Repo: "https://127.0.0.1:1/process.git", Commit: strings.Repeat("ab", 20), Manifest: "proc/manifest.json"}

// cache writes a complete exact-commit cache entry for ref, the way a
// finished fetch leaves it.
func cache(t *testing.T, root string, ref process.Ref, handbook string) {
	t.Helper()
	dir := process.CacheDir(root, ref)
	files := map[string]string{
		ref.Manifest:       `{"version":1,"handbook":"proc/handbook.md","checklists":{"READY":"proc/ready.json"},"templates":{"task":"proc/task.json"},"skills":["oh-code-review"]}`,
		"proc/handbook.md": handbook,
		"proc/ready.json":  `{"state":"READY","items":[{"id":"ready.outcome","text":"Objective and acceptance criteria are concrete."}]}`,
		"proc/task.json":   `{"title":"","objective":""}`,
		".complete":        ref.Manifest + "\n",
	}
	for p, body := range files {
		fp := filepath.Join(dir, filepath.FromSlash(p))
		if err := os.MkdirAll(filepath.Dir(fp), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(fp, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

// checkout binds a temporary directory (not a Git repository, not aimem's)
// to the fake hub. local installs a required project-local credential;
// otherwise the hub's own token is what the lookup presents.
func checkout(t *testing.T, h *fakeHub, local bool) (dir, root string, ts *httptest.Server) {
	t.Helper()
	ts = hubtest.NewServer(h)
	t.Cleanup(ts.Close)
	root, dir = t.TempDir(), t.TempDir()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	if err := adapter.SaveHubs(root, map[string]*adapter.HubConfig{"hub": {URL: ts.URL, Pin: hubtest.Pin(ts), Token: "checkpoint", TaskToken: "aimem_user_global"}}, "hub"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".aimem.json"), []byte(`{"project":"alpha"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if local {
		if err := taskcred.Set(context.Background(), dir, root, projectSecret); err != nil {
			t.Fatal(err)
		}
	}
	return dir, root, ts
}

func ready(h *fakeHub) {
	h.tasksEnabled, h.ref, h.identityStatus, h.gatewayStatus = true, &selection, 0, 0
}

func TestLoadDeliversTheCompleteSelectedUnitFromTheExactCache(t *testing.T) {
	h := &fakeHub{}
	h.change(ready)
	dir, root, _ := checkout(t, h, true)
	cache(t, root, selection, "# Handbook\n\nWork only on READY tasks.\n")

	r := Load(dir, root, "")
	if r.State != Ready || r.Source != SourceCache || r.Project != "alpha" || r.Ref.Commit != selection.Commit || r.Problem() != nil {
		t.Fatalf("load: %+v", r)
	}
	for _, want := range []string{"Work only on READY tasks.", "[ready.outcome]", "oh-code-review", "Process set: " + selection.DisplayName() + " @ " + selection.Commit[:12]} {
		if !strings.Contains(r.Unit, want) {
			t.Errorf("unit lacks %q:\n%s", want, r.Unit)
		}
	}
	text, err := r.Deliver()
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256([]byte(r.Unit))
	terminator := "=== end aimem process context unit project alpha commit " + selection.Commit + " manifest " + selection.Manifest + " sha256 " + hex.EncodeToString(sum[:]) + " ==="
	if !strings.HasSuffix(text, terminator+"\n") || !strings.Contains(text, r.Unit) || !strings.Contains(text, "state ready") {
		t.Fatalf("delivery:\n%s", text)
	}
	tmpl, err := r.Template("task")
	if err != nil || !strings.Contains(tmpl, `{"title":"","objective":""}`) || !strings.Contains(tmpl, "=== end aimem process context template task project alpha") {
		t.Fatalf("template: %v\n%s", err, tmpl)
	}
	for _, kind := range []string{"../proc/task.json", "proc/task.json", "https://example.com/t", "TASK"} {
		if _, err := r.Template(kind); err == nil || !strings.Contains(err.Error(), "kinds: task") {
			t.Errorf("kind %q: %v", kind, err)
		}
	}
	if _, err := r.Template("investigation"); err == nil || !strings.Contains(err.Error(), `unknown template kind "investigation"; kinds: task`) {
		t.Errorf("unknown kind: %v", err)
	}
	// The hook's text is unchanged for a ready project.
	if hook, set := Bootstrap(dir, root, "", false); set == nil || !strings.Contains(hook, "Work only on READY tasks.") || strings.Contains(hook, "=== end") {
		t.Errorf("hook text: %q", hook)
	}
}

func TestLoadStatesWhenThereIsNothingToDeliver(t *testing.T) {
	h := &fakeHub{}
	h.change(ready)
	dir, root, _ := checkout(t, h, true)

	h.change(func(h *fakeHub) { h.tasksEnabled = false })
	if r := Load(dir, root, ""); r.State != Disabled || r.Set != nil {
		t.Errorf("tasks off: %+v", r)
	}
	if text, _ := Bootstrap(dir, root, "", false); text != "" {
		t.Errorf("tasks off must stay silent in the hook: %q", text)
	}

	h.change(func(h *fakeHub) { h.tasksEnabled, h.ref = true, nil })
	r := Load(dir, root, "")
	if r.State != NotSelected || !strings.Contains(r.Fix, "aimem process select") {
		t.Errorf("no selection: %+v", r)
	}
	if _, err := r.Deliver(); err == nil || !strings.Contains(err.Error(), "state not_selected") {
		t.Errorf("no selection delivers: %v", err)
	}

	// Selected, but this machine has neither the commit cached nor a
	// reachable Git: unavailable, nothing substituted.
	h.change(ready)
	if r := Load(dir, root, ""); r.State != Unavailable || r.Set != nil || !strings.Contains(r.Detail, selection.Commit[:12]) {
		t.Errorf("cache miss: %+v", r)
	}
}

// A hub that refuses the credential is a denial: the selection this
// machine observed earlier, and its cached set, must not stand in for it.
func TestHubRefusalIsNeverMaskedByTheLastObservedSelection(t *testing.T) {
	for _, local := range []bool{false, true} {
		h := &fakeHub{}
		h.change(ready)
		dir, root, _ := checkout(t, h, local)
		cache(t, root, selection, "# Handbook\n\nsecret policy\n")
		if r := Load(dir, root, ""); r.State != Ready {
			t.Fatalf("local=%v: first load %+v", local, r)
		}
		for _, status := range []int{http.StatusUnauthorized, http.StatusForbidden} {
			h.change(func(h *fakeHub) { h.identityStatus = status })
			r := Load(dir, root, "")
			if r.State != Denied || r.Set != nil || r.Unit != "" || r.ObservedAt != "" {
				t.Errorf("local=%v status %d: %+v", local, status, r)
			}
			text, _ := Bootstrap(dir, root, "", false)
			if strings.Contains(text, "secret policy") || strings.Contains(text, "last observed") {
				t.Errorf("local=%v status %d: the hook served the cached selection: %q", local, status, text)
			}
			// The session-start notice names the refused local credential
			// and the step that replaces it.
			if local && (!strings.Contains(text, "the hub refused the task credential (label unknown") ||
				!strings.Contains(text, "bound project-locally to this checkout") ||
				!strings.Contains(text, "replace it: an admin issues a new project token (aimem access token-issue --project alpha), then run aimem task-token set --token-file FILE in this checkout")) {
				t.Errorf("status %d: the session-start notice lacks the credential or its replacement: %q", status, text)
			}
		}
	}
}

// Only a hub that cannot be asked (a transport failure, or a gateway saying
// so) lets the last-observed selection stand in, and only with its exact
// cached commit.
func TestUnreachableHubUsesOnlyTheExactCachedCommit(t *testing.T) {
	h := &fakeHub{}
	h.change(ready)
	dir, root, ts := checkout(t, h, false)
	cache(t, root, selection, "# Handbook\n\ncached rules\n")
	if r := Load(dir, root, ""); r.State != Ready {
		t.Fatalf("first load %+v", r)
	}

	h.change(func(h *fakeHub) { h.gatewayStatus = http.StatusServiceUnavailable })
	r := Load(dir, root, "")
	if r.State != LastObserved || r.ObservedAt == "" || !strings.Contains(r.Unit, "cached rules") {
		t.Fatalf("gateway 503: %+v", r)
	}
	text, err := r.Deliver()
	if err != nil || !strings.Contains(text, "state last_observed") || !strings.Contains(text, "NOTE: the hub is unreachable") {
		t.Errorf("last-observed delivery must say so: %v\n%.400s", err, text)
	}

	h.change(func(h *fakeHub) { h.gatewayStatus = http.StatusInternalServerError })
	if r := Load(dir, root, ""); r.State != Unavailable || r.Set != nil {
		t.Errorf("a hub error is not an outage: %+v", r)
	}

	ts.Close()
	r = Load(dir, root, "")
	if r.State != LastObserved || !strings.Contains(r.Unit, "cached rules") {
		t.Fatalf("closed hub: %+v", r)
	}
	if hook, _ := Bootstrap(dir, root, "", false); !strings.HasPrefix(hook, "NOTE: the hub is unreachable") {
		t.Errorf("hook text: %q", hook)
	}
	// Without the exact cached commit there is nothing to deliver.
	if err := os.RemoveAll(process.CacheDir(root, selection)); err != nil {
		t.Fatal(err)
	}
	if r := Load(dir, root, ""); r.State != Unavailable || r.Set != nil {
		t.Errorf("no exact cache: %+v", r)
	}
}

// A required local credential that is missing is the end of the lookup:
// the hub is not asked, and the per-hub user credential is not used.
func TestRequiredLocalCredentialNeverFallsBack(t *testing.T) {
	h := &fakeHub{}
	h.change(ready)
	dir, root, _ := checkout(t, h, true)
	cache(t, root, selection, "# Handbook\n")
	files, _ := filepath.Glob(filepath.Join(root, "task-credentials", "*.json"))
	if len(files) != 1 {
		t.Fatal("credential file", files)
	}
	if err := os.Remove(files[0]); err != nil {
		t.Fatal(err)
	}
	before := h.calls.Load()
	r := Load(dir, root, "")
	if r.State != Unavailable || r.Set != nil || !strings.Contains(r.Fix, "aimem task-token set") {
		t.Errorf("missing credential: %+v", r)
	}
	if h.calls.Load() != before {
		t.Error("the hub was contacted without the required credential")
	}
}

func TestTooLargeIsRefusedWholeButTemplatesStillServe(t *testing.T) {
	h := &fakeHub{}
	h.change(ready)
	dir, root, _ := checkout(t, h, true)
	cache(t, root, selection, "# Handbook\n\n"+strings.Repeat("rule line\n", 4000))
	r := Load(dir, root, "")
	if r.State != TooLarge || r.Unit != "" || r.Set == nil || !strings.Contains(r.Fix, "splits the handbook") {
		t.Fatalf("too large: %+v", r)
	}
	if _, err := r.Deliver(); err == nil || !strings.Contains(err.Error(), "state too_large") {
		t.Errorf("a too-large unit must not deliver: %v", err)
	}
	if tmpl, err := r.Template("task"); err != nil || !strings.Contains(tmpl, "state too_large") {
		t.Errorf("template of a complete set: %v %s", err, tmpl)
	}
}

// A Git server that refuses this machine is a denial, not an outage.
func TestGitRefusalIsDenied(t *testing.T) {
	git := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("WWW-Authenticate", `Basic realm="process"`)
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer git.Close()
	// No credential helper or TLS verification from this machine's
	// configuration may answer for the test.
	t.Setenv("GIT_SSL_NO_VERIFY", "1")
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("GIT_CONFIG_GLOBAL", filepath.Join(t.TempDir(), "none"))
	ref := process.Ref{Repo: git.URL + "/process.git", Commit: selection.Commit, Manifest: selection.Manifest}
	h := &fakeHub{}
	h.change(func(h *fakeHub) { h.tasksEnabled, h.ref = true, &ref })
	dir, root, _ := checkout(t, h, true)
	r := Load(dir, root, "")
	if r.State != Denied || r.Set != nil || !strings.Contains(r.Fix, "read access") {
		t.Fatalf("git refusal: %+v", r)
	}
	hook, _ := Bootstrap(dir, root, "", false)
	host := strings.TrimPrefix(git.URL, "https://")
	for _, text := range []string{r.Detail, r.Fix, hook} {
		if strings.Contains(text, ref.Repo) || strings.Contains(text, host) {
			t.Fatalf("a notice names the repository or its host:\n%s", text)
		}
	}
	if !strings.Contains(r.Detail, "git access denied") || !strings.Contains(hook, "DENIED") {
		t.Fatalf("the redacted notice lost its category: %q / %q", r.Detail, hook)
	}
}

// A malformed selection, from the hub or from a damaged last-observed
// record, is reported as unavailable; it never crashes the process that
// serves the lookup (the local MCP server, the session-start hook).
func TestMalformedSelectionIsUnavailableNotACrash(t *testing.T) {
	h := &fakeHub{}
	bad := process.Ref{Repo: selection.Repo, Commit: "abc", Manifest: selection.Manifest}
	h.change(func(h *fakeHub) { h.tasksEnabled, h.ref = true, &bad })
	dir, root, ts := checkout(t, h, false)
	if r := Load(dir, root, ""); r.State != Unavailable || r.Set != nil {
		t.Errorf("malformed hub selection: %+v", r)
	}
	last := filepath.Join(root, "process", "last-alpha.json")
	if err := os.WriteFile(last, []byte(`{"ref":{"repo":"https://127.0.0.1:1/p.git","commit":"abc","manifest":"m.json"},"observed_at":"2026-09-24T00:00:00Z"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	ts.Close()
	r := Load(dir, root, "")
	if r.State != Unavailable || r.Set != nil || !strings.Contains(r.Detail, "no last-observed selection") {
		t.Errorf("damaged last-observed record: %+v", r)
	}
}

// writeLast records sel as this machine's last observed selection.
func writeLast(t *testing.T, root string, sel process.Ref, observedAt string) {
	t.Helper()
	b, _ := json.Marshal(map[string]any{"ref": sel, "observed_at": observedAt})
	if err := os.MkdirAll(filepath.Join(root, "process"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "process", "last-alpha.json"), b, 0o600); err != nil {
		t.Fatal(err)
	}
}

// A last-observed selection is served from the exact cache only: with the
// commit missing from the cache and Git reachable, Git is not contacted.
func TestLastObservedSelectionNeverFetches(t *testing.T) {
	var gitHits atomic.Int64
	git := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gitHits.Add(1)
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer git.Close()
	t.Setenv("GIT_SSL_NO_VERIFY", "1")
	h := &fakeHub{}
	dir, root, ts := checkout(t, h, false)
	writeLast(t, root, process.Ref{Repo: git.URL + "/process.git", Commit: selection.Commit, Manifest: selection.Manifest}, "2026-09-24T00:00:00Z")
	ts.Close()
	r := Load(dir, root, "")
	if r.State != Unavailable || r.Set != nil || !strings.Contains(r.Detail, "not complete in this machine's cache") {
		t.Errorf("last observed, cache miss: %+v", r)
	}
	if n := gitHits.Load(); n != 0 {
		t.Errorf("Git was contacted %d times for a selection the hub did not confirm", n)
	}
}

// A hub that fails to answer the local credential's validation is an
// outage; only 401 and 403 are a verdict on the credential.
func TestLocalCredentialValidationOutageIsNotADenial(t *testing.T) {
	h := &fakeHub{}
	h.change(ready)
	dir, root, _ := checkout(t, h, true)
	cache(t, root, selection, "# Handbook\n")
	for _, status := range []int{http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout, http.StatusInternalServerError} {
		h.change(func(h *fakeHub) { h.gatewayStatus = status })
		if r := Load(dir, root, ""); r.State != Unavailable || strings.Contains(r.Fix, "reissues") {
			t.Errorf("status %d: %+v", status, r)
		}
	}
	h.change(func(h *fakeHub) { h.gatewayStatus, h.identityStatus = 0, http.StatusUnauthorized })
	if r := Load(dir, root, ""); r.State != Denied {
		t.Errorf("401: %+v", r)
	}
}

// A last-observed record that cannot say when it was observed is damaged:
// its selection is not delivered, and never as ready.
func TestLastObservedRecordWithoutTimeIsNotUsed(t *testing.T) {
	h := &fakeHub{}
	dir, root, ts := checkout(t, h, false)
	cache(t, root, selection, "# Handbook\n\nstale rules\n")
	ts.Close()
	for _, at := range []string{"", "yesterday"} {
		writeLast(t, root, selection, at)
		if r := Load(dir, root, ""); r.State != Unavailable || r.Set != nil || strings.Contains(r.Unit, "stale rules") {
			t.Errorf("observed_at %q: %+v", at, r)
		}
	}
	writeLast(t, root, selection, "2026-09-24T00:00:00Z")
	r := Load(dir, root, "")
	if r.State != LastObserved || !r.FromLastObserved {
		t.Fatalf("valid record: %+v", r)
	}
	if text, err := r.Deliver(); err != nil || !strings.Contains(text, "NOTE: the hub is unreachable") {
		t.Errorf("delivery must be marked: %v", err)
	}
}

// LoadRef runs Load's live checks: a refusal of the selection read after a
// successful identity read is a denial, and the pinned cache does not stand
// in for it.
func TestLoadRefHonorsADeniedSelectionRead(t *testing.T) {
	h := &fakeHub{}
	h.change(ready)
	dir, root, _ := checkout(t, h, true)
	cache(t, root, selection, "# Handbook\n\npinned rules\n")
	if r := LoadRef(dir, root, "", selection); r.State != Ready || !strings.Contains(r.Unit, "pinned rules") {
		t.Fatalf("pinned, ready: %+v", r)
	}
	for _, status := range []int{http.StatusUnauthorized, http.StatusForbidden} {
		h.change(func(h *fakeHub) { h.processStatus = status })
		r := LoadRef(dir, root, "", selection)
		if r.State != Denied || r.Set != nil || r.Unit != "" {
			t.Fatalf("status %d: %+v", status, r)
		}
		if _, err := r.Deliver(); err == nil {
			t.Fatalf("status %d: a denied pin delivered", status)
		}
	}
}

// A project-local credential is refused on an insecure hub entry before
// any request, with the re-add fix rather than a retry. The checkout's
// default lookup presents the shared checkpoint token, not an individual
// credential, and keeps the entry's own trust: that is the one exception.
func TestLocalCredentialRefusesAnInsecureHubEntry(t *testing.T) {
	h := &fakeHub{}
	h.change(ready)
	dir, root, ts := checkout(t, h, true)
	cache(t, root, selection, "# Handbook\n")
	if err := adapter.SaveHubs(root, map[string]*adapter.HubConfig{"hub": {URL: ts.URL, Insecure: true, Token: "checkpoint", TaskToken: "aimem_user_global"}}, "hub"); err != nil {
		t.Fatal(err)
	}
	before := h.calls.Load()
	r := Load(dir, root, "")
	if r.State != Unavailable || !strings.Contains(r.Fix, "aimem hub list") || strings.Contains(r.Fix, "retry") ||
		!strings.Contains(r.Detail, "configured with insecure") || strings.Contains(r.Detail, projectSecret) {
		t.Fatalf("insecure entry: %+v", r)
	}
	if h.calls.Load() != before {
		t.Fatal("the hub was called for a refused entry")
	}

	h2 := &fakeHub{}
	h2.change(ready)
	dir, root, ts = checkout(t, h2, false)
	cache(t, root, selection, "# Handbook\n")
	if err := adapter.SaveHubs(root, map[string]*adapter.HubConfig{"hub": {URL: ts.URL, Insecure: true, Token: "checkpoint", TaskToken: "aimem_user_global"}}, "hub"); err != nil {
		t.Fatal(err)
	}
	if r := Load(dir, root, ""); r.State != Ready {
		t.Fatalf("checkpoint-token lookup on an insecure entry: %+v", r)
	}
	h2.mu.Lock()
	defer h2.mu.Unlock()
	if len(h2.bearers) != 1 || !h2.bearers["Bearer checkpoint"] {
		t.Fatalf("the insecure entry must see only the checkpoint token: %v", h2.bearers)
	}
}

// A hub answers a project this credential may not read exactly as one it
// does not know (404 on the identity check). The load is a denial that
// names both, never served from the last observed selection.
func TestIdentityNotFoundIsADenialThatNamesBothCauses(t *testing.T) {
	for _, local := range []bool{false, true} {
		h := &fakeHub{}
		h.change(ready)
		dir, root, _ := checkout(t, h, local)
		cache(t, root, selection, "# Handbook\n\nsecret policy\n")
		if r := Load(dir, root, ""); r.State != Ready {
			t.Fatalf("local=%v: first load %+v", local, r)
		}
		h.change(func(h *fakeHub) { h.identityStatus = http.StatusNotFound })
		r := Load(dir, root, "")
		if r.State != Denied || r.Set != nil || r.Unit != "" || r.ObservedAt != "" ||
			!strings.Contains(r.Detail, "knows no project alpha, or this checkout's credential may not read it (no grant, or a token scoped to another project)") ||
			!strings.Contains(r.Fix, "aimem access grant add") {
			t.Errorf("local=%v: %+v", local, r)
		}
		if text, _ := Bootstrap(dir, root, "", false); strings.Contains(text, "secret policy") {
			t.Errorf("local=%v: the hook served the cached selection: %q", local, text)
		}
	}
}

// An answer the hub sent but whose body was cut short or is over the limit
// is a failed read, whatever its status: never a refusal, a "not found" or
// a definite answer, and never an outage, so the last-observed selection
// and the pinned cache do not stand in for it. Only a hub that could not
// be asked (a gateway's 503, a closed listener) is an outage.
func TestUnreadableAnswerIsNeitherARefusalNorAnOutage(t *testing.T) {
	h := &fakeHub{}
	h.change(ready)
	dir, root, ts := checkout(t, h, false)
	cache(t, root, selection, "# Handbook\n\ncached rules\n")
	writeLast(t, root, selection, "2026-09-24T00:00:00Z")
	type spoil struct {
		name string
		f    func(h *fakeHub)
	}
	reset := func(h *fakeHub) {
		ready(h)
		h.identityShape, h.processShape, h.processStatus = "", "", 0
	}
	identity := []spoil{
		{"identity 403 over the limit", func(h *fakeHub) { h.identityStatus, h.identityShape = http.StatusForbidden, "over" }},
		{"identity 403 cut short", func(h *fakeHub) { h.identityStatus, h.identityShape = http.StatusForbidden, "cut" }},
		{"identity 200 over the limit", func(h *fakeHub) { h.identityShape = "over" }},
		{"identity 200 cut short", func(h *fakeHub) { h.identityShape = "cut" }},
	}
	selectionReads := []spoil{
		{"selection 403 over the limit", func(h *fakeHub) { h.processStatus, h.processShape = http.StatusForbidden, "over" }},
		{"selection 403 cut short", func(h *fakeHub) { h.processStatus, h.processShape = http.StatusForbidden, "cut" }},
		{"selection 404 cut short", func(h *fakeHub) { h.ref, h.processShape = nil, "cut" }},
		{"selection 404 over the limit", func(h *fakeHub) { h.ref, h.processShape = nil, "over" }},
		{"selection 200 over the limit", func(h *fakeHub) { h.processShape = "over" }},
		{"selection 200 cut short", func(h *fakeHub) { h.processShape = "cut" }},
	}
	unreadable := func(name string, r *Result) {
		t.Helper()
		if r.State != Unavailable || r.FromLastObserved || r.Set != nil || strings.Contains(r.Unit, "cached rules") ||
			!strings.Contains(r.Detail, "could not be read") {
			t.Errorf("%s: %s %q fix %q observed %v", name, r.State, r.Detail, r.Fix, r.FromLastObserved)
		}
	}
	for _, c := range append(identity, selectionReads...) {
		h.change(reset)
		h.change(c.f)
		unreadable("Load, "+c.name, Load(dir, root, ""))
		unreadable("LoadRef, "+c.name, LoadRef(dir, root, "", selection))
	}

	// The pin reports the failed read, never that nothing is selected.
	b := bundle("# Handbook\n")
	sel := selection
	sel.Digest = b.Digest()
	for _, c := range selectionReads {
		h.change(reset)
		h.change(func(h *fakeHub) { h.ref, h.set = &sel, b })
		h.change(c.f)
		pin, err := ReadPin(dir, root, "")
		if err == nil || pin != nil || !strings.Contains(err.Error(), "could not be read") ||
			strings.Contains(err.Error(), "no process is selected") || strings.Contains(err.Error(), "refused") {
			t.Errorf("pin, %s: %+v %v", c.name, pin, err)
		}
	}

	// Control: a hub that cannot be asked is an outage, and the
	// last-observed selection is used, saying so.
	h.change(reset)
	h.change(func(h *fakeHub) { h.gatewayStatus = http.StatusServiceUnavailable })
	if r := Load(dir, root, ""); r.State != LastObserved || !r.FromLastObserved || !strings.Contains(r.Unit, "cached rules") {
		t.Errorf("gateway 503: %+v", r)
	}
	ts.Close()
	if r := Load(dir, root, ""); r.State != LastObserved || !r.FromLastObserved || !strings.Contains(r.Unit, "cached rules") {
		t.Errorf("hub closed: %+v", r)
	}
}

// stateFiles is every file under root with its bytes.
func stateFiles(t *testing.T, root string) map[string]string {
	t.Helper()
	all := map[string]string{}
	if err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		raw, err := os.ReadFile(p)
		all[p] = string(raw)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return all
}

// LoadOn against two real test hubs: the requested hub, the directory's own
// credential or the hub's, what this machine saw last, and the hub there or
// not. In every row: what is sent, to whom, and nothing written.
func TestLoadOnIsBoundToItsHubAndWritesNothing(t *testing.T) {
	noGit(t)
	const (
		noLast, ofIt, ofOther, movedURL, renamed, noHub = "no last selection", "one of this hub", "one of the other hub", "one of this hub's earlier address", "one of another name at this address", "one without a hub"
	)
	for _, own := range []bool{false, true} {
		for _, asked := range []string{"hub", "second"} {
			for _, up := range []bool{true, false} {
				for _, cached := range []bool{true, false} {
					for _, last := range []string{noLast, ofIt, ofOther, movedURL, renamed, noHub} {
						t.Run(fmt.Sprintf("own credential %v, asked %s, up %v, cached %v, %s", own, asked, up, cached, last), func(t *testing.T) {
							set := bundle("# Handbook\n\nx\n")
							ref := selection
							ref.Digest = set.Digest()
							serve := func(h *fakeHub) { ready(h); h.ref, h.set = &ref, set }
							hubs := map[string]*fakeHub{"hub": {}, "second": {}}
							hubs["hub"].change(serve)
							hubs["second"].change(serve)
							dir, root, ts := checkout(t, hubs["hub"], own)
							ts2 := hubtest.NewServer(hubs["second"])
							t.Cleanup(ts2.Close)
							urls := map[string]string{"hub": ts.URL, "second": ts2.URL}
							if err := adapter.SaveHubs(root, map[string]*adapter.HubConfig{
								"hub":    {URL: ts.URL, Pin: hubtest.Pin(ts), Token: "token-hub"},
								"second": {URL: ts2.URL, Pin: hubtest.Pin(ts2), Token: "token-second"},
							}, "hub"); err != nil {
								t.Fatal(err)
							}
							if cached {
								if _, err := process.StoreSet(root, set, ref.Digest); err != nil {
									t.Fatal(err)
								}
							}
							other := map[string]string{"hub": "second", "second": "hub"}[asked]
							rec := lastSelection{Ref: ref, ObservedAt: "2026-12-29T00:00:00Z", Hub: asked, HubURL: urls[asked]}
							switch last {
							case ofOther:
								rec.Hub, rec.HubURL = other, urls[other]
							case movedURL:
								rec.HubURL = "https://127.0.0.1:2"
							case renamed:
								rec.Hub = "before"
							case noHub:
								rec.Hub, rec.HubURL = "", ""
							}
							if last != noLast {
								raw, _ := json.Marshal(rec)
								if err := os.MkdirAll(filepath.Join(root, "process"), 0o700); err != nil {
									t.Fatal(err)
								}
								if err := os.WriteFile(filepath.Join(root, "process", "last-alpha.json"), raw, 0o600); err != nil {
									t.Fatal(err)
								}
							}
							if !up {
								map[string]*httptest.Server{"hub": ts, "second": ts2}[asked].Close()
							}
							tmp := t.TempDir()
							for _, v := range []string{"TMPDIR", "TMP", "TEMP"} {
								t.Setenv(v, tmp)
							}
							for _, h := range hubs {
								h.change(func(h *fakeHub) { h.bearers = nil })
								h.calls.Store(0)
							}
							before := stateFiles(t, root)

							r := LoadOn(dir, root, "alpha", asked)

							want := Unavailable
							switch {
							case own && asked == "second":
								if !strings.Contains(r.Detail, "never sent to another hub") || !strings.Contains(r.Fix, "`aimem wire --hub second`") {
									t.Fatalf("the refusal: %s / %s", r.Detail, r.Fix)
								}
							case up:
								want = Ready
							case !own && cached && last == ofIt:
								want = LastObserved
							}
							if r.State != want || (r.Set != nil) != (want != Unavailable) {
								t.Fatalf("state %s, want %s: %s", r.State, want, r.Detail)
							}
							if n := hubs[other].calls.Load(); n != 0 {
								t.Fatalf("the hub that was not asked got %d requests", n)
							}
							bearer := "Bearer token-" + asked
							if own {
								bearer = "Bearer " + projectSecret
							}
							if got := hubs[asked].bearers; up && want == Ready && (len(got) != 1 || !got[bearer]) || want != Ready && len(got) != 0 {
								t.Fatalf("the hub that was asked got the credentials %v", got)
							}
							if after := stateFiles(t, root); !maps.Equal(before, after) {
								t.Fatalf("the state root changed:\n%v\nwas\n%v", after, before)
							}
							if left, _ := os.ReadDir(tmp); len(left) != 0 {
								t.Fatalf("left in the temporary folder: %v", left)
							}
						})
					}
				}
			}
		}
	}
}

// A session's lookup records the hub it read the selection from, and a
// command that asks that hub takes it from there.
func TestLoadRecordsItsHub(t *testing.T) {
	h := &fakeHub{}
	h.change(ready)
	dir, root, ts := checkout(t, h, false)
	cache(t, root, selection, "# Handbook\n\nx\n")
	if r := Load(dir, root, ""); r.State != Ready {
		t.Fatalf("%+v", r)
	}
	raw, _ := os.ReadFile(filepath.Join(root, "process", "last-alpha.json"))
	var last lastSelection
	if json.Unmarshal(raw, &last) != nil || last.Hub != "hub" || last.HubURL != ts.URL || last.Ref != selection || !validTime(last.ObservedAt) {
		t.Fatalf("%s", raw)
	}
	ts.Close()
	if r := LoadOn(dir, root, "alpha", "hub"); r.State != LastObserved || r.Set == nil {
		t.Fatalf("%+v", r)
	}
}

// A commit's cache entry serves LoadOn where the hub keeps no set, as it
// serves a session.
func TestLoadOnUsesTheCommitsCache(t *testing.T) {
	noGit(t)
	pruned := selection
	pruned.Digest = strings.Repeat("ab", 32)
	for _, ref := range []process.Ref{selection, pruned} {
		h := &fakeHub{}
		h.change(func(h *fakeHub) { ready(h); h.ref = &ref })
		dir, root, _ := checkout(t, h, false)
		if r := LoadOn(dir, root, "alpha", "hub"); r.State != Unavailable {
			t.Fatalf("without a cache: %+v", r)
		}
		cache(t, root, selection, "# Handbook\n\nx\n")
		if r := LoadOn(dir, root, "alpha", "hub"); r.State != Ready || r.Source != SourceCache {
			t.Fatalf("%+v", r)
		}
	}
}

// LoadOn reads the process on the hub it is given, for a directory that is
// not bound to that hub yet.
func TestLoadOnTheGivenHub(t *testing.T) {
	h := &fakeHub{}
	h.change(ready)
	dir, root, ts := checkout(t, h, false)
	cache(t, root, selection, "# Handbook\n\nx\n")
	if err := adapter.SaveHubs(root, map[string]*adapter.HubConfig{
		"second": {URL: ts.URL, Pin: hubtest.Pin(ts), Token: "checkpoint", TaskToken: "aimem_user_global"},
		"dead":   {URL: "http://127.0.0.1:1", Token: "t"},
	}, "dead"); err != nil {
		t.Fatal(err)
	}
	if r := LoadOn(dir, root, "alpha", "second"); r.State != Ready || r.Set == nil {
		t.Fatalf("on the given hub: %+v", r)
	}
	if r := Load(dir, root, "alpha"); r.State == Ready {
		t.Fatalf("on the default hub: %+v", r)
	}
}
