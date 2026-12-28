package main

import (
	"bytes"
	"fmt"
	"net/http"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"aimem/internal/msgstore"
	"aimem/internal/msgstore/holdtest"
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

// TestConversationsHoldScenario: a hold that a service up to 0.29.0 left,
// the operator's list and release, through the real local service.
func TestConversationsHoldScenario(t *testing.T) {
	w := newNamesWorld(t)
	w.agent("arch")
	w.agent("worker")
	out, err := w.conv("held")
	if err != nil || !strings.Contains(out, "no conversation is held") {
		t.Fatalf("held, none: %q %v", out, err)
	}
	if code, body := w.send("arch", map[string]any{"to": []string{"worker"}, "subject": "ping", "text": "t", "idempotency_key": "p0"}); code != 200 {
		t.Fatalf("send: %d %s", code, body)
	}
	oldLocalHold(t, w.root, 1, "arch", "worker")
	// no field of an agent's send releases: an unknown field is refused
	for _, p := range [][2]string{{"arch", "worker"}, {"worker", "arch"}} {
		for _, f := range []string{"release", "released", "unhold", "override", "force"} {
			code, body := w.send(p[0], map[string]any{"conversation": "local:c1", "to": []string{p[1]}, "subject": "x", "text": "t", "idempotency_key": "f-" + p[0] + f, f: true})
			if code != 400 {
				t.Fatalf("a send by %s with %q: %d %s", p[0], f, code, body)
			}
		}
	}
	out, err = w.conv("held")
	if err != nil || !strings.Contains(out, "local:c1") || !strings.Contains(out, "pair per minute (4)") || !strings.Contains(out, "local:arch") {
		t.Fatalf("held:\n%s %v", out, err)
	}
	releaseHold(t, w, "c1", "released local:c1, held at the bound pair per minute (4)", 1)
	if code, body := w.send("arch", map[string]any{"conversation": "local:c1", "to": []string{"worker"}, "subject": "ping", "text": "t", "idempotency_key": "p5"}); code != 200 {
		t.Fatalf("the send after the release: %d %s", code, body)
	}
	if out, err = w.conv("held"); err != nil || !strings.Contains(out, "no conversation is held") {
		t.Fatalf("held after the release: %q %v", out, err)
	}
	for _, c := range [][]string{{"release", "c1"}, {"release", "local:c9"}, {"release"}, {"release", "arch"}, {"held", "x"}, {"bounds", "x"}} {
		if _, err := w.conv(c...); err == nil {
			t.Errorf("conversations %v succeeded", c)
		}
	}
	db, err := msgstore.Open(w.root)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Release("local:c1", "operator"); err == nil || !strings.Contains(err.Error(), "local:c1 is not held") {
		t.Fatalf("a second release: %v", err)
	}
}

// TestConversationsLongReplyChain: two names answer each other well past
// the 20 replies that held a conversation up to 0.28.0, through the real
// local service. The clock moves on, so no rate is reached.
func TestConversationsLongReplyChain(t *testing.T) {
	var mu sync.Mutex
	now := time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC)
	t.Cleanup(msgstore.ClockForTests(func() time.Time { mu.Lock(); defer mu.Unlock(); return now }))
	w := newNamesWorld(t)
	w.agent("arch")
	w.agent("worker")
	if code, body := w.send("arch", map[string]any{"to": []string{"worker"}, "subject": "task", "text": "t", "idempotency_key": "r0"}); code != 200 {
		t.Fatalf("the first message: %d %s", code, body)
	}
	who := []string{"arch", "worker"}
	for i := 1; i <= 25; i++ {
		mu.Lock()
		now = now.Add(2 * time.Minute)
		mu.Unlock()
		if code, body := w.send(who[i%2], map[string]any{"conversation": "local:c1", "reply_to": i, "subject": "re", "text": "t", "idempotency_key": fmt.Sprintf("r%d", i)}); code != 200 {
			t.Fatalf("reply %d: %d %s", i, code, body)
		}
	}
	if code, body := namesFind(t, "arch", map[string]any{"conversation": "local:c1", "seq": 26}); code != 200 || !strings.Contains(body, `"from":"worker"`) {
		t.Fatalf("the last reply: %d %s", code, body)
	}
	if out, err := w.conv("held"); err != nil || !strings.Contains(out, "no conversation is held") {
		t.Fatalf("held: %q %v", out, err)
	}
}

// The commands beside a service up to 0.28.0, whose answers still have the
// depth of a chain: they print it as that service has it.
func TestConversationsBesideAnOlderService(t *testing.T) {
	answers := map[string]string{
		"/v1/bounds": `[{"name":"chain depth","kind":"chain","limit":20},{"name":"pair per minute","kind":"pair","limit":4,"per":"minute"}]`,
		"/v1/holds":  `[{"conversation":"local:c1","bound":"chain depth","limit":20,"by":"local:arch","held_at":"T","refused":1}]`,
	}
	for command, want := range map[string]string{"bounds": "chain depth      20 replies deep", "held": "chain depth (20)"} {
		var out bytes.Buffer
		err := runConversations([]string{command}, namesEnv{out: &out, call: func(_, path string, _ any) (int, []byte, error) { return 200, []byte(answers[path]), nil }})
		if err != nil || !strings.Contains(out.String(), want) {
			t.Fatalf("%s: %v\n%s", command, err, out.String())
		}
	}
}

// oldLocalHold holds local:cCONV for from's messages to to, as a service up
// to 0.29.0 did at the rate of a pair.
func oldLocalHold(t *testing.T, root string, conv int64, from, to string) {
	t.Helper()
	if err := holdtest.Write(filepath.Join(msgstore.Dir(root), "messages.db"), holdtest.Hold{Reg: "local", Conv: conv, Bound: "pair per minute", Kind: "pair",
		Key: from + ">" + to, Limit: 4, At: time.Now(), Refused: []string{from}}); err != nil {
		t.Fatal(err)
	}
}

// releaseHold runs `aimem conversations release` from this test process,
// and the service answers it by who called (rule W4). Without a terminal
// (Linux and macOS CI) or under a client, it is refused with the text for
// a model and the hold stays; opening the store, as a start of the service
// does, then ends it, so the scenario goes on. From a person's
// terminal, or on Windows outside a client, it is carried out and prints
// the hold it ended. Either way the hold is gone afterwards. A person's release and its refusal, each forced, are
// pinned in internal/server (TestReleaseGuardOverTheSocket).
func releaseHold(t *testing.T, w *namesWorld, arg, wantOut string, refused int64) {
	t.Helper()
	out, err := w.conv("release", arg)
	if err == nil {
		if !strings.Contains(out, wantOut) || !strings.Contains(out, fmt.Sprintf("sends refused while held: %d", refused)) || !strings.Contains(out, releaseNext) {
			t.Fatalf("release: %q", out)
		}
		return
	}
	if !strings.Contains(err.Error(), "refused: releasing a held conversation is the operator's command") || !strings.Contains(err.Error(), "`aimem conversations release local:c1`; do not look for another way") {
		t.Fatalf("release: %v", err)
	}
	if held, err := w.conv("held"); err != nil || !strings.Contains(held, "local:c1") {
		t.Fatalf("held after the refused release: %q %v", held, err)
	}
	db, err := msgstore.Open(w.root)
	if err != nil {
		t.Fatal(err)
	}
	db.Close()
}

func namesFind(t *testing.T, name string, req map[string]any) (int, string) {
	t.Helper()
	req["name"], req["session"] = name, "s-"+name
	code, data, err := namesSocket(http.MethodPost, "/v1/messages/find", req)
	if err != nil {
		t.Fatal(err)
	}
	return code, string(data)
}

// TestRecordWithoutRecipients: a refused send whose recipients were all
// disabled names has none to print, and the record says so.
func TestRecordWithoutRecipients(t *testing.T) {
	var out bytes.Buffer
	e := msgstore.BoundEntry{ID: 1, Kind: "refused", Bound: "name-hour", By: "a", Count: 1, Limit: 40, Conversation: "local:c1", FreeAt: "2026-12-23T10:00:00Z"}
	if err := printRecord(namesEnv{out: &out}, recordAnswer{Entries: []msgstore.BoundEntry{e}}, false); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "in local:c1 to no deliverable recipients; free at 2026-12-23T10:00:00Z") {
		t.Fatal(out.String())
	}
}
