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
		{Address: addr, Seq: 1}, {Address: addr, Seq: math.MaxInt64}, {Address: addr, Seq: 2, ReplyTo: math.MaxInt64},
	}}
	got := threadNotice(th, math.MaxInt)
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
	if listed+left != 51 || !strings.Contains(got, fmt.Sprintf("local:c1#%d from", last)) {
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
