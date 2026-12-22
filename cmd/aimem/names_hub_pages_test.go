package main

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"testing"

	"aimem/internal/msgstore"
)

// hubSQL runs a statement on the hub's store of names.
func (g *hubNamesRig) hubSQL(t *testing.T, q string, args ...any) {
	t.Helper()
	db, err := sql.Open("sqlite", msgstore.HubPath(g.reg.Root()))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(q, args...); err != nil {
		t.Fatal(err)
	}
}

// history makes w1's history exactly n events, "event 1" the oldest.
func (g *hubNamesRig) history(t *testing.T, n int, pad string) {
	t.Helper()
	g.hubSQL(t, `DELETE FROM name_events`)
	g.hubSQL(t, `WITH RECURSIVE c(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM c WHERE i < ?)
INSERT INTO name_events(name, at, actor, action, detail) SELECT 'w1', '2026-12-22T00:00:00Z', 'user u', 'claimed', 'key: event ' || i || ' ' || ? FROM c WHERE ? > 0`, n, pad, n)
}

var (
	eventLine = regexp.MustCompile(`(?m)^  2026-12-22T00:00:00Z  claimed  user u  key: event (\d+) `)
	olderLine = regexp.MustCompile(`(?m)^older events: run this command again with --before (\d+)$`)
)

// shown reads show's text: the state block byte for byte as aimem 0.28.0
// printed it, then the numbers of the events and the ID of the older ones.
// aicrew's launcher takes the only line that begins with key: after its
// leading spaces, so no later line may.
func (g *hubNamesRig) shown(t *testing.T, out string) (events []string, older string) {
	t.Helper()
	state := "hub:w1\n  owner:   " + g.aliceID + "\n  client:  codex\n  role:    the worker\n  state:   active\n  key:     none\n  claim:   no\n  origin:  operator\n"
	rest, ok := strings.CutPrefix(out, state+"history:\n")
	if !ok {
		t.Fatalf("the state block changed:\n%.600s", out)
	}
	for _, line := range strings.Split(rest, "\n") {
		if strings.HasPrefix(strings.TrimLeft(line, " \t"), "key:") {
			t.Fatalf("a line after the state begins with key: %q", line)
		}
	}
	for _, m := range eventLine.FindAllStringSubmatch(rest, -1) {
		events = append(events, m[1])
	}
	lines := len(events)
	if m := olderLine.FindStringSubmatch(rest); m != nil {
		older = m[1]
		lines++
	}
	if strings.Count(rest, "\n") != lines {
		t.Fatalf("a line that is no event and no pointer to older ones:\n%.600s", rest)
	}
	return events, older
}

func numbersDown(from, to int) []string {
	var out []string
	for i := from; i >= to; i-- {
		out = append(out, fmt.Sprint(i))
	}
	return out
}

func registeredRig(t *testing.T, wrap func(http.Handler) http.Handler) *hubNamesRig {
	t.Helper()
	g := newHubNamesRig(t, wrap)
	g.adminOK(t, "register", "w1", "--owner", "Alice", "--client", "codex", "--role", "the worker")
	return g
}

// TestNamesHubShowPages: histories around a page and one above 1 MiB, read
// to the oldest event with the ID each answer gives.
func TestNamesHubShowPages(t *testing.T) {
	g := registeredRig(t, nil)
	for _, c := range []struct {
		n   int
		pad string
	}{{0, ""}, {1, ""}, {49, ""}, {50, ""}, {51, ""}, {100, ""}, {1100, strings.Repeat("p", 1000)}} {
		g.history(t, c.n, c.pad)
		var got []string
		args := []string{"show", "w1"}
		for page := 1; ; page++ {
			ev, older := g.shown(t, g.ownerOK(t, args...))
			got = append(got, ev...)
			if older == "" {
				if want := max(1, (c.n+49)/50); page != want {
					t.Fatalf("%d events: %d pages, want %d", c.n, page, want)
				}
				break
			}
			if len(ev) != 50 {
				t.Fatalf("%d events: page %d shows %d", c.n, page, len(ev))
			}
			args = []string{"show", "w1", "--before", older}
		}
		if !slices.Equal(got, numbersDown(c.n, 1)) {
			t.Fatalf("%d events: shown %d: %.200v", c.n, len(got), got)
		}
	}
	if ev, _ := g.shown(t, g.adminOK(t, "show", "hub:w1")); len(ev) != 50 {
		t.Fatalf("the administrator sees %d events", len(ev))
	}
}

// TestNamesHubShowLongEvents: a page that ends at its bytes prints its
// events and the line for the older ones; the pages give every event once,
// and the one that reaches the oldest has no such line.
func TestNamesHubShowLongEvents(t *testing.T) {
	g := registeredRig(t, nil)
	g.history(t, 50, strings.Repeat("p", 11_000))
	first, older := g.shown(t, g.ownerOK(t, "show", "w1"))
	if len(first) == 0 || len(first) >= 50 || older == "" {
		t.Fatalf("the first page shows %d events, older %q", len(first), older)
	}
	rest, older := g.shown(t, g.ownerOK(t, "show", "w1", "--before", older))
	if older != "" || !slices.Equal(append(first, rest...), numbersDown(50, 1)) {
		t.Fatalf("the pages show %d and %d events, older %q", len(first), len(rest), older)
	}
}

// TestNamesHubShowOneLinePerEvent: an administrator token's label is any
// text and stands in the actor. Whatever line break or control character
// the actor or the detail holds, the event is one line, and the state's
// key: line stays the only one.
func TestNamesHubShowOneLinePerEvent(t *testing.T) {
	g := registeredRig(t, nil)
	breaks := map[string]string{"\n": `\n`, "\r": `\r`, "\r\n": `\r\n`, "\v": `\v`, "\f": `\f`, "\x1c": `\x1c`, "\x1d": `\x1d`, "\x1e": `\x1e`,
		"\u0085": `\u0085`, "\u2028": `\u2028`, "\u2029": `\u2029`, "\t": `\t`, "\x00": `\x00`, "\x1b": `\x1b`, "\x7f": `\x7f`}
	for raw, shown := range breaks {
		g.hubSQL(t, `DELETE FROM name_events`)
		g.hubSQL(t, `INSERT INTO name_events(name, at, actor, action, detail) VALUES('w1', '2026-12-22T00:00:00Z', ?, 'disabled', ?)`,
			"admin é"+raw+"key: a", "d"+raw+"  key: b")
		_, history, _ := strings.Cut(g.ownerOK(t, "show", "w1"), "history:\n")
		if want := "  2026-12-22T00:00:00Z  disabled  admin é" + shown + "key: a  d" + shown + "  key: b\n"; history != want {
			t.Errorf("%q: %q, want %q", raw, history, want)
		}
	}
	// The same through the hub's own record of a label.
	hub, err := msgstore.OpenHub(g.reg.Root())
	if err != nil {
		t.Fatal(err)
	}
	defer hub.Close()
	if _, err := hub.HubSetState("w1", "disabled", msgstore.HubActor{Admin: true, Label: "ops\nkey: none"}); err != nil {
		t.Fatal(err)
	}
	out := g.ownerOK(t, "show", "w1")
	if n := len(regexp.MustCompile(`(?m)^\s*key:`).FindAllString(out, -1)); n != 1 || !strings.Contains(out, `  admin ops\nkey: none`+"\n") {
		t.Fatalf("%d key: lines:\n%s", n, out)
	}
}

// moreNames registers n names beside w1 with a long role.
func (g *hubNamesRig) moreNames(t *testing.T, n int) {
	t.Helper()
	db, err := sql.Open("sqlite", msgstore.HubPath(g.reg.Root()))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	hub, err := msgstore.OpenHub(g.reg.Root())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := hub.HubRegister("x", "codex", strings.Repeat("r", 200), g.aliceID, msgstore.HubActor{Admin: true, Label: "a"}); err != nil {
		t.Fatal(err)
	}
	hub.Close()
	for _, table := range []string{"names", "claims"} {
		var cols string
		if err := db.QueryRow(`SELECT group_concat(name) FROM pragma_table_info(?) WHERE name <> 'name'`, table).Scan(&cols); err != nil {
			t.Fatal(err)
		}
		if _, err := db.Exec(`WITH RECURSIVE c(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM c WHERE i < ?)
INSERT INTO `+table+`(name,`+cols+`) SELECT printf('x%05d', i),`+cols+` FROM c, `+table+` WHERE name = 'x'`, n); err != nil {
			t.Fatal(err)
		}
	}
}

// listed is the names a list printed, in its order.
func listed(t *testing.T, out string) []string {
	t.Helper()
	lines := strings.Split(strings.TrimSuffix(out, "\n"), "\n")
	if !strings.HasPrefix(lines[0], "ADDRESS ") {
		t.Fatalf("no heading: %.200s", out)
	}
	var names []string
	for _, l := range lines[1:] {
		names = append(names, strings.TrimPrefix(strings.Fields(l)[0], "hub:"))
	}
	return names
}

// TestNamesHubListPages: a list of no name, of exactly a page, one more,
// and one above 1 MiB, each name once and in order.
func TestNamesHubListPages(t *testing.T) {
	g := newHubNamesRig(t, nil)
	if out := g.ownerOK(t, "list"); out != "no hub names\n" {
		t.Fatalf("an empty list: %q", out)
	}
	g.adminOK(t, "register", "w1", "--owner", "Alice", "--client", "codex", "--role", "the worker")
	for _, n := range []int{msgstore.HubPageRows - 2, msgstore.HubPageRows - 1, 2500} {
		g.hubSQL(t, `DELETE FROM claims WHERE name <> 'w1'`)
		g.hubSQL(t, `DELETE FROM names WHERE name <> 'w1'`)
		g.moreNames(t, n)
		want := []string{"w1", "x"}
		for i := range n {
			want = append(want, fmt.Sprintf("x%05d", i+1))
		}
		if got := listed(t, g.ownerOK(t, "list")); !slices.Equal(got, want) {
			t.Fatalf("%d names: listed %d", len(want), len(got))
		}
	}
	// The list just read is above what one answer carries, and a command of
	// an earlier release, which asks for no page, is told so by the hub.
	c := g.client(t)
	err := c.hubCall(http.MethodGet, "/v1/hub/names", nil, http.StatusOK, &struct{}{})
	const old = "hub answered 400: the whole answer is larger than the 1 MiB the hub gives at once. A newer aimem reads it in pages: upgrade aimem on the machine this command ran on (a program gives the parameter limit)"
	if err == nil || err.Error() != old {
		t.Fatalf("an earlier command prints %v", err)
	}
}

func (g *hubNamesRig) client(t *testing.T) *hubNamesClient {
	t.Helper()
	env, _ := g.env()
	c, err := ownerHubClient(env, "h1")
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// TestNamesHubPagesOnAnEarlierHub: a hub that knows no pages ignores the
// query and answers whole, oldest first and without a cursor.
func TestNamesHubPagesOnAnEarlierHub(t *testing.T) {
	pad := false
	g := registeredRig(t, func(h http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method != http.MethodGet || !strings.HasPrefix(r.URL.Path, "/v1/hub/names") {
				h.ServeHTTP(w, r)
				return
			}
			r.URL.RawQuery = ""
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, r)
			body := rec.Body.Bytes()
			if pad && (strings.HasSuffix(r.URL.Path, "/events") || strings.HasSuffix(r.URL.Path, "/names")) {
				body = append([]byte(`{"pad":"`+strings.Repeat("x", hubAnswerLimit)+`",`), body[1:]...)
			}
			w.WriteHeader(rec.Code)
			w.Write(body)
		})
	})
	g.history(t, 120, "")
	ev, older := g.shown(t, g.ownerOK(t, "show", "w1"))
	if older != "" || !slices.Equal(ev, numbersDown(120, 1)) {
		t.Fatalf("an earlier hub: older %q, %v", older, ev)
	}
	if got := listed(t, g.ownerOK(t, "list")); !slices.Equal(got, []string{"w1"}) {
		t.Fatalf("an earlier hub lists %v", got)
	}
	pad = true
	const tooLarge = "the hub's answer is larger than the 1 MiB this command reads"
	out, err := g.owner(t, "show", "w1")
	if err == nil || err.Error() != "the history of hub:w1: "+tooLarge || !strings.HasPrefix(out, "hub:w1\n") || !strings.HasSuffix(out, "\n  origin:  operator\n") {
		t.Fatalf("a history above the limit: %q, %v", out, err)
	}
	if out, err := g.owner(t, "list"); err == nil || err.Error() != tooLarge || out != "" {
		t.Fatalf("a list above the limit: %q, %v", out, err)
	}
}

// TestNamesHubPageThatDoesNotAdvance: a cursor that stays, goes back or
// comes with no row ends the command with an error; it asks no further.
func TestNamesHubPageThatDoesNotAdvance(t *testing.T) {
	var cursor func(url.Values) string
	empty, asked := false, 0
	g := registeredRig(t, func(h http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			q := r.URL.Query()
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, r)
			body := rec.Body.Bytes()
			// Past the tenth page the hub's own cursor goes out, so a command
			// that does not stop still ends, and is counted.
			if q.Has("limit") {
				asked++
			}
			if cursor != nil && q.Has("limit") && asked < 10 {
				var v map[string]any
				json.Unmarshal(body, &v)
				v["next_cursor"] = json.RawMessage(cursor(q))
				if empty {
					v["names"], v["events"] = []any{}, []any{}
				}
				body, _ = json.Marshal(v)
			}
			w.WriteHeader(rec.Code)
			w.Write(bytes.TrimSpace(body))
		})
	})
	g.moreNames(t, 5)
	g.history(t, 60, "")
	for label, c := range map[string]struct {
		args   []string
		cursor func(url.Values) string
		empty  bool
		asks   int
	}{
		"list, the cursor stays":     {[]string{"list"}, func(url.Values) string { return `"x"` }, false, 2},
		"list, the cursor goes back": {[]string{"list"}, func(q url.Values) string { return map[bool]string{false: `"x"`, true: `"w1"`}[q.Has("after")] }, false, 2},
		"list, no row":               {[]string{"list"}, func(url.Values) string { return `"x"` }, true, 1},
		"show, the cursor stays":     {[]string{"show", "w1", "--before", "40"}, func(url.Values) string { return "40" }, false, 1},
		"show, the cursor goes back": {[]string{"show", "w1", "--before", "40"}, func(url.Values) string { return "41" }, false, 1},
		"show, a negative cursor":    {[]string{"show", "w1"}, func(url.Values) string { return "-1" }, false, 1},
		"show, no row":               {[]string{"show", "w1"}, func(url.Values) string { return "30" }, true, 1},
	} {
		cursor, empty, asked = c.cursor, c.empty, 0
		out, err := g.owner(t, c.args...)
		if err == nil || err.Error() != errHubPage.Error() || asked != c.asks {
			t.Errorf("%s: %v after %d pages, want %d", label, err, asked, c.asks)
		}
		if c.args[0] == "list" && out != "" || c.args[0] == "show" && (!strings.HasPrefix(out, "hub:w1\n") || strings.Contains(out, "history:")) {
			t.Errorf("%s printed %q", label, out)
		}
	}
}

// TestNamesHubShowBefore: the flag's spellings are refused before any
// request, and with a name the caller may not read, or that does not exist,
// it answers what show answers.
func TestNamesHubShowBefore(t *testing.T) {
	requests := 0
	g := registeredRig(t, func(h http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { requests++; h.ServeHTTP(w, r) })
	})
	requests = 0
	for _, args := range [][]string{
		{"show", "w1", "--before", ""}, {"show", "w1", "--before", "0"}, {"show", "w1", "--before", "-3"}, {"show", "w1", "--before", "+3"},
		{"show", "w1", "--before", "03"}, {"show", "w1", "--before", "x"}, {"show", "w1", "--before", "9223372036854775808"},
		{"show", "w1", "--before", "3", "--json"}, {"list", "--before", "3"}, {"rights", "w1", "--before", "3"},
	} {
		if out, err := g.owner(t, args...); err == nil || out != "" || !strings.Contains(err.Error(), "--before") {
			t.Errorf("%q: %q, %v", args, out, err)
		}
	}
	if requests != 0 {
		t.Fatalf("%d requests for refused flags", requests)
	}
	g.configure(t, g.ts.URL, g.bob)
	for _, name := range []string{"w1", "nobody"} {
		out, err := g.owner(t, "show", name)
		out2, err2 := g.owner(t, "show", name, "--before", "3")
		if err == nil || err2 == nil || err.Error() != err2.Error() || out != "" || out2 != "" {
			t.Errorf("%s: %q %v, with --before %q %v", name, out, err, out2, err2)
		}
	}
}
