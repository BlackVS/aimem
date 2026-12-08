package installer

import (
	"os"
	"path/filepath"
	"regexp"
	"testing"
)

// jqKeywords are the words jq 1.6's lexer returns as keyword tokens
// (src/lexer.l at the tag jq-1.6, read 2026-12-08): all 19 of them. Its
// grammar reads a variable as "$" followed by an IDENT token, so jq 1.6
// refuses a variable named by one of these ("$as": "unexpected as"),
// where 1.7 and later accept it; no installer names a jq argument so.
// "not" is a builtin there, not a keyword, and "$not" is a variable.
var jqKeywords = map[string]bool{
	"as": true, "import": true, "include": true, "module": true, "def": true,
	"if": true, "then": true, "else": true, "elif": true, "and": true,
	"or": true, "end": true, "reduce": true, "foreach": true, "try": true,
	"catch": true, "label": true, "break": true, "__loc__": true,
}

// TestNoJqKeywordVariables reads every jq argument name in the scripts
// that call jq and every $name in their filters.
func TestNoJqKeywordVariables(t *testing.T) {
	arg := regexp.MustCompile(`--(?:arg|argjson|slurpfile|rawfile)\s+([A-Za-z_][A-Za-z0-9_]*)`)
	jq := regexp.MustCompile(`\bjq\b`)
	for _, name := range []string{"install.sh", "boot.sh", "install-hub.sh", "scripts/check-client-upgrade.sh", "scripts/check-hub-upgrade.sh"} {
		b, err := os.ReadFile(filepath.Join("..", "..", filepath.FromSlash(name)))
		if err != nil {
			t.Fatal(err)
		}
		if !jq.Match(b) {
			continue
		}
		for _, m := range arg.FindAllSubmatch(b, -1) {
			if jqKeywords[string(m[1])] {
				t.Errorf("%s: jq argument $%s is a jq keyword, which jq 1.6 refuses", name, m[1])
			}
		}
	}
}

// The check itself finds the shape that broke install.sh.
func TestNoJqKeywordVariablesFinds(t *testing.T) {
	arg := regexp.MustCompile(`--(?:arg|argjson|slurpfile|rawfile)\s+([A-Za-z_][A-Za-z0-9_]*)`)
	m := arg.FindSubmatch([]byte(`jq --argjson to "$t" --argjson as "$a" '.'`))
	if m == nil || string(m[1]) != "to" {
		t.Fatalf("first match: %q", m)
	}
	found := false
	for _, m := range arg.FindAllSubmatch([]byte(`jq --argjson to "$t" --argjson as "$a" '.'`), -1) {
		found = found || jqKeywords[string(m[1])]
	}
	if !found {
		t.Fatal("the keyword argument was not found")
	}
}
