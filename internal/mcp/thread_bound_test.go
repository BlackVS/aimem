package mcp

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"

	"aimem/internal/msgstore"
)

// A row carries no text and no statuses, and the notice says what the
// answer leaves out and the call that reads each part.
func TestThreadTextRowsAndNotice(t *testing.T) {
	th := msgstore.Thread{Messages: []msgstore.Message{
		{Address: "local:c1#3", Conversation: "local:c1", Seq: 3, From: "arch", At: "T1", ReplyTo: 2, Subject: "one", Text: "a"},
		{Address: "local:c1#4", Conversation: "local:c1", Seq: 4, From: "worker", At: "T2", ReplyTo: 3, Subject: "two", TextWithheld: true,
			Recipients: []msgstore.Recipient{{Name: "arch", Status: "accepted"}}},
	}, Asked: 3, UpNotListed: 2, RepliesNotListed: 3}
	got := threadText(th)
	first := strings.SplitN(got, "\n", 2)[0]
	if first != fmt.Sprintf("This answer does not show the whole thread: it is bounded to %d characters, 50 messages up and 50 replies. "+
		"1 messages are rows without their text: read each with find message on its address. "+
		"3 later replies to local:c1#3 are not listed: read them with find thread on local:c1#3 after local:c1#4. "+
		"2 messages further up are not listed: read them with find thread on local:c1#2, the message local:c1#3 answers.", msgstore.AnswerLimit) ||
		!strings.Contains(got, "\n\nlocal:c1#4 from local:worker at T2, in reply to #3, subject: two (text not shown)") ||
		strings.Contains(got, "local:arch accepted") {
		t.Fatalf("thread text:\n%s", got)
	}
	if got := threadText(msgstore.Thread{Messages: th.Messages[:1]}); strings.Contains(got, "bounded") {
		t.Fatalf("a whole thread carries no notice:\n%s", got)
	}
}

// The largest thread the store accepts, rendered as the tools render it,
// stays within msgstore.AnswerLimit: 50 messages up, the asked one, 55
// replies, each with 32 recipients of 64-character names, ten refs at 512
// characters, a 200-character subject and a 6,000-character text. This is
// what holds the store's measure of a message to the facade's rendering.
// Two texts: all line breaks (the most a text renders to) and one character
// (the most messages that come whole).
func TestLargestThreadAnswer(t *testing.T) {
	t.Cleanup(msgstore.LiftBoundsForTests()) // it sends faster than the flood control allows
	for _, tc := range []struct{ name, text string }{
		{"line breaks", "x" + strings.Repeat("\n", msgstore.TextLimit-1)},
		{"one character", "x"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, err := msgstore.Open(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			defer s.Close()
			names := make([]string, 33)
			for i := range names {
				names[i] = fmt.Sprintf("n%s%04d", strings.Repeat("a", 59), i)
				if _, err := s.Register(msgstore.NewName{Name: names[i], Client: "claude-code", Role: "r", KeyDigest: msgstore.Digest("k" + names[i])}, "op", "box"); err != nil {
					t.Fatal(err)
				}
				if _, err := s.Claim(names[i], "k"+names[i], "s"+names[i], false); err != nil {
					t.Fatal(err)
				}
			}
			refs := make([]string, 10)
			for i := range refs {
				refs[i] = fmt.Sprintf("%d%s", i, strings.Repeat("r", 511))
			}
			send := func(n int, conv string, replyTo int64) msgstore.Message {
				from := names[n%len(names)]
				var to []string
				for _, x := range names {
					if x != from {
						to = append(to, x)
					}
				}
				m, err := s.Send(from, "s"+from, msgstore.SendRequest{Conversation: conv, ReplyTo: replyTo, To: to,
					Subject: fmt.Sprintf("%03d%s", n, strings.Repeat("s", msgstore.SubjectLimit-3)), Text: tc.text,
					IdempotencyKey: fmt.Sprint(n), Important: true, ReplyRequired: true, ReplyBy: "2026-12-31T18:00:00.123456789+14:00", Refs: refs})
				if err != nil {
					t.Fatal(err)
				}
				return m
			}
			m := send(0, "", 0)
			for i := 1; i <= 50; i++ { // the asked message, #51, has 50 messages up
				m = send(i, m.Conversation, m.Seq)
			}
			asked := m
			for i := 51; i <= 105; i++ { // 55 replies: 50 read, 5 past the cap
				send(i, asked.Conversation, asked.Seq)
			}
			reader := names[52%len(names)] // a recipient of the asked message
			th, err := s.Find(reader, "s"+reader, msgstore.FindRequest{Message: asked.Address, Thread: true})
			if err != nil {
				t.Fatal(err)
			}
			got := threadText(th)
			if n := utf8.RuneCountInString(got); n > msgstore.AnswerLimit {
				t.Fatalf("the rendered answer is %d characters; the bound is %d", n, msgstore.AnswerLimit)
			}
			listed, askedSeen := 0, 0
			for _, x := range th.Messages {
				listed++
				if x.Seq == asked.Seq {
					askedSeen++
					if x.TextWithheld || x.Text != tc.text {
						t.Fatal("the asked message did not come whole")
					}
				}
			}
			notListed := th.UpNotListed + th.RepliesNotListed
			if askedSeen != 1 || listed+notListed != 106 || notListed == 0 || !strings.HasPrefix(got, "This answer does not show the whole thread") {
				t.Fatalf("listed %d (the asked message %d times), not listed %d of 106", listed, askedSeen, notListed)
			}
			if th.UpNotListed > 0 { // the notice's instruction: thread on the message the topmost one listed answers
				top := th.Messages[0]
				parent := msgstore.MessageAddress(1, top.ReplyTo)
				if !strings.Contains(got, "read them with find thread on "+parent+", the message "+top.Address+" answers.") {
					t.Fatalf("the notice does not name %s:\n%.800s", parent, got)
				}
				above, err := s.Find(reader, "s"+reader, msgstore.FindRequest{Message: parent, Thread: true})
				if err != nil || !slices.ContainsFunc(above.Messages, func(x msgstore.Message) bool { return x.Seq == top.ReplyTo && !x.TextWithheld }) {
					t.Fatalf("thread on %s does not show it whole: %v", parent, err)
				}
			}
		})
	}
}
