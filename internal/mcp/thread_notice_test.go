package mcp

import (
	"fmt"
	"math"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"unicode/utf8"

	"aimem/internal/msgstore"
)

// The longest notice, every count and address at its largest, fits the
// allowance the store's bound keeps for it.
func TestThreadNoticeFitsItsAllowance(t *testing.T) {
	addr := msgstore.MessageAddress(math.MaxInt64, math.MaxInt64)
	th := msgstore.Thread{Asked: math.MaxInt64, UpNotListed: math.MaxInt, RepliesNotListed: math.MaxInt, Messages: []msgstore.Message{
		{Address: addr, Conversation: msgstore.ConversationAddress(math.MaxInt64), Seq: 1, ReplyTo: math.MaxInt64},
		{Address: addr, Seq: math.MaxInt64}, {Address: addr, Seq: 2, ReplyTo: math.MaxInt64},
	}}
	got := threadNotice(th, math.MaxInt)
	if !strings.Contains(got, "further up") || !strings.Contains(got, "later replies") {
		t.Fatalf("not the longest notice:\n%s", got)
	}
	if n := utf8.RuneCountInString(got); n > msgstore.NoticeAllowance {
		t.Fatalf("the longest notice is %d characters; the allowance is %d:\n%s", n, msgstore.NoticeAllowance, got)
	}
}

// A message with 51 replies: the answer lists what fits, and its notice
// names the last reply listed and no call that fails. Every reply it does
// not list is read by its address, as the notice says.
func TestThreadPastFiftyReplies(t *testing.T) {
	m := newMessaging(t)
	arch := m.named("arch")
	worker := m.named("worker")
	if text, isErr := call(t, arch, "send", map[string]any{"to": []string{"worker"}, "subject": "root", "text": "r", "idempotency_key": "root"}); isErr {
		t.Fatal(text)
	}
	for i := 1; i <= 51; i++ {
		if text, isErr := call(t, worker, "send", map[string]any{"conversation": "local:c1", "reply_to": 1, "to": []string{"arch"},
			"subject": fmt.Sprintf("reply %d", i), "text": fmt.Sprintf("reply text %d", i), "idempotency_key": fmt.Sprint(i)}); isErr {
			t.Fatal(text)
		}
	}
	got, isErr := call(t, arch, "find", map[string]any{"message": "local:c1#1", "thread": true})
	if isErr {
		t.Fatal(got)
	}
	notice := strings.SplitN(got, "\n", 2)[0]
	var left int
	var last int64
	found := regexp.MustCompile(`(\d+) later replies to local:c1#1 are not listed\. The last reply listed is local:c1#(\d+)\.`).FindStringSubmatch(notice)
	var err error
	if found != nil {
		left, _ = strconv.Atoi(found[1])
		last, _ = strconv.ParseInt(found[2], 10, 64)
	} else {
		err = fmt.Errorf("no count and last reply")
	}
	if err != nil ||
		!strings.Contains(notice, "Read each with find message on its address; this version has no call that lists them.") ||
		strings.Contains(notice, "find thread") {
		t.Fatalf("the notice of a thread with 51 replies (%v):\n%s", err, notice)
	}
	listed := strings.Count(got, ", in reply to #1")
	headers := regexp.MustCompile(`(?m)^local:c1#(\d+) from local:worker at [^\n]*, in reply to #1`).FindAllStringSubmatch(got, -1)
	if listed+left != 51 || len(headers) == 0 || headers[len(headers)-1][1] != strconv.FormatInt(last, 10) {
		t.Fatalf("%d replies listed and %d not, of 51; the last listed is #%d:\n%.600s", listed, left, last, got)
	}
	// following the notice: the last reply listed (here a row) and each reply after it, by its address
	for seq := last; seq <= 52; seq++ {
		read, isErr := call(t, arch, "find", map[string]any{"message": fmt.Sprintf("local:c1#%d", seq)})
		if isErr || !strings.Contains(read, fmt.Sprintf("reply text %d", seq-1)) || !strings.Contains(read, "in reply to #1") {
			t.Fatalf("find message on local:c1#%d:\n%s", seq, read)
		}
	}
}

// The asked message is a reply so large that not even its parent's row fits:
// sent to "all" in a conversation of 91, with every field at its largest.
// The notice names the message it answers for the thread read, never the
// call just made, and that read shows the message above.
func TestThreadOnlyTheAskedMessageFits(t *testing.T) {
	m := newMessaging(t)
	names := make([]string, 91)
	for i := range names {
		names[i] = fmt.Sprintf("n%s%04d", strings.Repeat("a", 59), i)
	}
	arch := m.named(names[0])
	worker := m.named(names[1])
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
	refs := make([]string, 10)
	for i := range refs {
		refs[i] = fmt.Sprintf("%d%s", i, strings.Repeat("r", 511))
	}
	if text, isErr := call(t, worker, "send", map[string]any{"conversation": "local:c1", "reply_to": 1, "to": []string{"all"},
		"subject": strings.Repeat("s", msgstore.SubjectLimit), "text": "x" + strings.Repeat("\n", msgstore.TextLimit-1),
		"refs": refs, "idempotency_key": "big"}); isErr {
		t.Fatal(text)
	}
	got, isErr := call(t, worker, "find", map[string]any{"message": "local:c1#2", "thread": true})
	if isErr {
		t.Fatal(got)
	}
	notice := strings.SplitN(got, "\n", 2)[0]
	found := regexp.MustCompile(`1 messages further up are not listed: read them with find thread on (local:c1#\d+), the message local:c1#2 answers\.`).FindStringSubmatch(notice)
	if found == nil || found[1] != "local:c1#1" || strings.Contains(got, "\n\nlocal:c1#1 from") || strings.Contains(notice, "later replies") {
		t.Fatalf("the notice of a thread where only the asked message fits:\n%.600s", got)
	}
	above, isErr := call(t, worker, "find", map[string]any{"message": found[1], "thread": true})
	if isErr || !strings.Contains(above, "local:c1#1 from local:"+names[0]) || !strings.Contains(above, "| the root") {
		t.Fatalf("find thread on %s:\n%.600s", found[1], above)
	}
	// with a reply to it, nothing above and nothing below is listed: the notice
	// says so for both, and the reply reads by its address
	if text, isErr := call(t, arch, "send", map[string]any{"conversation": "local:c1", "reply_to": 2, "to": []string{names[1]},
		"subject": "below", "text": "the reply", "idempotency_key": "below"}); isErr {
		t.Fatal(text)
	}
	got, isErr = call(t, worker, "find", map[string]any{"message": "local:c1#2", "thread": true})
	notice = strings.SplitN(got, "\n", 2)[0]
	if isErr || !strings.Contains(notice, "1 later replies to local:c1#2 are not listed. None of its replies is listed. Read each with find message on its address;") ||
		!strings.Contains(notice, "read them with find thread on local:c1#1, the message local:c1#2 answers.") || strings.Contains(got, "\n\nlocal:c1#3 from") {
		t.Fatalf("the notice with nothing above and nothing below listed:\n%.600s", got)
	}
	below, isErr := call(t, worker, "find", map[string]any{"message": "local:c1#3"})
	if isErr || !strings.Contains(below, "local:c1#3 from local:"+names[0]) || !strings.Contains(below, "| the reply") {
		t.Fatalf("find message on local:c1#3:\n%.600s", below)
	}
}
