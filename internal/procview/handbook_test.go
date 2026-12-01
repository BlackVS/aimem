package procview

import (
	"os"
	"reflect"
	"regexp"
	"strings"
	"testing"
)

// The process set's handbook and this package's rule state the same seven
// cases in the same order (rule.go, the comment on tier). Each case is
// named by terms both texts must hold; a change to one side alone fails.
var ruleCases = [][]string{
	{"Urgent", "P0"},
	{"Path", "mandatory feature", "not cancelled or archived"},
	{"Next", "optional feature"},
	{"support"},
	{"release", "best tier among its own dependencies", "undecided"},
	{"support", "not in the goal's epic"},
	{"undecided", "goal's epic", "best tier", "position"},
}

var caseLine = regexp.MustCompile(`^\s*(?://\s*)?(\d)\.\s`)

// numbered returns the numbered items of a list, each joined into one line,
// from the first line that holds start to the end of that list.
func numbered(t *testing.T, path, start string) []string {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.ReplaceAll(string(raw), "\r\n", "\n"), "\n")
	var items []string
	on := false
	for _, l := range lines {
		if !on {
			on = strings.Contains(l, start)
			continue
		}
		l = strings.TrimPrefix(strings.TrimSpace(l), "//")
		switch {
		case caseLine.MatchString(l):
			items = append(items, strings.TrimSpace(caseLine.ReplaceAllString(l, "")))
		case len(items) > 0 && strings.TrimSpace(l) == "":
			return items
		case len(items) > 0:
			items[len(items)-1] += " " + strings.TrimSpace(l)
		}
	}
	return items
}

func TestHandbookStatesTheRule(t *testing.T) {
	texts := map[string][]string{
		"handbook": numbered(t, "../../processes/aimem/handbook.md", "## Tiers and pickup"),
		"rule.go":  numbered(t, "rule.go", "The rule (the architect's answer"),
	}
	for name, items := range texts {
		if len(items) != len(ruleCases) {
			t.Fatalf("%s states %d cases, the rule has %d: %q", name, len(items), len(ruleCases), items)
		}
		for i, terms := range ruleCases {
			for _, term := range terms {
				if !strings.Contains(strings.ToLower(items[i]), strings.ToLower(term)) {
					t.Errorf("%s case %d lacks %q: %q", name, i+1, term, items[i])
				}
			}
		}
	}
}

// The handbook names signals of the numbers call and the reader; each must
// be one the product has. The order (priority, then the oldest ID) is held
// by TestReadExample, an optional-only goal reading ready by
// TestGoalReadyOptionalOnlyAndEmpty, a cancelled or archived feature giving
// no way by TestReadExample's S2 and Z1, and a tie across tiers by
// TestTieOnlyWithinTheBestTier.
func TestHandbookNamesTheProductsSignals(t *testing.T) {
	raw, err := os.ReadFile("../../processes/aimem/handbook.md")
	if err != nil {
		t.Fatal(err)
	}
	hb := strings.Join(strings.Fields(string(raw)), " ")
	src, err := os.ReadFile("procview.go")
	if err != nil {
		t.Fatal(err)
	}
	tags := map[string]bool{}
	dt := reflect.TypeOf(Distance{})
	for i := range dt.NumField() {
		tags[strings.Split(dt.Field(i).Tag.Get("json"), ",")[0]] = true
	}
	for _, c := range []struct {
		handbook string
		product  bool
		what     string
	}{
		{"opens with `**Course check`", strings.Contains(string(src), `"**Course check"`), "the prefix lastCheck matches"},
		{"`goal_ready`", tags["goal_ready"], "a field of the distance"},
		{"`ready_to_close`", tags["ready_to_close"], "a field of the distance"},
		{"(priority, then the oldest ID)", true, "the open tasks' order (TestReadExample)"},
	} {
		if !strings.Contains(hb, c.handbook) {
			t.Errorf("the handbook lacks %q", c.handbook)
		}
		if !c.product {
			t.Errorf("the product lacks %s, which the handbook names as %q", c.what, c.handbook)
		}
	}
}
