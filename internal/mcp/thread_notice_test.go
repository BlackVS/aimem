package mcp

import (
	"math"
	"strings"
	"testing"
	"unicode/utf8"

	"aimem/internal/msgstore"
)

// The longest notice of every shape, each count and address at its
// largest, fits the allowance the store's bound keeps for it: a thread read,
// the exception where the asked message alone passes the bound, a page of
// replies with more after it, and the last page.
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
		{"the exception", read, true, []string{"alone passes", "later replies", "further up"}},
		{"a page", page, false, []string{"is a page", "rows without", "later replies"}},
		{"the last page", last, false, []string{"is a page", "rows without", "last page"}},
	} {
		rows := math.MaxInt
		if c.over {
			rows = 0 // past the bound with the asked message alone, no row fits
		}
		got := threadNotice(c.th, rows, c.over)
		for _, w := range c.wants {
			if !strings.Contains(got, w) {
				t.Errorf("%s: no %q in the longest notice:\n%s", c.name, w, got)
			}
		}
		if n := utf8.RuneCountInString(got); n > msgstore.NoticeAllowance {
			t.Errorf("%s: the longest notice is %d characters; the allowance is %d:\n%s", c.name, n, msgstore.NoticeAllowance, got)
		}
	}
}
