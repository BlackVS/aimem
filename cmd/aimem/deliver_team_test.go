package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"aimem/internal/msgstore"
	"aimem/internal/teamsession"
)

// A team conversation's delivery (task R2; docs/MESSAGES.md, "A team
// conversation"): only the hub channel, only the home's hub name. The table
// is the binding by the point; every call the hook makes is recorded, so a
// cell that must call nothing proves it.
func TestDeliverInATeamConversation(t *testing.T) {
	const hubText = "HUB"
	bindings := []struct {
		label     string
		hub, name bool // a hub binding; a local binding (and AIMEM_NAME)
	}{
		{"no binding", false, false},
		{"a hub name", true, false},
		{"a local name only", false, true},
		{"both", true, true},
	}
	points := []struct {
		label, input string
		route        string // the hub point asked; "" none
		out          string // "context", "block" or ""
	}{
		{"SessionStart", `{"hook_event_name":"SessionStart","session_id":"S"}`, "start", "context"},
		{"UserPromptSubmit", `{"hook_event_name":"UserPromptSubmit","session_id":"S","aimem_point":"context"}`, "prompt", "context"},
		{"Stop with a reply owed", `{"hook_event_name":"Stop","session_id":"S"}`, "stop", "block"},
		{"Stop already refused once", `{"hook_event_name":"Stop","session_id":"S","stop_hook_active":true}`, "", ""},
		{"SessionEnd", `{"hook_event_name":"SessionEnd","session_id":"S"}`, "end", ""},
	}
	for _, b := range bindings {
		for _, p := range points {
			t.Run(b.label+"/"+p.label, func(t *testing.T) {
				root, dir := t.TempDir(), t.TempDir()
				if b.hub {
					bindTestHub(t, root, dir)
				}
				if b.name {
					writeKey(t, msgstore.DefaultKeyFile(root, "arch"), "k")
					if _, _, err := msgstore.SaveBinding(root, dir, "arch", ""); err != nil {
						t.Fatal(err)
					}
				}
				var mu sync.Mutex
				var routes []string
				call := func(method, path string, body any) (int, []byte, error) {
					mu.Lock()
					routes = append(routes, path)
					mu.Unlock()
					if strings.HasPrefix(path, "/v1/hub-channel/points/") {
						out, _ := json.Marshal(msgstore.HubPointAnswer{Text: hubText, Refuse: true})
						return 200, out, nil
					}
					out, _ := json.Marshal(map[string]any{"text": "LOCAL", "refuse": true})
					return 200, out, nil
				}
				getenv := func(k string) string {
					switch k {
					case msgstore.NameEnv:
						if b.name {
							return "arch"
						}
					case "CLAUDE_PROJECT_DIR":
						return dir
					}
					return ""
				}
				var out bytes.Buffer
				env := deliverEnv{call: call, root: root, dir: dir, getenv: getenv, team: true,
					in: strings.NewReader(p.input), out: &out, deadline: time.Now().Add(time.Minute),
					releaseBy: time.Now().Add(time.Minute), host: func() string { return "claude" }}
				if err := runDeliver(env); err != nil {
					t.Fatal(err)
				}
				mu.Lock()
				defer mu.Unlock()
				for _, r := range routes {
					if !strings.HasPrefix(r, "/v1/hub-channel/points/") {
						t.Fatalf("a team conversation called %s (all: %v)", r, routes)
					}
				}
				route, want := p.route, p.out
				if !b.hub {
					route, want = "", ""
				}
				if route == "" && len(routes) != 0 || route != "" && (len(routes) != 1 || routes[0] != "/v1/hub-channel/points/"+route) {
					t.Fatalf("the calls: %v, want the hub point %q", routes, route)
				}
				got := out.String()
				switch want {
				case "":
					if got != "" {
						t.Fatalf("printed %s", got)
					}
				case "block":
					var o struct{ Decision, Reason string }
					if json.Unmarshal(out.Bytes(), &o) != nil || o.Decision != "block" || o.Reason != hubText {
						t.Fatalf("the stop: %s", got)
					}
				case "context":
					var o struct {
						H struct {
							AdditionalContext string `json:"additionalContext"`
						} `json:"hookSpecificOutput"`
					}
					if json.Unmarshal(out.Bytes(), &o) != nil || o.H.AdditionalContext != hubText {
						t.Fatalf("the context: %s", got)
					}
				}
				if strings.Contains(got, "LOCAL") {
					t.Fatal("the local delivery reached a team conversation")
				}
			})
		}
	}
}

// unixListener serves h on a Unix socket at path and records each request's
// path.
func unixListener(t *testing.T, path string, h http.HandlerFunc) *[]string {
	t.Helper()
	l, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	got := &[]string{}
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		*got = append(*got, r.URL.Path)
		mu.Unlock()
		h(w, r)
	})}
	go srv.Serve(l)
	t.Cleanup(func() { srv.Close() })
	return got
}

// shortDir is a directory whose socket path fits the platform's bound.
func shortDir(t *testing.T) string {
	t.Helper()
	d, err := os.MkdirTemp("", "r2")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(d) })
	return d
}

// teamDeliverEnv reaches the home's local service only (the architect's
// addition 3): the home's socket gets the point; with AIMEM_STATE_DIR
// unset, or AIMEM_SOCKET naming another socket, no service is called.
func TestTeamDeliveryReachesOnlyTheHomesService(t *testing.T) {
	home, other := shortDir(t), shortDir(t)
	answer := func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(msgstore.HubPointAnswer{Text: "HUB"})
	}
	homeGot := unixListener(t, filepath.Join(home, teamsession.SocketName), answer)
	otherGot := unixListener(t, filepath.Join(other, teamsession.SocketName), answer)
	dir := t.TempDir()
	bindTestHub(t, home, dir)
	run := func(vars map[string]string) (string, bool) {
		getenv := func(k string) string {
			if k == "CLAUDE_PROJECT_DIR" {
				return dir
			}
			return vars[k]
		}
		var out bytes.Buffer
		env, ok := teamDeliverEnv(deliverEnv{dir: dir, getenv: getenv,
			in: strings.NewReader(`{"hook_event_name":"UserPromptSubmit","session_id":"S"}`), out: &out,
			deadline: time.Now().Add(time.Minute)})
		if !ok {
			return "", false
		}
		if err := runDeliver(env); err != nil {
			t.Fatal(err)
		}
		return out.String(), true
	}
	if out, ok := run(map[string]string{teamsession.StateDirVar: home, teamsession.SocketVar: filepath.Join(home, teamsession.SocketName)}); !ok || !strings.Contains(out, "HUB") {
		t.Fatalf("the home's service: %v %q", ok, out)
	}
	if len(*homeGot) != 1 || (*homeGot)[0] != "/v1/hub-channel/points/prompt" {
		t.Fatalf("the home's service got %v", *homeGot)
	}
	for label, vars := range map[string]map[string]string{
		"AIMEM_STATE_DIR unset":       {teamsession.SocketVar: filepath.Join(other, teamsession.SocketName)},
		"AIMEM_SOCKET another socket": {teamsession.StateDirVar: home, teamsession.SocketVar: filepath.Join(other, teamsession.SocketName)},
	} {
		if out, ok := run(vars); ok || out != "" {
			t.Fatalf("%s: delivered %v %q", label, ok, out)
		}
	}
	if len(*otherGot) != 0 || len(*homeGot) != 1 {
		t.Fatalf("a refused team delivery reached a service: home %v, other %v", *homeGot, *otherGot)
	}
}

// The waiters still exit in a team conversation, also with the home's hub
// name bound (task R2, criterion 4): the once-waiter answers unsupported
// and asks no service, and the waiter returns before it reads its input.
func TestWaitersStayOffInATeamConversation(t *testing.T) {
	home, dir := shortDir(t), t.TempDir()
	bindTestHub(t, home, dir)
	t.Setenv(teamsession.EnvVar, filepath.Join(home, "session.json"))
	t.Setenv(teamsession.StateDirVar, home)
	waited := false
	word, _ := runWaiterOnce(onceEnv{
		wait: func(context.Context, any) (int, []byte, error) { waited = true; return 200, []byte(`{}`), nil },
		root: home, getenv: os.Getenv, in: strings.NewReader(`{"session_id":"0190a1b2-c3d4-7e5f-8a9b-0c1d2e3f4a01","cwd":` + strconvQuote(dir) + `}` + "\n"), ask: 1,
	})
	if word != onceUnsupported || waited {
		t.Fatalf("the once-waiter in a team conversation: %q, asked the service %v", word, waited)
	}
	if err := waiterCmd(nil); err != nil {
		t.Fatalf("the waiter in a team conversation: %v", err)
	}
}

func strconvQuote(s string) string { b, _ := json.Marshal(s); return string(b) }

// deliverCmd's choice by AIMEM_TEAM_SESSION: set, without the home's state
// root, it calls no service, not even the one AIMEM_SOCKET names; empty,
// it is no team conversation and the hook's input is read as usual.
func TestDeliverCmdTeamBranch(t *testing.T) {
	other := shortDir(t)
	got := unixListener(t, filepath.Join(other, teamsession.SocketName), func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{}`))
	})
	t.Setenv(teamsession.StateDirVar, "")
	t.Setenv(teamsession.SocketVar, filepath.Join(other, teamsession.SocketName))
	t.Setenv(teamsession.EnvVar, filepath.Join(other, "session.json"))
	if !teamsession.Active() {
		t.Fatal("a set AIMEM_TEAM_SESSION is no team conversation")
	}
	if err := deliverCmd(nil); err != nil || len(*got) != 0 {
		t.Fatalf("a team conversation without the home's root: %v, the service got %v", err, *got)
	}
	t.Setenv(teamsession.EnvVar, "")
	if teamsession.Active() {
		t.Fatal("an empty AIMEM_TEAM_SESSION is a team conversation")
	}
}

// bindTestHub binds dir to hub:w1 under root, with a key path the platform
// counts as absolute, and fails unless the binding then resolves: a cell of
// a bound hub name must not pass on a binding that does not load.
func bindTestHub(t *testing.T, root, dir string) {
	t.Helper()
	key := filepath.Join(t.TempDir(), "w1.key")
	if _, _, err := msgstore.SaveHubBinding(root, dir, msgstore.HubBinding{Hub: "h", Base: "https://hub.test", Name: "w1", KeyFile: key, Client: "claude-code"}); err != nil {
		t.Fatal(err)
	}
	if b, err := msgstore.FindHubBinding(root, dir); err != nil || b == nil || b.Name != "w1" {
		t.Fatalf("the binding does not resolve: %+v %v", b, err)
	}
}
