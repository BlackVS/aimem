package reviewgates

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"unicode"
)

func TestNamedOnce(t *testing.T) {
	for _, good := range []string{
		`null`, `7`, `"a"`, `[]`, `{}`, `[1,"a",null,true]`, ` {"a":1,"b":2} `,
		`{"a":{"a":{"a":1}}}`, `[{"a":1},{"a":2}]`, `{"a":["b","b"],"b":"a"}`,
		`{"accounts":[],"account":[]}`, `{"set_at":"","set_by":""}`, `{"a":1e999}`, `{"é":1,"e":2}`,
	} {
		if err := NamedOnce([]byte(good)); err != nil {
			t.Errorf("%s: %v", good, err)
		}
	}
	for _, bad := range []string{
		`{"a":1,"a":1}`, `{"a":1,"b":2,"A":3}`, `{"a":1,"\u0061":2}`, `{"as":1,"a\u017f":2}`, `{"as":1,"aſ":2}`, `{"AS":1,"aſ":2}`,
		`{"k":1,"\u212a":2}`, `{"é":1,"É":2}`, `{"":1,"":2}`, `{"a":{},"a":{}}`, `{"a":[],"b":{},"a":null}`,
		`{"x":{"a":1,"a":2}}`, `[{"a":1,"a":2}]`, `{"x":[1,[{"y":{"a":1,"A":2}}]]}`, `{"x":{"a":1,"a":2},"y":3}`,
	} {
		if err := NamedOnce([]byte(bad)); !errors.Is(err, errNamedTwice) {
			t.Errorf("%s: %v", bad, err)
		}
	}
}

// foldRune agrees with the decoder of the Go release in use: a rune in the
// place of a letter of a field's name binds the field exactly when the two
// fold to the same rune.
func TestFoldRuneIsTheDecoders(t *testing.T) {
	bound := map[rune]string{}
	for r := rune(' '); r <= unicode.MaxRune; r++ {
		if r > 127 && unicode.SimpleFold(r) == r || r == '"' || r == '\\' {
			continue
		}
		var v struct {
			S int `json:"xs"`
			K int `json:"xk"`
		}
		if err := json.Unmarshal([]byte(`{"x`+string(r)+`":1}`), &v); err != nil {
			t.Fatal(err)
		}
		if (v.S == 1) != (foldRune(r) == foldRune('s')) || (v.K == 1) != (foldRune(r) == foldRune('k')) {
			t.Errorf("%U: the decoder binds s=%d k=%d", r, v.S, v.K)
		}
		if v.S+v.K > 0 {
			bound[r] = string(r)
		}
	}
	if len(bound) != 6 || bound['ſ'] == "" || bound['\u212a'] == "" {
		t.Errorf("runes that bind: %q", bound)
	}
}

// An answer that names a field twice is refused, whichever of the two is
// the good one, at its top and inside each of its two objects. Each second
// value is one that a reader would accept.
func TestDecodeRefusesAFieldNamedTwice(t *testing.T) {
	const (
		record = `{"external_review":"required","external_reviewer":"review-bot","set_by":"admin"}`
		list   = `{"status":"set","accounts":["alice"]}`
	)
	answer := func(record, list, more string) string {
		return `{"project":"p","status":"set","review_gates":` + record + `,"scope_owners":` + list + more + `}`
	}
	inRecord := func(more string) string { return answer(strings.TrimSuffix(record, "}")+more+"}", list, "") }
	inList := func(more string) string { return answer(record, strings.TrimSuffix(list, "}")+more+"}", "") }
	for name, raw := range map[string]string{
		"the list, same name":            inList(`,"accounts":[]`),
		"the list, other case":           inList(`,"Accounts":[]`),
		"the list, escape":               inList(`,"\u0061ccounts":[]`),
		"the list, long s":               inList(`,"accountſ":[]`),
		"the list, long s as an escape":  inList(`,"account\u017f":["mallory"]`),
		"the list, the same value":       inList(`,"accounts":["alice"]`),
		"the list's status":              inList(`,"Status":"set"`),
		"the record, same name":          inRecord(`,"external_review":"none","external_reviewer":""`),
		"the record, other case":         inRecord(`,"External_Review":"none","External_Reviewer":""`),
		"the record, escape":             inRecord(`,"\u0065xternal_reviewer":"mallory"`),
		"the record, long s":             inRecord(`,"ſet_by":"mallory"`),
		"scope_owners":                   answer(record, list, `,"scope_owners":{"status":"set","accounts":[]}`),
		"scope_owners, other case, null": answer(record, list, `,"Scope_Owners":null`),
		"scope_owners, long s":           answer(record, list, `,"scope_ownerſ":{"status":"set","accounts":[]}`),
		"review_gates":                   answer(record, list, `,"review_gates":{"external_review":"none"}`),
		"status":                         answer(record, list, `,"status":"set"`),
		"project":                        answer(record, list, `,"Project":"p"`),
		"an object nobody reads":         answer(record, list, `,"later":[{"a":1,"A":2}]`),
	} {
		if a, err := Decode([]byte(raw), "p"); a != nil || err == nil || err.Error() != "the answer is malformed: an object names a field twice" {
			t.Errorf("%s: %+v %v", name, a, err)
		}
	}
	if _, err := Decode([]byte(answer(record, list, `,"later":{"a":1,"b":2}`)), "p"); err != nil {
		t.Errorf("a field of a later release: %v", err)
	}
	// What is not JSON, or has a wrong type, keeps the decoder's error.
	for raw, want := range map[string]string{
		``:                               "unexpected end of JSON input",
		`{not json`:                      "invalid character 'n'",
		answer(record, list, "") + `{}`:  "after top-level value",
		inList(`,"accounts":"alice"`):    "cannot unmarshal string",
		answer(`{"a":1,"a":2}`, `7`, ``): "cannot unmarshal number",
	} {
		if a, err := Decode([]byte(raw), "p"); a != nil || err == nil || !strings.HasPrefix(err.Error(), "the answer is not a review gates answer: ") || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %+v %v", raw, a, err)
		}
	}
}
