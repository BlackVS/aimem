package server

// A project's review gates (internal/reviewgates): an admin sets and clears
// them, every change is recorded with the values before and after, an
// ordinary token reads them under its own live grant, a team session reads
// them under its profile's grant, and no one else writes them. An absent
// record reads as not_set, never as "no external review".

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"aimem/internal/access"
	"aimem/internal/reviewgates"
)

type reviewGatesBody struct {
	Project     string               `json:"project"`
	Status      string               `json:"status"`
	ReviewGates *reviewgates.Gates   `json:"review_gates"`
	Note        string               `json:"note"`
	History     []reviewgates.Change `json:"history"`
}

func TestProjectReviewGatesSetReadClear(t *testing.T) {
	g := newTeamRig(t)
	put := func(bearer, project, body string) identityResp {
		return g.call(t, g.tls, "PUT", "/v1/projects/"+project+"/review-gates", bearer, nil, body, true)
	}
	get := func(bearer, path string) (identityResp, reviewGatesBody) {
		r := g.call(t, g.tls, "GET", path, bearer, nil, "", true)
		var b reviewGatesBody
		json.Unmarshal(r.body, &b)
		return r, b
	}
	required := `{"external_review":"required","external_reviewer":"review-bot"}`

	// Nothing set: not_set with the note, for an admin and for a granted reader.
	for _, bearer := range []string{g.env, g.alice} {
		r, b := get(bearer, "/v1/projects/alpha/review-gates")
		if r.status != 200 || b.Status != reviewgates.StatusNotSet || b.ReviewGates != nil || b.Note != reviewgates.NotSetNote ||
			!strings.Contains(string(r.body), `"review_gates":null`) {
			t.Fatalf("unset: %d %s", r.status, r.body)
		}
	}

	// Only an admin sets them: an ordinary token, with or without a grant,
	// and a team session are refused, and nothing is stored.
	if r := put(g.alice, "alpha", `{"external_review":"none"}`); r.status != 403 {
		t.Fatalf("ordinary token set the review gates: %d %s", r.status, r.body)
	}
	if r := put(g.alice, "beta", `{"external_review":"none"}`); r.status != 403 {
		t.Fatalf("ordinary token without a grant set the review gates: %d %s", r.status, r.body)
	}
	h := validHandle(t)
	g.secrets = append(g.secrets, h)
	if r := g.call(t, g.tls, "PUT", "/v1/projects/alpha/review-gates", g.alice, teamHeader(h), `{"external_review":"none"}`, true); r.status == 200 || r.code() != "team_operation_unsupported" {
		t.Fatalf("team session set the review gates: %d %s", r.status, r.body)
	}
	if _, b := get(g.env, "/v1/projects/alpha/review-gates"); b.Status != reviewgates.StatusNotSet {
		t.Fatalf("a refused write changed the record: %+v", b)
	}

	// Malformed bodies are refused whole.
	for _, bad := range []string{
		`{}`,
		`{"external_review":"optional"}`,
		`{"external_review":"None"}`,
		`{"external_review":"none","external_reviewer":"review-bot"}`,
		`{"external_review":"required"}`,
		`{"external_review":"required","external_reviewer":"-bot"}`,
		`{"external_review":"required","external_reviewer":"review bot"}`,
		`{"external_review":"required","external_reviewer":"@review-bot"}`,
		`{"external_review":"required","external_reviewer":"` + strings.Repeat("a", 101) + `"}`,
		`{"external_review":"none","reviewers":["alice"]}`,
		`{"external_review":"none","required_reviews":2}`,
		`{"clear":true,"external_review":"none"}`,
	} {
		if r := put(g.env, "alpha", bad); r.status != 400 {
			t.Fatalf("bad review gates accepted: %d %s (%s)", r.status, r.body, bad)
		}
	}
	if r := put(g.env, "nope", `{"external_review":"none"}`); r.status != 404 {
		t.Fatalf("unknown project: %d %s", r.status, r.body)
	}
	if _, err := g.s.reg.OpenExisting("nope"); err == nil {
		t.Fatal("setting review gates created a project")
	}

	// Without a repository: required is refused (the reviewer is an account
	// on the project's forge), none is accepted (a project with no forge).
	if r := put(g.env, "alpha", required); r.status != 409 || !strings.Contains(string(r.body), "repository") {
		t.Fatalf("required without a repository: %d %s", r.status, r.body)
	}
	if _, b := get(g.env, "/v1/projects/alpha/review-gates"); b.Status != reviewgates.StatusNotSet {
		t.Fatalf("a refused required changed the record: %+v", b)
	}
	r := put(g.env, "alpha", `{"external_review":"none"}`)
	var out struct {
		Action      string             `json:"action"`
		ReviewGates *reviewgates.Gates `json:"review_gates"`
		Previous    *reviewgates.Gates `json:"previous"`
	}
	if r.status != 200 || json.Unmarshal(r.body, &out) != nil || out.Action != reviewgates.ActionSet || out.Previous != nil ||
		out.ReviewGates == nil || out.ReviewGates.ExternalReview != reviewgates.None || out.ReviewGates.SetBy == "" {
		t.Fatalf("none without a repository: %d %s", r.status, r.body)
	}

	// With a repository, required is accepted.
	if r := g.call(t, g.tls, "PUT", "/v1/projects/alpha/repository", g.env, nil, `{"kind":"github","url":"https://github.com/example/alpha.git"}`, true); r.status != 200 {
		t.Fatalf("set repository: %d %s", r.status, r.body)
	}
	if r := put(g.env, "alpha", required); r.status != 200 || !strings.Contains(string(r.body), `"previous":{"external_review":"none"`) {
		t.Fatalf("required with a repository: %d %s", r.status, r.body)
	}

	// The granted user reads them with either of its tokens; not without a
	// grant, not for a reserved or unknown project, and never the history.
	for _, bearer := range []string{g.alice, g.project} {
		r, b := get(bearer, "/v1/projects/alpha/review-gates")
		if r.status != 200 || b.Status != reviewgates.StatusSet || b.ReviewGates == nil || b.ReviewGates.ExternalReview != reviewgates.Required ||
			b.ReviewGates.ExternalReviewer != "review-bot" || b.Note != "" {
			t.Fatalf("granted read: %d %s", r.status, r.body)
		}
	}
	if r := put(g.env, "beta", `{"external_review":"none"}`); r.status != 200 {
		t.Fatalf("set beta: %d %s", r.status, r.body)
	}
	if r, _ := get(g.alice, "/v1/projects/beta/review-gates"); r.status != 403 || strings.Contains(string(r.body), "external_review") {
		t.Fatalf("read without a grant: %d %s", r.status, r.body)
	}
	_, readOnly, err := g.db.IssueScoped("admin", g.aliceID, "reader", access.ScopeReadOnly, "", time.Now().Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	g.secrets = append(g.secrets, readOnly)
	if r, _ := get(readOnly, "/v1/projects/alpha/review-gates"); r.status != 200 {
		t.Fatalf("read-only token with a grant: %d %s", r.status, r.body)
	}
	if r := put(readOnly, "alpha", `{"clear":true}`); r.status != 403 {
		t.Fatalf("read-only token cleared the review gates: %d %s", r.status, r.body)
	}
	if r, _ := get(g.alice, "/v1/projects/user/review-gates"); r.status != 400 {
		t.Fatalf("reserved project: %d %s", r.status, r.body)
	}
	if r, _ := get(g.alice, "/v1/projects/nope/review-gates"); r.status != 403 {
		t.Fatalf("unknown project, ordinary token: %d %s", r.status, r.body)
	}
	// A name in another case reaches no project the token is not granted:
	// beta's record stays hidden however its name is spelled. (Whether
	// "Alpha" names alpha depends on the file system under the hub's
	// project store, as for every project route.)
	if r, _ := get(g.alice, "/v1/projects/Beta/review-gates"); r.status != 403 || strings.Contains(string(r.body), "external_review") {
		t.Fatalf("an ungranted project's name in another case, ordinary token: %d %s", r.status, r.body)
	}
	if r, _ := get(g.env, "/v1/projects/nope/review-gates"); r.status != 404 {
		t.Fatalf("unknown project, admin: %d %s", r.status, r.body)
	}
	if r, _ := get(g.alice, "/v1/projects/alpha/review-gates?history=1"); r.status != 403 {
		t.Fatalf("history for an ordinary token: %d %s", r.status, r.body)
	}

	// A team session reads the review gates of a project its profile is
	// granted (alpha), and nothing else.
	if r := g.team(t, "GET", "/v1/projects/alpha/review-gates"); r.status != 200 || !strings.Contains(string(r.body), `"external_reviewer":"review-bot"`) {
		t.Fatalf("team mode, granted: %d %s", r.status, r.body)
	}
	for _, path := range []string{"/v1/projects/beta/review-gates", "/v1/projects/user/review-gates", "/v1/projects/nope/review-gates"} {
		if r := g.team(t, "GET", path); r.status != 403 || r.code() != "grant_denied" || strings.Contains(string(r.body), "external_review") {
			t.Fatalf("team mode %s: %d %s", path, r.status, r.body)
		}
	}
	if r := g.team(t, "GET", "/v1/projects/alpha/review-gates?history=1"); r.status != 400 || r.code() != "invalid_request" {
		t.Fatalf("team mode history: %d %s", r.status, r.body)
	}

	// Clear: the project reads not_set again; a second clear finds nothing.
	if r := put(g.env, "alpha", `{"clear":true}`); r.status != 200 || !strings.Contains(string(r.body), `"review_gates":null`) {
		t.Fatalf("clear: %d %s", r.status, r.body)
	}
	if r := put(g.env, "alpha", `{"clear":true}`); r.status != 404 {
		t.Fatalf("clear with nothing set: %d %s", r.status, r.body)
	}
	if _, b := get(g.alice, "/v1/projects/alpha/review-gates"); b.Status != reviewgates.StatusNotSet || b.Note != reviewgates.NotSetNote {
		t.Fatalf("after clear: %+v", b)
	}

	// The history records every change with the values before and after.
	r, hist := get(g.env, "/v1/projects/alpha/review-gates?history=1")
	if r.status != 200 || hist.ReviewGates != nil || len(hist.History) != 3 {
		t.Fatalf("history: %d %s", r.status, r.body)
	}
	e := hist.History
	if e[0].Action != reviewgates.ActionClear || e[0].New != nil || e[0].Old == nil || e[0].Old.ExternalReview != reviewgates.Required ||
		e[1].Action != reviewgates.ActionSet || e[1].Old == nil || e[1].Old.ExternalReview != reviewgates.None || e[1].New.ExternalReviewer != "review-bot" ||
		e[2].Action != reviewgates.ActionSet || e[2].Old != nil || e[2].New.ExternalReview != reviewgates.None || e[0].By == "" {
		t.Fatalf("history entries: %s", r.body)
	}
	g.assertNoSecretLeak(t)
}

// Clearing the repository does not clear the review gates: the record is
// checked against the repository when it is set, and a reader sees what the
// person last set.
func TestProjectReviewGatesOutliveTheRepository(t *testing.T) {
	g := newTeamRig(t)
	if r := g.call(t, g.tls, "PUT", "/v1/projects/alpha/repository", g.env, nil, `{"kind":"gitea","url":"https://forge.example.org/team/alpha.git"}`, true); r.status != 200 {
		t.Fatalf("set repository: %d %s", r.status, r.body)
	}
	if r := g.call(t, g.tls, "PUT", "/v1/projects/alpha/review-gates", g.env, nil, `{"external_review":"required","external_reviewer":"Review-Bot[bot]"}`, true); r.status != 200 {
		t.Fatalf("set: %d %s", r.status, r.body)
	}
	if r := g.call(t, g.tls, "PUT", "/v1/projects/alpha/repository", g.env, nil, `{"clear":true}`, true); r.status != 200 {
		t.Fatalf("clear repository: %d %s", r.status, r.body)
	}
	r := g.call(t, g.tls, "GET", "/v1/projects/alpha/review-gates", g.alice, nil, "", true)
	if r.status != 200 || !strings.Contains(string(r.body), `"external_reviewer":"Review-Bot[bot]"`) {
		t.Fatalf("read after the repository was cleared: %d %s", r.status, r.body)
	}
}

// A malformed admin body is refused before the store is touched: the record
// and its history are what they were. The history is an admin's, also for
// the legacy writer role the read rule admits, and a stored record no set
// could write is a hub error, never relayed as a policy.
func TestProjectReviewGatesRefusalsLeaveNoTrace(t *testing.T) {
	g := newTeamRig(t)
	put := func(body string) identityResp {
		return g.call(t, g.tls, "PUT", "/v1/projects/alpha/review-gates", g.env, nil, body, true)
	}
	if r := put(`{"external_review":"none"}`); r.status != 200 {
		t.Fatalf("set: %d %s", r.status, r.body)
	}
	read := func() (string, int) {
		r := g.call(t, g.tls, "GET", "/v1/projects/alpha/review-gates?history=1", g.env, nil, "", true)
		var b reviewGatesBody
		if r.status != 200 || json.Unmarshal(r.body, &b) != nil || b.ReviewGates == nil {
			t.Fatalf("read: %d %s", r.status, r.body)
		}
		return b.ReviewGates.ExternalReview, len(b.History)
	}
	for _, bad := range []string{
		`{"clear":true}{"clear":true}`,
		`{"clear":true} {}`,
		`{"clear":true} x`,
		`{"clear":true,"external_review":""}`,
		`{"clear":true,"external_reviewer":""}`,
		`{"clear":true,"external_review":null}`,
		`{"clear":true,"external_reviewer":null}`,
		`{"clear":false}`,
		`{"clear":null}`,
		`{"clear":"yes"}`,
		`{"external_review":null}`,
		`{"external_review":"required","external_reviewer":null}`,
		`{"external_review":"none","external_reviewer":5}`,
		`{"external_review":"none"}{"external_review":"none"}`,
		`null`,
		`[]`,
		``,
	} {
		if r := put(bad); r.status != 400 {
			t.Fatalf("malformed body accepted: %d %s (%s)", r.status, r.body, bad)
		}
		if ext, n := read(); ext != reviewgates.None || n != 1 {
			t.Fatalf("a refused body (%s) changed the record or its history: %s, %d entries", bad, ext, n)
		}
	}

	writer, wd, _ := NewTokenSecret()
	if err := SaveTokens(g.s.reg.Root(), []TokenEntry{{Name: "old-writer", Role: "writer", SHA256: wd}}); err != nil {
		t.Fatal(err)
	}
	g.secrets = append(g.secrets, writer)
	if r := g.call(t, g.tls, "GET", "/v1/projects/alpha/review-gates", writer, nil, "", true); r.status != 200 || !strings.Contains(string(r.body), `"status":"set"`) {
		t.Fatalf("the legacy writer's plain read: %d %s", r.status, r.body)
	}
	if r := g.call(t, g.tls, "GET", "/v1/projects/alpha/review-gates?history=1", writer, nil, "", true); r.status != 403 || strings.Contains(string(r.body), "history\"") {
		t.Fatalf("the legacy writer read the history: %d %s", r.status, r.body)
	}
	if r := g.call(t, g.tls, "PUT", "/v1/projects/alpha/review-gates", writer, nil, `{"clear":true}`, true); r.status != 403 {
		t.Fatalf("the legacy writer cleared the review gates: %d %s", r.status, r.body)
	}

	db, err := g.s.reg.OpenExisting("alpha")
	if err != nil {
		t.Fatal(err)
	}
	for _, stored := range []string{`{}`, `{"external_review":"required"}`, `{"external_review":"optional"}`} {
		if err := db.MetaTx(func(_ func(string) (string, error), set func(string, string) error) error {
			return set(reviewGatesMetaKey, stored)
		}); err != nil {
			t.Fatal(err)
		}
		if r := g.call(t, g.tls, "GET", "/v1/projects/alpha/review-gates", g.alice, nil, "", true); r.status != 500 || strings.Contains(string(r.body), `"status"`) {
			t.Fatalf("a malformed stored record (%s) was answered: %d %s", stored, r.status, r.body)
		}
	}
	// An admin replaces a malformed record.
	if r := put(`{"external_review":"none"}`); r.status != 200 {
		t.Fatalf("set over a malformed record: %d %s", r.status, r.body)
	}
	if ext, _ := read(); ext != reviewgates.None {
		t.Fatalf("after the repair: %s", ext)
	}
	g.assertNoSecretLeak(t)
}
