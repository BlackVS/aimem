package mcp

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"aimem/internal/msgstore"
)

// The session rows of task 01a24462 (part O1 of feature 2): the facade
// takes the session from the source of the client the name is registered
// for (Claude Code's variable, OpenCode's _meta), and finds the name from
// the directory it was started in up to the checkout's top. Each test is a
// row of the table in the pull request's description.

// callMeta runs one tools/call with _meta and returns its text and whether
// it is an error.
func callMeta(t *testing.T, s *srv, name string, args, meta any) (string, bool) {
	t.Helper()
	params := map[string]any{"name": name, "arguments": args}
	if meta != nil {
		params["_meta"] = meta
	}
	raw, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/call", "params": params})
	var out struct {
		Result struct {
			Content []struct {
				Text string `json:"text"`
			} `json:"content"`
			IsError bool `json:"isError"`
		} `json:"result"`
	}
	if err := json.Unmarshal(s.handle(t.Context(), raw), &out); err != nil {
		t.Fatal(err)
	}
	var parts []string
	for _, c := range out.Result.Content {
		parts = append(parts, c.Text)
	}
	return strings.Join(parts, "\n"), out.Result.IsError
}

// checkout makes a checkout (a directory holding .git) with sub and
// returns its canonical top.
func (m *messaging) checkout(subs ...string) string {
	m.t.Helper()
	repo := filepath.Join(m.t.TempDir(), "repo")
	for _, d := range append([]string{".git"}, subs...) {
		if err := os.MkdirAll(filepath.Join(repo, d), 0o700); err != nil {
			m.t.Fatal(err)
		}
	}
	top, err := msgstore.Canonical(repo) // once it exists (an 8.3 temp path)
	if err != nil {
		m.t.Fatal(err)
	}
	return top
}

// in is a facade started in dir with env as its environment.
func (m *messaging) in(dir string, env map[string]string) *srv {
	return &srv{api: m.api, taskState: taskStateEnabled, local: &localCheckout{dir: dir, root: m.root},
		getenv: func(k string) string { return env[k] }}
}

func ocMeta(session any) map[string]any { return map[string]any{"ai.opencode/sessionID": session} }

// cxMeta is a Codex tool call's _meta as codex-cli 0.172.0 sends it: the
// session at the top level and again in the turn's metadata.
func cxMeta(session any) map[string]any {
	return map[string]any{"callId": "call_1", "sessionId": session, "threadId": session,
		"x-codex-turn-metadata": map[string]any{"session_id": session, "thread_id": session}}
}

func sendTo(to, key string) map[string]any {
	return map[string]any{"to": []string{to}, "subject": "s", "text": "t", "idempotency_key": key}
}

// OpenCode with a valid _meta, started in the bound directory (P1) and in
// a subdirectory (P2), with no variable set: send and find act under the
// checkout's name. The done criterion of the task.
func TestOpenCodeSessionSendsFromAnyDirectoryOfTheCheckout(t *testing.T) {
	m := newMessaging(t)
	worker := m.named("worker")
	top := m.checkout(filepath.Join("pkg", "deep"))
	m.register("oc", "opencode")
	m.claim("oc", "ses_oc1", false)
	if _, _, err := msgstore.SaveBinding(m.root, top, "oc", ""); err != nil {
		t.Fatal(err)
	}
	for i, dir := range []string{top, filepath.Join(top, "pkg", "deep")} {
		s := m.in(dir, nil)
		if l := listed(t, s); !l["send"] || !l["find"] {
			t.Fatalf("in %s the tools are not listed", dir)
		}
		text, isErr := callMeta(t, s, "send", sendTo("worker", "oc"+string(rune('a'+i))), ocMeta("ses_oc1"))
		if isErr || !strings.Contains(text, "from local:oc") {
			t.Fatalf("send in %s: %q", dir, text)
		}
	}
	if text, isErr := call(t, worker, "find", map[string]any{"message": "local:c2#1"}); isErr || !strings.Contains(text, "local:oc") {
		t.Fatalf("the worker reads: %q", text)
	}
	text, isErr := callMeta(t, m.in(filepath.Join(top, "pkg"), nil), "find", map[string]any{"message": "local:c1#1"}, ocMeta("ses_oc1"))
	if isErr || !strings.Contains(text, "local:c1#1") {
		t.Fatalf("find in a subdirectory: %q", text)
	}
}

// None and malformed: an OpenCode name's call without a usable session id
// is refused with today's text, and nothing is stored.
func TestOpenCodeSessionAbsentOrMalformed(t *testing.T) {
	m := newMessaging(t)
	m.named("worker")
	top := m.checkout("sub")
	m.register("oc", "opencode")
	m.claim("oc", "ses_oc1", false)
	if _, _, err := msgstore.SaveBinding(m.root, top, "oc", ""); err != nil {
		t.Fatal(err)
	}
	s := m.in(filepath.Join(top, "sub"), nil)
	for label, meta := range map[string]any{
		"no _meta":         nil,
		"no key":           map[string]any{"progressToken": 1},
		"a number":         ocMeta(5),
		"an object":        ocMeta(map[string]any{"id": "ses_oc1"}),
		"empty":            ocMeta(""),
		"a space":          ocMeta("ses oc1"),
		"129 characters":   ocMeta(strings.Repeat("s", 129)),
		"another session":  ocMeta("ses_other"),
		"the Claude field": map[string]any{"claudecode/sessionId": "ses_oc1"},
	} {
		text, isErr := callMeta(t, s, "send", sendTo("worker", "k-"+label), meta)
		if !isErr || !strings.Contains(text, "does not act as local:oc") {
			t.Errorf("%s: %q", label, text)
		}
	}
	if text, _ := callMeta(t, s, "find", map[string]any{"message": "local:c1#1"}, ocMeta("ses_oc1")); !strings.Contains(text, "no conversation local:c1") {
		t.Fatalf("a refused send stored a message: %q", text)
	}
}

// Both present: the source is the one of the name's client. An OpenCode
// name ignores CLAUDE_CODE_SESSION_ID, and a Claude Code name ignores
// OpenCode's _meta.
func TestSessionSourceIsTheNamesClients(t *testing.T) {
	m := newMessaging(t)
	m.named("worker")
	top := m.checkout("sub")
	m.register("oc", "opencode")
	m.claim("oc", "ses_oc1", false)
	m.register("cc", "claude-code")
	m.claim("cc", "s-cc", false)
	sub := filepath.Join(top, "sub")

	oc := m.in(sub, map[string]string{msgstore.NameEnv: "oc", "CLAUDE_CODE_SESSION_ID": "ses_oc1"})
	if text, isErr := callMeta(t, oc, "send", sendTo("worker", "o1"), nil); !isErr || !strings.Contains(text, "does not act as local:oc") {
		t.Fatalf("an opencode name took the variable: %q", text)
	}
	if text, isErr := callMeta(t, oc, "send", sendTo("worker", "o2"), ocMeta("ses_oc1")); isErr {
		t.Fatalf("an opencode name with both: %q", text)
	}

	cc := m.in(sub, map[string]string{msgstore.NameEnv: "cc"})
	if text, isErr := callMeta(t, cc, "send", sendTo("worker", "c1"), ocMeta("s-cc")); !isErr || !strings.Contains(text, "does not act as local:cc") {
		t.Fatalf("a claude-code name took _meta: %q", text)
	}
	cc = m.in(sub, map[string]string{msgstore.NameEnv: "cc", "CLAUDE_CODE_SESSION_ID": "s-cc"})
	if text, isErr := callMeta(t, cc, "send", sendTo("worker", "c2"), ocMeta("ses_other")); isErr {
		t.Fatalf("a claude-code name with both: %q", text)
	}
	// Codex's key changes neither client's source.
	if text, isErr := callMeta(t, cc, "send", sendTo("worker", "c3"), cxMeta("s-other")); isErr {
		t.Fatalf("a claude-code name with Codex's key: %q", text)
	}
	if text, isErr := callMeta(t, oc, "send", sendTo("worker", "o3"), cxMeta("ses_oc1")); !isErr || !strings.Contains(text, "does not act as local:oc") {
		t.Fatalf("an opencode name took Codex's key: %q", text)
	}
}

// Codex in a subdirectory of a bound checkout: its MCP server starts in
// the launch directory and gets no AIMEM_NAME, so the name comes from the
// binding found upwards, and the session from _meta["sessionId"]. Without
// that key the call is refused as a call without a session is.
func TestCodexSessionSendsAndFinds(t *testing.T) {
	m := newMessaging(t)
	m.named("worker")
	top := m.checkout("sub")
	m.register("cx", "codex")
	m.claim("cx", "019a-thread", false)
	if _, _, err := msgstore.SaveBinding(m.root, top, "cx", ""); err != nil {
		t.Fatal(err)
	}
	cx := m.in(filepath.Join(top, "sub"), map[string]string{"CLAUDE_CODE_SESSION_ID": "019a-thread"})
	if text, isErr := callMeta(t, cx, "send", sendTo("worker", "x1"), cxMeta("019a-thread")); isErr {
		t.Fatalf("codex send: %q", text)
	}
	if text, isErr := callMeta(t, cx, "find", map[string]any{"to": "worker"}, cxMeta("019a-thread")); isErr || !strings.Contains(text, "from local:cx") {
		t.Fatalf("codex find: %q", text)
	}
	nested := map[string]any{"x-codex-turn-metadata": map[string]any{"session_id": "019a-thread"}}
	for name, meta := range map[string]any{"no _meta": nil, "only the nested object": nested, "another session": cxMeta("019b-other"), "OpenCode's key": ocMeta("019a-thread")} {
		if text, isErr := callMeta(t, cx, "send", sendTo("worker", "x-"+name), meta); !isErr || !strings.Contains(text, "does not act as local:cx") {
			t.Fatalf("%s: %q", name, text)
		}
	}
}

// Claude Code in a subdirectory of a bound checkout (P2), the one Claude
// Code cell this task changes: the name is found where there was none.
// P4: two bindings on the way up, the nearest wins. P3: no binding up to
// the top lists no tools.
func TestClaudeCodeSessionPositions(t *testing.T) {
	m := newMessaging(t)
	m.named("worker")
	top := m.checkout(filepath.Join("svc", "x"), "docs")
	if l := listed(t, m.in(filepath.Join(top, "docs"), map[string]string{"CLAUDE_CODE_SESSION_ID": "s-far"})); l["send"] {
		t.Fatal("no binding up to the top lists send")
	}
	m.register("far", "claude-code")
	m.claim("far", "s-far", false)
	m.register("near", "claude-code")
	m.claim("near", "s-near", false)
	if _, _, err := msgstore.SaveBinding(m.root, top, "far", ""); err != nil {
		t.Fatal(err)
	}
	if text, isErr := callMeta(t, m.in(filepath.Join(top, "docs"), map[string]string{"CLAUDE_CODE_SESSION_ID": "s-far"}), "send", sendTo("worker", "f1"), nil); isErr || !strings.Contains(text, "from local:far") {
		t.Fatalf("P2: %q", text)
	}
	if _, _, err := msgstore.SaveBinding(m.root, filepath.Join(top, "svc"), "near", ""); err != nil {
		t.Fatal(err)
	}
	if text, isErr := callMeta(t, m.in(filepath.Join(top, "svc", "x"), map[string]string{"CLAUDE_CODE_SESSION_ID": "s-near"}), "send", sendTo("worker", "n1"), nil); isErr || !strings.Contains(text, "from local:near") {
		t.Fatalf("P4: %q", text)
	}
	// the far session in the nearer binding's directory acts as near, which it does not hold
	if text, isErr := callMeta(t, m.in(filepath.Join(top, "svc", "x"), map[string]string{"CLAUDE_CODE_SESSION_ID": "s-far"}), "send", sendTo("worker", "n2"), nil); !isErr || !strings.Contains(text, "does not act as local:near") {
		t.Fatalf("P4, another session: %q", text)
	}
}

// Held by another session: a second session started in a subdirectory of
// the checkout, where the name is now found, is refused with today's text
// while the first one holds the name; for Claude Code and for OpenCode.
func TestNameHeldByASessionAtTheTop(t *testing.T) {
	m := newMessaging(t)
	m.named("worker")
	for _, c := range []struct {
		client string
		env    map[string]string
		meta   any
	}{
		{"claude-code", map[string]string{"CLAUDE_CODE_SESSION_ID": "s-second"}, nil},
		{"opencode", nil, ocMeta("ses_second")},
	} {
		top := m.checkout("sub")
		name := strings.ReplaceAll(c.client, "-", "")
		m.register(name, c.client)
		m.claim(name, "s-first-"+name, false)
		if _, _, err := msgstore.SaveBinding(m.root, top, name, ""); err != nil {
			t.Fatal(err)
		}
		text, isErr := callMeta(t, m.in(filepath.Join(top, "sub"), c.env), "send", sendTo("worker", "h-"+name), c.meta)
		if !isErr || !strings.Contains(text, "does not act as local:"+name) {
			t.Fatalf("%s, held at the top: %q", c.client, text)
		}
	}
}

// An unreadable binding on the way up: no tools are listed and a call is
// refused with the binding's reason; the file is left as it was.
func TestUnreadableBindingOnTheWayUp(t *testing.T) {
	m := newMessaging(t)
	top := m.checkout(filepath.Join("a", "b"))
	m.register("oc", "opencode")
	m.claim("oc", "ses_oc1", false)
	if _, _, err := msgstore.SaveBinding(m.root, top, "oc", ""); err != nil {
		t.Fatal(err)
	}
	a, err := msgstore.Canonical(filepath.Join(top, "a"))
	if err != nil {
		t.Fatal(err)
	}
	bad := msgstore.BindingPath(m.root, a)
	if err := os.WriteFile(bad, []byte("not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	s := m.in(filepath.Join(top, "a", "b"), nil)
	if l := listed(t, s); l["send"] {
		t.Fatal("tools listed past an unreadable binding")
	}
	if text, isErr := callMeta(t, s, "send", sendTo("oc", "u1"), ocMeta("ses_oc1")); !isErr || !strings.Contains(text, "is unreadable") {
		t.Fatalf("a call past an unreadable binding: %q", text)
	}
	if b, _ := os.ReadFile(bad); string(b) != "not json" {
		t.Fatal("the unreadable binding was changed")
	}
}
