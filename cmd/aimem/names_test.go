package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"aimem/internal/msgstore"
	"aimem/internal/procid"
	"aimem/internal/server"
	"aimem/internal/store"
)

// syncBuffer is the service log, written from the server's goroutines.
type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.b.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.b.String()
}

// namesWorld is a real local service on a socket with no hub configured,
// and the commands' surroundings: a state root, a checkout and a session's
// environment.
type namesWorld struct {
	t        *testing.T
	root     string
	checkout string
	env      map[string]string
	log      *syncBuffer
	srv      *server.Server
	// client is the client process the start hook reports, nil for none.
	client func() (procid.Process, bool)
	host   func() string // the delivery's host program; nil: unknown
	// transcript holds every command's output and error, to prove that no
	// key appears in any of them.
	transcript strings.Builder
}

func newNamesWorld(t *testing.T) *namesWorld {
	t.Helper()
	root := t.TempDir()
	t.Setenv("AIMEM_STATE_DIR", root)
	sock := filepath.Join(os.TempDir(), fmt.Sprintf("aimem-names-%d.sock", os.Getpid()))
	os.Remove(sock)
	t.Setenv("AIMEM_SOCKET", sock)
	for _, v := range []string{"AIMEM_HUB", "AIMEM_HUB_URL", "AIMEM_HTTP_LISTEN", msgstore.NameEnv, "CLAUDE_CODE_SESSION_ID"} {
		t.Setenv(v, "")
	}
	reg, err := store.NewRegistry(root)
	if err != nil {
		t.Fatal(err)
	}
	logBuf := &syncBuffer{}
	srv := server.New(reg, slog.New(slog.NewJSONHandler(logBuf, &slog.HandlerOptions{Level: slog.LevelDebug})))
	httpSrv, ln, err := srv.ListenAndServe(root)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { httpSrv.Close(); ln.Close(); srv.Close(); reg.Close(); os.Remove(sock) })
	return &namesWorld{t: t, root: root, checkout: t.TempDir(), env: map[string]string{}, log: logBuf, srv: srv}
}

func (w *namesWorld) run(args ...string) (string, error) {
	var out bytes.Buffer
	err := runNames(args, namesEnv{call: namesSocket, root: w.root, dir: w.checkout, getenv: func(k string) string { return w.env[k] }, out: &out})
	fmt.Fprintf(&w.transcript, "$ aimem names %s\n%s", strings.Join(args, " "), out.String())
	if err != nil {
		fmt.Fprintf(&w.transcript, "error: %v\n", err)
	}
	return out.String(), err
}

func (w *namesWorld) ok(args ...string) string {
	w.t.Helper()
	out, err := w.run(args...)
	if err != nil {
		w.t.Fatalf("aimem names %s: %v\n%s", strings.Join(args, " "), err, out)
	}
	return out
}

func (w *namesWorld) refused(want string, args ...string) {
	w.t.Helper()
	_, err := w.run(args...)
	if err == nil || !strings.Contains(err.Error(), want) {
		w.t.Fatalf("aimem names %s: err = %v, want one containing %q", strings.Join(args, " "), err, want)
	}
}

func (w *namesWorld) key(name string) string {
	w.t.Helper()
	k, err := msgstore.ReadKey(msgstore.DefaultKeyFile(w.root, name))
	if err != nil {
		w.t.Fatal(err)
	}
	return k
}

func (w *namesWorld) history(name string) string {
	w.t.Helper()
	out := w.ok("show", name)
	_, h, _ := strings.Cut(out, "history:\n")
	var a []string
	for _, line := range strings.Split(strings.TrimSpace(h), "\n") {
		if f := strings.Fields(line); len(f) > 1 {
			a = append(a, f[1])
		}
	}
	return strings.Join(a, ",")
}

// TestNamesScenarios runs every documented path of the names commands
// against a real local service with no hub configured.
func TestNamesScenarios(t *testing.T) {
	w := newNamesWorld(t)
	var keys []string

	// Register: the key goes into a private file; the output names the
	// file and never the key.
	out := w.ok("register", "arch", "--client", "claude-code", "--role", "the architect of project X", "--checkout", w.checkout)
	if !strings.Contains(out, "registered local:arch") || !strings.Contains(out, msgstore.DefaultKeyFile(w.root, "arch")) {
		t.Fatalf("register output: %s", out)
	}
	keys = append(keys, w.key("arch"))
	if runtime.GOOS != "windows" {
		fi, _ := os.Stat(msgstore.DefaultKeyFile(w.root, "arch"))
		if fi.Mode().Perm() != 0o600 {
			t.Fatalf("key file mode %o", fi.Mode().Perm())
		}
	}
	w.ok("register", "worker", "--client", "codex", "--role", "a worker")
	keys = append(keys, w.key("worker"))
	w.refused("already exists", "register", "arch", "--client", "claude-code", "--role", "again")
	w.refused("client is one of", "register", "odd", "--client", "vim", "--role", "r")
	w.refused(`"all" is not a name`, "register", "all", "--client", "codex", "--role", "r")
	if _, err := os.Stat(msgstore.DefaultKeyFile(w.root, "odd")); !os.IsNotExist(err) {
		t.Fatalf("a refused registration left a key file: %v", err)
	}

	list := w.ok("list")
	for _, want := range []string{"local:arch", "local:worker", "claude-code", "the architect of project X", "gen 1"} {
		if !strings.Contains(list, want) {
			t.Fatalf("list lacks %q:\n%s", want, list)
		}
	}

	// Bind, then claim from the binding.
	w.ok("bind", "arch")
	w.refused("needs --session", "claim")
	out = w.ok("claim", "--session", "s1")
	if !strings.Contains(out, "session s1 holds local:arch") || !strings.Contains(out, "checkout's binding") {
		t.Fatalf("claim output: %s", out)
	}
	w.ok("claim", "--session", "s1") // a repeated claim is safe

	// The session link: the matching session id holds the name; an absent
	// or differing one does not, with the reason.
	w.env["CLAUDE_CODE_SESSION_ID"] = "s1"
	if out := w.ok("status"); !strings.Contains(out, "holds local:arch") || !strings.Contains(out, "waiter: none on this machine") {
		t.Fatalf("status: %s", out)
	}
	w.env["CLAUDE_CODE_SESSION_ID"] = ""
	w.refused("no session id", "status")
	w.env["CLAUDE_CODE_SESSION_ID"] = "s9"
	w.refused("this process has session id s9, and the claim records session s1", "status")

	// A second live claim is refused; a take-over is recorded, and the old
	// session no longer holds the name.
	w.refused("held by another session", "claim", "--session", "s9")
	w.ok("claim", "--session", "s9", "--take-over")
	w.ok("status")
	w.refused("this process has session id s1, and the claim records session s9", "status", "--session", "s1")

	// AIMEM_NAME overrides the binding: a second session in the same
	// checkout acts under another name.
	w.env[msgstore.NameEnv] = "worker"
	out = w.ok("claim", "--session", "s2")
	if !strings.Contains(out, "holds local:worker") || !strings.Contains(out, "variable AIMEM_NAME") {
		t.Fatalf("claim under AIMEM_NAME: %s", out)
	}
	// worker is a Codex name: this goal knows no Codex session source yet.
	w.refused("no session id", "status")
	w.ok("status", "--session", "s2")
	delete(w.env, msgstore.NameEnv)

	// A claim without the key: a wrong key file, then a missing one.
	other := filepath.Join(t.TempDir(), "other.key")
	if tmp, err := msgstore.WriteKeyTemp(other, "aimem-name-key-not-this-one"); err != nil {
		t.Fatal(err)
	} else if err := os.Rename(tmp, other); err != nil {
		t.Fatal(err)
	}
	w.refused("does not match", "claim", "arch", "--session", "s3", "--key-file", other)
	w.refused("does not exist", "claim", "arch", "--session", "s3", "--key-file", other+".missing")

	// Disable refuses the name and ends its claim; enable accepts it again.
	w.ok("disable", "arch")
	w.refused("is disabled", "claim", "arch", "--session", "s9")
	w.refused("is disabled", "status", "--session", "s9")
	w.ok("enable", "arch")
	w.refused("is not claimed", "status", "--session", "s9")
	w.ok("claim", "arch", "--session", "s9")

	// Reissue: the old key stops working and the claim ends.
	oldKey := w.key("arch")
	w.ok("reissue-key", "arch")
	keys = append(keys, w.key("arch"))
	if w.key("arch") == oldKey {
		t.Fatal("reissue kept the key")
	}
	stale := filepath.Join(t.TempDir(), "stale.key")
	if tmp, err := msgstore.WriteKeyTemp(stale, oldKey); err != nil {
		t.Fatal(err)
	} else if err := os.Rename(tmp, stale); err != nil {
		t.Fatal(err)
	}
	w.refused("does not match", "claim", "arch", "--session", "s9", "--key-file", stale)
	w.ok("claim", "arch", "--session", "s9")

	// Revoke: nobody claims the name until a new key is issued.
	w.ok("revoke-key", "arch")
	w.refused("no key", "claim", "arch", "--session", "s9")
	w.ok("reissue-key", "arch")
	keys = append(keys, w.key("arch"))
	w.ok("claim", "arch", "--session", "s9")

	// Every step is in the name's history.
	want := "registered,claimed,claim_refused,taken_over,claim_refused,disabled,claim_refused,enabled,claimed,key_reissued,claim_refused,claimed,key_revoked,claim_refused,key_reissued,claimed"
	if got := w.history("arch"); got != want {
		t.Fatalf("history of arch:\n got %s\nwant %s", got, want)
	}

	w.ok("unbind")
	delete(w.env, msgstore.NameEnv)
	w.refused("no name", "claim", "--session", "s1")
	w.refused("no name ghost is registered", "show", "ghost")

	// No key in any command's output or error, nor in the service's log.
	for _, k := range keys {
		if strings.Contains(w.transcript.String(), k) {
			t.Fatal("a command's output or error holds a key")
		}
		if strings.Contains(w.log.String(), k) {
			t.Fatal("the service log holds a key")
		}
	}
	if !strings.Contains(w.log.String(), "name claimed") {
		t.Fatal("the service log was not captured; the test proves nothing about it")
	}
	if path := os.Getenv("AIMEM_NAMES_TRANSCRIPT"); path != "" {
		os.WriteFile(path, []byte(w.transcript.String()), 0o600)
	}
}

// TestNamesRoutesAreLocalOnly: the hub's TCP listener does not serve the
// names routes, and the route table its OpenAPI document is pinned to does
// not list them.
func TestNamesRoutesAreLocalOnly(t *testing.T) {
	root := t.TempDir()
	t.Setenv("AIMEM_STATE_DIR", root)
	reg, err := store.NewRegistry(root)
	if err != nil {
		t.Fatal(err)
	}
	defer reg.Close()
	srv := server.New(reg, slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelError})))
	defer srv.Close()
	const token = "hub-test-token"
	hub := httptest.NewServer(srv.TCPHandler(token, nil))
	defer hub.Close()
	for _, r := range []struct{ method, path string }{
		{"GET", "/v1/names"}, {"POST", "/v1/names"}, {"GET", "/v1/names/arch"},
		{"POST", "/v1/names/arch/claim"}, {"GET", "/v1/names/arch/holder"}, {"PUT", "/v1/names/arch/key"},
		{"GET", "/v1/conversations"}, {"GET", "/v1/conversations/c1"}, {"POST", "/v1/conversations/c1/participants"},
		{"DELETE", "/v1/conversations/c1/participants/arch"}, {"POST", "/v1/messages"}, {"POST", "/v1/messages/find"}, {"POST", "/v1/messages/deliver"},
	} {
		req, _ := http.NewRequest(r.method, hub.URL+r.path, strings.NewReader("{}"))
		req.Header.Set("Authorization", "Bearer "+token)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusNotFound {
			t.Errorf("hub %s %s = %d, want 404", r.method, r.path, resp.StatusCode)
		}
	}
	for _, rt := range srv.Routes() {
		if strings.HasPrefix(rt.Pattern, "/v1/names") || strings.HasPrefix(rt.Pattern, "/v1/conversations") || strings.HasPrefix(rt.Pattern, "/v1/messages") {
			t.Errorf("the hub's route table lists %s %s", rt.Method, rt.Pattern)
		}
	}
	// The socket's surface serves them.
	local := httptest.NewServer(srv.LocalHandler())
	defer local.Close()
	resp, err := http.Get(local.URL + "/v1/names")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("socket GET /v1/names = %d", resp.StatusCode)
	}
}

// noAdvice takes the table and fails at the line below it.
type noAdvice struct{}

func (noAdvice) Write(p []byte) (int, error) {
	if bytes.Contains(p, []byte("No session holds")) {
		return 0, io.ErrClosedPipe
	}
	return len(p), nil
}

// The list says what to do about the names a session could take and none
// holds; a held, a disabled and a keyless name are not among them.
func TestNamesListSaysWhatToDoForAnUnheldName(t *testing.T) {
	w := newNamesWorld(t)
	if out := w.ok("list"); strings.Contains(out, "No session holds") {
		t.Fatalf("no names: %q", out)
	}
	for _, n := range []string{"free1", "free2", "held", "off", "keyless"} {
		w.ok("register", n, "--client", "claude-code", "--role", "a role")
	}
	w.ok("claim", "held", "--session", "S")
	w.ok("disable", "off")
	w.ok("revoke-key", "keyless")
	_, line, _ := strings.Cut(w.ok("list"), "\n\n")
	if want := "No session holds local:free1, local:free2. A session takes its name at its start: start it in the name's checkout. When it is open, give it a prompt, and restart it if that changes nothing.\n"; line != want {
		t.Fatalf("got %q, want %q", line, want)
	}
	env := namesEnv{call: namesSocket, root: w.root, dir: w.checkout, getenv: func(string) string { return "" }, out: noAdvice{}}
	if err := runNames([]string{"list"}, env); !errors.Is(err, io.ErrClosedPipe) {
		t.Fatalf("the table is written and the line is not: %v", err)
	}
	w.ok("claim", "free1", "--session", "S1")
	w.ok("claim", "free2", "--session", "S2")
	if out := w.ok("list"); strings.Contains(out, "No session holds") {
		t.Fatalf("all held: %q", out)
	}
}

// An unreachable service is named as such, without the hub-host hint of
// the team commands: names run on any machine.
func TestNamesUnreachableService(t *testing.T) {
	down := func(string, string, any) (int, []byte, error) {
		return 0, nil, fmt.Errorf("%w: dial unix: no such file", errSocketUnreachable)
	}
	var out bytes.Buffer
	err := runNames([]string{"list"}, namesEnv{call: down, root: t.TempDir(), dir: t.TempDir(), getenv: func(string) string { return "" }, out: &out})
	if err == nil || !strings.Contains(err.Error(), "is `aimem serve` running?") || strings.Contains(err.Error(), "hub host") {
		t.Fatalf("err = %v", err)
	}
}

// TestNamesOverlappingReissues forces two reissues of one name to overlap:
// the first is paused after the service accepted its key and before its
// file is renamed into place. The key-file lock makes the second wait, so
// the file ends with the key the service accepted last, and it claims.
func TestNamesOverlappingReissues(t *testing.T) {
	w := newNamesWorld(t)
	w.ok("register", "arch", "--client", "claude-code", "--role", "the architect")

	paused, release := make(chan struct{}), make(chan struct{})
	var released sync.Once
	free := func() { released.Do(func() { close(release) }) }
	t.Cleanup(free)
	var calls atomic.Int32
	beforeKeyRename = func() {
		if calls.Add(1) == 1 {
			close(paused)
			<-release
		}
	}
	t.Cleanup(func() { beforeKeyRename = func() {} })
	keyLockForever(t)
	busy := make(chan struct{})
	var busyOnce sync.Once
	keyLockBusy = func() { busyOnce.Do(func() { close(busy) }) }
	t.Cleanup(func() { keyLockBusy = func() {} })

	reissue := func() <-chan error {
		done := make(chan error, 1)
		go func() {
			var out bytes.Buffer
			done <- runNames([]string{"reissue-key", "arch"}, namesEnv{call: namesSocket, root: w.root, dir: w.checkout,
				getenv: func(string) string { return "" }, out: &out})
		}()
		return done
	}
	first := reissue()
	select {
	case <-paused:
	case err := <-first:
		t.Fatalf("the first reissue ended before its rename (err %v)", err)
	}
	second := reissue()
	select {
	case err := <-second:
		t.Fatalf("the second reissue finished while the first held the key file (err %v)", err)
	case <-busy: // the second found the lock held and waits on it
	case <-time.After(hangGuard):
		t.Fatal("the second reissue never reached the key file's lock")
	}
	free()
	if err := <-first; err != nil {
		t.Fatal(err)
	}
	if err := <-second; err != nil {
		t.Fatal(err)
	}
	if out := w.ok("claim", "arch", "--session", "s1"); !strings.Contains(out, "holds local:arch") {
		t.Fatalf("the key in the file does not claim: %s", out)
	}
	if n := w.ok("show", "arch"); !strings.Contains(n, "gen 3") {
		t.Fatalf("both reissues should be recorded:\n%s", n)
	}
}

// TestNamesRelativeKeyFile: a relative --key-file is the file the operator
// named from where the command runs, whichever checkout --dir binds.
func TestNamesRelativeKeyFile(t *testing.T) {
	w := newNamesWorld(t)
	w.ok("register", "arch", "--client", "claude-code", "--role", "the architect", "--key-file", "keys/arch.key")
	abs := filepath.Join(w.checkout, "keys", "arch.key")
	if _, err := os.Stat(abs); err != nil {
		t.Fatalf("the key file is not where the relative path names it: %v", err)
	}
	other := t.TempDir()
	w.ok("bind", "arch", "--dir", other, "--key-file", "keys/arch.key")
	b, err := msgstore.LoadBinding(w.root, other)
	if err != nil || b == nil || b.KeyFile != abs {
		t.Fatalf("binding = %+v, %v; want the key file %s", b, err, abs)
	}
	w.checkout = other // a claim from the other checkout reads the bound file
	if out := w.ok("claim", "--session", "s1"); !strings.Contains(out, "holds local:arch") {
		t.Fatalf("claim from the other checkout: %s", out)
	}
}

// TestNamesReadTheWholeAnswer: a name's history over the team commands'
// 4 MiB read limit is read whole and printed by show, while a team
// command's read of the same answer keeps its limit.
func TestNamesReadTheWholeAnswer(t *testing.T) {
	root := t.TempDir()
	t.Setenv("AIMEM_STATE_DIR", root)
	sock := filepath.Join(os.TempDir(), fmt.Sprintf("aimem-names-big-%d.sock", os.Getpid()))
	os.Remove(sock)
	t.Setenv("AIMEM_SOCKET", sock)
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	var events []msgstore.Event
	for size := 0; size <= operatorReadLimit; size += 160 {
		events = append(events, msgstore.Event{At: "2026-12-03T08:00:00.000000Z", Actor: "arch", Action: "claim_refused",
			Detail: "the key does not match " + strings.Repeat("x", 80)})
	}
	events[len(events)-1].Detail = "the last event"
	big, _ := json.Marshal(map[string]any{"events": events})
	if len(big) <= operatorReadLimit {
		t.Fatalf("the answer is %d bytes, not over the limit", len(big))
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/names/arch", func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(msgstore.Name{Name: "arch", Address: "local:arch", Registry: "local", State: "active", Client: "claude-code", Role: "the architect"})
	})
	mux.HandleFunc("GET /v1/names/arch/events", func(w http.ResponseWriter, r *http.Request) { w.Write(big) })
	hs := &http.Server{Handler: mux}
	go hs.Serve(ln)
	t.Cleanup(func() { hs.Close(); os.Remove(sock) })

	// Through the command itself, so its own choice of reader is what runs.
	r, pw, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout := os.Stdout
	os.Stdout = pw
	printed := make(chan string)
	go func() { b, _ := io.ReadAll(r); printed <- string(b) }()
	err = namesCmd([]string{"show", "arch"})
	pw.Close()
	os.Stdout = stdout
	s := <-printed
	if err != nil {
		t.Fatalf("show of a history over 4 MiB: %v", err)
	}
	if !strings.Contains(s, "address:  local:arch") || !strings.HasSuffix(strings.TrimSpace(s), "the last event") {
		t.Fatalf("show did not print the name and its whole history (%d bytes)", len(s))
	}
	if _, data, err := socketRequest(http.MethodGet, "/v1/names/arch/events", nil); err != nil || len(data) != operatorReadLimit {
		t.Fatalf("the team commands' read = %d bytes, %v; want its %d-byte limit", len(data), err, operatorReadLimit)
	}
}
