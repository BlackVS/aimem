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
		if err != nil || len(got) != 1 || got[0] != c.req || out != "local:b: waking on, at most 5 wakes in an hour\n" {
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
