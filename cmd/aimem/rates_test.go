package main

import (
	"bytes"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"aimem/internal/msgstore"
)

// TestConversationsRates: the rates in force and the record as the commands
// print them, through the real local service. The setting by a person and
// its refusal to a session are pinned in internal/server (TestLocalRates).
func TestConversationsRates(t *testing.T) {
	w := newNamesWorld(t)
	w.agent("arch")
	w.agent("worker")
	if out, err := w.conv("refused"); err != nil || out != "no send was refused at a bound and no rate was changed in the last 30 days\n" {
		t.Fatalf("an empty record: %q %v", out, err)
	}
	out, err := w.conv("bounds")
	if err != nil || strings.Count(out, "\n") != 8 || strings.Count(out, "start value\n") != 7 || !strings.Contains(out, "4 messages per minute") {
		t.Fatalf("bounds:\n%s %v", out, err)
	}
	// Without a person's terminal the service refuses; the test then sets
	// the rate in the store, so the scenario goes on.
	if out, err := w.conv("bound", "pair", "minute", "1"); err != nil {
		if !strings.Contains(err.Error(), "refused: setting a rate bound is the operator's command") {
			t.Fatalf("bound: %v", err)
		}
		db, err := msgstore.Open(w.root)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := db.SetRate("pair", "minute", 1, "op"); err != nil {
			t.Fatal(err)
		}
		db.Close()
	} else if out != "pair per minute: 1 messages per minute (the start value is 4), was 4. In force from the next send.\n" {
		t.Fatalf("bound: %q", out)
	}
	if out, err = w.conv("bounds"); err != nil || strings.Count(out, "start value\n") != 6 || !strings.Contains(out, "; start value 4\n") {
		t.Fatalf("bounds after the change:\n%s %v", out, err)
	}
	for i, want := range []int{200, 429, 429} {
		code, body := w.send("arch", map[string]any{"to": []string{"worker"}, "subject": "the subject", "text": "the text", "idempotency_key": fmt.Sprintf("k%d", i)})
		if code != want {
			t.Fatalf("send %d: %d %s", i, code, body)
		}
	}
	out, err = w.conv("refused")
	if err != nil || strings.Count(out, "\n") != 3 || !strings.Contains(out, "refused 2 at the limit 1, in a new conversation to local:worker; free at ") || !strings.Contains(out, "rate set to 1, was 4 (start value)") || strings.Contains(out, "the subject") || strings.Contains(out, "the text") {
		t.Fatalf("record:\n%s %v", out, err)
	}
	if out, err = w.conv("refused", "--before", "1"); err != nil || out != "no older entries\n" {
		t.Fatalf("before the first entry: %q %v", out, err)
	}
	if out, err = w.conv("held"); err != nil || !strings.Contains(out, "no conversation is held") {
		t.Fatalf("held: %q %v", out, err)
	}
}

// TestConversationsRateArguments: what the setting and the record refuse
// before any request, locally and on a hub, without repeating the value.
func TestConversationsRateArguments(t *testing.T) {
	const rng = "a rate is a whole number from 1 to 10000, or the word default for the start value"
	const all = "the bounds are: sender minute, sender hour, conversation minute, conversation hour, pair minute, pair hour"
	env := namesEnv{getenv: func(string) string { return "" }, out: &bytes.Buffer{}, call: func(string, string, any) (int, []byte, error) {
		t.Fatal("a request was made")
		return 0, nil, nil
	}}
	for _, hub := range []bool{false, true} {
		for _, c := range []struct {
			args []string
			want string
		}{
			{[]string{"bound", "pair", "hour", "0"}, rng},
			{[]string{"bound", "pair", "hour", "-77"}, rng},
			{[]string{"bound", "pair", "hour", "077"}, rng},
			{[]string{"bound", "pair", "hour", "77.0"}, rng},
			{[]string{"bound", "pair", "hour", "10077"}, rng},
			{[]string{"bound", "pair", "hour", ""}, rng},
			{[]string{"bound", "chain77", "hour", "5"}, all},
			{[]string{"bound", "pair", "77", "5"}, all},
			{[]string{"bound", "pair", "hour"}, "give KIND WINDOW N"},
			{[]string{"bound"}, "give KIND WINDOW N"},
			{[]string{"bound", "pair", "hour", "5", "77"}, "give KIND WINDOW N"},
			{[]string{"bounds", "77"}, "takes no arguments"},
			{[]string{"refused", "77"}, "takes no arguments"},
			{[]string{"refused", "--before", "0"}, "--before takes the ID"},
			{[]string{"refused", "--before", "x77"}, "--before takes the ID"},
			{[]string{"refused", "--before", ""}, "--before takes the ID"},
		} {
			args, want := c.args, c.want
			if want == all && !hub {
				want += ", critical hour"
			}
			if hub {
				args = append([]string{"hub"}, args...)
			}
			if err := runConversations(args, env); err == nil || !strings.Contains(err.Error(), want) || hub && strings.Contains(err.Error(), "critical") || strings.Contains(err.Error(), "77") {
				t.Errorf("%v: %v", args, err)
			}
		}
	}
	// Locally this is a rate, on a hub an option that is not known.
	for _, args := range [][]string{{"bound", "pair", "hour", "-oops77"}, {"hub", "bound", "pair", "hour", "-oops77"}, {"hub", "bound", "pair", "hour", "--hub-pin=77", "--oops=77"}} {
		want := rng
		if args[0] == "hub" {
			want = "give KIND WINDOW N, and no options but --hub,"
		}
		if err := runConversations(args, env); err == nil || !strings.HasPrefix(err.Error(), want) || strings.Contains(err.Error(), "77") {
			t.Errorf("%v: %v", args, err)
		}
	}
}

// TestConversationsRatesBesideOlderVersions: a service and a hub up to
// 0.29.0 say that their rates are fixed and that they keep no record.
func TestConversationsRatesBesideOlderVersions(t *testing.T) {
	const fixed = `[{"name":"pair per minute","kind":"pair","limit":4,"per":"minute"}]`
	for _, c := range []struct {
		args       []string
		code       int
		body, want string
	}{
		{[]string{"bounds"}, 200, fixed, ""},
		{[]string{"bound", "pair", "hour", "5"}, 404, "404 page not found\n", errFixedRates.Error()},
		{[]string{"refused"}, 404, "404 page not found\n", errNoRecord.Error()},
		// A refusal of its own is not taken for an older version.
		{[]string{"refused"}, 404, `{"error":"its own words","code":"not_found"}`, "its own words"},
	} {
		var out bytes.Buffer
		err := runConversations(c.args, namesEnv{out: &out, call: func(string, string, any) (int, []byte, error) { return c.code, []byte(c.body), nil }})
		if c.want == "" && (err != nil || !strings.Contains(out.String(), "4 messages per minute  fixed in this version")) || c.want != "" && (err == nil || !strings.Contains(err.Error(), c.want)) {
			t.Errorf("%v: %v\n%s", c.args, err, out.String())
		}
	}
	g := newHubNamesRig(t, func(h http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if strings.HasPrefix(r.URL.Path, "/v1/hub/bounds") {
				http.NotFound(w, r)
				return
			}
			h.ServeHTTP(w, r)
		})
	})
	for _, args := range [][]string{{"bounds"}, {"bound", "pair", "hour", "5"}, {"refused"}} {
		if _, err := g.conversationsAdmin(t, args...); err == nil || err.Error() != errNoHubRates.Error() {
			t.Errorf("%v on an older hub: %v", args, err)
		}
	}
}

// TestConversationsHubRates: the administrator's commands on a hub, from
// the hub's start on.
func TestConversationsHubRates(t *testing.T) {
	g := newHubNamesRig(t, nil)
	if out := g.conversationsAdminOK(t, "bounds"); strings.Count(out, "start value\n") != 6 {
		t.Fatalf("bounds on a fresh hub:\n%s", out)
	}
	if out := g.conversationsAdminOK(t, "refused"); !strings.HasPrefix(out, "no send was refused") {
		t.Fatalf("record on a fresh hub: %q", out)
	}
	for _, c := range [][2]string{
		{"3", "pair per hour: 3 messages per hour (the start value is 40), was 40. In force from the next send.\nThe minute's rate is above the hour's, so pair per hour decides.\n"},
		{"3", "pair per hour: 3 messages per hour (the start value is 40), was 3. In force from the next send.\nThe minute's rate is above the hour's, so pair per hour decides.\n"},
		{"default", "pair per hour: 40 messages per hour (the start value), was 3. In force from the next send.\n"},
	} {
		if out := g.conversationsAdminOK(t, "bound", "pair", "hour", c[0]); out != c[1] {
			t.Fatalf("bound %s: %q", c[0], out)
		}
	}
	out := g.conversationsAdminOK(t, "refused")
	if strings.Count(out, "\n") != 3 || !strings.Contains(out, "rate set to 40 (start value), was 3") || !strings.Contains(out, "rate set to 3, was 40 (start value)") {
		t.Fatalf("record:\n%s", out)
	}
	for i := range 51 {
		g.conversationsAdminOK(t, "bound", "sender", "hour", fmt.Sprint(i+1))
	}
	out = g.conversationsAdminOK(t, "refused")
	_, id, ok := strings.Cut(out, "older entries: run this command again with --before ")
	if !ok || strings.Count(out, "\n") != 52 {
		t.Fatalf("a full page:\n%s", out)
	}
	if none := g.conversationsAdminOK(t, "refused", "--before", "1"); none != "no older entries\n" {
		t.Fatalf("before the first entry: %q", none)
	}
	if out = g.conversationsAdminOK(t, "refused", "--before", strings.TrimSpace(id)); strings.Count(out, "\n") != 4 || strings.Contains(out, "older entries") {
		t.Fatalf("the older page:\n%s", out)
	}
}

// TestNoToolSetsARate: the MCP facade, which a model calls, holds no route
// that sets a rate or reads the record.
func TestNoToolSetsARate(t *testing.T) {
	files, err := filepath.Glob(filepath.Join("..", "..", "internal", "mcp", "*.go"))
	if err != nil || len(files) == 0 {
		t.Fatalf("%d files, %v", len(files), err)
	}
	for _, f := range files {
		src, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		for _, bad := range []string{"/bounds", "SetRate", "BoundLog"} {
			if strings.Contains(string(src), bad) {
				t.Errorf("%s holds %q", f, bad)
			}
		}
	}
}
