package msgstore

import (
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

var updateGolden = flag.Bool("update-golden", false, "rewrite testdata/local-texts.golden from this run")

// textCalls is how a scenario acts as a name: the local store's own calls,
// or the hub's with a session's handle.
type textCalls struct {
	send    func(from string, req SendRequest) (Message, error)
	find    func(name string, req FindRequest) (Thread, error)
	deliver func(name string, req DeliverRequest) (Delivery, error)
	// foreign is a registry the store does not know.
	foreign string
}

// textLog records every text a scenario's calls generate, in order.
type textLog struct{ strings.Builder }

func (l *textLog) step(label string) { fmt.Fprintf(l, "== %s\n", label) }

func (l *textLog) err(err error) {
	if err == nil {
		l.WriteString("ok\n")
		return
	}
	fmt.Fprintf(l, "refused %s: %s\n", kind(err), err.Error())
}

func (l *textLog) msg(m Message) {
	var st []string
	for _, r := range m.Recipients {
		st = append(st, r.Name+"="+r.Status)
	}
	fmt.Fprintf(l, "message %s in %s from %s, subject %q, reply_to %d, fragment %q, withheld %v, statuses %s\n",
		m.Address, m.Conversation, m.From, m.Subject, m.ReplyTo, m.Fragment, m.TextWithheld, strings.Join(st, " "))
	if !m.TextWithheld && m.Text != "" {
		l.WriteString(MessageText(m) + "\n")
	}
}

func (l *textLog) thread(th Thread, err error) {
	if err != nil {
		l.err(err)
		return
	}
	fmt.Fprintf(l, "thread asked %d, more %v, up %d, replies %d\n", th.Asked, th.More, th.UpNotListed, th.RepliesNotListed)
	if th.Next != nil {
		fmt.Fprintf(l, "next %+v\n", *th.Next)
	}
	for _, m := range th.Messages {
		l.msg(m)
	}
}

func (l *textLog) delivery(d Delivery, err error) {
	if err != nil {
		l.err(err)
		return
	}
	fmt.Fprintf(l, "delivery refuse %v, read %v, noticed %v, counted %v, repeated %v\n%s\n", d.Refuse, d.Read, d.Noticed, d.Counted, d.Repeated, d.Text)
}

func (l *textLog) hold(h Hold, err error) {
	if err != nil {
		l.err(err)
		return
	}
	fmt.Fprintf(l, "hold %s, bound %s (%d), by %s, refused %d, released %v\n", h.Conversation, h.Bound, h.Limit, h.By, h.Refused, h.ReleasedAt != "")
}

func (l *textLog) conv(c Conversation, err error) {
	if err != nil {
		l.err(err)
		return
	}
	fmt.Fprintf(l, "conversation %s, participants %v\n", c.Address, c.Participants)
}

// textScenario runs every call whose answer or refusal holds a generated
// text: addresses, deliveries in each form, a search with its next page,
// the refusals of each spelling, a hold with its notice and its release,
// and the admissions. The names a, b, c and d are registered and claimed;
// d is admitted nowhere at first.
func textScenario(s *Store, f textCalls) string {
	var l textLog
	at := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	s.clock = func() time.Time { return at }
	key := 0
	send := func(from string, req SendRequest) (Message, error) {
		key++
		req.IdempotencyKey = fmt.Sprintf("k%d", key)
		return f.send(from, req)
	}

	l.step("a asks b, reply required")
	m1, err := send("a", SendRequest{To: []string{"b"}, Subject: "first", Text: "line one\nline two", ReplyRequired: true})
	l.err(err)
	l.msg(m1)
	l.step("b at its prompt")
	l.delivery(f.deliver("b", DeliverRequest{Point: PointPrompt}))
	l.step("b at the end of its turn, before it answers")
	l.delivery(f.deliver("b", DeliverRequest{Point: PointStop}))
	l.step("b reads it by its address")
	l.thread(f.find("b", FindRequest{Message: m1.Address}))
	l.step("b answers")
	m2, err := send("b", SendRequest{Conversation: m1.Conversation, ReplyTo: m1.Seq, Subject: "re: first", Text: "the answer"})
	l.err(err)
	l.msg(m2)
	l.step("a at its prompt")
	l.delivery(f.deliver("a", DeliverRequest{Point: PointPrompt}))
	l.step("a reads the thread")
	l.thread(f.find("a", FindRequest{Message: m2.Address, Thread: true}))

	l.step("a group of four, and many messages to all")
	g, err := send("a", SendRequest{To: []string{"b", "c", "d"}, Subject: "group", Text: "hello all"})
	l.err(err)
	l.msg(g)
	for i := 0; i < 60; i++ {
		_, err := send("a", SendRequest{Conversation: g.Conversation, To: []string{"all"}, Subject: fmt.Sprintf("note %02d %s", i, strings.Repeat("word ", 30)), Text: "a note"})
		if err != nil {
			l.err(err)
		}
	}
	for _, subject := range []string{"long one", "long two"} {
		long, err := send("a", SendRequest{Conversation: g.Conversation, To: []string{"b"}, Subject: subject, Text: strings.Repeat("a long text line\n", 290)})
		l.err(err)
		l.msg(long)
	}
	l.step("b at its prompt: lines, too long, counted")
	l.delivery(f.deliver("b", DeliverRequest{Point: PointPrompt}))

	l.step("a search with a next page")
	l.thread(f.find("b", FindRequest{From: "a", Conversation: g.Conversation}))
	l.step("a search by recipient")
	l.thread(f.find("a", FindRequest{To: "b"}))

	l.step("refusals of spellings")
	reg := strings.TrimSuffix(strings.SplitN(m1.Address, ":", 2)[0], ":")
	for _, req := range []FindRequest{
		{Message: f.foreign + ":c1#1"},
		{Message: "zz:c1#1"},
		{Message: "c1"},
		{Message: reg + ":c1#0"},
		{Message: reg + ":c01#1"},
		{Conversation: f.foreign + ":c1", Seq: 1},
		{Conversation: "c0", Seq: 1},
		{From: f.foreign + ":a"},
		{From: "Bad"},
		{To: "zz:b"},
		{},
	} {
		l.thread(f.find("b", req))
	}
	_, err = send("a", SendRequest{To: []string{"c12"}, Subject: "to a conversation", Text: "t"})
	l.err(err)
	_, err = send("a", SendRequest{To: []string{f.foreign + ":b"}, Subject: "to a foreign name", Text: "t"})
	l.err(err)

	l.step("not admitted")
	_, err = send("d", SendRequest{Conversation: m1.Conversation, To: []string{"a"}, Subject: "may I", Text: "t"})
	l.err(err)
	l.thread(f.find("d", FindRequest{Message: m1.Address}))
	l.thread(f.find("d", FindRequest{Conversation: m1.Conversation, Seq: 1}))

	l.step("admissions")
	l.conv(s.Admit(m1.Conversation, "d", false))
	l.conv(s.Admit(m1.Conversation, "d", false))
	l.conv(s.Remove(m1.Conversation, "d"))
	l.conv(s.Remove(m1.Conversation, "d"))
	l.conv(s.ShowConversation(m1.Conversation))
	l.conv(s.ShowConversation(f.foreign + ":c1"))

	l.step("a hold at a sender's bound, its notice, and its release")
	s.unbounded = false
	for i := 0; i < 7; i++ {
		_, err := send("c", SendRequest{Conversation: g.Conversation, To: []string{"a"}, Subject: fmt.Sprintf("burst %d", i), Text: "t"})
		if err != nil {
			l.err(err)
		}
	}
	_, err = send("a", SendRequest{Conversation: g.Conversation, To: []string{"c"}, Subject: "while held", Text: "t"})
	l.err(err)
	l.delivery(f.deliver("d", DeliverRequest{Point: PointPrompt}))
	held, err := s.Held()
	l.err(err)
	for _, h := range held {
		l.hold(h, nil)
	}
	l.hold(s.Release(g.Conversation, "operator"))
	l.hold(s.Release(g.Conversation, "operator"))
	l.hold(s.Release(m1.Conversation, "operator"))
	s.unbounded = true

	l.step("a reply to a message from before the name joined")
	l.conv(s.Admit(m1.Conversation, "d", false))
	_, err = send("a", SendRequest{Conversation: m1.Conversation, To: []string{"d"}, ReplyTo: 1, Subject: "for d", Text: "late"})
	l.err(err)
	l.delivery(f.deliver("d", DeliverRequest{Point: PointPrompt}))
	return l.String()
}

// localCalls are the local store's calls, each session "s-NAME".
func localCalls(s *Store) textCalls {
	return textCalls{
		send: func(from string, req SendRequest) (Message, error) { return s.Send(from, "s-"+from, req) },
		find: func(name string, req FindRequest) (Thread, error) { return s.Find(name, "s-"+name, req) },
		deliver: func(name string, req DeliverRequest) (Delivery, error) {
			return s.Deliver(name, "s-"+name, req)
		},
		foreign: "hub",
	}
}

// TestLocalTextsUnchanged holds every text the local store generates in the
// scenario byte for byte, against testdata/local-texts.golden. The file was
// written by this test run against the store before the hub's registry
// reached the texts (part H2a), so a change there shows here.
func TestLocalTextsUnchanged(t *testing.T) {
	s, _ := open(t)
	for _, n := range []string{"a", "b", "c", "d"} {
		register(t, s, n, "k-"+n)
		if _, err := s.Claim(n, "k-"+n, "s-"+n, false); err != nil {
			t.Fatal(err)
		}
	}
	got := textScenario(s, localCalls(s))
	path := filepath.Join("testdata", "local-texts.golden")
	if *updateGolden {
		if err := os.MkdirAll("testdata", 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(got), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if got != strings.ReplaceAll(string(want), "\r\n", "\n") {
		gl, wl := strings.Split(got, "\n"), strings.Split(strings.ReplaceAll(string(want), "\r\n", "\n"), "\n")
		for i := 0; i < len(gl) && i < len(wl); i++ {
			if gl[i] != wl[i] {
				t.Fatalf("the local texts changed at line %d:\n got %q\nwant %q", i+1, gl[i], wl[i])
			}
		}
		t.Fatalf("the local texts changed in length: %d lines, want %d", len(gl), len(wl))
	}
}
