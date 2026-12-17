package main

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"aimem/internal/msgstore"
	"aimem/internal/procid"
)

// TestDeliverHookWithTheHub: the hook asks the hub channel after the local
// delivery, with the local text's size, and puts the hub's text after the
// local one; the claim's line comes last and never at the end of a turn,
// while the hub's text there refuses the stop (comment 921, S3; comment
// 922, note 2).
func TestDeliverHookWithTheHub(t *testing.T) {
	root, dir := t.TempDir(), t.TempDir()
	writeKey(t, msgstore.DefaultKeyFile(root, "b"), "k")
	if _, _, err := msgstore.SaveHubBinding(root, dir, msgstore.HubBinding{Hub: "h", Base: "https://hub.test", Name: "w1", KeyFile: "/k", Client: "claude-code"}); err != nil {
		t.Fatal(err)
	}
	getenv := func(k string) string {
		if k == msgstore.NameEnv {
			return "b"
		}
		return ""
	}
	const local = "aimem: messages from other agents on this machine.\n| é local"
	cases := []struct {
		label     string
		input     string
		local     string
		hub       msgstore.HubPointAnswer
		wantPoint string
		wantOut   string // additionalContext, or the stop's reason
		block     bool
	}{
		{"a prompt: local, hub, line", `{"hook_event_name":"UserPromptSubmit","session_id":"S","aimem_point":"context"}`, local,
			msgstore.HubPointAnswer{Text: "HUB", Line: "LINE"}, "prompt", local + "\n\nHUB\n\nLINE", false},
		{"a start with the hub only", `{"hook_event_name":"SessionStart","session_id":"S"}`, "",
			msgstore.HubPointAnswer{Text: "HUB"}, "start", "HUB", false},
		{"a stop: the hub's text refuses it", `{"hook_event_name":"Stop","session_id":"S"}`, "",
			msgstore.HubPointAnswer{Text: "HUB", Refuse: true, Line: "LINE"}, "stop", "HUB", true},
		{"a stop: both refuse it", `{"hook_event_name":"Stop","session_id":"S"}`, local,
			msgstore.HubPointAnswer{Text: "HUB", Refuse: true}, "stop", local + "\n\nHUB", true},
		{"a stop: a claim's line alone refuses nothing", `{"hook_event_name":"Stop","session_id":"S"}`, "",
			msgstore.HubPointAnswer{Line: "LINE"}, "stop", "", false},
	}
	for _, c := range cases {
		t.Run(c.label, func(t *testing.T) {
			var asked map[string]any
			order := []string{}
			call := func(method, path string, body any) (int, []byte, error) {
				order = append(order, path)
				if strings.HasPrefix(path, "/v1/hub-channel/points/") {
					raw, _ := json.Marshal(body)
					json.Unmarshal(raw, &asked)
					out, _ := json.Marshal(c.hub)
					return 200, out, nil
				}
				if path == "/v1/messages/deliver" {
					out, _ := json.Marshal(map[string]any{"text": c.local, "refuse": c.local != ""})
					return 200, out, nil
				}
				return 200, []byte(`{}`), nil
			}
			var out bytes.Buffer
			env := deliverEnv{call: call, root: root, dir: dir, getenv: getenv,
				in: strings.NewReader(c.input), out: &out, deadline: time.Now().Add(time.Minute)}
			if err := runDeliver(env); err != nil {
				t.Fatal(err)
			}
			hubAt := -1
			for i, p := range order {
				if p == "/v1/hub-channel/points/"+c.wantPoint {
					hubAt = i
				}
			}
			if hubAt < 0 || hubAt < len(order)-1 && order[len(order)-1] == "/v1/messages/deliver" {
				t.Fatalf("the hub channel was not asked after the local delivery: %v", order)
			}
			if c.local != "" && (asked["before_runes"] != float64(utf8.RuneCountInString(c.local)) || asked["before_bytes"] != float64(len(c.local))) {
				t.Fatalf("the size before: %v", asked)
			}
			if c.local == "" && (asked["before_runes"] != nil || asked["before_bytes"] != nil) {
				t.Fatalf("a size before with no local text: %v", asked)
			}
			if strings.Contains(c.input, "aimem_point") && asked["turn"] != "context" {
				t.Fatalf("the turn: %v", asked)
			}
			got := ""
			if out.Len() > 0 {
				var o struct {
					Decision string `json:"decision"`
					Reason   string `json:"reason"`
					Hook     struct {
						Context string `json:"additionalContext"`
					} `json:"hookSpecificOutput"`
				}
				json.Unmarshal(out.Bytes(), &o)
				if (o.Decision == "block") != c.block {
					t.Fatalf("the decision: %s", out.String())
				}
				got = o.Reason + o.Hook.Context
			}
			if got != c.wantOut {
				t.Fatalf("the output: %q, want %q", got, c.wantOut)
			}
		})
	}
	t.Run("a stop already refused once asks nothing", func(t *testing.T) {
		asked := false
		call := func(method, path string, body any) (int, []byte, error) {
			if strings.HasPrefix(path, "/v1/hub-channel/points/") {
				asked = true
			}
			return 200, []byte(`{}`), nil
		}
		env := deliverEnv{call: call, root: root, dir: dir, getenv: getenv,
			in: strings.NewReader(`{"hook_event_name":"Stop","session_id":"S","stop_hook_active":true}`), out: &bytes.Buffer{}, deadline: time.Now().Add(time.Minute)}
		runDeliver(env)
		if asked {
			t.Fatal("a stop with stop_hook_active asked the hub channel")
		}
	})
}

// The hook sends the client's process at every point of a checkout with a
// hub binding (return 3 of #504): a later point may do what a start that
// did not arrive does, and the file it writes then names the process.
func TestDeliverHookSendsTheProcessAtEveryPoint(t *testing.T) {
	root, dir := t.TempDir(), t.TempDir()
	if _, _, err := msgstore.SaveHubBinding(root, dir, msgstore.HubBinding{Hub: "h", Base: "https://hub.test", Name: "w1", KeyFile: "/k", Client: "claude-code"}); err != nil {
		t.Fatal(err)
	}
	for _, event := range []string{"SessionStart", "UserPromptSubmit", "Stop"} {
		var asked map[string]any
		call := func(method, path string, body any) (int, []byte, error) {
			if strings.HasPrefix(path, "/v1/hub-channel/points/") {
				raw, _ := json.Marshal(body)
				json.Unmarshal(raw, &asked)
			}
			return 200, []byte(`{}`), nil
		}
		env := deliverEnv{call: call, root: root, dir: dir, getenv: func(string) string { return "" },
			client: func() (procid.Process, bool) { return procid.Process{PID: 4242}, true },
			in:     strings.NewReader(`{"hook_event_name":"` + event + `","session_id":"S"}`), out: &bytes.Buffer{}, deadline: time.Now().Add(time.Minute)}
		if err := runDeliver(env); err != nil {
			t.Fatal(err)
		}
		if asked["pid"] != float64(4242) {
			t.Fatalf("%s: the ask %v", event, asked)
		}
	}
}
