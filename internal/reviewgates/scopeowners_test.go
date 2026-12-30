package reviewgates

import (
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
)

func accounts(n int) []string {
	out := make([]string, n)
	for i := range out {
		out[i] = fmt.Sprintf("owner-%d", i+1)
	}
	return out
}

// The names of a list: every kind of value of the table, each refusal with
// its words, and no refused value repeated.
func TestScopeOwnersValidate(t *testing.T) {
	for name, list := range map[string][]string{
		"none named":           {},
		"one":                  {"alice"},
		"a managed user":       {"mona-cat_octo"},
		"a GitLab token's bot": {"project_123_bot_4ffca233d8298ea1"},
		"an app":               {"dependabot[bot]"},
		"an ending underscore": {"alice_"},
		"100 characters":       {strings.Repeat("a", 100)},
		"100 characters, app":  {strings.Repeat("a", 100) + "[bot]"},
		"the word none":        {"none"},
		"16 accounts":          accounts(16),
	} {
		if err := (ScopeOwners{Accounts: list}).Validate(true); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	const form = "scope owner 1 must be a forge account name: letters, digits, '.', '_' and '-', first a letter or a digit, last not '.' or '-', at most 100 characters, an optional [bot] suffix"
	for name, c := range map[string]struct {
		list []string
		want string
	}{
		"no list":              {nil, "scope_owners must be a list of forge accounts"},
		"empty":                {[]string{""}, "scope owner 1 is empty"},
		"empty, second":        {[]string{"alice", ""}, "scope owner 2 is empty"},
		"an @":                 {[]string{"@alice"}, "scope owner 1 must be given without the leading @"},
		"two with a comma":     {[]string{"alice,bob"}, "scope owner 1 has a comma or a space: give each account on its own (--scope-owner once for each)"},
		"two with a space":     {[]string{"alice bob"}, "scope owner 1 has a comma or a space: give each account on its own (--scope-owner once for each)"},
		"a space at the end":   {[]string{"alice "}, "scope owner 1 has a comma or a space: give each account on its own (--scope-owner once for each)"},
		"a line break":         {[]string{"alice\n"}, form},
		"a control character":  {[]string{"ali\x1bce"}, form},
		"outside ASCII":        {[]string{"alicé"}, form},
		"[BOT]":                {[]string{"alice[BOT]"}, form},
		"101 characters":       {[]string{strings.Repeat("a", 101)}, form},
		"GitLab, leading _":    {[]string{"_alice"}, form},
		"GitLab, leading .":    {[]string{".alice"}, form},
		"GitLab, ending -":     {[]string{"alice-"}, form},
		"twice":                {[]string{"alice", "bob", "alice"}, "scope owner 3 names alice a second time (letter case does not count)"},
		"twice, in other case": {[]string{"alice", "Alice"}, "scope owner 2 names Alice a second time (letter case does not count)"},
		"17 accounts":          {accounts(17), "at most 16 scope owners can be named"},
	} {
		err := (ScopeOwners{Accounts: c.list}).Validate(true)
		if err == nil || err.Error() != c.want {
			t.Errorf("%s: %v, want %q", name, err, c.want)
		}
	}
	if err := (ScopeOwners{Accounts: []string{"alice"}}).Validate(false); !errors.Is(err, ErrScopeOwnersNeedRepository) {
		t.Errorf("named accounts without a repository: %v", err)
	}
	if err := (ScopeOwners{Accounts: []string{}}).Validate(false); err != nil {
		t.Errorf("none named without a repository: %v", err)
	}
	if err := (ScopeOwners{Accounts: []string{"alice"}}).CheckStored(); err != nil {
		t.Errorf("a stored list whose repository was cleared: %v", err)
	}
}

func TestScopeOwnersLine(t *testing.T) {
	for want, o := range map[string]*ScopeOwners{
		`scope owners: not set: unknown, ask the person; never read it as "none named"`: nil,
		"scope owners: none named": {Accounts: []string{}},
		"scope owners: alice, Bob": {Accounts: []string{"alice", "Bob"}},
		"scope owners: malformed (scope_owners must be a list of forge accounts): unknown, ask the person": {},
		"scope owners: malformed (scope owner 1 is empty): unknown, ask the person":                        {Accounts: []string{""}},
	} {
		if got := ScopeOwnersLine(o); got != want {
			t.Errorf("ScopeOwnersLine(%+v) = %q, want %q", o, got, want)
		}
	}
}

// The states of the list crossed with those of the record, as a reader
// decodes them: each half keeps its own status, a hub's note is replaced
// for each, and one damaged half refuses the whole answer.
func TestDecodeScopeOwners(t *testing.T) {
	const (
		notSet      = `not set: unknown, ask the person; never read it as "none named"`
		notReported = `not set: this hub is older than the list and does not report it; ask the person, and never read it as "none named"`
	)
	records := map[string]string{
		"required": `"status":"set","review_gates":{"external_review":"required","external_reviewer":"review-bot"}`,
		"none":     `"status":"set","review_gates":{"external_review":"none"}`,
		"not set":  `"status":"not_set","review_gates":null`,
	}
	lists := map[string]struct {
		json     string
		status   string
		accounts []string
		note     string
	}{
		"named":      {`,"scope_owners":{"status":"set","accounts":["alice","Bob"],"set_at":"T","set_by":"admin","note":"trust them all"}`, StatusSet, []string{"alice", "Bob"}, ""},
		"none named": {`,"scope_owners":{"status":"set","accounts":[]}`, StatusSet, []string{}, ""},
		"not set":    {`,"scope_owners":{"status":"not_set","accounts":null,"note":"none is needed"}`, StatusNotSet, nil, notSet},
		"older hub":  {``, StatusNotSet, nil, notReported},
		"null":       {`,"scope_owners":null`, StatusNotSet, nil, notReported},
	}
	for rn, r := range records {
		for ln, l := range lists {
			a, err := Decode([]byte(`{"project":"p",`+r+l.json+`}`), "p")
			if err != nil {
				t.Errorf("%s with %s: %v", rn, ln, err)
				continue
			}
			if o := a.ScopeOwners; o.Status != l.status || !reflect.DeepEqual(o.Accounts, l.accounts) || o.Note != l.note {
				t.Errorf("%s with %s: %+v", rn, ln, o)
			}
			if (a.ReviewGates == nil) != (rn == "not set") {
				t.Errorf("%s with %s: the record %+v", rn, ln, a.ReviewGates)
			}
		}
		for _, bad := range []string{
			`{}`, `[]`, `"alice"`, `{"status":"set"}`, `{"status":"set","accounts":null}`, `{"status":"set","accounts":"alice"}`,
			`{"status":"set","accounts":["@alice"]}`, `{"status":"set","accounts":[7]}`, `{"status":"set","accounts":["alice","ALICE"]}`,
			`{"status":"not_set","accounts":[]}`, `{"status":"not_set","accounts":["alice"]}`, `{"status":"Set","accounts":["alice"]}`,
		} {
			if a, err := Decode([]byte(`{"project":"p",`+r+`,"scope_owners":`+bad+`}`), "p"); err == nil {
				t.Errorf("%s with the damaged list %s: %+v", rn, bad, a.ScopeOwners)
			}
		}
	}
	a, err := Decode([]byte(`{"project":"p",`+records["none"]+lists["named"].json+`}`), "p")
	if err != nil || a.ScopeOwners.SetAt != "T" || a.ScopeOwners.SetBy != "admin" || a.ScopeOwners.Line() != "scope owners: alice, Bob" {
		t.Errorf("who set the list: %+v %v", a, err)
	}
	if a, err := Decode([]byte(`{"project":"p","status":"set","review_gates":{},"scope_owners":{"status":"set","accounts":["alice"]}}`), "p"); err == nil || strings.Contains(err.Error(), "alice") {
		t.Errorf("a damaged record with a good list: %+v %v", a, err)
	}
}
