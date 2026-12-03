package mcp

import (
	"math"
	"strings"
	"testing"
	"unicode/utf8"

	"aimem/internal/msgstore"
)

// shortNoticeLimit bounds the short notice, which an answer carries where
// the full one does not fit beside it: counts and calls only.
const shortNoticeLimit = 400

// The longest notice of every shape, each count and address at its
// largest, fits the allowance the store's bound keeps for it: a thread read,
// a page of replies with more after it, and the last page; and the longest
// short notice is within shortNoticeLimit and states no bound.
func TestThreadNoticeFitsItsAllowance(t *testing.T) {
	addr := msgstore.MessageAddress(math.MaxInt64, math.MaxInt64)
	conv := msgstore.ConversationAddress(math.MaxInt64)
	read := msgstore.Thread{Asked: math.MaxInt64, UpNotListed: math.MaxInt, RepliesNotListed: math.MaxInt, Messages: []msgstore.Message{
		{Address: addr, Conversation: conv, Seq: 1, ReplyTo: math.MaxInt64},
		{Address: addr, Conversation: conv, Seq: math.MaxInt64}, {Address: addr, Seq: 2, ReplyTo: math.MaxInt64},
	}}
	page := read
	page.After, page.UpNotListed = math.MaxInt64, 0
	page.Messages = read.Messages[1:]
	last := page
	last.RepliesNotListed = 0
	for _, c := range []struct {
		name  string
		th    msgstore.Thread
		over  bool
		wants []string
	}{
		{"a thread read", read, false, []string{"bounded to", "rows without", "later replies", "further up"}},
		{"a page", page, false, []string{"is a page", "rows without", "later replies"}},
		{"the last page", last, false, []string{"is a page", "rows without", "last page"}},
		{"the short form", read, true, []string{"rows (find message", "later replies (find thread", "further up (find thread"}},
		{"the short last page", last, true, []string{"rows (find message"}},
	} {
		got := threadNotice(c.th, math.MaxInt, c.over)
		for _, w := range c.wants {
			if !strings.Contains(got, w) {
				t.Errorf("%s: no %q in the longest notice:\n%s", c.name, w, got)
			}
		}
		limit := msgstore.NoticeAllowance
		if c.over {
			limit = shortNoticeLimit
			if strings.Contains(got, "bound") {
				t.Errorf("%s: the short notice states a bound:\n%s", c.name, got)
			}
		}
		if n := utf8.RuneCountInString(got); n > limit {
			t.Errorf("%s: the longest notice is %d characters; the limit is %d:\n%s", c.name, n, limit, got)
		}
		t.Logf("%s: %d characters", c.name, utf8.RuneCountInString(got))
	}
	// with nothing left out on a last page, the short form says so
	if got := threadNotice(last, 0, true); got != "This answer leaves out no later reply: this is the last page." {
		t.Errorf("the short last page with no rows:\n%s", got)
	}
}
