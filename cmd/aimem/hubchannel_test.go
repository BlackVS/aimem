package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"aimem/internal/hubchan"
	"aimem/internal/msgstore"
	"aimem/internal/procid"
	"aimem/internal/server"
	"aimem/internal/store"
)

// hubChannelWorld is a real hub (hubNamesRig: TLS, Alice's hub user token
// stored for the configured hub h1) and this machine's real local service
// on the same state root, with the hub channel.
type hubChannelWorld struct {
	*hubNamesRig
	w  *namesWorld
	ch *hubchan.Channel
	// answers holds every hook output and route answer, for the scan.
	answers []string
}

// testPointBound is the bound of a point's hub calls in these tests: the
// hook's whole time (hookCall), so a hub call on a loaded runner is never
// cut short at PointBound. TestHubChannelHubWithoutAnswer sets the bound
// itself.
const testPointBound = time.Minute

// newTestHubChannel is the hub channel of a test's local service.
func newTestHubChannel(root string, log *slog.Logger) *hubchan.Channel {
	ch := hubchan.New(root, log)
	ch.SetPointBound(testPointBound)
	return ch
}

func newHubChannelWorld(t *testing.T) *hubChannelWorld {
	t.Helper()
	return newHubChannelWorldWrapped(t, nil)
}

func newHubChannelWorldWrapped(t *testing.T, wrap func(http.Handler) http.Handler) *hubChannelWorld {
	t.Helper()
	g := newHubNamesRig(t, wrap)
	root := g.root
	t.Setenv("AIMEM_STATE_DIR", root)
	sock := filepath.Join(os.TempDir(), fmt.Sprintf("aimem-hubch-%d.sock", os.Getpid()))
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
	log := slog.New(slog.NewJSONHandler(logBuf, &slog.HandlerOptions{Level: slog.LevelDebug}))
	ch := newTestHubChannel(root, log)
	srv := server.New(reg, log).WithHubChannel(ch)
	httpSrv, ln, err := srv.ListenAndServe(root)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { httpSrv.Close(); ln.Close(); srv.Close(); reg.Close(); os.Remove(sock) })
	w := &namesWorld{t: t, root: root, checkout: t.TempDir(), env: map[string]string{}, log: logBuf, srv: srv,
		client: func() (procid.Process, bool) {
			p, st := procid.Lookup(int64(os.Getpid()))
			return p, st == procid.Alive
		}}
	return &hubChannelWorld{hubNamesRig: g, w: w, ch: ch}
}

// bind runs `aimem names bind` in dir.
func (h *hubChannelWorld) bind(t *testing.T, dir string, args ...string) (string, error) {
	t.Helper()
	var out bytes.Buffer
	err := runNames(append([]string{"bind"}, args...), namesEnv{call: namesSocket, root: h.root, dir: dir, getenv: func(string) string { return "" }, out: &out})
	h.answers = append(h.answers, out.String())
	if err != nil {
		h.answers = append(h.answers, err.Error())
	}
	return out.String(), err
}

// hook runs the delivery hook in dir.
func (h *hubChannelWorld) hook(t *testing.T, dir, event, session string) string {
	t.Helper()
	h.w.checkout = dir
	out := h.w.hook(event, session, nil)
	h.answers = append(h.answers, out)
	return out
}

// tool calls a hub channel route as the MCP server does.
func (h *hubChannelWorld) tool(t *testing.T, path string, body map[string]any, into any) (int, string) {
	t.Helper()
	code, data, err := namesSocket(http.MethodPost, path, body)
	if err != nil {
		t.Fatal(err)
	}
	h.answers = append(h.answers, string(data))
	if into != nil && code == 200 {
		if err := json.Unmarshal(data, into); err != nil {
			t.Fatal(err)
		}
	}
	return code, string(data)
}

func (h *hubChannelWorld) claimFile(t *testing.T, name string) map[string]any {
	t.Helper()
	dir, err := msgstore.HubDir(h.root, "h1", msgstore.HubBase(h.ts.URL))
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(dir, name+".claim"))
	if os.IsNotExist(err) {
		return nil
	} else if err != nil {
		t.Fatal(err)
	}
	var f map[string]any
	json.Unmarshal(raw, &f)
	return f
}

// TestHubChannelEndToEnd: two checkouts bound to two hub names on a real
// hub; their sessions claim at their starts, exchange a message through
// the hub and find it, a third session is told the name is held, and the
// ends release. No hook output, route answer or service log carries the
// token, a key or a handle, or the prefix of any.
func TestHubChannelEndToEnd(t *testing.T) {
	h := newHubChannelWorld(t)
	for _, n := range []string{"w1", "w2"} {
		h.adminOK(t, "register", n, "--owner", "Alice", "--client", "claude-code", "--role", "a worker")
		h.ownerOK(t, "key", n)
	}
	c1, c2 := t.TempDir(), t.TempDir()
	if out, err := h.bind(t, c1, "hub:w1"); err != nil || !strings.Contains(out, "bound ") || !strings.Contains(out, "Messages through the hub arrive by themselves at a session's start, a new prompt and the end of a turn.") {
		t.Fatalf("bind: %v %s", err, out)
	}
	if _, err := h.bind(t, c2, "hub:w2"); err != nil {
		t.Fatal(err)
	}
	// An older client reads no hub binding: the local name stays unbound.
	if b, err := msgstore.FindBinding(h.root, c1); err != nil || b != nil {
		t.Fatalf("a hub binding read as a local one: %+v %v", b, err)
	}
	// One string in both registries is refused, in either order.
	if _, err := h.bind(t, c1, "w1"); err == nil || !strings.Contains(err.Error(), "both registries") {
		t.Fatalf("a local bind of the hub name's string: %v", err)
	}

	if out := h.hook(t, c1, "SessionStart", "s1"); out != "" {
		t.Fatalf("a start that claimed printed %q", out)
	}
	if f := h.claimFile(t, "w1"); f == nil || f["state"] != "held" {
		t.Fatalf("the claim file after the start: %v", f)
	}
	h.hook(t, c2, "SessionStart", "s2")
	handles := []string{h.claimFile(t, "w1")["handle"].(string), h.claimFile(t, "w2")["handle"].(string)}

	var m msgstore.Message
	code, body := h.tool(t, "/v1/hub-channel/messages", map[string]any{"checkout": c1, "session": "s1",
		"to": []string{"hub:w2"}, "subject": "hello", "text": "through the hub", "idempotency_key": "k1"}, &m)
	if code != 200 || !strings.HasPrefix(m.Address, "hub:c") || m.From != "w1" {
		t.Fatalf("send: %d %s", code, body)
	}
	var th msgstore.Thread
	code, body = h.tool(t, "/v1/hub-channel/messages/find", map[string]any{"checkout": c2, "session": "s2", "status": "unread"}, &th)
	if code != 200 || len(th.Messages) != 1 || th.Messages[0].Address != m.Address {
		t.Fatalf("find: %d %s", code, body)
	}
	code, body = h.tool(t, "/v1/hub-channel/messages/find", map[string]any{"checkout": c2, "session": "s2", "message": m.Address}, &th)
	if code != 200 || len(th.Messages) != 1 || th.Messages[0].Text != "through the hub" {
		t.Fatalf("find message: %d %s", code, body)
	}
	// A session that holds no claim, while another holds the name, is
	// refused with that reason.
	if code, body := h.tool(t, "/v1/hub-channel/messages/find", map[string]any{"checkout": c2, "session": "s9"}, nil); code != 409 || !strings.Contains(body, "hub:w2 is held by another session") {
		t.Fatalf("find by another session: %d %s", code, body)
	}

	// A second session of c1 while s1's client process lives: held, said once.
	out := h.hook(t, c1, "SessionStart", "s3")
	if !strings.Contains(out, "hub:w1 is held by another session") || !strings.Contains(out, "aimem names hub key w1") {
		t.Fatalf("a start while another session holds the name printed %q", out)
	}
	// s3 holds nothing; its tool calls say why each time.
	for range 2 {
		if code, body := h.tool(t, "/v1/hub-channel/messages", map[string]any{"checkout": c1, "session": "s3", "subject": "x", "text": "y", "idempotency_key": "k3"}, nil); code == 200 || !strings.Contains(body, "held by another session") {
			t.Fatalf("send by s3: %d %s", code, body)
		}
	}

	// s3's start left s1's claim as it was: s1 still sends, and its end
	// releases below.
	if f := h.claimFile(t, "w1"); f == nil || f["session"] != "s1" || f["state"] != "held" {
		t.Fatalf("a refused start changed the holder's claim file: %v", f)
	}
	if code, body := h.tool(t, "/v1/hub-channel/messages", map[string]any{"checkout": c1, "session": "s1", "to": []string{"hub:w2"}, "subject": "again", "text": "still here", "idempotency_key": "k4"}, nil); code != 200 {
		t.Fatalf("the holder's send after another start: %d %s", code, body)
	}
	h.hook(t, c1, "SessionEnd", "s1")
	if f := h.claimFile(t, "w1"); f != nil {
		t.Fatalf("the holder's end did not release: %v", f)
	}

	// The ends: s2 releases, and its claim file goes.
	h.hook(t, c2, "SessionEnd", "s2")
	if f := h.claimFile(t, "w2"); f != nil {
		t.Fatalf("the claim file after the end: %v", f)
	}
	out = h.ownerOK(t, "show", "w2")
	if !strings.Contains(out, "released") {
		t.Fatalf("the hub did not record the release: %s", out)
	}

	scan := append(append([]string{}, h.answers...), h.w.log.String())
	scan = append(scan, h.outputs...)
	for _, text := range scan {
		for _, s := range append([]string{h.alice, msgstore.KeyPrefix, msgstore.HandlePrefix, "aimem_user_"}, handles...) {
			if strings.Contains(strings.ToLower(text), strings.ToLower(s)) {
				t.Fatalf("an output or the service log carries a secret or its prefix %q:\n%s", s, text)
			}
		}
	}
}

// TestHubChannelReleaseThatProvesNothing (X2): against the real store, a
// release refused before the hub's check of the holder proves nothing, so
// the session is not forgotten: the credential of another hub user gives
// not_found, and an older key file gives key. With the right credential
// and key again, the next end releases.
func TestHubChannelReleaseThatProvesNothing(t *testing.T) {
	h := newHubChannelWorld(t)
	h.adminOK(t, "register", "w1", "--owner", "Alice", "--client", "claude-code", "--role", "a worker")
	keyPath := h.defaultKey(t, "h1", h.ts.URL, "w1")
	h.ownerOK(t, "key", "w1")
	older, err := os.ReadFile(keyPath)
	if err != nil {
		t.Fatal(err)
	}
	h.ownerOK(t, "key", "w1") // the key the claim uses
	current, err := os.ReadFile(keyPath)
	if err != nil {
		t.Fatal(err)
	}
	c1 := t.TempDir()
	if _, err := h.bind(t, c1, "hub:w1"); err != nil {
		t.Fatal(err)
	}
	ending := func(label string) {
		t.Helper()
		if f := h.claimFile(t, "w1"); f == nil || f["session"] != "s1" || f["state"] != "ending" {
			t.Fatalf("%s: the session was forgotten: %v", label, f)
		}
		if out := h.ownerOK(t, "show", "w1"); strings.Contains(out, "released") {
			t.Fatalf("%s: the hub released: %s", label, out)
		}
	}
	h.hook(t, c1, "SessionStart", "s1")
	if f := h.claimFile(t, "w1"); f == nil || f["state"] != "held" {
		t.Fatalf("the start: %v", f)
	}

	h.configure(t, h.ts.URL, h.bob)
	h.hook(t, c1, "SessionEnd", "s1")
	h.configure(t, h.ts.URL, h.alice)
	ending("another hub user's credential")

	if err := os.WriteFile(keyPath, older, 0o600); err != nil {
		t.Fatal(err)
	}
	h.hook(t, c1, "SessionEnd", "s1")
	ending("an older key file")

	if err := os.WriteFile(keyPath, current, 0o600); err != nil {
		t.Fatal(err)
	}
	h.hook(t, c1, "SessionEnd", "s1")
	if f := h.claimFile(t, "w1"); f != nil {
		t.Fatalf("the release with the right credential and key: %v", f)
	}
	if out := h.ownerOK(t, "show", "w1"); !strings.Contains(out, "released") {
		t.Fatalf("the hub did not record the release: %s", out)
	}
}

// TestHubChannelNoBinding: a checkout without a hub name asks the hub
// channel nothing, and its hook output is as before.
func TestHubChannelNoBinding(t *testing.T) {
	h := newHubChannelWorld(t)
	c := t.TempDir()
	if out := h.hook(t, c, "SessionStart", "s1"); out != "" {
		t.Fatalf("%q", out)
	}
	if code, body := h.tool(t, "/v1/hub-channel/messages/find", map[string]any{"checkout": c, "session": "s1"}, nil); code != 409 || !strings.Contains(body, "bound to no hub name") {
		t.Fatalf("%d %s", code, body)
	}
	if l := h.w.log.String(); strings.Contains(l, "hub name claimed") || strings.Contains(l, "hub name not claimed") || h.requests.Load() != 0 {
		t.Fatalf("the service logged a hub call: %s", h.w.log.String())
	}
}

// TestHubChannelHubWithoutAnswer: a start whose claim the hub holds
// without an answer prints nothing and leaves the claim wanted; the next
// prompt completes it.
func TestHubChannelHubWithoutAnswer(t *testing.T) {
	var hang atomic.Bool
	h := newHubChannelWorldWrapped(t, func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if hang.Load() && strings.HasSuffix(r.URL.Path, "/claim") {
				// The server sees the client go only once the body is read.
				io.Copy(io.Discard, r.Body)
				<-r.Context().Done()
				return
			}
			next.ServeHTTP(w, r)
		})
	})
	h.adminOK(t, "register", "w1", "--owner", "Alice", "--client", "claude-code", "--role", "a worker")
	h.ownerOK(t, "key", "w1")
	c := t.TempDir()
	if _, err := h.bind(t, c, "hub:w1"); err != nil {
		t.Fatal(err)
	}
	// The start at the product's bound: the hub holds the claim until the
	// service gives up on it, however long the bound.
	h.ch.SetPointBound(hubchan.PointBound)
	hang.Store(true)
	if out := h.hook(t, c, "SessionStart", "s1"); out != "" {
		t.Fatalf("%q", out)
	}
	if f := h.claimFile(t, "w1"); f == nil || f["state"] != "wanted" {
		t.Fatalf("%v", f)
	}
	hang.Store(false)
	h.ch.SetPointBound(testPointBound)
	h.hook(t, c, "UserPromptSubmit", "s1")
	if f := h.claimFile(t, "w1"); f == nil || f["state"] != "held" {
		t.Fatalf("the prompt did not complete the claim: %v", f)
	}
}
