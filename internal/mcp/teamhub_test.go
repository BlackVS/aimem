package mcp

import (
	"encoding/json"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"aimem/internal/msgstore"
	"aimem/internal/server"
	"aimem/internal/store"
	"aimem/internal/teamsession"
)

// teamHome is a home's state root whose local service, with its hub
// channel faked, listens on the home's socket and records each path.
type teamHome struct {
	root string
	fake *hubChannelFake
	mu   sync.Mutex
	got  []string
}

func (h *teamHome) paths() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]string(nil), h.got...)
}

func newTeamHome(t *testing.T) *teamHome {
	t.Helper()
	root, err := os.MkdirTemp("", "r2") // a socket path within the platform's bound
	if err != nil {
		t.Fatal(err)
	}
	reg, err := store.NewRegistry(root)
	if err != nil {
		t.Fatal(err)
	}
	h := &teamHome{root: root, fake: &hubChannelFake{}}
	svc := server.New(reg, slog.New(slog.NewTextHandler(new(strings.Builder), nil))).WithHubChannel(h.fake)
	l, err := net.Listen("unix", filepath.Join(root, teamsession.SocketName))
	if err != nil {
		t.Fatal(err)
	}
	local := svc.LocalHandler()
	hs := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h.mu.Lock()
		h.got = append(h.got, r.URL.Path)
		h.mu.Unlock()
		local.ServeHTTP(w, r)
	})}
	go hs.Serve(l)
	t.Cleanup(func() { hs.Close(); svc.Close(); reg.Close(); os.RemoveAll(root) })
	return h
}

// member is the team server of a conversation in the checkout dir, with
// vars as its environment.
func (h *teamHome) member(t *testing.T, dir string, vars map[string]string) *srv {
	t.Helper()
	s := newTeamSrv(filepath.Join(h.root, "session.json"), h.root, "proj")
	s.getenv = func(k string) string { return vars[k] }
	s.setTeamHub(s.getenv)
	if s.teamHub != nil {
		if s.teamHub.dir != "." {
			t.Fatalf("the team server reads %q, not its working directory", s.teamHub.dir)
		}
		s.teamHub.dir = dir // the test's stand-in for the working directory
	}
	return s
}

func (h *teamHome) bindHub(t *testing.T, dir string) {
	t.Helper()
	if _, _, err := msgstore.SaveHubBinding(h.root, dir, msgstore.HubBinding{Hub: "h1", Base: "https://hub.example:8443",
		Name: "w1", KeyFile: filepath.Join(t.TempDir(), "w1.key"), Client: "claude-code"}); err != nil {
		t.Fatal(err)
	}
}

func initialized(t *testing.T, s *srv) bool {
	t.Helper()
	var out struct {
		Result map[string]any `json:"result"`
	}
	if err := json.Unmarshal(s.handle(t.Context(), []byte(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{}}`)), &out); err != nil {
		t.Fatal(err)
	}
	_, ok := out.Result["instructions"]
	return ok
}

// The team server's send and find (task R2; docs/MESSAGES.md, "A team
// conversation"), by the binding: only the home's hub name, through the
// home's service; never a local name.
func TestTeamServerMessages(t *testing.T) {
	const sess = "0190a1b2-c3d4-7e5f-8a9b-0c1d2e3f4a11"
	sendHub := map[string]any{"to": []string{"hub:w2"}, "subject": "hi", "text": "t", "idempotency_key": "k"}
	sendLocal := map[string]any{"to": []string{"local:w2"}, "subject": "hi", "text": "t", "idempotency_key": "k2"}
	for _, b := range []struct {
		label     string
		hub, name bool
	}{{"no binding", false, false}, {"a hub name", true, false}, {"a local name only", false, true}, {"both", true, true}} {
		t.Run(b.label, func(t *testing.T) {
			h := newTeamHome(t)
			dir := t.TempDir()
			vars := map[string]string{teamsession.StateDirVar: h.root, teamsession.SocketVar: filepath.Join(h.root, teamsession.SocketName),
				"CLAUDE_CODE_SESSION_ID": sess}
			if b.hub {
				h.bindHub(t, dir)
			}
			if b.name {
				vars[msgstore.NameEnv] = "arch"
				if _, _, err := msgstore.SaveBinding(h.root, dir, "arch", ""); err != nil {
					t.Fatal(err)
				}
			}
			s := h.member(t, dir, vars)
			l := listed(t, s)
			if l["send"] != b.hub || l["find"] != b.hub || initialized(t, s) != b.hub {
				t.Fatalf("listed send %v find %v, instructions %v; want %v", l["send"], l["find"], initialized(t, s), b.hub)
			}
			if !l["session_context"] {
				t.Fatal("the member's own tools are gone")
			}
			text, isErr := call(t, s, "send", sendHub)
			if !b.hub {
				if !isErr || !strings.Contains(text, "bound to no hub name") {
					t.Fatalf("send without a hub name: %v %s", isErr, text)
				}
				if p := h.paths(); len(p) != 0 {
					t.Fatalf("the service was called: %v", p)
				}
				return
			}
			if abs, _ := filepath.Abs(dir); isErr || !strings.Contains(text, "sent hub:c4#1") || h.fake.checkout != abs || h.fake.session != sess {
				t.Fatalf("send: %v %s; the service got %q %q", isErr, text, h.fake.checkout, h.fake.session)
			}
			if text, isErr := call(t, s, "send", sendLocal); !isErr || !strings.Contains(text, "reaches only the hub in a team conversation") {
				t.Fatalf("a local send: %v %s", isErr, text)
			}
			if text, isErr := call(t, s, "find", map[string]any{"status": "unread"}); isErr || !strings.Contains(text, "hub:c4#1") || strings.Contains(text, "on this machine") {
				t.Fatalf("find: %v %s", isErr, text)
			}
			if text, isErr := call(t, s, "find", map[string]any{"message": "c4#1"}); !isErr || !strings.Contains(text, "reaches only the hub") {
				t.Fatalf("a local find: %v %s", isErr, text)
			}
			if text, isErr := call(t, s, "find", map[string]any{"names": true}); isErr || !strings.Contains(text, "hub:w2") || strings.Contains(text, "on this machine") || h.fake.directories != 1 {
				t.Fatalf("the names: %v %s", isErr, text)
			}
			for _, p := range h.paths() {
				if !strings.HasPrefix(p, "/v1/hub-channel/") {
					t.Fatalf("a team conversation called the local route %s", p)
				}
			}
		})
	}
}

// The team server reaches only the home's service (the architect's
// addition 3), and reads its own directory (addition 2).
func TestTeamServerReachesOnlyTheHomesService(t *testing.T) {
	h, other := newTeamHome(t), newTeamHome(t)
	dir := t.TempDir()
	h.bindHub(t, dir)
	other.bindHub(t, dir)
	for label, c := range map[string]struct {
		vars map[string]string
		want string
	}{
		"AIMEM_STATE_DIR unset":       {map[string]string{teamsession.SocketVar: filepath.Join(other.root, teamsession.SocketName)}, "AIMEM_STATE_DIR"},
		"AIMEM_SOCKET another socket": {map[string]string{teamsession.StateDirVar: h.root, teamsession.SocketVar: filepath.Join(other.root, teamsession.SocketName)}, "AIMEM_SOCKET"},
	} {
		t.Run(label, func(t *testing.T) {
			s := h.member(t, dir, c.vars)
			if l := listed(t, s); l["send"] || l["find"] || initialized(t, s) {
				t.Fatal("send or find listed without the home's service")
			}
			text, isErr := call(t, s, "send", map[string]any{"to": []string{"hub:w2"}, "subject": "hi", "text": "t", "idempotency_key": "k"})
			if !isErr || !strings.Contains(text, c.want) {
				t.Fatalf("send: %v %s", isErr, text)
			}
			if len(h.paths()) != 0 || len(other.paths()) != 0 {
				t.Fatalf("a service was called: home %v, other %v", h.paths(), other.paths())
			}
		})
	}
	t.Run("the server's directory is not the bound one", func(t *testing.T) {
		vars := map[string]string{teamsession.StateDirVar: h.root}
		s := h.member(t, t.TempDir(), vars)
		if l := listed(t, s); l["send"] || l["find"] || initialized(t, s) {
			t.Fatal("send or find listed for a directory with no binding")
		}
	})
}
