package mcp

import (
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"aimem/internal/adapter"
	"aimem/internal/hubchan"
	"aimem/internal/msgstore"
	"aimem/internal/server"
	"aimem/internal/store"
	"aimem/internal/teamsession"
)

const (
	realHubA  = "https://hub-a.example:8443"
	realHubB  = "https://hub-b.example:8443"
	realToken = "aimem-task-token-for-the-test"
)

// newRealTeamHome is newTeamHome with the real hub channel, the hub entry
// h1 at realHubA, and dir bound to hub:w1 with a key under keyFile.
func newRealTeamHome(t *testing.T) (h *teamHome, dir, keyFile string) {
	t.Helper()
	root, err := os.MkdirTemp("", "r2")
	if err != nil {
		t.Fatal(err)
	}
	dir, keyFile = t.TempDir(), filepath.Join(t.TempDir(), "w1-secret.key")
	if err := adapter.SaveHubs(root, map[string]*adapter.HubConfig{"h1": {URL: realHubA, TaskToken: realToken}}, "h1"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := msgstore.SaveHubBinding(root, dir, msgstore.HubBinding{Hub: "h1", Base: msgstore.HubBase(realHubA), Name: "w1", KeyFile: keyFile, Client: "claude-code"}); err != nil {
		t.Fatal(err)
	}
	if b, err := msgstore.FindHubBinding(root, dir); err != nil || b == nil || b.Name != "w1" {
		t.Fatalf("the binding does not resolve: %+v %v", b, err)
	}
	reg, err := store.NewRegistry(root)
	if err != nil {
		t.Fatal(err)
	}
	h = &teamHome{root: root}
	svc := server.New(reg, slog.New(slog.NewTextHandler(new(strings.Builder), nil))).WithHubChannel(hubchan.New(root, nil))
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
	return h, dir, keyFile
}

// The team server with a binding it cannot use (task R2, the external
// review's first return; the scope owner's disposition), through the real
// hub channel. A binding that cannot be read lists neither tool and sends no
// instructions; a call refuses with the cause. A moved hub's binding reads,
// so the tools are listed and the instructions sent; after the start, where
// the service refused the claim, a call refuses with that cause. Nothing
// reaches either hub, and no answer repeats the binding's content, the
// key's path, the token or a hub's address.
func TestTeamServerWithAnUnusableBinding(t *testing.T) {
	const sess = "0190a1b2-c3d4-7e5f-8a9b-0c1d2e3f4a31"
	for cell, c := range map[string]struct {
		listed bool
		cause  string
	}{
		"read error": {false, "the hub name binding of "},
		"moved":      {true, "the bound hub's entry now names another address"},
	} {
		t.Run(cell, func(t *testing.T) {
			h, dir, keyFile := newRealTeamHome(t)
			switch cell {
			case "moved":
				if err := adapter.SaveHubs(h.root, map[string]*adapter.HubConfig{"h1": {URL: realHubB, TaskToken: realToken}}, "h1"); err != nil {
					t.Fatal(err)
				}
			case "read error":
				cdir, err := msgstore.Canonical(dir)
				if err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(msgstore.HubBindingPath(h.root, cdir), []byte(`{"not json`), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			s := h.member(t, dir, map[string]string{teamsession.StateDirVar: h.root, "CLAUDE_CODE_SESSION_ID": sess})
			// The hook's start, through the real point handler.
			abs, _ := filepath.Abs(dir)
			var start msgstore.HubPointAnswer
			if err := s.post("/v1/hub-channel/points/start", map[string]any{"checkout": abs, "session": sess}, &start); err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(start.Line, "bind") || start.Text != "" {
				t.Fatalf("the start: %+v", start)
			}
			l := listed(t, s)
			if l["send"] != c.listed || l["find"] != c.listed || initialized(t, s) != c.listed {
				t.Fatalf("listed send %v find %v, instructions %v; want %v", l["send"], l["find"], initialized(t, s), c.listed)
			}
			answers := []string{start.Line}
			for _, tc := range []struct {
				tool string
				args map[string]any
			}{
				{"send", map[string]any{"to": []string{"hub:w2"}, "subject": "hi", "text": "t", "idempotency_key": "k"}},
				{"find", map[string]any{"status": "unread"}},
				{"find", map[string]any{"names": true}},
			} {
				text, isErr := call(t, s, tc.tool, tc.args)
				if !isErr || !strings.Contains(text, c.cause) || !strings.Contains(text, "aimem names bind hub:NAME") {
					t.Fatalf("%s %v: %v %s", tc.tool, tc.args, isErr, text)
				}
				answers = append(answers, text)
			}
			for _, a := range answers {
				for _, secret := range []string{keyFile, filepath.Base(keyFile), filepath.ToSlash(keyFile), realToken, "hub-a.example", "hub-b.example", `{"not json`} {
					if strings.Contains(a, secret) {
						t.Fatalf("an answer repeats %q: %s", secret, a)
					}
				}
			}
			for _, p := range h.paths() {
				if !strings.HasPrefix(p, "/v1/hub-channel/") {
					t.Fatalf("a team conversation called %s", p)
				}
			}
		})
	}
}
