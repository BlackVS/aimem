package msgstore

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"aimem/internal/privatefile"
)

func env(m map[string]string) func(string) string { return func(k string) string { return m[k] } }

func TestSessionPerClient(t *testing.T) {
	e := env(map[string]string{"CLAUDE_CODE_SESSION_ID": "cc-1"})
	meta := map[string]any{"ai.opencode/sessionID": "oc-1"}
	if got := Session("claude-code", e, meta); got != "cc-1" {
		t.Errorf("claude-code session = %q", got)
	}
	if got := Session("opencode", e, meta); got != "oc-1" {
		t.Errorf("opencode session = %q", got)
	}
	// A client nobody registers holds no session.
	if got := Session("", e, meta); got != "" {
		t.Errorf("no client: session = %q, want none", got)
	}
	// Claude Code and OpenCode ignore Codex's keys.
	cx := map[string]any{"sessionId": "cx-1", "ai.opencode/sessionID": "oc-1"}
	if got := Session("claude-code", e, cx); got != "cc-1" {
		t.Errorf("claude-code with Codex's key = %q", got)
	}
	if got := Session("opencode", e, cx); got != "oc-1" {
		t.Errorf("opencode with Codex's key = %q", got)
	}
	if got := Session("claude-code", env(nil), nil); got != "" {
		t.Errorf("claude-code without the variable = %q", got)
	}
}

// Codex's rows of the session-source table: only the top-level
// _meta["sessionId"] is read.
func TestSessionCodex(t *testing.T) {
	nested := map[string]any{"session_id": "cx-nested", "thread_id": "cx-nested"}
	cases := []struct {
		name string
		env  map[string]string
		meta map[string]any
		want string
	}{
		{"sessionId, a string", nil, map[string]any{"sessionId": "cx-1", "threadId": "cx-1", "x-codex-turn-metadata": nested}, "cx-1"},
		{"no _meta", nil, nil, ""},
		{"_meta without the key", nil, map[string]any{"callId": "c1"}, ""},
		{"sessionId empty", nil, map[string]any{"sessionId": ""}, ""},
		{"sessionId not a string", nil, map[string]any{"sessionId": 42}, ""},
		{"sessionId an object", nil, map[string]any{"sessionId": map[string]any{"id": "cx-1"}}, ""},
		{"only threadId", nil, map[string]any{"threadId": "cx-1"}, ""},
		{"only the nested object", nil, map[string]any{"x-codex-turn-metadata": nested}, ""},
		{"only OpenCode's key", nil, map[string]any{"ai.opencode/sessionID": "oc-1"}, ""},
		{"only CLAUDE_CODE_SESSION_ID", map[string]string{"CLAUDE_CODE_SESSION_ID": "cc-1"}, nil, ""},
		{"sessionId with another client's", map[string]string{"CLAUDE_CODE_SESSION_ID": "cc-1"}, map[string]any{"sessionId": "cx-1", "ai.opencode/sessionID": "oc-1"}, "cx-1"},
	}
	for _, c := range cases {
		if got := Session("codex", env(c.env), c.meta); got != c.want {
			t.Errorf("%s: session = %q, want %q", c.name, got, c.want)
		}
	}
}

func TestResolveOrderAndBindingPlace(t *testing.T) {
	root, checkout := t.TempDir(), t.TempDir()
	if _, err := Resolve(root, checkout, "", "", env(nil)); err == nil || !strings.Contains(err.Error(), "no name") {
		t.Fatalf("Resolve with nothing = %v", err)
	}
	_, path, err := SaveBinding(root, checkout, "arch", "/keys/arch.key")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(path, root) {
		t.Fatalf("the binding %s is not under the state root", path)
	}
	if entries, _ := os.ReadDir(checkout); len(entries) != 0 {
		t.Fatalf("binding wrote into the checkout: %v", entries)
	}
	id, err := Resolve(root, checkout, "", "", env(nil))
	if err != nil || id.Name != "arch" || id.Source != "binding" || id.KeyFile != "/keys/arch.key" {
		t.Fatalf("from the binding: %+v %v", id, err)
	}
	id, _ = Resolve(root, checkout, "", "", env(map[string]string{NameEnv: "local:worker"}))
	if id.Name != "worker" || id.Source != NameEnv || id.KeyFile != DefaultKeyFile(root, "worker") {
		t.Fatalf("AIMEM_NAME over the binding: %+v", id)
	}
	id, _ = Resolve(root, checkout, "other", "/k", env(map[string]string{NameEnv: "worker"}))
	if id.Name != "other" || id.Source != "argument" || id.KeyFile != "/k" {
		t.Fatalf("an explicit name over both: %+v", id)
	}
	if _, err := Resolve(root, checkout, "hub:arch", "", env(nil)); err == nil {
		t.Fatal("a hub address resolved in the local registry")
	}
	if _, err := RemoveBinding(root, checkout); err != nil {
		t.Fatal(err)
	}
	if b, err := LoadBinding(root, checkout); b != nil || err != nil {
		t.Fatalf("after unbind: %+v %v", b, err)
	}
}

func TestReadKey(t *testing.T) {
	path := filepath.Join(t.TempDir(), "k.key")
	tmp, err := WriteKeyTemp(path, "aimem-name-key-abc")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(tmp, path); err != nil {
		t.Fatal(err)
	}
	if k, err := ReadKey(path); err != nil || k != "aimem-name-key-abc" {
		t.Fatalf("ReadKey = %q, %v", k, err)
	}
	if runtime.GOOS != "windows" {
		privatefile.Expose(path)
		if _, err := ReadKey(path); err == nil || strings.Contains(err.Error(), "abc") {
			t.Fatalf("a key file others can read: %v", err)
		}
	}
	if _, err := ReadKey(path + ".none"); err == nil || !strings.Contains(err.Error(), "does not exist") {
		t.Fatalf("a missing key file: %v", err)
	}
	k1, _ := NewKey()
	k2, _ := NewKey()
	if k1 == k2 || !strings.HasPrefix(k1, "aimem-name-key-") || len(k1) < 50 {
		t.Fatalf("NewKey = %q, %q", k1, k2)
	}
}
