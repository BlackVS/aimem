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
