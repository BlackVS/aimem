package mcp

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"

	"aimem/internal/msgstore"
)

var (
	// a message's header line: whole ("in reply to #N" at the end of the line) or a row
	// ("..., subject: ... (text not shown)")
	headerLine = regexp.MustCompile(`(?m)^(local:c\d+#\d+) from \S+ at [^,\n]*(?:, in reply to #(\d+))?(.*)$`)
	pageCall   = regexp.MustCompile(`find thread on (local:c\d+#\d+) after (local:c\d+#\d+)`)
	// the notice sentences that state the bound: a thread read's opening and a page's
	boundSentence = regexp.MustCompile(`bounded to \d+ characters`)
)

// withinBound fails a find answer that states the bound and passes it: a
// notice names the bound only on an answer within it.
func withinBound(t *testing.T, text string) {
	t.Helper()
	if n := utf8.RuneCountInString(text); n > msgstore.AnswerLimit && boundSentence.MatchString(text) {
		t.Fatalf("an answer of %d characters states the bound of %d:\n%.400s", n, msgstore.AnswerLimit, text)
	}
}

// answered is a find answer read as a reader does: its notice, if any, and
// the messages it lists, each with what it answers and whether it is a row.
type answered struct {
	notice string
	listed []listedMessage
}

type listedMessage struct {
	address, replyTo string
	row              bool
}

func readAnswer(text string) answered {
	var a answered
	if strings.HasPrefix(text, "This answer") {
		a.notice = strings.SplitN(text, "\n", 2)[0]
	}
	for _, m := range headerLine.FindAllStringSubmatch(text, -1) {
		a.listed = append(a.listed, listedMessage{address: m[1], replyTo: m[2], row: strings.HasSuffix(m[3], "(text not shown)")})
	}
	return a
}

// followReplies reads every reply to asked the way the notices say: a
// thread read, then each page its notice names, and each row by find
// message on its address. It returns the replies in the order they were
// listed, each read whole once, and the notices it followed. Every page
// must list at least one reply, so the calls move forward and end.
func followReplies(t *testing.T, s *srv, asked string) (replies []string, notices []string) {
	t.Helper()
	seq := asked[strings.LastIndex(asked, "#")+1:]
	args := map[string]any{"message": asked, "thread": true}
	for page := 0; ; page++ {
		if page > 100 {
			t.Fatalf("the notices of %s never end", asked)
		}
		text, isErr := call(t, s, "find", args)
		if isErr {
			t.Fatalf("find %v:\n%.600s", args, text)
		}
		withinBound(t, text)
		a := readAnswer(text)
		notices = append(notices, a.notice)
		got := 0
		for _, m := range a.listed {
			if m.replyTo != seq {
				continue
			}
			got++
			if slices.Contains(replies, m.address) {
				t.Fatalf("%s listed twice; the notice was:\n%s", m.address, a.notice)
			}
			replies = append(replies, m.address)
			if !m.row {
				continue
			}
			if !strings.Contains(a.notice, "rows without their text: read each with find message on its address") &&
				!strings.Contains(a.notice, " rows (find message on each)") {
				t.Fatalf("a row and no notice that says how to read it:\n%s", a.notice)
			}
			whole, isErr := call(t, s, "find", map[string]any{"message": m.address})
			if isErr || strings.Contains(whole, "(text not shown)") || !strings.Contains(whole, "\n| ") {
				t.Fatalf("find message on the row %s:\n%.600s", m.address, whole)
			}
		}
		if args["after"] != nil && got == 0 {
			t.Fatalf("a page of the replies to %s after %v listed none:\n%.600s", asked, args["after"], text)
		}
		next := pageCall.FindStringSubmatch(a.notice)
		if next == nil {
			if args["after"] != nil && !strings.Contains(a.notice, "No later replies to "+asked+" are left out: this is the last page.") &&
				a.notice != "This answer leaves out no later reply: this is the last page." {
				t.Fatalf("the last page does not say so:\n%s", a.notice)
			}
			return replies, notices
		}
		if next[1] != asked {
			t.Fatalf("the notice names a page of another message, %s:\n%s", next[1], a.notice)
		}
		args = map[string]any{"message": asked, "thread": true, "after": next[2]}
	}
}

func sequence(conv string, from, to int) []string {
	var out []string
	for i := from; i <= to; i++ {
		out = append(out, fmt.Sprintf("%s#%d", conv, i))
	}
	return out
}

// A message with 120 replies: the first answer lists what fits of its 50, each notice names
// the page after the last reply listed, and following them reads every
// reply once, in order, to a last page that says nothing is left out.
func TestThreadRepliesByPages(t *testing.T) {
	t.Cleanup(msgstore.LiftBoundsForTests()) // it sends faster than the flood control allows
	m := newMessaging(t)
	arch := m.named("arch")
	worker := m.named("worker")
	if text, isErr := call(t, arch, "send", map[string]any{"to": []string{"worker"}, "subject": "root", "text": "r", "idempotency_key": "root"}); isErr {
		t.Fatal(text)
	}
	for i := 1; i <= 120; i++ {
		if text, isErr := call(t, worker, "send", map[string]any{"conversation": "local:c1", "reply_to": 1, "to": []string{"arch"},
			"subject": fmt.Sprintf("reply %d", i), "text": fmt.Sprintf("reply text %d", i), "idempotency_key": fmt.Sprint(i)}); isErr {
			t.Fatal(text)
		}
	}
	replies, notices := followReplies(t, arch, "local:c1#1")
	if !slices.Equal(replies, sequence("local:c1", 2, 121)) {
		t.Fatalf("replies read: %v", replies)
	}
	want := []string{
		"This answer does not show the whole thread: it is bounded to 32000 characters, 50 messages up and 50 replies. " +
			"1 messages are rows without their text: read each with find message on its address. " +
			"72 later replies to local:c1#1 are not listed: read them with find thread on local:c1#1 after local:c1#49.",
		"This answer is a page of the replies to local:c1#1 after local:c1#49: at most 50, bounded to 32000 characters, with local:c1#1 itself as a row. " +
			"1 messages are rows without their text: read each with find message on its address. " +
			"24 later replies to local:c1#1 are not listed: read them with find thread on local:c1#1 after local:c1#97.",
		"This answer is a page of the replies to local:c1#1 after local:c1#97: at most 50, bounded to 32000 characters, with local:c1#1 itself as a row. " +
			"1 messages are rows without their text: read each with find message on its address. " +
			"No later replies to local:c1#1 are left out: this is the last page.",
	}
	if !slices.Equal(notices, want) {
		t.Fatalf("notices:\n%s", strings.Join(notices, "\n"))
	}
	// the last page lists all its replies whole: its notice is still there,
	// since the asked message is a row, and that row is the one it counts
	last, _ := call(t, arch, "find", map[string]any{"message": "local:c1#1", "thread": true, "after": "local:c1#97"})
	if a := readAnswer(last); a.notice != want[2] || strings.Count(last, "(text not shown)") != 1 || !a.listed[0].row || a.listed[0].address != "local:c1#1" {
		t.Fatalf("the last page:\n%.800s", last)
	}
	// the first page from the asked message's own address: the replies from
	// the first, the same cut as the thread read, and the same next page
	first, _ := call(t, arch, "find", map[string]any{"message": "local:c1#1", "thread": true, "after": "local:c1#1"})
	if a := readAnswer(first); a.notice != "This answer is a page of the replies to local:c1#1 after local:c1#1: at most 50, bounded to 32000 characters, with local:c1#1 itself as a row. "+
		"1 messages are rows without their text: read each with find message on its address. "+
		"72 later replies to local:c1#1 are not listed: read them with find thread on local:c1#1 after local:c1#49." || a.listed[1].address != "local:c1#2" {
		t.Fatalf("the first page from the asked message:\n%.800s", first)
	}
}

// Replies cut by the character bound: texts of line breaks, about 18,000
// characters each as rendered, so one answer holds the asked message and
// one reply whole and lists the rest as rows; each row reads whole by its
// address.
func TestThreadRepliesPastTheCharacterBound(t *testing.T) {
	m := newMessaging(t)
	arch := m.named("arch")
	worker := m.named("worker")
	tall := "x" + strings.Repeat("\n", msgstore.TextLimit-1)
	if text, isErr := call(t, arch, "send", map[string]any{"to": []string{"worker"}, "subject": "root", "text": "r", "idempotency_key": "root"}); isErr {
		t.Fatal(text)
	}
	for i := 1; i <= 4; i++ {
		if text, isErr := call(t, worker, "send", map[string]any{"conversation": "local:c1", "reply_to": 1, "to": []string{"arch"},
			"subject": fmt.Sprintf("tall %d", i), "text": tall, "idempotency_key": fmt.Sprint(i)}); isErr {
			t.Fatal(text)
		}
	}
	replies, notices := followReplies(t, arch, "local:c1#1")
	if !slices.Equal(replies, sequence("local:c1", 2, 5)) || len(notices) != 1 ||
		notices[0] != "This answer does not show the whole thread: it is bounded to 32000 characters, 50 messages up and 50 replies. "+
			"3 messages are rows without their text: read each with find message on its address." {
		t.Fatalf("replies %v, notices:\n%s", replies, strings.Join(notices, "\n"))
	}
}

// wideConversation is local:c1 with 150 participants, each name at its
// longest, and #1 from the first; it returns the first two sessions and ten
// refs at their largest.
func wideConversation(t *testing.T) (m *messaging, arch, worker *srv, names, refs []string) {
	t.Helper()
	m = newMessaging(t)
	names = make([]string, 150)
	for i := range names {
		names[i] = fmt.Sprintf("n%s%04d", strings.Repeat("a", 59), i)
	}
	arch = m.named(names[0])
	worker = m.named(names[1])
	for _, n := range names[2:] {
		m.register(n, "claude-code")
	}
	if text, isErr := call(t, arch, "send", map[string]any{"to": names[1:33], "subject": "root", "text": "the root", "idempotency_key": "root"}); isErr {
		t.Fatal(text)
	}
	for _, n := range names[33:] {
		if err := m.operator("POST", "/v1/conversations/local:c1/participants", map[string]any{"name": n, "history": true}); err != nil {
			t.Fatal(err)
		}
	}
	refs = make([]string, 10)
	for i := range refs {
		refs[i] = fmt.Sprintf("%d%s", i, strings.Repeat("r", 511))
	}
	return m, arch, worker, names, refs
}

// Near the bound, a thread read of a reply to #1 sent to "all" in the wide
// conversation, its text one character and LINES-1 line breaks: the answer
// is the asked message, whole, and the notice. Where the full notice does
// not fit beside it, the short one does: counts and calls, no bound. With
// 4,732 line breaks (the external review's case) the message alone is
// 31,902 characters and the answer with the short notice stays within the
// bound; a few lines more and the message with the short notice passes it,
// the one documented exception, with the same notice. Across the range,
// no answer states the bound and passes it.
func TestThreadNearTheBound(t *testing.T) {
	t.Cleanup(msgstore.LiftBoundsForTests()) // it sends faster than the flood control allows
	_, _, worker, _, refs := wideConversation(t)
	short := "This answer leaves out 1 messages further up (find thread on local:c1#1)."
	read := func(seq int, breaks int) (thread, alone string) {
		t.Helper()
		if text, isErr := call(t, worker, "send", map[string]any{"conversation": "local:c1", "reply_to": 1, "to": []string{"all"},
			"subject": strings.Repeat("s", msgstore.SubjectLimit), "text": "x" + strings.Repeat("\n", breaks),
			"refs": refs, "idempotency_key": fmt.Sprintf("near %d", breaks)}); isErr {
			t.Fatal(text)
		}
		addr := fmt.Sprintf("local:c1#%d", seq)
		alone, _ = call(t, worker, "find", map[string]any{"message": addr})
		thread, isErr := call(t, worker, "find", map[string]any{"message": addr, "thread": true})
		if isErr {
			t.Fatal(thread)
		}
		withinBound(t, thread)
		return thread, alone
	}
	got, alone := read(2, 4732)
	if n, a := utf8.RuneCountInString(got), utf8.RuneCountInString(alone); a != 31902 || n > msgstore.AnswerLimit || readAnswer(got).notice != short {
		t.Fatalf("the review's case: alone %d, answer %d characters, notice:\n%s", a, n, readAnswer(got).notice)
	}
	got, alone = read(3, 4745)
	if n, a := utf8.RuneCountInString(got), utf8.RuneCountInString(alone); a > msgstore.AnswerLimit || n <= msgstore.AnswerLimit || readAnswer(got).notice != short {
		t.Fatalf("just past: alone %d, answer %d characters, notice:\n%s", a, n, readAnswer(got).notice)
	}
	// the class: each size from well within the bound to past it with the
	// message alone; the full notice where it fits, else the short one
	full, shorts := 0, 0
	for i, breaks := 0, 4500; breaks <= 4800; i, breaks = i+1, breaks+10 {
		got, _ := read(4+i, breaks)
		switch readAnswer(got).notice {
		case short:
			shorts++
		case "This answer does not show the whole thread: it is bounded to 32000 characters, 50 messages up and 50 replies. " +
			"1 messages further up are not listed: read them with find thread on local:c1#1, the message " + fmt.Sprintf("local:c1#%d", 4+i) + " answers.":
			full++
		default:
			t.Fatalf("%d line breaks: notice:\n%s", breaks, readAnswer(got).notice)
		}
	}
	if full == 0 || shorts == 0 {
		t.Fatalf("the range gives %d full and %d short notices; it must cross the bound", full, shorts)
	}
}

// The documented exception: the asked message is a reply sent to "all" in
// a conversation of 150, every field at its largest, so it alone passes the
// bound. The short notice names the message it answers for the messages
// further up, and a page of the replies from the asked message itself, and
// states no bound. One of those replies is as large, too large to be shown
// whole beside anything: the page lists it as a row, and it reads whole by
// its address.
func TestThreadOnlyTheAskedMessageFits(t *testing.T) {
	_, arch, worker, names, refs := wideConversation(t)
	big := func(from *srv, key string) {
		t.Helper()
		if text, isErr := call(t, from, "send", map[string]any{"conversation": "local:c1", "reply_to": 1, "to": []string{"all"},
			"subject": strings.Repeat("s", msgstore.SubjectLimit), "text": "x" + strings.Repeat("\n", msgstore.TextLimit-1),
			"refs": refs, "idempotency_key": key}); isErr {
			t.Fatal(text)
		}
	}
	big(worker, "big") // #2
	got, isErr := call(t, worker, "find", map[string]any{"message": "local:c1#2", "thread": true})
	notice := readAnswer(got).notice
	if isErr || utf8.RuneCountInString(got) <= msgstore.AnswerLimit ||
		notice != "This answer leaves out 1 messages further up (find thread on local:c1#1)." {
		t.Fatalf("the exception (%d characters):\n%.600s", utf8.RuneCountInString(got), got)
	}
	above, isErr := call(t, worker, "find", map[string]any{"message": "local:c1#1", "thread": true})
	if isErr || !strings.Contains(above, "local:c1#1 from local:"+names[0]) || !strings.Contains(above, "| the root") {
		t.Fatalf("find thread on local:c1#1:\n%.600s", above)
	}

	// replies to #2: one as large as #2 (#3), then a short one (#4)
	if text, isErr := call(t, arch, "send", map[string]any{"conversation": "local:c1", "reply_to": 2, "to": []string{"all"},
		"subject": strings.Repeat("t", msgstore.SubjectLimit), "text": "y" + strings.Repeat("\n", msgstore.TextLimit-1),
		"refs": refs, "idempotency_key": "big reply"}); isErr {
		t.Fatal(text)
	}
	if text, isErr := call(t, arch, "send", map[string]any{"conversation": "local:c1", "reply_to": 2, "to": []string{names[1]},
		"subject": "below", "text": "the reply", "idempotency_key": "below"}); isErr {
		t.Fatal(text)
	}
	replies, notices := followReplies(t, worker, "local:c1#2")
	if !slices.Equal(replies, []string{"local:c1#3", "local:c1#4"}) || len(notices) != 2 ||
		notices[0] != "This answer leaves out 2 later replies (find thread on local:c1#2 after local:c1#2); "+
			"1 messages further up (find thread on local:c1#1)." ||
		notices[1] != "This answer is a page of the replies to local:c1#2 after local:c1#2: at most 50, bounded to 32000 characters, with local:c1#2 itself as a row. "+
			"3 messages are rows without their text: read each with find message on its address. "+
			"No later replies to local:c1#2 are left out: this is the last page." {
		t.Fatalf("replies %v, notices:\n%s", replies, strings.Join(notices, "\n"))
	}
}

// An after the caller may not use is refused with a reason that names
// nothing of the message beyond its own address: one of another
// conversation, one the caller may not read, one that does not exist, one
// that is not a reply to the asked message, and an after without thread.
func TestThreadAfterRefusals(t *testing.T) {
	m := newMessaging(t)
	arch := m.named("arch")
	worker := m.named("worker")
	late := m.named("late")
	send := func(s *srv, args map[string]any) {
		t.Helper()
		if text, isErr := call(t, s, "send", args); isErr {
			t.Fatal(text)
		}
	}
	send(arch, map[string]any{"to": []string{"worker"}, "subject": "root", "text": "r", "idempotency_key": "1"})                                         // c1#1
	send(worker, map[string]any{"conversation": "local:c1", "reply_to": 1, "to": []string{"arch"}, "subject": "a", "text": "a", "idempotency_key": "2"}) // c1#2
	send(arch, map[string]any{"conversation": "local:c1", "to": []string{"worker"}, "subject": "b", "text": "b", "idempotency_key": "3"})                // c1#3, no reply
	send(arch, map[string]any{"to": []string{"worker"}, "subject": "other", "text": "o", "idempotency_key": "4"})                                        // c2#1
	if err := m.operator("POST", "/v1/conversations/local:c1/participants", map[string]any{"name": "late"}); err != nil {
		t.Fatal(err)
	}
	send(worker, map[string]any{"conversation": "local:c1", "reply_to": 1, "to": []string{"arch"}, "subject": "c", "text": "c", "idempotency_key": "5"}) // c1#4
	for _, c := range []struct {
		name string
		s    *srv
		args map[string]any
		want string
	}{
		{"another conversation", arch, map[string]any{"message": "local:c1#1", "thread": true, "after": "local:c2#1"},
			"after names a message of another conversation than local:c1#1"},
		{"not a reply to it", arch, map[string]any{"message": "local:c1#1", "thread": true, "after": "local:c1#3"},
			"after names local:c1#3, which is not a reply to local:c1#1"},
		{"does not exist", arch, map[string]any{"message": "local:c1#1", "thread": true, "after": "local:c1#99"},
			"no message local:c1#99 for local:arch"},
		{"not readable by the caller", late, map[string]any{"message": "local:c1#4", "thread": true, "after": "local:c1#2"},
			"no message local:c1#2 for local:late"},
		{"without thread", arch, map[string]any{"message": "local:c1#1", "after": "local:c1#2"},
			"after is a position among a thread's replies: give it with thread"},
		{"not an address", arch, map[string]any{"message": "local:c1#1", "thread": true, "after": "local:c1#x"}, "is not a message"},
	} {
		t.Run(c.name, func(t *testing.T) {
			text, isErr := call(t, c.s, "find", c.args)
			if !isErr || !strings.Contains(text, c.want) || strings.Contains(text, "| ") {
				t.Fatalf("find %v: %v\n%s", c.args, isErr, text)
			}
		})
	}
	// a hidden message and one that does not exist are refused alike
	hidden, _ := call(t, late, "find", map[string]any{"message": "local:c1#4", "thread": true, "after": "local:c1#2"})
	missing, _ := call(t, late, "find", map[string]any{"message": "local:c1#4", "thread": true, "after": "local:c1#98"})
	if strings.Replace(hidden, "#2", "#98", 1) != missing {
		t.Fatalf("a hidden after and a missing one differ:\n%s\n%s", hidden, missing)
	}
}
