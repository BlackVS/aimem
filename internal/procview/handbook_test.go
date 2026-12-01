package procview

import (
	"os"
	"regexp"
	"strings"
	"testing"
)

// The process set's handbook and this package's rule state the same seven
// cases in the same order (rule.go, the comment on tier). Each case is
// named by terms both texts must hold; a change to one side alone fails.
var ruleCases = [][]string{
	{"Urgent", "P0"},
	{"Path", "mandatory feature"},
	{"Next", "optional feature"},
	{"support"},
	{"release", "best tier among its own dependencies", "undecided"},
	{"support", "not in the goal's epic"},
	{"undecided", "goal's epic", "position"},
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
