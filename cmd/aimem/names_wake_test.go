package main

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"

	"aimem/internal/msgstore"
)

// TestNamesWakeRequests: each command sends its request and prints the
// answer; a bad N is refused before any request.
func TestNamesWakeRequests(t *testing.T) {
	setCodexNote(t, "")
	var got []string
	call := func(method, path string, body any) (int, []byte, error) {
		b, _ := json.Marshal(body)
		got = append(got, method+" "+path+" "+string(b))
		if path == "/v1/wakes?name=b" {
			return 200, []byte(`{"settings":[{"name":"b","address":"local:b","on":true,"per_hour":5,"updated_at":"2026-12-06T10:00:00.000000Z","updated_by":"op"}],"wakes":[{"name":"b","conversation":"local:c1","message":"local:c1#2","at":"2026-12-06T10:01:00.000000Z","over":true},{"name":"b","conversation":"local:c1","message":"local:c1#1","at":"2026-12-06T10:00:30.000000Z","wake":1,"over":false}]}`), nil
		}
		return 200, []byte(`{"name":"b","address":"local:b","on":true,"per_hour":5}`), nil
	}
	run := func(args ...string) (string, error) {
		var out bytes.Buffer
		err := runNames(args, namesEnv{call: call, root: t.TempDir(), dir: t.TempDir(), getenv: func(string) string { return "" }, out: &out})
		return out.String(), err
	}
	for _, c := range []struct {
		args []string
		req  string
	}{
		{[]string{"wake", "on", "b"}, "POST /v1/names/b/wake/on null"},
		{[]string{"wake", "off", "local:b"}, "POST /v1/names/b/wake/off null"},
		{[]string{"wake", "bound", "b", "5"}, `PUT /v1/names/b/wake/bound {"per_hour":5}`},
	} {
		got = nil
		out, err := run(c.args...)
		if err != nil || got[0] != c.req || len(got) != map[bool]int{true: 2, false: 1}[c.args[1] == "on"] || out != "local:b: waking on, at most 5 wakes in an hour\n" {
			t.Fatalf("%v: %v %q %q", c.args, err, got, out)
		}
	}
	got = nil
	for _, bad := range [][]string{{"wake", "bound", "b", "x"}, {"wake", "bound", "b"}, {"wake", "on"}, {"wake", "up", "b"}, {"wake"}} {
		if _, err := run(bad...); err == nil {
			t.Fatalf("%v accepted", bad)
		}
	}
	if len(got) != 0 {
		t.Fatalf("a refused command called the service: %q", got)
	}
	out, err := run("wakes", "b")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"local:b  on      5         2026-12-06T10:00:00.000000Z  op", "local:c1#2  over the bound", "local:c1#1  woke (wake 1)"} {
		if !strings.Contains(out, want) {
			t.Fatalf("wakes: no %q in\n%s", want, out)
		}
	}
	if strings.Index(out, "local:c1#2") > strings.Index(out, "local:c1#1") {
		t.Fatalf("not newest first:\n%s", out)
	}
}

func setCodexNote(t *testing.T, note string) {
	old := codexNote
	codexNote = note
	t.Cleanup(func() { codexNote = old })
}

// Where the platform has a note for Codex's names, `wake on` prints it for
// a name of Codex only; for Codex and OpenCode it says from when a session
// waits. Neither comes at `off`, and a name that cannot be read
// changes neither the setting nor the exit.
func TestNamesWakeCodexNote(t *testing.T) {
	setCodexNote(t, "THE NOTE")
	const set = "local:b: waking on, at most 5 wakes in an hour\n"
	const after = "a session waits only after its first turn\n"
	for _, tc := range []struct {
		name, sub string
		code      int
		body      string
		want      string
	}{
		{"codex", "on", 200, `{"name":"b","client":"codex"}`, set + after + "THE NOTE\n"},
		{"claude-code", "on", 200, `{"name":"b","client":"claude-code"}`, set},
		{"opencode", "on", 200, `{"name":"b","client":"opencode"}`, set + after},
		{"no client", "on", 200, `{"name":"b"}`, set},
		{"off", "off", 200, `{"name":"b","client":"codex"}`, set},
		{"not readable", "on", 500, `{}`, set},
		{"not JSON", "on", 200, `x`, set},
	} {
		call := func(method, path string, _ any) (int, []byte, error) {
			if method == "GET" {
				if path != "/v1/names/b" {
					t.Errorf("%s: read %s", tc.name, path)
				}
				return tc.code, []byte(tc.body), nil
			}
			return 200, []byte(`{"name":"b","address":"local:b","on":true,"per_hour":5}`), nil
		}
		var out bytes.Buffer
		err := runNames([]string{"wake", tc.sub, "b"}, namesEnv{call: call, root: t.TempDir(), dir: t.TempDir(), getenv: func(string) string { return "" }, out: &out})
		if err != nil || out.String() != tc.want {
			t.Errorf("%s: %q %v, want %q", tc.name, out.String(), err, tc.want)
		}
	}
}

// TestNamesWakeOverTheSocket: off and the list are carried out for any
// caller; on is the operator's, so from an agent's session (this test run
// inside a client) it is refused with the command to give the person, and
// from a terminal it is carried out.
func TestNamesWakeOverTheSocket(t *testing.T) {
	w := newNamesWorld(t)
	w.ok("register", "b", "--client", "claude-code", "--role", "r")
	out, err := w.run("wake", "on", "b")
	switch {
	case err == nil && out == "local:b: waking on, at most 20 wakes in an hour\n":
	case err != nil && strings.Contains(err.Error(), "refused: turning waking on for a name is the operator's command") && strings.Contains(err.Error(), "`aimem names wake on b`; do not look for another way"):
	default:
		t.Fatalf("wake on: %q %v", out, err)
	}
	if out := w.ok("wake", "off", "b"); out != "local:b: waking off, at most 20 wakes in an hour\n" {
		t.Fatalf("wake off: %q", out)
	}
	out = w.ok("wakes")
	if !strings.Contains(out, "local:b") || !strings.Contains(out, "off") || !strings.Contains(out, "no wakes are recorded") {
		t.Fatalf("wakes: %q", out)
	}
	w.refused("no name local:nobody is registered", "wakes", "nobody")
	db, err := msgstore.Open(w.root)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	ws, err := db.WakeSettings("b")
	if err != nil || ws[0].On || ws[0].UpdatedBy == "" {
		t.Fatalf("%+v %v", ws, err)
	}
}
