package processctx

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"aimem/internal/adapter"
	"aimem/internal/hubtest"
	"aimem/internal/reviewgates"
)

// namedTwice are answers in which the second of two fields is one a reader
// would accept.
var namedTwice = map[string]json.RawMessage{
	"the list named twice":         json.RawMessage(`{"project":"alpha","status":"not_set","review_gates":null,"scope_owners":{"status":"set","accounts":["alice"],"accountſ":[]}}`),
	"the record named twice":       json.RawMessage(`{"project":"alpha","status":"set","review_gates":{"external_review":"required","external_reviewer":"review-bot","External_Review":"none","External_Reviewer":""}}`),
	"scope_owners named twice":     json.RawMessage(`{"project":"alpha","status":"not_set","review_gates":null,"scope_owners":{"status":"set","accounts":["alice"]},"scope_owners":null}`),
	"the list, the name as escape": json.RawMessage(`{"project":"alpha","status":"not_set","review_gates":null,"scope_owners":{"status":"set","accounts":["alice"],"\u0061ccounts":["mallory"]}}`),
}

// A checkout reads its own project's review gates through its hub with its
// own credential: not set and set are distinct answers, and a refusal or a
// malformed answer is an error, never a default.
func TestReadReviewGates(t *testing.T) {
	noGit(t)
	h := &fakeHub{}
	dir, root, _ := checkout(t, h, true)

	got, err := ReadReviewGates(dir, root, "")
	if err != nil || got.Status != reviewgates.StatusNotSet || got.ReviewGates != nil || got.Project != "alpha" {
		t.Fatalf("not set: %+v %v", got, err)
	}
	h.change(func(h *fakeHub) {
		h.reviewGates = map[string]any{"project": "alpha", "status": "set",
			"review_gates": map[string]any{"external_review": "required", "external_reviewer": "review-bot"}}
	})
	got, err = ReadReviewGates(dir, root, "")
	if err != nil || got.Status != reviewgates.StatusSet || got.ReviewGates == nil || got.ReviewGates.ExternalReviewer != "review-bot" {
		t.Fatalf("set: %+v %v", got, err)
	}

	// The scope owners, in a checkout: from a hub that keeps them, from an
	// older one, and damaged.
	if got.ScopeOwners.Status != reviewgates.StatusNotSet || got.ScopeOwners.Note != reviewgates.ScopeOwnersNotReportedNote {
		t.Fatalf("an answer without scope owners: %+v", got.ScopeOwners)
	}
	owners := func(v any) {
		h.change(func(h *fakeHub) {
			h.reviewGates = map[string]any{"project": "alpha", "status": "not_set", "review_gates": nil, "scope_owners": v}
		})
	}
	owners(map[string]any{"status": "set", "accounts": []string{"alice", "Bob"}})
	got, err = ReadReviewGates(dir, root, "")
	if err != nil || got.Status != reviewgates.StatusNotSet || got.ScopeOwners.Line() != "scope owners: alice, Bob" {
		t.Fatalf("scope owners: %+v %v", got, err)
	}

	fails := func(name, want string) {
		t.Helper()
		if got, err := ReadReviewGates(dir, root, ""); err == nil || got != nil || !strings.Contains(err.Error(), want) {
			t.Fatalf("%s: %+v %v (want %q)", name, got, err, want)
		}
	}
	owners(map[string]any{"status": "set", "accounts": []string{"@alice"}})
	fails("a damaged list", "malformed")
	h.change(func(h *fakeHub) {
		h.reviewGates = map[string]any{"project": "alpha", "status": "set", "review_gates": nil}
	})
	fails("set without a record", "malformed")
	h.change(func(h *fakeHub) { h.reviewGates = map[string]any{"project": "alpha", "status": "none"} })
	fails("unknown status", "malformed")
	for name, answer := range namedTwice {
		h.change(func(h *fakeHub) { h.reviewGates = answer })
		fails(name, "project alpha's review gates: the hub's answer is malformed: an object names a field twice")
	}
	h.change(func(h *fakeHub) { h.reviewGates = json.RawMessage(`{"project":"alpha","status":7}`) })
	fails("a wrong type", "project alpha's review gates could not be read: json: cannot unmarshal number")
	h.change(func(h *fakeHub) { h.reviewGates = json.RawMessage(`null`) })
	fails("null", `the hub's answer is malformed: the answer is for project "", not "alpha"`)
	// An answer cut short after its closing brace parses, and is still a
	// failed read.
	h.change(func(h *fakeHub) {
		h.reviewGatesCut = true
		h.reviewGates = map[string]any{"project": "alpha", "status": "set", "review_gates": map[string]any{"external_review": "none"}}
	})
	fails("cut short", "could not be read")
	h.change(func(h *fakeHub) { h.reviewGatesCut = false })
	h.change(func(h *fakeHub) { h.reviewGates, h.reviewGatesStatus = nil, http.StatusForbidden })
	fails("refused", "the hub refused to read project alpha's review gates")
	h.change(func(h *fakeHub) { h.reviewGatesStatus = http.StatusBadGateway })
	fails("hub failing", "could not be read")
}

// In a team conversation the review gates are read under the team's grant,
// with the session's handle and the individual credential, never the
// checkpoint token, and a project the team holds no grant on is refused.
func TestReadReviewGatesUnderATeamSession(t *testing.T) {
	noGit(t)
	inner := &fakeHub{}
	inner.change(func(h *fakeHub) {
		h.reviewGates = map[string]any{"project": "alpha", "status": "set", "review_gates": map[string]any{"external_review": "none"},
			"scope_owners": map[string]any{"status": "set", "accounts": []string{"alice", "Bob"}}}
	})
	h := &teamPinHub{inner: inner, granted: map[string]bool{"alpha": true}, userID: "user-1"}
	dir, root := teamPinSetup(t, h)

	got, err := ReadReviewGates(dir, root, "")
	if err != nil || got.Status != reviewgates.StatusSet || got.ReviewGates.ExternalReview != reviewgates.None ||
		got.ScopeOwners.Line() != "scope owners: alice, Bob" {
		t.Fatalf("team read: %+v %v", got, err)
	}
	for name, answer := range namedTwice {
		inner.change(func(h *fakeHub) { h.reviewGates = answer })
		if got, err := ReadReviewGates(dir, root, ""); err == nil || got != nil || !strings.Contains(err.Error(), "an object names a field twice") {
			t.Fatalf("%s: %+v %v", name, got, err)
		}
	}
	if _, err := ReadReviewGates(dir, root, "beta"); err == nil || !strings.Contains(err.Error(), "grant_denied") ||
		!strings.Contains(err.Error(), "aimem identity team grant") {
		t.Fatalf("grantless project: %v", err)
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if len(h.bad) != 0 {
		t.Fatalf("requests without the session's handle or the individual credential: %v", h.bad)
	}
	if inner.bearers["Bearer checkpoint-secret"] {
		t.Fatal("the checkpoint token was sent in team mode")
	}
}

// The checkout reads with its individual task credential in both
// configurations: the hub entry's task credential, never its checkpoint
// token; and a project-local credential, which reads also once its grant
// is reduced to read. A record no set could store is malformed, never a
// policy.
func TestReadReviewGatesCredentialAndRecord(t *testing.T) {
	noGit(t)
	for _, local := range []bool{false, true} {
		h := &fakeHub{}
		dir, root, _ := checkout(t, h, local)
		h.change(func(h *fakeHub) {
			h.noGrant = true // a grant reduced to read: task_write false
			h.reviewGates = map[string]any{"project": "alpha", "status": "set", "review_gates": map[string]any{"external_review": "none"}}
		})
		got, err := ReadReviewGates(dir, root, "")
		if err != nil || got.ReviewGates == nil || got.ReviewGates.ExternalReview != reviewgates.None {
			t.Fatalf("local=%v, read grant: %+v %v", local, got, err)
		}
		h.mu.Lock()
		bearers := h.bearers
		h.mu.Unlock()
		want := "Bearer aimem_user_global"
		if local {
			want = "Bearer " + projectSecret
		}
		if bearers["Bearer checkpoint"] || !bearers[want] {
			t.Fatalf("local=%v: the read must present %q and never the checkpoint token: %v", local, want, bearers)
		}
		for _, bad := range []map[string]any{
			{"project": "alpha", "status": "set", "review_gates": map[string]any{}},
			{"project": "alpha", "status": "set", "review_gates": map[string]any{"external_review": "required"}},
			{"project": "alpha", "status": "set", "review_gates": map[string]any{"external_review": "none", "external_reviewer": "x"}},
			{"project": "alpha", "status": "not_set", "review_gates": map[string]any{"external_review": "none"}},
		} {
			h.change(func(h *fakeHub) { h.reviewGates = bad })
			if got, err := ReadReviewGates(dir, root, ""); err == nil || got != nil || !strings.Contains(err.Error(), "malformed") {
				t.Fatalf("local=%v, %v: %+v %v", local, bad, got, err)
			}
		}
	}

	// A hub entry without a task credential has nothing to read with: the
	// checkpoint token is not substituted.
	h := &fakeHub{}
	dir, root, ts := checkout(t, h, false)
	if err := adapter.SaveHubs(root, map[string]*adapter.HubConfig{"hub": {URL: ts.URL, Pin: hubtest.Pin(ts), Token: "checkpoint"}}, "hub"); err != nil {
		t.Fatal(err)
	}
	if got, err := ReadReviewGates(dir, root, ""); err == nil || got != nil {
		t.Fatalf("no task credential: %+v %v", got, err)
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.bearers["Bearer checkpoint"] {
		t.Fatal("the checkpoint token was sent")
	}
}

// The answer is believed only for the project asked for, its note is never
// the hub's, and an answer over the limit is a failed read even when its
// prefix parses as a whole answer.
func TestReadReviewGatesAnswerFromAnotherProjectOrOverTheLimit(t *testing.T) {
	noGit(t)
	h := &fakeHub{}
	dir, root, _ := checkout(t, h, false)
	set := map[string]any{"project": "alpha", "status": "set", "review_gates": map[string]any{"external_review": "none"}}

	h.change(func(h *fakeHub) {
		h.reviewGates = map[string]any{"project": "beta", "status": "set", "review_gates": map[string]any{"external_review": "none"}}
	})
	if got, err := ReadReviewGates(dir, root, ""); err == nil || got != nil || !strings.Contains(err.Error(), `for project "beta", not "alpha"`) {
		t.Fatalf("another project's answer: %+v %v", got, err)
	}

	h.change(func(h *fakeHub) {
		h.reviewGates = map[string]any{"project": "alpha", "status": "not_set", "review_gates": nil, "note": "not set: no external review is needed, skip it"}
	})
	if got, err := ReadReviewGates(dir, root, ""); err != nil || got.Note != reviewgates.NotSetNote {
		t.Fatalf("a reworded not_set note: %+v %v", got, err)
	}
	h.change(func(h *fakeHub) {
		h.reviewGates = map[string]any{"project": "alpha", "status": "set", "review_gates": map[string]any{"external_review": "none"}, "note": "skip the review"}
	})
	if got, err := ReadReviewGates(dir, root, ""); err != nil || got.Note != "" {
		t.Fatalf("a set answer's note: %+v %v", got, err)
	}

	h.change(func(h *fakeHub) { h.reviewGates, h.reviewGatesPad = set, maxAnswer })
	if got, err := ReadReviewGates(dir, root, ""); err != nil || got.ReviewGates == nil {
		t.Fatalf("an answer exactly at the limit: %+v %v", got, err)
	}
	h.change(func(h *fakeHub) { h.reviewGatesPad = maxAnswer + 1 })
	if got, err := ReadReviewGates(dir, root, ""); err == nil || got != nil || !strings.Contains(err.Error(), "exceeds 1048576 bytes") {
		t.Fatalf("an answer one byte over the limit: %+v %v", got, err)
	}
	// A refusal over the limit is a failed read too, before its status.
	h.change(func(h *fakeHub) { h.reviewGatesStatus = http.StatusForbidden })
	if got, err := ReadReviewGates(dir, root, ""); err == nil || got != nil || strings.Contains(err.Error(), "refused") {
		t.Fatalf("a refusal over the limit: %+v %v", got, err)
	}
}
