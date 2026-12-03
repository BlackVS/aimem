package main

import (
	"bytes"
	"fmt"
	"net/http"
	"strings"
	"testing"
)

// conv runs one conversations command in the world's surroundings.
func (w *namesWorld) conv(args ...string) (string, error) {
	var out bytes.Buffer
	err := runConversations(args, namesEnv{call: namesSocket, root: w.root, dir: w.checkout, getenv: func(k string) string { return w.env[k] }, out: &out})
	fmt.Fprintf(&w.transcript, "$ aimem conversations %s\n%s", strings.Join(args, " "), out.String())
	if err != nil {
		fmt.Fprintf(&w.transcript, "error: %v\n", err)
	}
	return out.String(), err
}

// agent registers and claims name for session s-NAME.
func (w *namesWorld) agent(name string) {
	w.t.Helper()
	w.ok("register", name, "--client", "claude-code", "--role", "test "+name)
	w.ok("claim", name, "--session", "s-"+name)
}

// send is an agent's send through the socket, as the MCP tool makes it.
func (w *namesWorld) send(from string, req map[string]any) (int, string) {
	w.t.Helper()
	req["name"], req["session"] = from, "s-"+from
	code, data, err := namesSocket(http.MethodPost, "/v1/messages", req)
	if err != nil {
		w.t.Fatal(err)
	}
	return code, string(data)
}

// TestConversationsScenarios runs every documented path of the
// conversations commands against a real local service with no hub.
func TestConversationsScenarios(t *testing.T) {
	w := newNamesWorld(t)
	if out, err := w.conv("list"); err != nil || !strings.Contains(out, "no conversations yet") {
		t.Fatalf("empty list: %q %v", out, err)
	}
	for _, n := range []string{"arch", "worker", "reviewer"} {
		w.agent(n)
	}
	if code, body := w.send("arch", map[string]any{"to": []string{"worker"}, "subject": "take part 1b-1", "text": "the secret plan text", "idempotency_key": "a1"}); code != 200 {
		t.Fatalf("send: %d %s", code, body)
	}
	if code, body := w.send("worker", map[string]any{"conversation": "local:c1", "reply_to": 1, "subject": "taken", "text": "on it", "idempotency_key": "w1"}); code != 200 {
		t.Fatalf("reply: %d %s", code, body)
	}
	out, err := w.conv("list")
	if err != nil || !strings.Contains(out, "local:c1") || !strings.Contains(out, "local:arch, local:worker") {
		t.Fatalf("list:\n%s %v", out, err)
	}
	out, err = w.conv("show", "local:c1")
	if err != nil || !strings.Contains(out, "#1") || !strings.Contains(out, "take part 1b-1") || !strings.Contains(out, "local:worker replied") ||
		!strings.Contains(out, "#2") || !strings.Contains(out, "reply to #1") {
		t.Fatalf("show:\n%s %v", out, err)
	}
	if out, err = w.conv("add", "c1", "local:reviewer"); err != nil || !strings.Contains(out, "added local:reviewer to local:c1; it reads from the next message") {
		t.Fatalf("add: %q %v", out, err)
	}
	if code, body := w.send("reviewer", map[string]any{"conversation": "local:c1", "to": []string{"all"}, "subject": "joined", "text": "t", "idempotency_key": "r1"}); code != 200 || !strings.Contains(body, `"seq":3`) {
		t.Fatalf("a joiner's send: %d %s", code, body)
	}
	if out, err = w.conv("remove", "local:c1", "worker"); err != nil || !strings.Contains(out, "removed local:worker from local:c1") {
		t.Fatalf("remove: %q %v", out, err)
	}
	if code, body := w.send("worker", map[string]any{"conversation": "local:c1", "to": []string{"arch"}, "subject": "x", "text": "t", "idempotency_key": "w2"}); code != 403 || !strings.Contains(body, "not a participant") {
		t.Fatalf("a removed name's send: %d %s", code, body)
	}
	out, _ = w.conv("show", "c1")
	for _, want := range []string{"added   local:reviewer by operator (from #3)", "removed local:worker by operator"} {
		if !strings.Contains(out, want) {
			t.Errorf("show lacks %q:\n%s", want, out)
		}
	}
	if out, err = w.conv("add", "c1", "arch", "--with-history"); err == nil || !strings.Contains(err.Error(), "already a participant") {
		t.Fatalf("a second admission: %q %v", out, err)
	}
	for _, c := range [][]string{{"show", "local:c9"}, {"show", "arch"}, {"add", "c1", "ghost"}, {"remove", "c1", "ghost"}, {"bogus"}} {
		if _, err := w.conv(c...); err == nil {
			t.Errorf("conversations %v succeeded", c)
		}
	}
	// No command prints a message's text or a key; the log has no text either.
	for _, secret := range []string{"the secret plan text", w.key("arch"), w.key("worker")} {
		if strings.Contains(w.transcript.String(), secret) || strings.Contains(w.log.String(), secret) {
			t.Fatalf("%q in the output or the log", secret[:8])
		}
	}
}
