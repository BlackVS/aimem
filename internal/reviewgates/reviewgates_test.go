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
