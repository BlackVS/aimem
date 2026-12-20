package main

import (
	"bytes"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"aimem/internal/adapter"
	"aimem/internal/hubchan"
	"aimem/internal/msgstore"
	"aimem/internal/server"
	"aimem/internal/store"
	"aimem/internal/teamsession"
)

// realHome is a home's state root whose local service runs the real hub
// channel on the home's socket, with the hub entry h1 at the address hub.
type realHome struct {
	root, dir, keyFile string
}

const (
	hubA = "https://hub-a.example:8443"
	hubB = "https://hub-b.example:8443"
)

func newRealHome(t *testing.T) *realHome {
	t.Helper()
	root := shortDir(t)
	h := &realHome{root: root, dir: t.TempDir(), keyFile: filepath.Join(t.TempDir(), "w1-secret.key")}
	if err := adapter.SaveHubs(root, map[string]*adapter.HubConfig{"h1": {URL: hubA, TaskToken: "aimem-task-token-for-the-test"}}, "h1"); err != nil {
		t.Fatal(err)
	}
	b, _, err := msgstore.SaveHubBinding(root, h.dir, msgstore.HubBinding{Hub: "h1", Base: msgstore.HubBase(hubA), Name: "w1", KeyFile: h.keyFile, Client: "claude-code"})
	if err != nil || b == nil {
		t.Fatalf("the binding: %+v %v", b, err)
	}
	if got, err := msgstore.FindHubBinding(root, h.dir); err != nil || got == nil || got.Name != "w1" {
		t.Fatalf("the binding does not resolve: %+v %v", got, err)
	}
	reg, err := store.NewRegistry(root)
	if err != nil {
		t.Fatal(err)
	}
	svc := server.New(reg, slog.New(slog.NewTextHandler(new(strings.Builder), nil))).WithHubChannel(hubchan.New(root, nil))
	l, err := net.Listen("unix", filepath.Join(root, teamsession.SocketName))
	if err != nil {
		t.Fatal(err)
	}
	hs := &http.Server{Handler: svc.LocalHandler()}
	go hs.Serve(l)
	t.Cleanup(func() { hs.Close(); svc.Close(); reg.Close() })
	return h
}

func (h *realHome) point(t *testing.T, input string) string {
	t.Helper()
	getenv := func(k string) string {
		switch k {
		case teamsession.StateDirVar:
			return h.root
		case "CLAUDE_PROJECT_DIR":
			return h.dir
		}
		return ""
	}
	var out bytes.Buffer
	env, ok := teamDeliverEnv(deliverEnv{dir: h.dir, getenv: getenv, in: strings.NewReader(input), out: &out,
		deadline: time.Now().Add(20 * time.Second), releaseBy: time.Now().Add(20 * time.Second)})
	if !ok {
		t.Fatal("no team delivery for the home")
	}
	if err := runDeliver(env); err != nil {
		t.Fatal(err)
	}
	return out.String()
}

// breakBinding makes the home's binding unusable as cell names it: "read
// error" (a file that does not parse) or "moved" (the hub entry now names
// another address, the checkout not bound again).
func (h *realHome) breakBinding(t *testing.T, cell string) {
	t.Helper()
	switch cell {
	case "moved":
		if err := adapter.SaveHubs(h.root, map[string]*adapter.HubConfig{"h1": {URL: hubB, TaskToken: "aimem-task-token-for-the-test"}}, "h1"); err != nil {
			t.Fatal(err)
		}
	case "read error":
		c, err := msgstore.Canonical(h.dir)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(msgstore.HubBindingPath(h.root, c), []byte(`{"not json`), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

// noBindingContent fails when out repeats the binding's content, the key's
// path, the token or a hub's address.
func (h *realHome) noBindingContent(t *testing.T, where, out string) {
	t.Helper()
	for _, s := range []string{h.keyFile, filepath.Base(h.keyFile), filepath.ToSlash(h.keyFile), "aimem-task-token-for-the-test",
		"hub-a.example", "hub-b.example", `{"not json`, h.root, filepath.ToSlash(h.root)} {
		if strings.Contains(out, s) {
			t.Fatalf("%s repeats %q: %s", where, s, out)
		}
	}
}

// A team conversation's hook with a binding it cannot use (task R2, the
// external review's first return; the scope owner's disposition): through
// the real hub channel, the start prints the channel's line with the cause
// and the command that binds again, and nothing else is delivered.
func TestTeamDeliveryWithAnUnusableBinding(t *testing.T) {
	for cell, cause := range map[string]string{
		"read error": "this checkout's hub name binding cannot be read: bind it again with `aimem names bind hub:NAME`",
		"moved":      "the bound hub's entry now names another address: bind the checkout again with `aimem names bind hub:NAME`",
	} {
		t.Run(cell, func(t *testing.T) {
			h := newRealHome(t)
			h.breakBinding(t, cell)
			const s = "0190a1b2-c3d4-7e5f-8a9b-0c1d2e3f4a21"
			start := h.point(t, `{"hook_event_name":"SessionStart","session_id":"`+s+`"}`)
			if !strings.Contains(start, "aimem: this session gets no messages through the hub: "+cause+".") {
				t.Fatalf("the start: %s", start)
			}
			h.noBindingContent(t, "the start", start)
			for _, in := range []string{
				`{"hook_event_name":"UserPromptSubmit","session_id":"` + s + `"}`,
				`{"hook_event_name":"Stop","session_id":"` + s + `"}`,
			} {
				if out := h.point(t, in); out != "" {
					t.Fatalf("%s printed %s", in, out)
				}
			}
		})
	}
}
