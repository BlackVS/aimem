package server

import (
	"encoding/json"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"aimem/internal/msgstore"
)

// A session's directory over TLS: the other names of its owner and the
// names whose owners gave it a right, each with its address, its role and
// whether it is enabled, and nothing else of another owner's names. The
// routes' credentials are in TestHubMessagesCredentialsByAction.
func TestHubDirectoryOverTLS(t *testing.T) {
	g := newHubRig(t)
	h := g.hubTalk(t)
	g.mustDo(t, "PUT", "/v1/hub/names/w3/state", g.env, `{"state":"disabled"}`, 200)
	g.mustDo(t, "PUT", "/v1/hub/names/x1/rights/w2", g.bob, "", 200)
	var got struct {
		Names []map[string]any `json:"names"`
	}
	if err := json.Unmarshal(g.mustDo(t, "POST", "/v1/hub/messages/directory", g.alice, agentBody("w2", h["w2"], ""), 200), &got); err != nil {
		t.Fatal(err)
	}
	want := []map[string]any{
		{"address": "hub:w1", "role": "r", "enabled": true},
		{"address": "hub:w3", "role": "r", "enabled": false},
		{"address": "hub:x1", "role": "r", "enabled": true},
	}
	if !reflect.DeepEqual(got.Names, want) {
		t.Fatalf("w2's directory: %+v", got.Names)
	}
	var x struct {
		Names []msgstore.DirEntry `json:"names"`
	}
	json.Unmarshal(g.mustDo(t, "POST", "/v1/hub/messages/directory", g.bob, agentBody("x1", h["x1"], ""), 200), &x)
	if len(x.Names) != 0 {
		t.Fatalf("x1's directory: %+v", x.Names)
	}
	g.assertNoSecretLeak(t)
}

// Giving and withdrawing over TLS: the owner's give answers the right,
// a rerun the same, and the answer does not tell whether the sender is
// registered; the administrator's give is owner_only before any lookup.
func TestHubRightsOverTLS(t *testing.T) {
	g := newHubRig(t)
	g.hubTalk(t)
	first := g.mustDo(t, "PUT", "/v1/hub/names/w1/rights/x1", g.alice, "", 200)
	if again := g.mustDo(t, "PUT", "/v1/hub/names/w1/rights/hub:x1", g.alice, "", 200); string(again) != string(first) {
		t.Fatalf("the rerun answers %s, the first %s", again, first)
	}
	var r msgstore.Right
	json.Unmarshal(first, &r)
	if r.Name != "hub:w1" || r.Sender != "hub:x1" || r.GivenAt == "" {
		t.Fatalf("the right: %s", first)
	}
	unreg := g.mustDo(t, "PUT", "/v1/hub/names/w1/rights/nobody", g.alice, "", 200)
	var u msgstore.Right
	json.Unmarshal(unreg, &u)
	if u.Name != r.Name || u.Sender != "hub:nobody" {
		t.Fatalf("an unregistered sender: %s", unreg)
	}
	if a := g.do(t, "PUT", "/v1/hub/names/w9/rights/x1", g.env, ""); a.status != 403 || a.code() != "owner_only" {
		t.Fatalf("the administrator's give of a name that is not there: %d %s", a.status, a.body)
	}
	var list struct {
		Rights []msgstore.Right `json:"rights"`
	}
	json.Unmarshal(g.mustDo(t, "GET", "/v1/hub/names/w1/rights", g.alice, "", 200), &list)
	if len(list.Rights) != 2 {
		t.Fatalf("rights on w1: %+v", list.Rights)
	}
	// Both spellings of the names answer the same addresses (the external
	// review of return 1: hub:x1 was shown as hub:hub:x1).
	for _, path := range []string{"/v1/hub/names/w1/rights/x1", "/v1/hub/names/w1/rights/hub:x1"} {
		var gone struct{ Name, Sender string }
		json.Unmarshal(g.mustDo(t, "DELETE", path, g.alice, "", 200), &gone)
		if gone.Name != "hub:w1" || gone.Sender != "hub:x1" {
			t.Fatalf("DELETE %s answered %+v", path, gone)
		}
	}
	json.Unmarshal(g.mustDo(t, "GET", "/v1/hub/rights", g.env, "", 200), &list)
	if len(list.Rights) != 1 || list.Rights[0].Sender != "hub:nobody" {
		t.Fatalf("every right, for the administrator: %+v", list.Rights)
	}
	g.assertNoSecretLeak(t)
}

// The send rule over TLS (H4): w1 writes to x1 of another owner under x1's
// owner's right, x1 replies in that conversation without a right of its
// own, and without the right the send answers as for a name not
// registered.
func TestHubSendUnderARightOverTLS(t *testing.T) {
	g := newHubRig(t)
	h := g.hubTalk(t)
	before := g.do(t, "POST", "/v1/hub/messages", g.alice, agentBody("w1", h["w1"], `"to":["x1"],"subject":"s","text":"t","idempotency_key":"before"`))
	if before.status == 200 || !strings.Contains(string(before.body), "no name x1 is registered") {
		t.Fatalf("without the right: %d %s", before.status, before.body)
	}
	g.mustDo(t, "PUT", "/v1/hub/names/x1/rights/w1", g.bob, "", 200)
	var m msgstore.Message
	json.Unmarshal(g.mustDo(t, "POST", "/v1/hub/messages", g.alice, agentBody("w1", h["w1"], `"to":["x1"],"subject":"s","text":"t","idempotency_key":"under"`), 200), &m)
	g.mustDo(t, "POST", "/v1/hub/messages", g.bob, agentBody("x1", h["x1"], `"conversation":"`+m.Conversation+`","reply_to":`+strconv.FormatInt(m.Seq, 10)+`,"subject":"re","text":"yes","idempotency_key":"reply"`), 200)
	g.assertNoSecretLeak(t)
}

// AC4: a grant on a project's board gives no right to write to a name, and
// a right gives no grant, in each direction.
func TestRightsAndGrantsAreSeparate(t *testing.T) {
	g := newHubRig(t)
	h := g.hubTalk(t)
	db, err := g.s.openAccess(false)
	if err != nil {
		t.Fatal(err)
	}
	snap, _ := db.Snapshot()
	bobID := ""
	for _, u := range snap.Users {
		if u.Name == "Bob" {
			bobID = u.ID
		}
	}
	const project = "0000000000000000000000000000000000000000000000000000000000000001"
	if err := db.SetGrant("admin", project, "user", bobID, true); err != nil {
		t.Fatal(err)
	}
	if err := db.SetGrant("admin", project, "user", g.aliceID, true); err != nil {
		t.Fatal(err)
	}
	// Both hold a write grant on one board: x1 still does not reach w1.
	r := g.do(t, "POST", "/v1/hub/messages", g.bob, agentBody("x1", h["x1"], `"to":["w1"],"subject":"s","text":"t","idempotency_key":"grant"`))
	if r.status == 200 || !strings.Contains(string(r.body), "no name w1 is registered") {
		t.Fatalf("a grant as a right: %d %s", r.status, r.body)
	}
	before, err := db.ProjectGrantees(project)
	if err != nil {
		t.Fatal(err)
	}
	g.mustDo(t, "PUT", "/v1/hub/names/w1/rights/x1", g.alice, "", 200)
	g.mustDo(t, "PUT", "/v1/hub/names/x1/rights/w1", g.bob, "", 200)
	after, err := db.ProjectGrantees(project)
	if err != nil || !reflect.DeepEqual(before, after) {
		t.Fatalf("a right changed the grants: %+v, then %+v (%v)", before, after, err)
	}
	snap2, _ := db.Snapshot()
	if len(snap2.Grants) != len(snap.Grants)+2 {
		t.Fatalf("grants: %d, then %d", len(snap.Grants), len(snap2.Grants))
	}
	// Without any grant the right alone is enough.
	if err := db.SetGrant("admin", project, "user", bobID, false); err != nil {
		t.Fatal(err)
	}
	g.mustDo(t, "POST", "/v1/hub/messages", g.bob, agentBody("x1", h["x1"], `"to":["w1"],"subject":"s","text":"t","idempotency_key":"right"`), 200)
}
