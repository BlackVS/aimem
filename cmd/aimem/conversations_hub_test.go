package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"aimem/internal/msgstore"
	"aimem/internal/msgstore/holdtest"
)

// hubPost sends a JSON body to the rig's hub with a bearer and answers the
// status and the decoded body.
func (g *hubNamesRig) hubPost(t *testing.T, path, bearer string, body any, out any) int {
	t.Helper()
	raw, _ := json.Marshal(body)
	req, _ := http.NewRequest("POST", g.ts.URL+path, bytes.NewReader(raw))
	req.Header.Set("Authorization", "Bearer "+bearer)
	resp, err := g.ts.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if out != nil {
		json.NewDecoder(resp.Body).Decode(out)
	}
	return resp.StatusCode
}

// conversationsAdmin runs a conversations hub command with the
// administrator's flags.
func (g *hubNamesRig) conversationsAdmin(t *testing.T, args ...string) (string, error) {
	t.Helper()
	full := append(append([]string{"hub"}, args...), "--hub", g.ts.URL, "--admin-token-file", g.tokenFile, "--hub-ca-file", g.caFile)
	env, out := g.env()
	err := runConversations(full, env)
	g.outputs = append(g.outputs, out.String())
	if err != nil {
		g.outputs = append(g.outputs, err.Error())
	}
	return out.String(), err
}

func (g *hubNamesRig) conversationsAdminOK(t *testing.T, args ...string) string {
	t.Helper()
	out, err := g.conversationsAdmin(t, args...)
	if err != nil {
		t.Fatalf("%v: %v\n%s", args, err, out)
	}
	return out
}

// TestConversationsHubCommands runs the administrator's commands in the
// order an operator does, each twice, the second time on the state the
// first one left: list, show, add, remove, held and release. No output
// holds a message's text or a local address.
func TestConversationsHubCommands(t *testing.T) {
	var mu sync.Mutex
	now := time.Date(2026, 12, 17, 9, 0, 0, 0, time.UTC)
	t.Cleanup(msgstore.ClockForTests(func() time.Time { mu.Lock(); defer mu.Unlock(); return now }))
	g := newHubNamesRig(t, nil)
	if out := g.conversationsAdminOK(t, "list"); !strings.Contains(out, "no hub conversations yet") {
		t.Fatalf("list on a fresh hub: %q", out)
	}
	if out := g.conversationsAdminOK(t, "held"); out != "no hub conversation is held\n" {
		t.Fatalf("held on a fresh hub: %q", out)
	}
	if _, err := g.conversationsAdmin(t, "show", "hub:c1"); err == nil || !strings.Contains(err.Error(), "no conversation hub:c1") {
		t.Fatalf("show on a fresh hub: %v", err)
	}
	handles := map[string]string{}
	for _, n := range []string{"w1", "w2", "w3"} {
		g.adminOK(t, "register", n, "--owner", "Alice", "--client", "codex", "--role", "r")
		g.ownerOK(t, "key", n)
		key := readKey(t, g.defaultKey(t, "h1", g.ts.URL, n))
		var c msgstore.Name
		if st := g.hubPost(t, "/v1/hub/names/"+n+"/claim", g.alice, map[string]any{"key": key, "session": "s-" + n}, &c); st != 200 {
			t.Fatalf("claim %s: %d", n, st)
		}
		handles[n] = c.Handle
	}
	send := func(subject, key string) int {
		return g.hubPost(t, "/v1/hub/messages", g.alice, map[string]any{"name": "w1", "session": "s-w1", "handle": handles["w1"],
			"conversation": map[bool]string{true: "", false: "hub:c1"}[key == "first"], "to": []string{"w2"}, "subject": subject,
			"text": "a text no command prints", "idempotency_key": key}, nil)
	}
	if st := send("first", "first"); st != 200 {
		t.Fatalf("first send: %d", st)
	}
	for i := 0; i < 2; i++ {
		if out := g.conversationsAdminOK(t, "list"); !strings.Contains(out, "hub:c1") || !strings.Contains(out, "hub:w1, hub:w2") {
			t.Fatalf("list %d: %q", i, out)
		}
		if out := g.conversationsAdminOK(t, "show", "hub:c1"); !strings.Contains(out, "hub:c1, started by hub:w1") || !strings.Contains(out, "hub:w2 accepted") {
			t.Fatalf("show %d: %q", i, out)
		}
	}
	if out := g.conversationsAdminOK(t, "add", "hub:c1", "hub:w3", "--with-history"); out != "added hub:w3 to hub:c1; it reads from the first message\n" {
		t.Fatalf("add: %q", out)
	}
	if _, err := g.conversationsAdmin(t, "add", "hub:c1", "hub:w3"); err == nil || !strings.Contains(err.Error(), "hub:w3 is already a participant of hub:c1") {
		t.Fatalf("add again: %v", err)
	}
	if out := g.conversationsAdminOK(t, "show", "c1"); !strings.Contains(out, "added   hub:w3 by admin ") {
		t.Fatalf("show after add: %q", out)
	}
	if out := g.conversationsAdminOK(t, "remove", "c1", "w3"); out != "removed hub:w3 from hub:c1; its next send or read there is refused\n" {
		t.Fatalf("remove: %q", out)
	}
	if _, err := g.conversationsAdmin(t, "remove", "c1", "w3"); err == nil || !strings.Contains(err.Error(), "hub:w3 is not a participant of hub:c1") {
		t.Fatalf("remove again: %v", err)
	}
	// A hold that a hub up to 0.29.0 left.
	oldHold := func(bound, kind, key string, limit int) {
		t.Helper()
		if err := holdtest.Write(msgstore.HubPath(g.reg.Root()), holdtest.Hold{Reg: "hub", Conv: 1, Bound: bound, Kind: kind, Key: key, Limit: limit, At: now, Refused: []string{"w1"}}); err != nil {
			t.Fatal(err)
		}
	}
	oldHold("pair per minute", "pair", "w1>w2", 4)
	var first string
	for i := 0; i < 2; i++ {
		out := g.conversationsAdminOK(t, "held")
		if !strings.HasPrefix(out, "HOLD  CONVERSATION") || !strings.Contains(out, "hub:c1") || !strings.Contains(out, "pair per minute (4)") || !strings.Contains(out, "hub:w1") {
			t.Fatalf("held %d: %q", i, out)
		}
		first = heldNumber(t, out)
	}
	mu.Lock()
	now = now.Add(time.Second)
	mu.Unlock()
	out := g.conversationsAdminOK(t, "release", "hub:c1", "--hold", first)
	if !strings.HasPrefix(out, "released the hold "+first+" of hub:c1, held at the bound pair per minute (4)") || !strings.Contains(out, hubReleaseNext) {
		t.Fatalf("release: %q", out)
	}
	released := "the hold " + first + " of hub:c1 is not held: it was released at "
	if _, err := g.conversationsAdmin(t, "release", "hub:c1", "--hold", first); err == nil || !strings.Contains(err.Error(), released) {
		t.Fatalf("release again: %v", err)
	}
	if out := g.conversationsAdminOK(t, "held"); out != "no hub conversation is held\n" {
		t.Fatalf("held after the release: %q", out)
	}
	// The same command again after a new hold at another bound: refused as
	// released, and the new hold stays open.
	oldHold("sender per minute", "sender", "w1", 6)
	second := heldNumber(t, g.conversationsAdminOK(t, "held"))
	if second == first {
		t.Fatalf("no new hold: %s", second)
	}
	if _, err := g.conversationsAdmin(t, "release", "hub:c1", "--hold", first); err == nil || !strings.Contains(err.Error(), released) {
		t.Fatalf("the first release again: %v", err)
	}
	if got := heldNumber(t, g.conversationsAdminOK(t, "held")); got != second {
		t.Fatalf("the new hold after the repeated release: %s", got)
	}
	if out := g.conversationsAdminOK(t, "release", "hub:c1", "--hold", second); !strings.HasPrefix(out, "released the hold "+second+" of hub:c1") {
		t.Fatalf("the new hold's release: %q", out)
	}
	for _, o := range g.outputs {
		if strings.Contains(o, "a text no command prints") || strings.Contains(o, "local:") || strings.Contains(o, "this machine") || strings.Contains(o, "aimem conversations release") {
			t.Fatalf("an output holds a text or a local address: %q", o)
		}
	}
}

// TestConversationsHubRefusesBeforeAnyRequest: a wrong command, argument
// or flag, a local address and a missing credential are refused before
// any request, in the hub's texts.
func TestConversationsHubRefusesBeforeAnyRequest(t *testing.T) {
	env := namesEnv{getenv: func(string) string { return "" }, out: &bytes.Buffer{}}
	for label, c := range map[string]struct {
		args []string
		want string
	}{
		"unknown":         {[]string{"hub", "drop"}, `unknown conversations hub command "drop"`},
		"no credential":   {[]string{"hub", "list"}, "is the hub administrator's: give --hub"},
		"local address":   {[]string{"hub", "show", "local:c1"}, `this hub knows only "hub" conversations`},
		"local name":      {[]string{"hub", "add", "hub:c1", "local:w1"}, `this hub knows only "hub" names`},
		"no conversation": {[]string{"hub", "release"}, "give one conversation, such as hub:c1"},
		"history":         {[]string{"hub", "remove", "c1", "w1", "--with-history"}, "does not take --with-history"},
		"arguments":       {[]string{"hub", "held", "c1"}, "conversations hub held takes no arguments"},
		"no hold":         {[]string{"hub", "release", "c1"}, "give the number of the hold to release with --hold N; `aimem conversations hub held` shows it"},
		"hold zero":       {[]string{"hub", "release", "c1", "--hold", "0"}, "give the number of the hold to release with --hold N"},
		"hold elsewhere":  {[]string{"hub", "held", "--hold", "1"}, "conversations hub held does not take --hold"},
	} {
		err := runConversations(c.args, env)
		if err == nil || !strings.Contains(err.Error(), c.want) || strings.Contains(err.Error(), "local:cN") {
			t.Errorf("%s: %v", label, err)
		}
	}
}

// TestConversationsHubOnAnOlderHub: a hub of a release without the hub's
// conversation routes, as its mux answers the administrator, reads as an
// older hub.
func TestConversationsHubOnAnOlderHub(t *testing.T) {
	older := func(h http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if strings.HasPrefix(r.URL.Path, "/v1/hub/conversations") || r.URL.Path == "/v1/hub/holds" {
				http.NotFound(w, r)
				return
			}
			h.ServeHTTP(w, r)
		})
	}
	g := newHubNamesRig(t, older)
	for _, args := range [][]string{{"list"}, {"show", "hub:c1"}, {"add", "hub:c1", "w1"}, {"remove", "hub:c1", "w1"}, {"held"}, {"release", "hub:c1", "--hold", "1"}} {
		if _, err := g.conversationsAdmin(t, args...); err == nil || err.Error() != errNoHubConversations.Error() {
			t.Errorf("%v: %v", args, err)
		}
	}
}

// TestConversationsHubLargeAnswer: a hub whose conversation answers are
// larger than the client reads. add and remove make their change and say
// so without reading the answer; show and list name the answer as too
// large, with the limit, instead of an unreadable one.
func TestConversationsHubLargeAnswer(t *testing.T) {
	large := func(h http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if !strings.HasPrefix(r.URL.Path, "/v1/hub/conversations") {
				h.ServeHTTP(w, r)
				return
			}
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, r)
			body := rec.Body.Bytes()
			if rec.Code == http.StatusOK && len(body) > 1 && body[0] == '{' {
				body = append([]byte(`{"pad":"`+strings.Repeat("x", hubAnswerLimit+1024)+`",`), body[1:]...)
			}
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(rec.Code)
			w.Write(body)
		})
	}
	g := newHubNamesRig(t, large)
	handles := map[string]string{}
	for _, n := range []string{"w1", "w2", "w3"} {
		g.adminOK(t, "register", n, "--owner", "Alice", "--client", "codex", "--role", "r")
		g.ownerOK(t, "key", n)
		key := readKey(t, g.defaultKey(t, "h1", g.ts.URL, n))
		var c msgstore.Name
		if st := g.hubPost(t, "/v1/hub/names/"+n+"/claim", g.alice, map[string]any{"key": key, "session": "s-" + n}, &c); st != 200 {
			t.Fatalf("claim %s: %d", n, st)
		}
		handles[n] = c.Handle
	}
	if st := g.hubPost(t, "/v1/hub/messages", g.alice, map[string]any{"name": "w1", "session": "s-w1", "handle": handles["w1"],
		"to": []string{"w2"}, "subject": "s", "text": "t", "idempotency_key": "k"}, nil); st != 200 {
		t.Fatalf("send: %d", st)
	}
	tooLarge := "the hub's answer is larger than the 1 MiB this command reads"
	for _, args := range [][]string{{"show", "hub:c1"}, {"list"}} {
		if _, err := g.conversationsAdmin(t, args...); err == nil || err.Error() != tooLarge {
			t.Errorf("%v: %v", args, err)
		}
	}
	if out := g.conversationsAdminOK(t, "add", "hub:c1", "w3"); out != "added hub:w3 to hub:c1; it reads from the next message\n" {
		t.Fatalf("add: %q", out)
	}
	// The change was made: a second add is refused as a participant's.
	if _, err := g.conversationsAdmin(t, "add", "hub:c1", "w3"); err == nil || !strings.Contains(err.Error(), "hub:w3 is already a participant of hub:c1") {
		t.Fatalf("add again: %v", err)
	}
	if out := g.conversationsAdminOK(t, "remove", "hub:c1", "w3"); out != "removed hub:w3 from hub:c1; its next send or read there is refused\n" {
		t.Fatalf("remove: %q", out)
	}
	if _, err := g.conversationsAdmin(t, "remove", "hub:c1", "w3"); err == nil || !strings.Contains(err.Error(), "hub:w3 is not a participant of hub:c1") {
		t.Fatalf("remove again: %v", err)
	}
}

// heldNumber is the number of the one hold the hub's held lists.
func heldNumber(t *testing.T, out string) string {
	t.Helper()
	lines := strings.Split(strings.TrimSpace(out), "\n")
	if len(lines) != 2 {
		t.Fatalf("held lists %d lines: %q", len(lines), out)
	}
	return strings.Fields(lines[1])[0]
}

// TestConversationsHubInterruptedAnswer: the hub answers add and remove
// with a success status and a body that is cut before its end. The change
// is made, and the commands, which do not use the body, report it.
func TestConversationsHubInterruptedAnswer(t *testing.T) {
	cut := func(h http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if !strings.Contains(r.URL.Path, "/participants") {
				h.ServeHTTP(w, r)
				return
			}
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, r)
			body := rec.Body.Bytes()
			if rec.Code == http.StatusOK {
				// The length promised is longer than the body sent: the
				// connection ends inside the body.
				w.Header().Set("Content-Length", strconv.Itoa(len(body)+64))
			}
			w.WriteHeader(rec.Code)
			w.Write(body)
		})
	}
	g := newHubNamesRig(t, cut)
	handles := map[string]string{}
	for _, n := range []string{"w1", "w2", "w3"} {
		g.adminOK(t, "register", n, "--owner", "Alice", "--client", "codex", "--role", "r")
		g.ownerOK(t, "key", n)
		key := readKey(t, g.defaultKey(t, "h1", g.ts.URL, n))
		var c msgstore.Name
		if st := g.hubPost(t, "/v1/hub/names/"+n+"/claim", g.alice, map[string]any{"key": key, "session": "s-" + n}, &c); st != 200 {
			t.Fatalf("claim %s: %d", n, st)
		}
		handles[n] = c.Handle
	}
	if st := g.hubPost(t, "/v1/hub/messages", g.alice, map[string]any{"name": "w1", "session": "s-w1", "handle": handles["w1"],
		"to": []string{"w2"}, "subject": "s", "text": "t", "idempotency_key": "k"}, nil); st != 200 {
		t.Fatalf("send: %d", st)
	}
	if out := g.conversationsAdminOK(t, "add", "hub:c1", "w3"); out != "added hub:w3 to hub:c1; it reads from the next message\n" {
		t.Fatalf("add: %q", out)
	}
	if _, err := g.conversationsAdmin(t, "add", "hub:c1", "w3"); err == nil || !strings.Contains(err.Error(), "hub:w3 is already a participant of hub:c1") {
		t.Fatalf("add again: %v", err)
	}
	if out := g.conversationsAdminOK(t, "remove", "hub:c1", "w3"); out != "removed hub:w3 from hub:c1; its next send or read there is refused\n" {
		t.Fatalf("remove: %q", out)
	}
	if _, err := g.conversationsAdmin(t, "remove", "hub:c1", "w3"); err == nil || !strings.Contains(err.Error(), "hub:w3 is not a participant of hub:c1") {
		t.Fatalf("remove again: %v", err)
	}
}
