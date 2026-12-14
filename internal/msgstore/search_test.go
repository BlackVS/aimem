package msgstore

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

// ticking gives the store a clock one second apart per call from a fixed
// start, so the order of a search is the order of sending.
func ticking(s *Store) {
	t := time.Date(2026, 12, 3, 10, 0, 0, 0, time.UTC)
	s.clock = func() time.Time { t = t.Add(time.Second); return t }
}

func search(t *testing.T, s *Store, name string, req FindRequest) Thread {
	t.Helper()
	th, err := s.Find(name, "s-"+name, req)
	if err != nil {
		t.Fatalf("search by %s: %v", name, err)
	}
	if !th.Search {
		t.Fatalf("search by %s answered as a read: %+v", name, th)
	}
	return th
}

func subjects(th Thread) []string {
	var out []string
	for _, m := range th.Messages {
		out = append(out, m.Subject)
	}
	return out
}

func same(t *testing.T, what string, got, want []string) {
	t.Helper()
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Fatalf("%s: got %q, want %q", what, got, want)
	}
}

// a conversation of arch, worker and reviewer, with one of each kind of message
func searchWorld(t *testing.T) (*Store, string) {
	t.Helper()
	s := world(t, "arch", "worker", "reviewer")
	ticking(s)
	m := send(t, s, "arch", SendRequest{To: []string{"worker", "reviewer"}, Subject: "plan", Text: "The plan for the index.\nWe decided on FTS5."})
	c := m.Conversation
	send(t, s, "arch", SendRequest{Conversation: c, To: []string{"worker"}, Subject: "question", Text: "Which tokenizer?", ReplyRequired: true})
	send(t, s, "worker", SendRequest{Conversation: c, To: []string{"arch"}, Subject: "ask back", Text: "Is the cut decided?", ReplyRequired: true})
	send(t, s, "reviewer", SendRequest{Conversation: c, To: []string{"arch"}, Subject: "review", Text: "Looks right to me."})
	return s, c
}

func TestSearchEachFilter(t *testing.T) {
	s, c := searchWorld(t)
	cases := []struct {
		name string
		req  FindRequest
		want []string
	}{
		{"conversation", FindRequest{Conversation: c}, []string{"review", "ask back", "question", "plan"}},
		{"text", FindRequest{Text: "decided"}, []string{"ask back", "plan"}},
		{"from", FindRequest{From: "local:arch"}, []string{"question", "plan"}},
		{"to", FindRequest{To: "worker"}, []string{"question", "plan"}},
		{"since", FindRequest{Since: "2026-12-03T10:00:03Z"}, []string{"review", "ask back"}},
		{"until", FindRequest{Until: "2026-12-03T10:00:03Z"}, []string{"question", "plan"}},
		{"status unanswered", FindRequest{Status: StatusUnanswered}, []string{"ask back"}},
		{"status awaiting", FindRequest{Status: StatusAwaiting}, []string{"question"}},
		{"status unread", FindRequest{Status: StatusUnread}, []string{"review", "ask back"}},
		{"two combined: text and from", FindRequest{Text: "decided", From: "arch"}, []string{"plan"}},
		{"two combined: to and since", FindRequest{To: "arch", Since: "2026-12-03T10:00:04Z"}, []string{"review"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			th := search(t, s, "arch", tc.req)
			same(t, tc.name, subjects(th), tc.want)
			if th.More {
				t.Fatal("more on a short answer")
			}
		})
	}
}

// The three ready questions of the design's section 7, as queries.
func TestSearchReadyQuestions(t *testing.T) {
	s, c := searchWorld(t)
	// what I have not answered: the worker was asked "question"
	same(t, "unanswered by the worker", subjects(search(t, s, "worker", FindRequest{Status: StatusUnanswered})), []string{"question"})
	// what I asked and got no answer to: the worker asked "ask back"
	same(t, "awaiting by the worker", subjects(search(t, s, "worker", FindRequest{Status: StatusAwaiting})), []string{"ask back"})
	// what was decided about X
	same(t, "decided about the cut", subjects(search(t, s, "worker", FindRequest{Text: "decided cut", Conversation: c})), []string{"ask back"})
	// an answer takes the message out of both questions
	send(t, s, "worker", SendRequest{Conversation: c, ReplyTo: 2, Subject: "answer", Text: "unicode61."})
	same(t, "unanswered after the reply", subjects(search(t, s, "worker", FindRequest{Status: StatusUnanswered})), nil)
	same(t, "awaiting after the reply", subjects(search(t, s, "arch", FindRequest{Status: StatusAwaiting})), nil)
}

// awaiting: an undeliverable recipient is no one to wait for; the status
// of a reply never depends on another filter.
func TestSearchAwaitingSkipsUndeliverable(t *testing.T) {
	s := world(t, "arch", "worker")
	ticking(s)
	send(t, s, "arch", SendRequest{To: []string{"worker", "ghost"}, Subject: "q", Text: "a?", ReplyRequired: true})
	same(t, "awaiting", subjects(search(t, s, "arch", FindRequest{Status: StatusAwaiting})), []string{"q"})
	send(t, s, "worker", SendRequest{Conversation: "local:c1", ReplyTo: 1, Subject: "a", Text: "yes"})
	same(t, "awaiting once the only deliverable recipient replied", subjects(search(t, s, "arch", FindRequest{Status: StatusAwaiting})), nil)
	same(t, "awaiting with a from filter", subjects(search(t, s, "arch", FindRequest{Status: StatusAwaiting, From: "worker"})), nil)
}

func TestSearchPages(t *testing.T) {
	s := world(t, "arch", "worker")
	ticking(s)
	c := send(t, s, "arch", SendRequest{To: []string{"worker"}, Subject: "m1", Text: "page"}).Conversation
	for i := 2; i <= 23; i++ {
		send(t, s, "arch", SendRequest{Conversation: c, To: []string{"worker"}, Subject: fmt.Sprintf("m%d", i), Text: "page"})
	}
	var all []string
	req := FindRequest{Text: "page"}
	for pages := 0; ; pages++ {
		th := search(t, s, "worker", req)
		if len(th.Messages) > SearchPage {
			t.Fatalf("a page of %d rows", len(th.Messages))
		}
		all = append(all, subjects(th)...)
		if !th.More {
			if pages != 2 {
				t.Fatalf("%d pages", pages+1)
			}
			break
		}
		req.After = th.Messages[len(th.Messages)-1].Address
	}
	var want []string
	for i := 23; i >= 1; i-- {
		want = append(want, fmt.Sprintf("m%d", i))
	}
	same(t, "every row once, newest first", all, want)
	// after is a position only: a message that does not match continues the search below it
	send(t, s, "arch", SendRequest{Conversation: c, To: []string{"worker"}, Subject: "other", Text: "nothing alike"})
	th := search(t, s, "worker", FindRequest{Text: "page", After: "local:c1#24"})
	same(t, "after a message that does not match", subjects(th)[:2], []string{"m23", "m22"})
}

// Nothing of a conversation the caller is not admitted to: a removed name,
// a late joiner without history, an after it may not read.
func TestSearchVisibility(t *testing.T) {
	s := world(t, "arch", "worker", "late", "early", "out")
	ticking(s)
	c := send(t, s, "arch", SendRequest{To: []string{"worker", "out"}, Subject: "before", Text: "secret plan"}).Conversation
	if _, err := s.Remove(c, "out"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Admit(c, "late", false); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Admit(c, "early", true); err != nil {
		t.Fatal(err)
	}
	send(t, s, "arch", SendRequest{Conversation: c, To: []string{"worker"}, Subject: "after", Text: "secret plan two"})
	for name, want := range map[string][]string{"out": nil, "late": {"after"}, "early": {"after", "before"}, "worker": {"after", "before"}} {
		same(t, name+": text", subjects(search(t, s, name, FindRequest{Text: "secret"})), want)
		same(t, name+": since", subjects(search(t, s, name, FindRequest{Since: "2026-01-01T00:00:00Z"})), want)
	}
	// a hidden after is refused exactly like one that does not exist
	_, hidden := s.Find("late", "s-late", FindRequest{Text: "secret", After: "local:c1#1"})
	_, missing := s.Find("late", "s-late", FindRequest{Text: "secret", After: "local:c1#99"})
	if kind(hidden) != "not_found" || kind(missing) != "not_found" ||
		strings.Replace(hidden.Error(), "#1 ", "#99 ", 1) != missing.Error() {
		t.Fatalf("hidden %v, missing %v", hidden, missing)
	}
	// a conversation filter the name is not admitted to is refused, as a read is
	if _, err := s.Find("out", "s-out", FindRequest{Conversation: c}); kind(err) != "not_admitted" {
		t.Fatalf("removed name's conversation filter: %v", err)
	}
	// a session that does not hold the name searches nothing
	if _, err := s.Find("worker", "s-arch", FindRequest{Text: "secret"}); kind(err) != "not_holder" {
		t.Fatalf("another session: %v", err)
	}
}

func TestSearchFragment(t *testing.T) {
	s := world(t, "arch", "worker")
	ticking(s)
	long := strings.Repeat("x", 500)
	c := send(t, s, "arch", SendRequest{To: []string{"worker"}, Subject: "lines", Text: "first line\nthe needle here\r\nlast line"}).Conversation
	send(t, s, "arch", SendRequest{Conversation: c, To: []string{"worker"}, Subject: "needle in the subject", Text: "nothing alike"})
	send(t, s, "arch", SendRequest{Conversation: c, To: []string{"worker"}, Subject: "long", Text: "needle" + long})
	send(t, s, "arch", SendRequest{Conversation: c, To: []string{"worker"}, Subject: "long word", Text: "needle " + long})
	th := search(t, s, "worker", FindRequest{Text: "needle"})
	got := map[string]string{}
	for _, m := range th.Messages {
		got[m.Subject] = m.Fragment
		if strings.ContainsFunc(m.Fragment, IsLineBreak) {
			t.Fatalf("a line break in the fragment of %s: %q", m.Subject, m.Fragment)
		}
		if n := len([]rune(m.Fragment)); n > FragmentLimit {
			t.Fatalf("fragment of %s is %d characters", m.Subject, n)
		}
		if m.Text != "" || len(m.Recipients) > 0 || !m.TextWithheld {
			t.Fatalf("a row with its text or statuses: %+v", m)
		}
	}
	if !strings.Contains(got["lines"], "line the "+markOpen+"needle"+markClose+" here last") {
		t.Fatalf("lines folded: %q", got["lines"])
	}
	// "long" is one word, needlexxx...: not a match
	if len(th.Messages) != 3 {
		t.Fatalf("%d rows, want lines, the subject match and long word", len(th.Messages))
	}
	if _, ok := got["needle in the subject"]; !ok {
		t.Fatal("a match in the subject alone gave no row")
	}
	if got["needle in the subject"] != "" {
		t.Fatalf("a match in the subject alone gave a fragment: %q", got["needle in the subject"])
	}
	if !strings.HasPrefix(got["long word"], markOpen+"needle"+markClose+" x") {
		t.Fatalf("long word: %q", got["long word"])
	}
}

func TestSearchRefusals(t *testing.T) {
	s, _ := searchWorld(t)
	cases := map[string]FindRequest{
		"no word":            {Text: "!!! ---"},
		"too many words":     {Text: strings.Repeat("w ", queryWords+1)},
		"too long":           {Text: strings.Repeat("w", queryLimit+1)},
		"a line break":       {Text: "a\nb"},
		"since not a time":   {Since: "yesterday"},
		"until not a time":   {Until: "2026-12-03"},
		"unknown status":     {Status: "expired"},
		"thread in a search": {Text: "plan", Thread: true},
		"a filter on a read": {Message: "local:c1#1", Text: "plan"},
		"bad from":           {From: "hub:arch"},
		"bad after":          {Text: "plan", After: "c1"},
	}
	for name, req := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := s.Find("arch", "s-arch", req); kind(err) != "invalid" {
				t.Fatalf("got %v", err)
			}
		})
	}
	// every character the search's own syntax could read is a literal
	for _, q := range []string{`"plan`, `plan*`, `NEAR(plan index)`, `plan OR review`, `subject:plan`, `^plan`, `(plan`, `plan -index`, `{body}: plan`} {
		if _, err := s.Find("arch", "s-arch", FindRequest{Text: q}); err != nil && kind(err) != "invalid" {
			t.Fatalf("%q surfaced a store error: %v", q, err)
		}
	}
	same(t, "OR is a word", subjects(search(t, s, "arch", FindRequest{Text: "plan OR review"})), nil)
}

// A search sets no status and moves no cursor.
func TestSearchSetsNoStatus(t *testing.T) {
	s, c := searchWorld(t)
	before := fmt.Sprint(find(t, s, "arch", FindRequest{Conversation: c, Seq: 1})[0].Recipients)
	var cursors int
	s.db.QueryRow(`SELECT COUNT(*) FROM cursors`).Scan(&cursors)
	for _, req := range []FindRequest{{Conversation: c}, {Text: "decided"}, {Status: StatusUnread}} {
		search(t, s, "worker", req)
		search(t, s, "reviewer", req)
	}
	if after := fmt.Sprint(find(t, s, "arch", FindRequest{Conversation: c, Seq: 1})[0].Recipients); after != before {
		t.Fatalf("statuses moved: %s -> %s", before, after)
	}
	var now int
	s.db.QueryRow(`SELECT COUNT(*) FROM cursors`).Scan(&now)
	if now != cursors {
		t.Fatalf("cursors %d -> %d", cursors, now)
	}
}

// A store of version 2 holds messages without an index: the migration to
// version 3 indexes them.
func TestSearchMigrationIndexesWhatExists(t *testing.T) {
	root := t.TempDir()
	s, err := Open(root)
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range []string{"arch", "worker"} {
		register(t, s, n, "k-"+n)
		if _, err := s.Claim(n, "k-"+n, "s-"+n, false); err != nil {
			t.Fatal(err)
		}
	}
	send(t, s, "arch", SendRequest{To: []string{"worker"}, Subject: "old", Text: "written before the index"})
	// roll the file back to what version 2 wrote: no index, no triggers, user_version 2
	if _, err := s.db.Exec(rollBack6 + rollBack5 + rollBack4 + `DROP TRIGGER messages_text_insert; DROP TRIGGER messages_text_delete; DROP TRIGGER messages_text_update;
DROP TABLE messages_text; PRAGMA user_version = 2`); err != nil {
		t.Fatal(err)
	}
	s.Close()
	if s, err = Open(root); err != nil {
		t.Fatalf("open of a version 2 file: %v", err)
	}
	same(t, "the old message", subjects(search(t, s, "worker", FindRequest{Text: "before index"})), []string{"old"})
	send(t, s, "arch", SendRequest{Conversation: "local:c1", To: []string{"worker"}, Subject: "new", Text: "written after the index"})
	// a store already at version 3 opens as it is: the index is neither made again nor filled twice
	s.Close()
	if s, err = Open(root); err != nil {
		t.Fatalf("open of a version 3 file: %v", err)
	}
	t.Cleanup(func() { s.Close() })
	same(t, "both, once each", subjects(search(t, s, "worker", FindRequest{Text: "written"})), []string{"new", "old"})
}

// The index keeps its own copy keyed by (conv, seq): compacting the file,
// which may renumber the messages' implicit rows, changes no answer.
func TestSearchAfterVacuum(t *testing.T) {
	s, c := searchWorld(t)
	// a hole in the messages' row numbers, which a VACUUM closes
	if _, err := s.db.Exec(`INSERT INTO messages(conv, seq, id, sender, to_all, subject, body, reply_to, important, reply_required, reply_by, refs, retry_key, content_digest, at)
VALUES(1, 99, 'x', 'arch', 0, 'gone', 'decided gone', 0, 0, 0, '', '[]', 'gone', '', '2026-12-03T09:00:00.000000Z')`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`DELETE FROM recipients WHERE conv = 1 AND seq = 1; DELETE FROM messages WHERE conv = 1 AND seq = 1`); err != nil {
		t.Fatal(err)
	}
	send(t, s, "arch", SendRequest{Conversation: c, To: []string{"worker"}, Subject: "after the hole", Text: "decided again"})
	before := subjects(search(t, s, "worker", FindRequest{Text: "decided"}))
	if _, err := s.db.Exec(`VACUUM`); err != nil {
		t.Fatal(err)
	}
	after := search(t, s, "worker", FindRequest{Text: "decided"})
	same(t, "after VACUUM", subjects(after), before)
	same(t, "the right messages", before, []string{"after the hole", "ask back", "gone"})
	for _, m := range after.Messages {
		if !strings.Contains(m.Fragment, markOpen+"decided"+markClose) {
			t.Fatalf("%s: fragment %q", m.Address, m.Fragment)
		}
	}
}

// A few thousand messages: the search still pages them.
func TestSearchThousands(t *testing.T) {
	if testing.Short() {
		t.Skip("a few thousand sends")
	}
	s := world(t, "arch", "worker")
	ticking(s)
	send(t, s, "arch", SendRequest{To: []string{"worker"}, Subject: "s1", Text: "bulk 1"})
	// the rest in one transaction, written as a send writes them: the index's trigger fills it
	tx, err := s.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	for i := 2; i <= 3000; i++ {
		word := "bulk"
		if i%100 == 0 {
			word = "rare"
		}
		if _, err := tx.Exec(`INSERT INTO messages(conv, seq, id, sender, to_all, subject, body, reply_to, important, reply_required, reply_by, refs, retry_key, content_digest, at)
VALUES(1, ?, ?, 'arch', 0, ?, ?, 0, 0, 0, '', '[]', ?, '', ?)`, i, fmt.Sprint("id-", i), fmt.Sprintf("s%d", i), fmt.Sprintf("%s %d", word, i),
			fmt.Sprint("k-", i), s.now()); err != nil {
			t.Fatal(err)
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	th := search(t, s, "worker", FindRequest{Text: "rare"})
	same(t, "the newest rare page", subjects(th), []string{"s3000", "s2900", "s2800", "s2700", "s2600", "s2500", "s2400", "s2300", "s2200", "s2100"})
	if !th.More {
		t.Fatal("no more")
	}
	// 30 rare messages: three pages, the last without more
	for page := 2; page <= 3; page++ {
		th = search(t, s, "worker", FindRequest{Text: "rare", After: th.Messages[len(th.Messages)-1].Address})
		if len(th.Messages) != 10 || th.More != (page < 3) {
			t.Fatalf("page %d: %d rows, more %v", page, len(th.Messages), th.More)
		}
	}
	same(t, "the oldest rare", subjects(th)[9:], []string{"s100"})
}

// What the documentation says of words: a word is a run of letters and
// digits, every other character separates words, case and accents do not
// count, and a word matches whole, as written: no stemming, no prefix.
func TestSearchWords(t *testing.T) {
	s := world(t, "arch", "worker")
	ticking(s)
	send(t, s, "arch", SendRequest{To: []string{"worker"}, Subject: "words", Text: "We DECIDED on the café's tool-set: snake_case, v1.2 and 42."})
	for q, found := range map[string]bool{
		"decided": true, "Decided": true, "cafe": true, "CAFÉ": true, "tool": true, "set": true,
		"snake": true, "case": true, "v1": true, "2": true, "42": true, "tool-set": true, "café's": true,
		"decide": false, "decid": false, "deci": false, "tools": false, "4": false, "snake_cases": false,
	} {
		got := len(search(t, s, "worker", FindRequest{Text: q}).Messages) == 1
		if got != found {
			t.Errorf("%q: found %v, want %v", q, got, found)
		}
	}
}
