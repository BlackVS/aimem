package processctx

import (
	"net/http"
	"strings"
	"testing"

	"aimem/internal/reviewgates"
)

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

	fails := func(name, want string) {
		t.Helper()
		if got, err := ReadReviewGates(dir, root, ""); err == nil || got != nil || !strings.Contains(err.Error(), want) {
			t.Fatalf("%s: %+v %v (want %q)", name, got, err, want)
		}
	}
	h.change(func(h *fakeHub) {
		h.reviewGates = map[string]any{"project": "alpha", "status": "set", "review_gates": nil}
	})
	fails("set without a record", "malformed")
	h.change(func(h *fakeHub) { h.reviewGates = map[string]any{"project": "alpha", "status": "none"} })
	fails("unknown status", "malformed")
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
		h.reviewGates = map[string]any{"project": "alpha", "status": "set", "review_gates": map[string]any{"external_review": "none"}}
	})
	h := &teamPinHub{inner: inner, granted: map[string]bool{"alpha": true}, userID: "user-1"}
	dir, root := teamPinSetup(t, h)

	got, err := ReadReviewGates(dir, root, "")
	if err != nil || got.Status != reviewgates.StatusSet || got.ReviewGates.ExternalReview != reviewgates.None {
		t.Fatalf("team read: %+v %v", got, err)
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
