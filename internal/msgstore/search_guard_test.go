package msgstore

// The search's three guards, each as a finite table (the pull request
// carries the same tables): the visibility filter, the after cursor, and
// the quoting of the text.

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

// guardWorld is conversation local:c1 started by arch, with twelve old
// messages that hold "secret" (six in the subject only, six in the text
// only), then the admissions that make each state, then one new message
// that holds it in the text. local:c2 is arch's and other's, with "secret"
// too, and late-n is admitted to it from its start.
func guardWorld(t *testing.T) *Store {
	t.Helper()
	s := world(t, "arch", "start", "removed", "readd-n", "readd-h", "late-n", "late-h", "never", "disabled", "other")
	ticking(s)
	first := []string{"start", "removed", "readd-n", "readd-h", "disabled"}
	c := send(t, s, "arch", SendRequest{To: first, Subject: "opening", Text: "hello"}).Conversation
	for i := 1; i <= 12; i++ {
		req := SendRequest{Conversation: c, To: first, Subject: fmt.Sprintf("old %d secret", i), Text: "nothing alike"}
		if i > 6 {
			req.Subject, req.Text = fmt.Sprintf("old %d", i), "the secret plan"
		}
		send(t, s, "arch", req)
	}
	for _, n := range []string{"removed", "readd-n", "readd-h"} {
		if _, err := s.Remove(c, n); err != nil {
			t.Fatal(err)
		}
	}
	for n, history := range map[string]bool{"readd-n": false, "readd-h": true, "late-n": false, "late-h": true} {
		if _, err := s.Admit(c, n, history); err != nil {
			t.Fatal(err)
		}
	}
	send(t, s, "arch", SendRequest{Conversation: c, To: []string{"start", "readd-n", "readd-h", "late-n", "late-h", "disabled"}, Subject: "new", Text: "a new secret"})
	send(t, s, "arch", SendRequest{To: []string{"other", "late-n"}, Subject: "elsewhere", Text: "another secret"})
	if _, err := s.SetState("disabled", "disabled"); err != nil {
		t.Fatal(err)
	}
	return s
}

// all reads every page of a search, following after, and checks each page.
func all(t *testing.T, s *Store, name string, req FindRequest) []Message {
	t.Helper()
	var out []Message
	for {
		th := search(t, s, name, req)
		if len(th.Messages) > SearchPage || th.More && len(th.Messages) != SearchPage {
			t.Fatalf("a page of %d rows, more %v", len(th.Messages), th.More)
		}
		out = append(out, th.Messages...)
		if !th.More {
			return out
		}
		req.After = th.Messages[len(th.Messages)-1].Address
	}
}

func addresses(ms []Message) string {
	var a []string
	for _, m := range ms {
		a = append(a, m.Address)
	}
	return strings.Join(a, " ")
}

// Visibility: each state of a name in local:c1, by where a match can show:
// a subject, a text (its fragment), whether more exist, the row past the
// page, and the status and recipient filters.
func TestSearchGuardVisibility(t *testing.T) {
	s := guardWorld(t)
	var old []string
	for seq := 13; seq >= 2; seq-- {
		old = append(old, fmt.Sprintf("local:c1#%d", seq))
	}
	whole := "local:c1#14 " + strings.Join(old, " ")
	cases := []struct {
		name, text, unread, to string
	}{
		// state                      text "secret"      unread (sent to it)  to "start"
		{"start", whole, whole + " local:c1#1", whole + " local:c1#1"},
		{"readd-h", whole, whole + " local:c1#1", whole + " local:c1#1"},
		{"late-h", whole, "local:c1#14", whole + " local:c1#1"},
		{"readd-n", "local:c1#14", "local:c1#14", "local:c1#14"},
		{"late-n", "local:c2#1 local:c1#14", "local:c2#1 local:c1#14", "local:c1#14"},
		{"removed", "", "", ""},
		{"never", "", "", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := addresses(all(t, s, tc.name, FindRequest{Text: "secret"})); got != tc.text {
				t.Fatalf("text:\n got %s\nwant %s", got, tc.text)
			}
			if got := addresses(all(t, s, tc.name, FindRequest{Status: StatusUnread})); got != tc.unread {
				t.Fatalf("unread:\n got %s\nwant %s", got, tc.unread)
			}
			if got := addresses(all(t, s, tc.name, FindRequest{To: "start"})); got != tc.to {
				t.Fatalf("to:\n got %s\nwant %s", got, tc.to)
			}
			// the first page: more exist only when a visible row is past it
			th := search(t, s, tc.name, FindRequest{Text: "secret"})
			if want := strings.Count(tc.text, " ")+1 > SearchPage && tc.text != ""; th.More != want {
				t.Fatalf("more %v with %q", th.More, tc.text)
			}
			for _, m := range th.Messages {
				subjectOnly := strings.HasSuffix(m.Subject, "secret")
				if subjectOnly != (m.Fragment == "") {
					t.Fatalf("%s %q: fragment %q", m.Address, m.Subject, m.Fragment)
				}
			}
		})
	}
	// a disabled name searches nothing: every search is refused
	for _, req := range []FindRequest{{Text: "secret"}, {Status: StatusUnread}, {Conversation: "local:c1"}} {
		if _, err := s.Find("disabled", "s-disabled", req); kind(err) != "not_holder" {
			t.Fatalf("disabled %+v: %v", req, err)
		}
	}
	// a conversation filter the name may not read is refused as a read is
	for _, n := range []string{"removed", "never"} {
		if _, err := s.Find(n, "s-"+n, FindRequest{Conversation: "local:c1", Text: "secret"}); kind(err) != "not_admitted" {
			t.Fatalf("%s: %v", n, err)
		}
	}
}

// The search and a read by address agree: for every state and every
// message, a search finds the message if and only if find by its address
// returns it to the same name. Two writings of visibility, held equal.
func TestSearchGuardAgreesWithRead(t *testing.T) {
	s := guardWorld(t)
	var every []string
	for seq := 1; seq <= 14; seq++ {
		every = append(every, fmt.Sprintf("local:c1#%d", seq))
	}
	every = append(every, "local:c2#1")
	names := []string{"arch", "start", "removed", "readd-n", "readd-h", "late-n", "late-h", "never", "other"}
	found := map[string]map[string]bool{}
	for _, n := range names {
		found[n] = map[string]bool{}
		for _, m := range all(t, s, n, FindRequest{Since: "0001-01-01T00:00:00Z"}) {
			found[n][m.Address] = true
		}
	}
	// the reads come after every search: a read sets a status, never an admission
	for _, n := range names {
		for _, addr := range every {
			_, err := s.Find(n, "s-"+n, FindRequest{Message: addr})
			if err != nil && kind(err) != "not_found" && kind(err) != "not_admitted" {
				t.Fatalf("%s reads %s: %v", n, addr, err)
			}
			if found[n][addr] != (err == nil) {
				t.Errorf("%s, %s: the search finds it %v, the read returns it %v (%v)", n, addr, found[n][addr], err == nil, err)
			}
		}
	}
}

// The cursor: readable, not readable, absent, another conversation, a
// message that does not match, and malformed.
func TestSearchGuardCursor(t *testing.T) {
	s := guardWorld(t)
	// late-n reads local:c1 from #14 and local:c2 from #1
	refusedAlike := map[string]string{
		"before its admission":    "local:c1#13",
		"the first of local:c1":   "local:c1#1",
		"absent seq":              "local:c1#99",
		"absent conversation":     "local:c9#1",
		"a conversation not read": "local:c1#2",
	}
	// late-h never joined local:c2: its message, and one of a conversation that does not exist
	for what, after := range map[string]string{"never joined": "local:c2#1", "no such conversation": "local:c9#1", "no such seq": "local:c1#99"} {
		_, err := s.Find("late-h", "s-late-h", FindRequest{Text: "secret", After: after})
		if kind(err) != "not_found" || strings.Replace(err.Error(), after, "X", 1) != "no message X for local:late-h" {
			t.Fatalf("late-h, %s: %v", what, err)
		}
	}
	var reasons []string
	for what, after := range refusedAlike {
		_, err := s.Find("late-n", "s-late-n", FindRequest{Text: "secret", After: after})
		if kind(err) != "not_found" {
			t.Fatalf("%s: %v", what, err)
		}
		reasons = append(reasons, strings.Replace(err.Error(), after, "X", 1))
	}
	for _, r := range reasons {
		if r != reasons[0] {
			t.Fatalf("the refusals differ beyond the address: %q", reasons)
		}
	}
	// readable, in the same conversation: below it nothing visible is left
	if got := addresses(all(t, s, "late-n", FindRequest{Text: "secret", After: "local:c1#14"})); got != "" {
		t.Fatalf("after the only c1 row: %s", got)
	}
	// readable, of another conversation than the filter: a position in the order only
	if got := addresses(all(t, s, "late-h", FindRequest{Conversation: "local:c1", Text: "secret", After: "local:c1#8"})); got != "local:c1#7 local:c1#6 local:c1#5 local:c1#4 local:c1#3 local:c1#2" {
		t.Fatalf("after #8: %s", got)
	}
	if got := addresses(all(t, s, "late-n", FindRequest{Conversation: "local:c1", Text: "secret", After: "local:c2#1"})); got != "local:c1#14" {
		t.Fatalf("after local:c2#1, sent after local:c1#14: %s", got)
	}
	// readable, not matching: the opening message holds no "secret"
	if got := addresses(all(t, s, "start", FindRequest{Text: "secret", After: "local:c1#1"})); got != "" {
		t.Fatalf("after the oldest: %s", got)
	}
	if got := addresses(all(t, s, "start", FindRequest{Text: "hello", After: "local:c1#14"})); got != "local:c1#1" {
		t.Fatalf("after a message that does not match: %s", got)
	}
	for _, after := range []string{"c1", "local:c1", "local:c1#0", "local:c1#-1", "local:c1#x", "local:c#1", "hub:c1#1", "local:c1#1 "} {
		if _, err := s.Find("start", "s-start", FindRequest{Text: "secret", After: after}); kind(err) != "invalid" {
			t.Fatalf("after %q: %v", after, err)
		}
	}
}

// The time filters, at the store's microsecond: since is inclusive and until
// exclusive, a finer time and an offset included.
func TestSearchGuardTimes(t *testing.T) {
	s := world(t, "arch", "worker")
	at := time.Date(2026, 12, 3, 10, 0, 0, 0, time.UTC)
	s.clock = func() time.Time { return at }
	send(t, s, "arch", SendRequest{To: []string{"worker"}, Subject: "at ten", Text: "t"})
	for f, want := range map[FindRequest]int{
		{Since: "2026-12-03T10:00:00Z"}: 1, {Since: "2026-12-03T10:00:00.0000005Z"}: 0, {Since: "2026-12-03T10:00:00.000001Z"}: 0,
		{Since: "2026-12-03T09:59:59.9999995Z"}: 1, {Until: "2026-12-03T10:00:00Z"}: 0, {Until: "2026-12-03T10:00:00.0000005Z"}: 1,
		{Until: "2026-12-03T09:59:59.9999995Z"}: 0, {Since: "2026-12-03T11:00:00+01:00"}: 1, {Since: "2026-12-03T05:00:00.000001-05:00"}: 0,
		{Since: "2026-12-03T10:00:00Z", Until: "2026-12-03T10:00:00Z"}: 0, {Since: "2026-12-03T10:00:00Z", Until: "2026-12-03T10:00:00.000001Z"}: 1,
		{Since: "9999-12-31T23:59:59Z"}: 0, {Until: "9999-12-31T23:59:59Z"}: 1, {Since: "0001-01-01T00:00:00Z"}: 1, {Until: "0001-01-01T00:00:00Z"}: 0,
		{Since: "0001-01-01T23:59:59+23:59"}: 1,
	} {
		if got := len(search(t, s, "worker", f).Messages); got != want {
			t.Errorf("since %q until %q: %d rows, want %d", f.Since, f.Until, got, want)
		}
	}
	// past the calendar's ends in UTC: the text order of the store's layout would misread them
	for _, v := range []string{"9999-12-31T23:59:59-23:59", "0001-01-01T00:00:00+23:59"} {
		for _, f := range []FindRequest{{Since: v}, {Until: v}} {
			if _, err := s.Find("worker", "s-worker", f); kind(err) != "invalid" || !strings.Contains(err.Error(), "between the years 1 and 9999") {
				t.Errorf("%+v: %v", f, err)
			}
		}
	}
}

// A message sent to all is sent to each participant: the recipient and
// unread filters find it; "all" is no recipient to filter by.
func TestSearchGuardToAll(t *testing.T) {
	s := world(t, "arch", "worker", "third")
	ticking(s)
	c := send(t, s, "arch", SendRequest{To: []string{"worker"}, Subject: "first", Text: "t"}).Conversation
	if _, err := s.Admit(c, "third", false); err != nil {
		t.Fatal(err)
	}
	send(t, s, "arch", SendRequest{Conversation: c, To: []string{"all"}, Subject: "everyone", Text: "to all"})
	for _, f := range []FindRequest{{To: "worker", Text: "all"}, {To: "third"}, {Status: StatusUnread}} {
		if got := addresses(search(t, s, "third", f).Messages); got != "local:c1#2" {
			t.Errorf("%+v: %s", f, got)
		}
	}
	if _, err := s.Find("third", "s-third", FindRequest{To: "all"}); kind(err) != "invalid" {
		t.Fatalf("to all: %v", err)
	}
}

// The quoting: every text is words matched literally, or refused with a
// reason; none reaches the index as syntax or surfaces a store error.
func TestSearchGuardQuery(t *testing.T) {
	s := world(t, "arch", "worker")
	ticking(s)
	c := send(t, s, "arch", SendRequest{To: []string{"worker"}, Subject: "plan", Text: "the secret plan, not near"}).Conversation
	send(t, s, "arch", SendRequest{Conversation: c, To: []string{"worker"}, Subject: "or and", Text: "subject body conv seq"})
	send(t, s, "arch", SendRequest{Conversation: c, To: []string{"worker"}, Subject: "long", Text: strings.Repeat("w", 200)})
	send(t, s, "arch", SendRequest{Conversation: c, To: []string{"worker"}, Subject: "scripts", Text: "𞤀𞤁 café ٣ 𐵐𐵑"})
	rows := func(text string) (string, error) {
		th, err := s.Find("worker", "s-worker", FindRequest{Text: text})
		return addresses(th.Messages), err
	}
	cases := []struct{ text, want string }{
		// operator words are words
		{"OR", "local:c1#2"}, {"and", "local:c1#2"}, {"NOT near", "local:c1#1"}, {"NEAR(secret plan)", ""}, {"NEAR(plan secret)", ""}, {"near(secret", ""},
		{"secret NOT plan", "local:c1#1"}, {"secret OR missing", ""},
		// a column filter is a phrase of words, never a column
		{"subject:plan", ""}, {"body:secret", ""}, {"conv:1", ""}, {"seq:1", ""}, {"{subject}:plan", ""},
		{"subject body", "local:c1#2"}, {"messages_text:plan", ""},
		// quotes, balanced or not, are separators
		{`"secret`, "local:c1#1"}, {`secret"`, "local:c1#1"}, {`"secret plan"`, "local:c1#1"}, {`"" secret`, "local:c1#1"},
		{`se"cret`, ""}, {`'secret'`, "local:c1#1"},
		// no prefixes, no stemming; a star or caret is a separator
		{"secr*", ""}, {"secret*", "local:c1#1"}, {"^secret", "local:c1#1"}, {"-secret", "local:c1#1"}, {"+plan", "local:c1#1"},
		// a word written with separators inside matches its words next to each other
		{"secret-plan", "local:c1#1"}, {"plan-secret", ""},
		// letters of any script are words, accents fold, and a digit is its own character
		{"𞤀𞤁", "local:c1#4"}, {"𞤀", ""}, {"cafe", "local:c1#4"}, {"CAFÉ", "local:c1#4"}, {"٣", "local:c1#4"}, {"3", ""},
		// a letter with a combining accent folds to the letter
		{"café", "local:c1#4"},
		// letters of a script newer than Go's tables (Garay, Unicode 16) are words the index holds
		{"𐵐𐵑", "local:c1#4"}, {"𐵐", ""},
		// a very long word: whole, at the limit
		{strings.Repeat("w", 200), "local:c1#3"}, {strings.Repeat("w", 199), ""},
	}
	for _, tc := range cases {
		got, err := rows(tc.text)
		if err != nil || got != tc.want {
			t.Errorf("%q: got %q, %v; want %q", tc.text, got, err, tc.want)
		}
	}
	for _, text := range []string{`"`, `""`, `"""`, `" "`, "*", "( )", "-", "^", ":", "{}", "«»", "…", "🙂"} {
		if _, err := rows(text); kind(err) != "invalid" || !strings.Contains(err.Error(), "no word to search") {
			t.Errorf("%q: %v", text, err)
		}
	}
	for _, text := range []string{strings.Repeat("w", 201), "a\x00b", "a\tb", "a b"} {
		if _, err := rows(text); kind(err) != "invalid" {
			t.Errorf("%q: %v", text, err)
		}
	}
	// no text and no other filter is no search
	if _, err := s.Find("worker", "s-worker", FindRequest{}); kind(err) != "invalid" {
		t.Fatalf("empty: %v", err)
	}
}

// A time filter is at most 64 bytes and nine digits after the second, both
// refused before the parser reads it: digits past the ninth would be dropped
// by the parser, so a time a part of a nanosecond after a stored one would
// read as equal to it. A status is at most 16 bytes.
func TestSearchGuardTimeSpelling(t *testing.T) {
	s := world(t, "arch", "worker")
	s.clock = func() time.Time { return time.Date(2026, 12, 3, 10, 0, 0, 0, time.UTC) }
	send(t, s, "arch", SendRequest{To: []string{"worker"}, Subject: "at ten", Text: "t"})
	if got := len(search(t, s, "worker", FindRequest{Since: "2026-12-03T10:00:00.000000000+00:00"}).Messages); got != 1 {
		t.Fatalf("nine digits: %d rows", got)
	}
	for _, v := range []string{"2026-12-03T10:00:00.0000000001Z", "2026-12-03T10:00:00.0000000000Z", "2026-12-03T10:00:00." + strings.Repeat("0", 32001) + "Z"} {
		for _, f := range []FindRequest{{Since: v}, {Until: v}} {
			_, err := s.Find("worker", "s-worker", f)
			if kind(err) != "invalid" || !(strings.Contains(err.Error(), "is not a time") || strings.Contains(err.Error(), "at most 64 bytes")) {
				t.Errorf("%d bytes: %v", len(v), err)
			}
		}
	}
	// what Go's parser forgives is no time here: each form is read by its whole text first
	for v, ok := range map[string]bool{
		"2026-12-03T10:00:00Z": true, "2026-12-03T10:00:00.123456789Z": true, "2026-12-03T10:00:00.5+01:00": true,
		"2026-12-03T10:00:00-00:00": true, // the same instant as Z: a filter's input, not a record of where it was written
		"2026-12-03T23:59:59+23:59": true, "2026-12-03T00:00:00-23:59": true,
		"2026-12-03T10:00:00,0000000001Z": false, "2026-12-03T10:00:00,5Z": false, "2026-12-03T10:00:00.0000000001Z": false,
		"2026-12-03T10:00:00.12345678901234567890Z": false, "2026-12-03T10:00:00.Z": false,
		"2026-12-03t10:00:00Z": false, "2026-12-03T10:00:00z": false, "2026-12-03 10:00:00Z": false,
		"2026-12-03T10:00:00+0100": false, "2026-12-03T10:00:00+01": false, "2026-12-03T10:00:00+01:00:00": false,
		"2026-12-03T1:00:00Z": false, "2026-12-03T10:00:00+24:00": false, "2026-12-03T10:00:00+01:60": false,
		"2026-12-03T24:00:00Z": false, "2026-12-03T10:00:60Z": false, "2026-02-30T10:00:00Z": false,
		"+2026-12-03T10:00:00Z": false, "2026-12-3T10:00:00Z": false, "2026-12-03T10:00Z": false,
		" 2026-12-03T10:00:00Z": false, "2026-12-03T10:00:00Z ": false, "2026-12-03T10:00:00 Z": false,
		"２026-12-03T10:00:00Z": false, "2026-12-03T10:00:00.١Z": false, "2026-12-03T10:00:00UTC": false,
	} {
		_, err := s.Find("worker", "s-worker", FindRequest{Since: v})
		if ok != (err == nil) || !ok && (kind(err) != "invalid" || !strings.Contains(err.Error(), "is not a time")) {
			t.Errorf("%q: %v, want accepted %v", v, err, ok)
		}
	}
	if _, err := s.Find("worker", "s-worker", FindRequest{Status: strings.Repeat("u", 17)}); kind(err) != "invalid" || !strings.Contains(err.Error(), "at most 16 bytes") {
		t.Errorf("a long status: %v", err)
	}
}

// The word count is over the fields that hold a word: a field of separators
// is left out, and a field with separators inside is one word.
func TestSearchGuardWordCount(t *testing.T) {
	s := world(t, "arch", "worker")
	ticking(s)
	send(t, s, "arch", SendRequest{To: []string{"worker"}, Subject: "plan", Text: "the secret plan"})
	find := func(text string) (string, error) {
		th, err := s.Find("worker", "s-worker", FindRequest{Text: text})
		return addresses(th.Messages), err
	}
	letters := strings.Split("abcdefghijklmnopq", "")
	words := make([]string, 17)
	for i := range words {
		words[i] = "w" + letters[i]
	}
	for _, tc := range []struct{ text, want string }{
		{"plan" + strings.Repeat(" -", 16), "local:c1#1"},
		{"plan" + strings.Repeat(" «»", 40), "local:c1#1"},
		{strings.Join(letters, "-"), ""},
		{strings.Join(words[:16], " "), ""},
	} {
		if got, err := find(tc.text); err != nil || got != tc.want {
			t.Errorf("%q: %q, %v; want %q", tc.text, got, err, tc.want)
		}
	}
	if _, err := find(strings.Join(words, " ")); kind(err) != "invalid" || !strings.Contains(err.Error(), "has 17 words") {
		t.Errorf("17 words: %v", err)
	}
}

// A fragment's cut never leaves a mark open.
func TestSearchGuardFragmentMark(t *testing.T) {
	s := world(t, "arch", "worker")
	ticking(s)
	send(t, s, "arch", SendRequest{To: []string{"worker"}, Subject: "long", Text: strings.Repeat("w", 200)})
	th := search(t, s, "worker", FindRequest{Text: strings.Repeat("w", 200)})
	if len(th.Messages) != 1 {
		t.Fatalf("rows: %d", len(th.Messages))
	}
	want := "«" + strings.Repeat("w", 158) + "»"
	if f := th.Messages[0].Fragment; f != want {
		t.Errorf("the 200-letter match: %q (%d characters)", f, len([]rune(f)))
	}
	long := strings.Repeat("x", 300)
	for _, tc := range []struct{ in, want string }{
		{strings.Repeat("a", 159) + "«" + long, strings.Repeat("a", 159)},
		{strings.Repeat("a", 150) + "«bb»" + long, strings.Repeat("a", 150) + "«bb»" + strings.Repeat("x", 6)},
		{strings.Repeat("a", 150) + "«bbbbbbbbbbbbbbbbbbbbb»" + long, strings.Repeat("a", 150) + "«bbbbbbbb»"},
		// a mark of the text's own: a spare closing mark
		{"«" + long, "«" + strings.Repeat("x", 158) + "»"},
	} {
		got := Fragment(tc.in)
		if got != tc.want {
			t.Errorf("Fragment(%.20q…): %q, want %q", tc.in, got, tc.want)
		}
		if n := len([]rune(got)); n > FragmentLimit {
			t.Errorf("%d characters", n)
		}
	}
}

// A refusal repeats at most quoteLimit characters of a caller's value, so a
// value of any length gives a refusal of bounded length. Each row is a
// refusal that repeats a value; the value is as long as a request carries,
// of the character that quoting makes longest.
func TestSearchGuardRefusalSize(t *testing.T) {
	s := world(t, "arch", "worker")
	ticking(s)
	send(t, s, "arch", SendRequest{To: []string{"worker"}, Subject: "plan", Text: "the plan"})
	huge := strings.Repeat("\U0010ffff", 256<<10/4)
	reqs := map[string]FindRequest{
		"since not a time":       {Since: strings.Repeat("\U0010ffff", 16)},
		"since past 9999":        {Since: "9999-12-31T23:59:59.123456789-23:59"},
		"until with ten digits":  {Until: "2026-12-03T10:00:00.0123456789Z"},
		"status":                 {Status: strings.Repeat("\U0010ffff", 4)},
		"from, another registry": {From: huge + ":" + huge},
		"to, not a name":         {To: "local:" + strings.Repeat("\U0010ffff", 16)},
		"conversation":           {Conversation: "local:" + huge, Text: "plan"},
		"conversation registry":  {Conversation: huge + ":c1", Text: "plan"},
		"after":                  {After: huge, Text: "plan"},
		"after seq":              {After: "local:c1#" + huge, Text: "plan"},
		"text with no word":      {Text: strings.Repeat("\u200b", 200)},
		"message (a read)":       {Message: huge},
	}
	longest := 0
	for name, req := range reqs {
		_, err := s.Find("worker", "s-worker", req)
		if kind(err) != "invalid" {
			t.Errorf("%s: %v", name, err)
			continue
		}
		n := len([]rune(err.Error()))
		longest = max(longest, n)
		// two quoted values at most, each of quoteLimit characters of ten in quoting, and the sentence
		if n > 2*(quoteLimit*10+3)+200 {
			t.Errorf("%s: %d characters: %.200s", name, n, err)
		}
	}
	t.Logf("the longest refusal: %d characters", longest)
	// the number itself, as the document says it: a value's first 64
	// characters are quoted, then the mark; a value of 64 is quoted whole
	if got, want := quote(strings.Repeat("é", 65)), `"`+strings.Repeat("é", 64)+`"…`; quoteLimit != 64 || got != want {
		t.Errorf("a value of 65 characters is quoted as %s", got)
	}
	if got := quote(strings.Repeat("é", 64)); got != `"`+strings.Repeat("é", 64)+`"` {
		t.Errorf("a value of 64 characters is quoted as %s", got)
	}
}

// The next page's request is the store's reading of the filters, in
// canonical form, never the caller's spelling of them.
func TestSearchGuardNextCanonical(t *testing.T) {
	s := world(t, "arch", "worker")
	ticking(s)
	c := send(t, s, "arch", SendRequest{To: []string{"worker"}, Subject: "s0", Text: "plan"}).Conversation
	for i := 1; i <= 10; i++ {
		send(t, s, "arch", SendRequest{Conversation: c, To: []string{"worker"}, Subject: fmt.Sprint("s", i), Text: "plan"})
	}
	th := search(t, s, "worker", FindRequest{Text: "plan", From: "arch", To: "local:worker", Conversation: "c" + strings.Repeat("0", 5000) + "1",
		Since: "2000-01-01T00:00:00.123456789+05:30", Until: "9998-12-31T00:00:00-05:30", Status: StatusUnread})
	if !th.More || th.Next == nil {
		t.Fatalf("more %v, next %v", th.More, th.Next)
	}
	want := FindRequest{Text: "plan", From: "local:arch", To: "local:worker", Conversation: "local:c1",
		Since: "1999-12-31T18:30:00.123457Z", Until: "9998-12-31T05:30:00.000000Z", Status: StatusUnread, After: th.Messages[9].Address}
	if *th.Next != want {
		t.Fatalf("next %+v\nwant %+v", *th.Next, want)
	}
	if got := search(t, s, "worker", *th.Next); addresses(got.Messages) != "local:c1#1" || got.More {
		t.Fatalf("the next page: %s, more %v", addresses(got.Messages), got.More)
	}
}

// The time filter as a whole, over the product of its edges: the first and
// last instants of the years 0, 1, 2, 9998 and 9999 (a year has four digits,
// so 10000 cannot be written); no fraction, and one to nine digits, all
// nines or a single one last; Z and the largest offset each way; since and
// until. The answer each value should get is computed here from its fields
// by integer arithmetic on the calendar, apart from the code under test:
// refused when the time given or the time rounded up to the microsecond is
// outside the years 1 to 9999 in UTC, else that rounded time in the store's
// layout.
func TestSearchTimeEdges(t *testing.T) {
	type edge struct {
		y, mo, d, h, mi, s int64
		frac               string // the digits after the point
		off                int64  // minutes east of UTC
		zone               string
	}
	var fracs []string
	fracs = append(fracs, "")
	for n := 1; n <= 9; n++ {
		fracs = append(fracs, strings.Repeat("9", n), strings.Repeat("0", n-1)+"1")
	}
	zones := map[string]int64{"Z": 0, "+23:59": 23*60 + 59, "-23:59": -(23*60 + 59)}
	var edges []edge
	for _, y := range []int64{0, 1, 2, 9998, 9999} {
		for _, at := range [][5]int64{{1, 1, 0, 0, 0}, {12, 31, 23, 59, 59}} {
			for _, f := range fracs {
				for zone, off := range zones {
					edges = append(edges, edge{y, at[0], at[1], at[2], at[3], at[4], f, off, zone})
				}
			}
		}
	}
	refused, accepted := 0, 0
	for _, e := range edges {
		v := fmt.Sprintf("%04d-%02d-%02dT%02d:%02d:%02d", e.y, e.mo, e.d, e.h, e.mi, e.s)
		if e.frac != "" {
			v += "." + e.frac
		}
		v += e.zone

		// the expected answer, from the fields
		secs := civilDays(e.y, e.mo, e.d)*86400 + e.h*3600 + e.mi*60 + e.s - e.off*60
		nanos := int64(0)
		for _, c := range e.frac + strings.Repeat("0", 9-len(e.frac)) {
			nanos = nanos*10 + int64(c-'0')
		}
		givenYear, _, _, _ := civilTime(secs)
		micros := nanos / 1000
		if nanos%1000 != 0 {
			micros++
		}
		if micros == 1e6 {
			secs, micros = secs+1, 0
		}
		roundYear, mo, d, sod := civilTime(secs)
		want := ""
		if givenYear >= 1 && givenYear <= 9999 && roundYear >= 1 && roundYear <= 9999 {
			want = fmt.Sprintf("%04d-%02d-%02dT%02d:%02d:%02d.%06dZ", roundYear, mo, d, sod/3600, sod/60%60, sod%60, micros)
		}

		for _, field := range []string{"since", "until"} {
			req := FindRequest{Since: v}
			if field == "until" {
				req = FindRequest{Until: v}
			}
			f, err := req.filters(LocalReg)
			got := f.since
			if field == "until" {
				got = f.until
			}
			switch {
			case want == "" && (kind(err) != "invalid" || !strings.Contains(err.Error(), "a time is between the years 1 and 9999")):
				t.Errorf("%s %s: got %q, %v; want refused by the year", field, v, got, err)
			case want != "" && (err != nil || got != want):
				t.Errorf("%s %s: got %q, %v; want %s", field, v, got, err, want)
			}
		}
		if want == "" {
			refused++
		} else {
			accepted++
		}
	}
	// the value the third external review found: one nanosecond before year 1
	if _, err := (FindRequest{Since: "0000-12-31T23:59:59.999999999Z"}).filters(LocalReg); kind(err) != "invalid" {
		t.Errorf("one nanosecond before year 1: %v", err)
	}
	t.Logf("%d values, each as since and as until: %d refused, %d accepted", len(edges), refused, accepted)
}

// civilDays is the number of days from 1970-01-01 to a date of the
// proleptic Gregorian calendar (H. Hinnant's days_from_civil).
func civilDays(y, m, d int64) int64 {
	if m <= 2 {
		y--
	}
	era := y
	if era < 0 {
		era -= 399
	}
	era /= 400
	yoe := y - era*400
	mp := m - 3
	if m <= 2 {
		mp = m + 9
	}
	doy := (153*mp+2)/5 + d - 1
	doe := yoe*365 + yoe/4 - yoe/100 + doy
	return era*146097 + doe - 719468
}

// civilTime is the year, month, day and second of the day of a count of
// seconds from 1970-01-01T00:00:00Z (H. Hinnant's civil_from_days).
func civilTime(secs int64) (y, m, d, sod int64) {
	z, sod := secs/86400, secs%86400
	if sod < 0 {
		z, sod = z-1, sod+86400
	}
	z += 719468
	era := z
	if era < 0 {
		era -= 146096
	}
	era /= 146097
	doe := z - era*146097
	yoe := (doe - doe/1460 + doe/36524 - doe/146096) / 365
	y = yoe + era*400
	doy := doe - (365*yoe + yoe/4 - yoe/100)
	mp := (5*doy + 2) / 153
	d = doy - (153*mp+2)/5 + 1
	m = mp + 3
	if mp >= 10 {
		m = mp - 9
	}
	if m <= 2 {
		y++
	}
	return y, m, d, sod
}
