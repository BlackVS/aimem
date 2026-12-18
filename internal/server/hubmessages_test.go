package server

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"aimem/internal/msgstore"
)

// hubTalk registers w1, w2 and w3 for Alice and x1 for Bob, sets each key,
// claims w1, w2 and x1 for the sessions s-NAME, and sends w1's first
// message to w2, which opens hub:c1. It answers each claim's handle.
func (g *hubRig) hubTalk(t *testing.T) map[string]string {
	t.Helper()
	handles := map[string]string{}
	for _, n := range []struct{ name, owner, token string }{{"w1", "Alice", g.alice}, {"w2", "Alice", g.alice}, {"w3", "Alice", g.alice}, {"x1", "Bob", g.bob}} {
		g.mustDo(t, "POST", "/v1/hub/names", g.env, `{"name":"`+n.name+`","owner":"`+n.owner+`","client":"codex","role":"r"}`, 201)
		g.mustDo(t, "PUT", "/v1/hub/names/"+n.name+"/key", n.token, `{"key_digest":"`+msgstore.Digest(hubNameKey)+`"}`, 200)
		if n.name == "w3" {
			continue
		}
		var c msgstore.Name
		json.Unmarshal(g.mustDo(t, "POST", "/v1/hub/names/"+n.name+"/claim", n.token, `{"key":"`+hubNameKey+`","session":"s-`+n.name+`"}`, 200), &c)
		if !strings.HasPrefix(c.Handle, msgstore.HandlePrefix) {
			t.Fatalf("claim of %s: no handle", n.name)
		}
		handles[n.name] = c.Handle
	}
	g.mustDo(t, "POST", "/v1/hub/messages", g.alice, agentBody("w1", handles["w1"], `"to":["w2"],"subject":"first","text":"`+hubSecretText+`","idempotency_key":"first"`), 200)
	return handles
}

// hubSecretText is a message's text: no log line may hold it.
const hubSecretText = "the text of a message that no log line holds"

// agentBody is a session's request body for the hub name name.
func agentBody(name, handle, rest string) string {
	b := `{"name":"` + name + `","session":"s-` + name + `","handle":"` + handle + `"`
	if rest != "" {
		b += "," + rest
	}
	return b + "}"
}

// hubMessageRoutesFor is every hub conversation route with a body its
// rightful credential sends: w2's send, fetch, find and directory, and the
// administrator's routes on hub:c1.
func hubMessageRoutesFor(h map[string]string) [][3]string {
	return [][3]string{
		{"POST", "/v1/hub/messages", agentBody("w2", h["w2"], `"conversation":"hub:c1","to":["w1"],"subject":"s","text":"t","idempotency_key":"k-matrix"`)},
		{"POST", "/v1/hub/messages/deliver", agentBody("w2", h["w2"], `"fetch_key":"f-matrix","point":"prompt"`)},
		{"POST", "/v1/hub/messages/find", agentBody("w2", h["w2"], `"message":"hub:c1#1"`)},
		{"POST", "/v1/hub/messages/directory", agentBody("w2", h["w2"], "")},
		{"GET", "/v1/hub/conversations", ""},
		{"GET", "/v1/hub/conversations/c1", ""},
		{"POST", "/v1/hub/conversations/c1/participants", `{"name":"w3"}`},
		{"DELETE", "/v1/hub/conversations/c1/participants/w2", ""},
		{"GET", "/v1/hub/holds", ""},
		{"POST", "/v1/hub/conversations/c1/release", `{"hold":1}`},
	}
}

func agentRoute(path string) bool { return strings.HasPrefix(path, "/v1/hub/messages") }

// TestHubMessagesRequireTLS: every route over the plain listener, with the
// administrator's and the owner's credentials, and over the socket's
// handler, is refused with tls_required, and no hub.db appears.
func TestHubMessagesRequireTLS(t *testing.T) {
	g := newHubRig(t)
	local := g.s.LocalHandler()
	for _, rt := range hubMessageRoutesFor(map[string]string{"w2": msgstore.HandlePrefix + "x"}) {
		for _, bearer := range []string{g.env, g.alice} {
			r := g.call(t, g.plain, rt[0], rt[1], bearer, nil, rt[2], true)
			if r.status != 403 || r.code() != "tls_required" {
				t.Errorf("%s %s over plain HTTP: %d %s", rt[0], rt[1], r.status, r.body)
			}
		}
		w := httptest.NewRecorder()
		local.ServeHTTP(w, httptest.NewRequest(rt[0], rt[1], strings.NewReader(rt[2])))
		if w.Code != 403 || !strings.Contains(w.Body.String(), `"tls_required"`) {
			t.Errorf("%s %s over the socket: %d %s", rt[0], rt[1], w.Code, w.Body)
		}
	}
	if _, err := os.Lstat(msgstore.HubPath(g.s.reg.Root())); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("hub.db exists after refused requests: %v", err)
	}
}

// TestHubMessagesWithoutAStore: a hub that never registered a hub name
// answers a session's route as for a name that is not there, a listing
// empty and a conversation's route as for one that does not exist, and
// creates no hub.db.
func TestHubMessagesWithoutAStore(t *testing.T) {
	g := newHubRig(t)
	for _, rt := range hubMessageRoutesFor(map[string]string{"w2": msgstore.HandlePrefix + "x"}) {
		bearer, want, text := g.env, 404, "no conversation hub:c1"
		switch {
		case agentRoute(rt[1]):
			bearer, text = g.alice, "no hub name w2 is registered for you"
		case rt[0] == "GET" && (rt[1] == "/v1/hub/conversations" || rt[1] == "/v1/hub/holds"):
			want, text = 200, "[]"
		}
		r := g.do(t, rt[0], rt[1], bearer, rt[2])
		if r.status != want || !strings.Contains(string(r.body), text) {
			t.Errorf("%s %s without a store: %d %s, want %d with %q", rt[0], rt[1], r.status, r.body, want, text)
		}
	}
	for _, path := range []string{"/v1/hub/conversations/local:c1", "/v1/hub/conversations/c0"} {
		r := g.do(t, "GET", path, g.env, "")
		if r.status != 400 || strings.Contains(string(r.body), "local:cN") {
			t.Errorf("%s without a store: %d %s", path, r.status, r.body)
		}
	}
	if _, err := os.Lstat(msgstore.HubPath(g.s.reg.Root())); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("a route created hub.db: %v", err)
	}
}

// TestHubMessagesCredentialsByAction is section 1 of comment 909 over TLS:
// each route with each credential kind. A session's route acts only for
// the name's owner with the session and its handle; the administrator gets
// owner_only there and acts on its own routes, where every user's token
// gets admin_only before any lookup; another user's token gets the answer
// for a name nobody registered.
func TestHubMessagesCredentialsByAction(t *testing.T) {
	g := newHubRig(t)
	h := g.hubTalk(t)
	type cred struct{ label, bearer string }
	creds := []cred{{"admin", g.env}, {"owner", g.alice}, {"other", g.bob}, {"read-only", g.readOnly},
		{"project", g.project}, {"peer", g.peer}, {"writer", g.writer}, {"revoked", g.revoked}, {"none", ""}}
	for _, rt := range hubMessageRoutesFor(h) {
		for _, c := range creds {
			t.Run(rt[0]+" "+rt[1]+"/"+c.label, func(t *testing.T) {
				r := g.do(t, rt[0], rt[1], c.bearer, rt[2])
				agent := agentRoute(rt[1])
				switch {
				case c.label == "none" || c.label == "revoked":
					if r.status != 401 {
						t.Fatalf("got %d %s, want 401", r.status, r.body)
					}
				case c.label == "read-only" || c.label == "project" || c.label == "writer":
					if r.status != 403 || r.code() != "credential_refused" {
						t.Fatalf("got %d %s, want 403 credential_refused", r.status, r.body)
					}
				case c.label == "peer":
					if r.status != 401 && r.status != 403 {
						t.Fatalf("got %d %s, want a refusal", r.status, r.body)
					}
				case c.label == "admin" && agent:
					if r.status != 403 || r.code() != "owner_only" {
						t.Fatalf("got %d %s, want 403 owner_only", r.status, r.body)
					}
				case c.label == "admin":
					// The release of a conversation that is not held reaches
					// the store and is refused there.
					if strings.HasSuffix(rt[1], "/release") {
						if r.status != 404 || !strings.Contains(string(r.body), "hub:c1 has no open hold 1") {
							t.Fatalf("got %d %s", r.status, r.body)
						}
						return
					}
					if r.status != 200 {
						t.Fatalf("got %d %s, want 200", r.status, r.body)
					}
				case !agent:
					if r.status != 403 || r.code() != "admin_only" {
						t.Fatalf("got %d %s, want 403 admin_only", r.status, r.body)
					}
				case c.label == "owner":
					if r.status != 200 {
						t.Fatalf("got %d %s, want 200", r.status, r.body)
					}
				default: // another user's token, for Alice's name
					if r.status != 404 || r.code() != "not_found" || !strings.Contains(string(r.body), "no hub name w2 is registered for you") {
						t.Fatalf("got %d %s, want the unknown name's 404", r.status, r.body)
					}
					u := g.do(t, rt[0], rt[1], c.bearer, strings.Replace(rt[2], `"name":"w2"`, `"name":"w9"`, 1))
					if u.status != 404 || strings.ReplaceAll(string(u.body), "w9", "w2") != string(r.body) {
						t.Fatalf("an unregistered name answers %d %s, another's %d %s", u.status, u.body, r.status, r.body)
					}
				}
			})
		}
	}
	t.Run("the same owner without the live handle", func(t *testing.T) {
		for label, handle := range map[string]string{"another name's": h["w1"], "empty": "", "a made one": msgstore.HandlePrefix + strings.Repeat("A", 43)} {
			for _, rt := range hubMessageRoutesFor(map[string]string{"w2": handle})[:4] {
				r := g.do(t, rt[0], rt[1], g.alice, rt[2])
				if r.status != 403 || r.code() != "not_holder" || (handle != "" && strings.Contains(string(r.body), handle)) {
					t.Fatalf("%s handle, %s: %d %s", label, rt[1], r.status, r.body)
				}
			}
		}
	})
	g.assertNoSecretLeak(t)
}

// errorText is the text of a refusal's body.
func errorText(body []byte) string {
	var e struct {
		Error   string `json:"error"`
		Message string `json:"message"`
	}
	json.Unmarshal(body, &e)
	return e.Error + e.Message
}

// TestHubMessagesOverTLS runs the plain path once over TLS: a send with a
// recipient of another owner, a fetch asked twice under its key, a find,
// another owner's name refused the conversation as one that does not
// exist, the administrator's listing, admission and removal recorded with
// its credential, a hold, its release once, and the release's notice. No
// log line holds a message's text or a handle.
func TestHubMessagesOverTLS(t *testing.T) {
	var mu sync.Mutex
	now := time.Date(2026, 12, 17, 9, 0, 0, 0, time.UTC)
	t.Cleanup(msgstore.ClockForTests(func() time.Time { mu.Lock(); defer mu.Unlock(); return now }))
	g := newHubRig(t)
	h := g.hubTalk(t)

	var m msgstore.Message
	json.Unmarshal(g.mustDo(t, "POST", "/v1/hub/messages", g.alice, agentBody("w1", h["w1"], `"conversation":"hub:c1","to":["w2","x1"],"subject":"second","text":"`+hubSecretText+`","idempotency_key":"second"`), 200), &m)
	got := map[string]string{}
	for _, r := range m.Recipients {
		got[r.Name] = r.Status + " " + r.Reason
	}
	if m.Address != "hub:c1#2" || got["w2"] != "accepted " || got["x1"] != "undeliverable no name x1 is registered" {
		t.Fatalf("send: %+v", m)
	}
	alone := g.do(t, "POST", "/v1/hub/messages", g.alice, agentBody("w1", h["w1"], `"to":["x1"],"subject":"s","text":"t","idempotency_key":"alone"`))
	if alone.status != 422 || errorText(alone.body) != "no recipient can be reached, so nothing was stored: no name x1 is registered" {
		t.Fatalf("a send to another owner's name alone: %d %s", alone.status, alone.body)
	}

	// A given limit of 0 is refused before anything is marked (return 1
	// of #504, B2): the fetch below still reads both messages.
	if r := g.do(t, "POST", "/v1/hub/messages/deliver", g.alice, agentBody("w2", h["w2"], `"fetch_key":"f0","point":"prompt","limit":0`)); r.status != 400 || !strings.Contains(errorText(r.body), "limit is from") {
		t.Fatalf("a fetch with limit 0: %d %s", r.status, r.body)
	}
	fetch := agentBody("w2", h["w2"], `"fetch_key":"f1","point":"prompt"`)
	first := g.mustDo(t, "POST", "/v1/hub/messages/deliver", g.alice, fetch, 200)
	again := g.mustDo(t, "POST", "/v1/hub/messages/deliver", g.alice, fetch, 200)
	var d1, d2 msgstore.Delivery
	json.Unmarshal(first, &d1)
	json.Unmarshal(again, &d2)
	if strings.Join(d1.Read, " ") != "hub:c1#1 hub:c1#2" || strings.Join(d2.Read, " ") != strings.Join(d1.Read, " ") || !strings.Contains(d1.Text, "through the hub") {
		t.Fatalf("a fetch and its repeat: %+v / %+v", d1, d2)
	}
	// A JSON null is no limit.
	g.mustDo(t, "POST", "/v1/hub/messages/deliver", g.alice, agentBody("w2", h["w2"], `"fetch_key":"f-null","point":"prompt","limit":null`), 200)
	for field, value := range map[string]string{"deadline": `"2026-12-17T09:00:00Z"`, "mark": `"running"`} {
		r := g.do(t, "POST", "/v1/hub/messages/deliver", g.alice, agentBody("w2", h["w2"], `"fetch_key":"f2","point":"prompt","`+field+`":`+value))
		if r.status != 400 || !strings.Contains(errorText(r.body), "the hub's fetch takes no "+field) {
			t.Fatalf("a fetch with %s: %d %s", field, r.status, r.body)
		}
	}
	for field, body := range map[string]string{
		"from":       agentBody("w1", h["w1"], `"from":"w2","to":["w2"],"subject":"s","text":"t","idempotency_key":"f"`),
		"fetch_key":  agentBody("w1", h["w1"], `"fetch_key":"x","to":["w2"],"subject":"s","text":"t","idempotency_key":"f"`),
		"local name": `{"name":"local:w1","session":"s-w1","handle":"` + h["w1"] + `","to":["w2"],"subject":"s","text":"t","idempotency_key":"f"}`,
	} {
		r := g.do(t, "POST", "/v1/hub/messages", g.alice, body)
		if r.status != 400 || strings.Contains(string(r.body), h["w1"]) {
			t.Fatalf("a send with %s: %d %s", field, r.status, r.body)
		}
	}

	var th msgstore.Thread
	json.Unmarshal(g.mustDo(t, "POST", "/v1/hub/messages/find", g.alice, agentBody("w2", h["w2"], `"message":"hub:c1#2"`), 200), &th)
	if len(th.Messages) != 1 || th.Messages[0].Address != "hub:c1#2" {
		t.Fatalf("find: %+v", th)
	}
	for _, conv := range []string{"c1", "c9"} {
		r := g.do(t, "POST", "/v1/hub/messages/find", g.bob, agentBody("x1", h["x1"], `"message":"hub:`+conv+`#1"`))
		if r.status != 404 || errorText(r.body) != "no conversation hub:"+conv {
			t.Fatalf("another owner's name reads hub:%s#1: %d %s", conv, r.status, r.body)
		}
	}

	var list struct {
		Conversations []msgstore.Conversation `json:"conversations"`
	}
	json.Unmarshal(g.mustDo(t, "GET", "/v1/hub/conversations", g.env, "", 200), &list)
	if len(list.Conversations) != 1 || list.Conversations[0].Address != "hub:c1" || list.Conversations[0].Creator != "w1" {
		t.Fatalf("list: %+v", list)
	}
	if r := g.do(t, "POST", "/v1/hub/conversations/c1/participants", g.env, `{"name":"x1"}`); r.status != 400 || !strings.Contains(errorText(r.body), "belongs to another hub user") {
		t.Fatalf("admit another owner's name: %d %s", r.status, r.body)
	}
	g.mustDo(t, "POST", "/v1/hub/conversations/hub:c1/participants", g.env, `{"name":"hub:w3","history":true}`, 200)
	var c msgstore.Conversation
	json.Unmarshal(g.mustDo(t, "DELETE", "/v1/hub/conversations/c1/participants/w3", g.env, "", 200), &c)
	var actors []string
	for _, a := range c.Admissions {
		if a.Name == "w3" {
			actors = append(actors, a.Actor)
		}
	}
	if len(actors) != 2 || !strings.HasPrefix(actors[0], "admin ") || actors[0] != actors[1] {
		t.Fatalf("w3's admission and removal recorded by %v", actors)
	}
	for _, hm := range c.History {
		if strings.Contains(hm.Text, hubSecretText) {
			t.Fatal("show gave a message's text")
		}
	}

	// A hold: the pair w1>w2 reaches 4 a minute; the conversation is held.
	var held error
	for i := 0; i < 4 && held == nil; i++ {
		r := g.do(t, "POST", "/v1/hub/messages", g.alice, agentBody("w1", h["w1"], `"conversation":"hub:c1","to":["w2"],"subject":"burst","text":"t","idempotency_key":"burst-`+string(rune('a'+i))+`"`))
		if r.status == 409 {
			held = errors.New(errorText(r.body))
		}
	}
	if held == nil || !strings.Contains(held.Error(), "the hub's administrator releases it with `aimem conversations hub release hub:c1 --hold N`, N from `aimem conversations hub held`") {
		t.Fatalf("no hold: %v", held)
	}
	var holds []msgstore.Hold
	json.Unmarshal(g.mustDo(t, "GET", "/v1/hub/holds", g.env, "", 200), &holds)
	if len(holds) != 1 || holds[0].Conversation != "hub:c1" || holds[0].By != "hub:w1" || holds[0].Number == 0 {
		t.Fatalf("holds: %+v", holds)
	}
	firstHold := holds[0].Number
	if strings.Contains(held.Error(), fmt.Sprintf("--hold %d", firstHold)) {
		t.Fatalf("an agent's text shows the hold's number: %v", held)
	}
	release := func(n int64) string { return fmt.Sprintf(`{"hold":%d}`, n) }
	if r := g.do(t, "POST", "/v1/hub/conversations/c1/release", g.alice, release(firstHold)); r.status != 403 || r.code() != "admin_only" {
		t.Fatalf("an owner's release: %d %s", r.status, r.body)
	}
	for _, body := range []string{"", `{}`, `{"hold":0}`, `{"hold":"1"}`, `{"hold":1,"x":1}`} {
		if r := g.do(t, "POST", "/v1/hub/conversations/c1/release", g.env, body); r.status != 400 {
			t.Fatalf("release with %q: %d %s", body, r.status, r.body)
		}
	}
	mu.Lock()
	now = now.Add(time.Second)
	mu.Unlock()
	var released msgstore.Hold
	json.Unmarshal(g.mustDo(t, "POST", "/v1/hub/conversations/c1/release", g.env, release(firstHold), 200), &released)
	if released.Number != firstHold || released.ReleasedAt == "" {
		t.Fatalf("the release: %+v", released)
	}
	alreadyReleased := fmt.Sprintf("the hold %d of hub:c1 is not held: it was released at ", firstHold)
	if r := g.do(t, "POST", "/v1/hub/conversations/c1/release", g.env, release(firstHold)); r.status != 404 || !strings.HasPrefix(errorText(r.body), alreadyReleased) {
		t.Fatalf("a second release: %d %s", r.status, r.body)
	}
	var notice msgstore.Delivery
	json.Unmarshal(g.mustDo(t, "POST", "/v1/hub/messages/deliver", g.alice, agentBody("w1", h["w1"], `"fetch_key":"f-w1","point":"prompt"`), 200), &notice)
	if !strings.Contains(notice.Text, "This conversation is released") || strings.Contains(notice.Text, "local:") {
		t.Fatalf("the release's notice: %q", notice.Text)
	}
	// The first release again after a new hold at another bound: refused
	// as released, and the new hold stays open with one notice of a release.
	var reheld error
	for i := 0; i < 8 && reheld == nil; i++ {
		r := g.do(t, "POST", "/v1/hub/messages", g.alice, agentBody("w1", h["w1"], `"conversation":"hub:c1","to":["w2"],"subject":"more","text":"t","idempotency_key":"more-`+string(rune('a'+i))+`"`))
		if r.status == 409 {
			reheld = errors.New(errorText(r.body))
		}
	}
	holds = nil
	json.Unmarshal(g.mustDo(t, "GET", "/v1/hub/holds", g.env, "", 200), &holds)
	if reheld == nil || len(holds) != 1 || holds[0].Number == firstHold {
		t.Fatalf("no new hold: %v %+v", reheld, holds)
	}
	secondHold := holds[0].Number
	if r := g.do(t, "POST", "/v1/hub/conversations/c1/release", g.env, release(firstHold)); r.status != 404 || !strings.HasPrefix(errorText(r.body), alreadyReleased) {
		t.Fatalf("the first release again: %d %s", r.status, r.body)
	}
	holds = nil
	json.Unmarshal(g.mustDo(t, "GET", "/v1/hub/holds", g.env, "", 200), &holds)
	if len(holds) != 1 || holds[0].Number != secondHold {
		t.Fatalf("the new hold after the repeated release: %+v", holds)
	}
	var notices msgstore.Delivery
	json.Unmarshal(g.mustDo(t, "POST", "/v1/hub/messages/deliver", g.alice, agentBody("w1", h["w1"], `"fetch_key":"f-w1-again","point":"prompt"`), 200), &notices)
	if strings.Contains(notices.Text, "This conversation is released") {
		t.Fatalf("a second notice of a release: %q", notices.Text)
	}
	g.mustDo(t, "POST", "/v1/hub/conversations/c1/release", g.env, release(secondHold), 200)
	mu.Lock()
	now = now.Add(2 * time.Hour)
	mu.Unlock()
	g.mustDo(t, "POST", "/v1/hub/messages", g.alice, agentBody("w1", h["w1"], `"conversation":"hub:c1","to":["w2"],"subject":"after","text":"t","idempotency_key":"after"`), 200)

	logs := g.logs.String()
	for label, secret := range map[string]string{"a message's text": hubSecretText, "w1's handle": h["w1"], "w2's handle": h["w2"], "x1's handle": h["x1"], "a handle's prefix": msgstore.HandlePrefix} {
		if strings.Contains(logs, secret) {
			t.Fatalf("the log holds %s", label)
		}
	}
	if !strings.Contains(logs, "hub message sent") || !strings.Contains(logs, "hub conversation released") {
		t.Fatalf("the log has no line of the sends or the release:\n%s", logs)
	}
	g.assertNoSecretLeak(t)
}
