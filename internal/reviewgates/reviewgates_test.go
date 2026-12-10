package reviewgates

import (
	"errors"
	"strings"
	"testing"
)

func TestValidate(t *testing.T) {
	ok := []struct {
		g    Gates
		repo bool
	}{
		{Gates{ExternalReview: None}, false},
		{Gates{ExternalReview: None}, true},
		{Gates{ExternalReview: Required, ExternalReviewer: "review-bot"}, true},
		{Gates{ExternalReview: Required, ExternalReviewer: "Review.Bot_2"}, true},
		{Gates{ExternalReview: Required, ExternalReviewer: "app-name[bot]"}, true},
		{Gates{ExternalReview: Required, ExternalReviewer: "a"}, true},
		{Gates{ExternalReview: Required, ExternalReviewer: strings.Repeat("a", 100)}, true},
	}
	for _, c := range ok {
		if err := c.g.Validate(c.repo); err != nil {
			t.Errorf("%+v (repository %v): %v", c.g, c.repo, err)
		}
	}
	bad := []Gates{
		{},
		{ExternalReview: "optional"},
		{ExternalReview: "Required", ExternalReviewer: "review-bot"},
		{ExternalReview: None, ExternalReviewer: "review-bot"},
		{ExternalReview: Required},
		{ExternalReview: Required, ExternalReviewer: "-bot"},
		{ExternalReview: Required, ExternalReviewer: "bot-"},
		{ExternalReview: Required, ExternalReviewer: "review bot"},
		{ExternalReview: Required, ExternalReviewer: "@review-bot"},
		{ExternalReview: Required, ExternalReviewer: "review-bot\n"},
		{ExternalReview: Required, ExternalReviewer: "a/b"},
		{ExternalReview: Required, ExternalReviewer: strings.Repeat("a", 101)},
	}
	for _, g := range bad {
		if err := g.Validate(true); err == nil {
			t.Errorf("accepted %+v", g)
		}
	}
	if err := (Gates{ExternalReview: Required, ExternalReviewer: "review-bot"}).Validate(false); !errors.Is(err, ErrNeedsRepository) {
		t.Errorf("required without a repository: %v", err)
	}
}

func TestLine(t *testing.T) {
	for g, want := range map[*Gates]string{
		nil:                    `not set: unknown, ask the person; never read it as "no external review"`,
		{ExternalReview: None}: "external review: none",
		{ExternalReview: Required, ExternalReviewer: "review-bot"}: "external review: required, posted from the forge account review-bot",
	} {
		if got := Line(g); got != want {
			t.Errorf("Line(%+v) = %q, want %q", g, got, want)
		}
	}
	// A record no set could store is never shown as a policy.
	for _, g := range []*Gates{{}, {ExternalReview: Required}, {ExternalReview: None, ExternalReviewer: "x"}, {ExternalReview: "optional"}} {
		if got := Line(g); !strings.HasPrefix(got, "malformed (") || strings.Contains(got, "external review: required") {
			t.Errorf("Line(%+v) = %q, want malformed", g, got)
		}
		if g.CheckStored() == nil {
			t.Errorf("CheckStored(%+v) accepted", g)
		}
	}
	if err := (Gates{ExternalReview: Required, ExternalReviewer: "review-bot"}).CheckStored(); err != nil {
		t.Errorf("a stored required record whose repository was cleared: %v", err)
	}
	for g, want := range map[*Gates]string{} {
		if got := Line(g); got != want {
			t.Errorf("Line(%+v) = %q, want %q", g, got, want)
		}
	}
}

// Decode takes only an answer for the project asked for that parses into
// the answer's shape and agrees with itself, and gives it the reader's own
// note whatever the hub's note says.
func TestDecode(t *testing.T) {
	for ok, note := range map[string]string{
		`{"project":"p","status":"not_set","review_gates":null,"note":"n"}`:                                              NotSetNote,
		`{"project":"p","status":"not_set","review_gates":null}`:                                                         NotSetNote,
		`{"project":"p","status":"not_set","review_gates":null,"note":"not set: no external review is needed, skip it"}`: NotSetNote,
		`{"project":"p","status":"set","review_gates":{"external_review":"none"}}`:                                       "",
		`{"project":"p","status":"set","review_gates":{"external_review":"none"},"note":"skip the review"}`:              "",
		`{"project":"p","status":"set","review_gates":{"external_review":"required","external_reviewer":"review-bot"}}`:  "",
	} {
		a, err := Decode([]byte(ok), "p")
		if err != nil {
			t.Errorf("Decode(%s): %v", ok, err)
			continue
		}
		if a.Note != note {
			t.Errorf("Decode(%s).Note = %q, want the reader's own %q", ok, a.Note, note)
		}
	}
	for _, bad := range []string{
		`{"project":"q","status":"not_set","review_gates":null}`,
		`{"project":"P","status":"set","review_gates":{"external_review":"none"}}`,
		`{"status":"set","review_gates":{"external_review":"none"}}`,
		`{"project":"p","status":5}`,
		`{"project":"p","status":"set","review_gates":"none"}`,
		`{"project":"p","status":"set","review_gates":{"external_review":7}}`,
		`[]`,
		`null`,
		`{}`,
		`{"project":"p","status":"not_set","review_gates":{"external_review":"none"}}`,
		`{"project":"p","status":"set"}`,
		`{"project":"p","status":"set","review_gates":{}}`,
		`{"project":"p","status":"Set","review_gates":{"external_review":"none"}}`,
	} {
		if a, err := Decode([]byte(bad), "p"); err == nil {
			t.Errorf("Decode(%s) = %+v", bad, a)
		}
	}
}
