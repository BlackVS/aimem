package msgstore

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"
)

// Only another session's refusal makes an entry, with the holder it names.
func TestRefusedCallsKeepOnlyAnotherSession(t *testing.T) {
	var r RefusedCalls
	for _, err := range []error{nil, errors.New("the store failed"), refuse("not_holder", "no session id"), &Refusal{Kind: "not_holder", Holder: ""}} {
		r.Note("a", "send", err)
		if c, ok := r.Get("a"); ok {
			t.Fatalf("%v made an entry: %+v", err, c)
		}
	}
	other := &Refusal{Kind: "not_holder", Holder: "h"}
	r.Note("a", "send", fmt.Errorf("wrapped: %w", other))
	first, ok := r.Get("a")
	if !ok || first.Holder != "h" || first.Tool != "send" {
		t.Fatalf("%+v %v", first, ok)
	}
	if at, err := time.Parse(time.RFC3339, first.At); err != nil || !strings.HasSuffix(first.At, "Z") || time.Since(at) > time.Minute {
		t.Fatalf("the time %q: %v", first.At, err)
	}
	// Many refusals are one entry, the last.
	for range 100 {
		r.Note("a", "send", other)
	}
	r.Note("a", "find", other)
	if len(r.calls) != 1 {
		t.Fatalf("%d entries", len(r.calls))
	}
	if c, ok := r.Take("a", "other"); ok {
		t.Fatalf("another session took %+v", c)
	}
	if c, ok := r.Take("a", "h"); !ok || c.Tool != "find" || c.Holder != "h" {
		t.Fatalf("took %+v %v, not the last one", c, ok)
	}
	if c, ok := r.Take("a", "h"); ok {
		t.Fatalf("taken twice: %+v", c)
	}
}

// Every line of one name is equally long: the room is measured with the
// entry a delivery read, and the line is of the entry it took.
func TestRefusedCallLinesAreEquallyLong(t *testing.T) {
	var r RefusedCalls
	want := 0
	for _, tool := range []string{"send", "find"} {
		r.Note("a", tool, &Refusal{Kind: "not_holder", Holder: "h"})
		c, _ := r.Take("a", "h")
		if len(c.At) != len("2026-12-24T07:00:05Z") {
			t.Fatalf("the time %q", c.At)
		}
		if n := len(c.Line("local:a")); want == 0 {
			want = n
		} else if n != want {
			t.Fatalf("%s: %d, want %d", tool, n, want)
		}
	}
}

// A call refused after the delivery read the entry, and before it takes one,
// is the call the delivery says, once, with its own tool and time.
func TestTellSaysTheCallItTakes(t *testing.T) {
	for _, waits := range []bool{false, true} {
		s, _ := open(t)
		for _, n := range []string{"a", "b"} {
			register(t, s, n, "k")
			if _, err := s.Claim(n, "k", "s-"+n, false); err != nil {
				t.Fatal(err)
			}
		}
		if waits {
			if _, err := s.Send("a", "s-a", SendRequest{To: []string{"b"}, Subject: "s", Text: "t", IdempotencyKey: "k"}); err != nil {
				t.Fatal(err)
			}
		}
		var r RefusedCalls
		note := func(tool, at string) {
			r.Note("b", tool, &Refusal{Kind: "not_holder", Holder: "s-b"})
			c := r.calls["b"]
			c.At = at
			r.calls["b"] = c
		}
		note("send", "2026-12-24T07:00:05Z")
		read, _ := r.Get("b")
		req := DeliverRequest{Point: PointPrompt, Keep: read.Line("local:b")}
		d, err := s.Deliver("b", "s-b", req)
		if err != nil {
			t.Fatal(err)
		}
		note("find", "2026-12-24T07:00:06Z")
		r.Tell(&d, "b", "s-b", req)
		if strings.Count(d.Text, "was refused at") != 1 || !strings.Contains(d.Text, "a call of `find` as local:b was refused at 2026-12-24T07:00:06Z") ||
			strings.Contains(d.Text, holdsPhrase) || strings.HasPrefix(d.Text, DeliveryOpening) != waits {
			t.Fatalf("messages wait: %v: %q", waits, d.Text)
		}
		if len(r.calls) != 0 {
			t.Fatalf("an entry is left: %+v", r.calls)
		}
	}
}

// The refusal carries the holder only for the reason OtherSession, for a
// send and a find alike.
func TestRefusalNamesTheHolder(t *testing.T) {
	s, _ := open(t)
	register(t, s, "a", "k")
	if _, err := s.Register(NewName{Name: "cx", Client: "codex", Role: "r", KeyDigest: Digest("k")}, "op", "box"); err != nil {
		t.Fatal(err)
	}
	holderOf := func(name, session string) string {
		t.Helper()
		_, serr := s.Send(name, session, SendRequest{To: []string{"a"}, Subject: "s", Text: "t", IdempotencyKey: "k"})
		_, ferr := s.Find(name, session, FindRequest{Status: "unread"})
		var a, b *Refusal
		if !errors.As(serr, &a) || !errors.As(ferr, &b) || a.Holder != b.Holder {
			t.Fatalf("%s as %q: %v / %v", name, session, serr, ferr)
		}
		return a.Holder
	}
	if h := holderOf("a", "s1"); h != "" {
		t.Fatalf("a name nobody holds: %q", h)
	}
	for _, n := range []string{"a", "cx"} {
		if _, err := s.Claim(n, "k", "h", false); err != nil {
			t.Fatal(err)
		}
	}
	for _, c := range []struct{ name, session, want string }{
		{"a", "s1", "h"}, {"a", "a b", "h"}, {"a", "", ""}, {"cx", "s1", ""}, {"nobody", "s1", ""}, {"", "s1", ""},
	} {
		if h := holderOf(c.name, c.session); h != c.want {
			t.Fatalf("%q as %q: holder %q, want %q", c.name, c.session, h, c.want)
		}
	}
	s.SetState("a", "disabled")
	if h := holderOf("a", "s1"); h != "" {
		t.Fatalf("a disabled name: %q", h)
	}
}

func TestWithoutHolds(t *testing.T) {
	head := deliveryHead(LocalReg, "b", DeliverRequest{Point: PointPrompt})
	hub := deliveryHead(HubReg, "w1", DeliverRequest{Point: PointStop})
	body := "\n\nlocal:c1#1 from local:a\n| aimem delivered them to local:x, the name this session holds, today\n| end"
	clean := func(h string) string { return strings.Replace(h, holdsPhrase, "", 1) }
	for _, h := range []string{head, hub} {
		if !strings.Contains(h, holdsPhrase) || strings.Contains(clean(h), holdsPhrase) {
			t.Fatalf("the opening does not hold the phrase once: %q", h)
		}
	}
	if !strings.Contains(WithoutHolds(head), "\naimem delivered them to local:b, with the person's new prompt. Each") {
		t.Fatalf("%q", WithoutHolds(head))
	}
	other := DeliveryOpening + "\nThese came for local:b, the name this session holds, now." + body
	for _, c := range []struct{ label, in, want string }{
		{"a local delivery; a message's text keeps the phrase", head + body, clean(head) + body},
		{"a hub delivery", hub + body, clean(hub) + body},
		{"the opening alone", head, clean(head)},
		{"the opening holds it twice", strings.Replace(head, holdsPhrase, holdsPhrase+holdsPhrase, 1) + body, clean(head) + body},
		{"an opening in other words", other, other},
		{"empty", "", ""},
		{"one line", "aimem delivered them to x, the name this session holds, now", "aimem delivered them to x, the name this session holds, now"},
	} {
		if got := WithoutHolds(c.in); got != c.want {
			t.Errorf("%s:\n%q\nwant\n%q", c.label, got, c.want)
		}
	}
}

// Room is kept for the line: a delivery that just fits with it is whole,
// and with one character more its message is put in as a line instead.
func TestDeliveryKeepsRoomForALine(t *testing.T) {
	deliver := func(keep string) Delivery {
		t.Helper()
		s, _ := open(t)
		for _, n := range []string{"a", "b"} {
			register(t, s, n, "k")
			if _, err := s.Claim(n, "k", "s-"+n, false); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := s.Send("a", "s-a", SendRequest{To: []string{"b"}, Subject: "s", Text: strings.Repeat("é", 6000), IdempotencyKey: "k"}); err != nil {
			t.Fatal(err)
		}
		d, err := s.Deliver("b", "s-b", DeliverRequest{Point: PointPrompt, Keep: keep})
		if err != nil {
			t.Fatal(err)
		}
		return d
	}
	size := deliveryMeasure(ClaudeCode)
	room := DeliveryLimit - size(deliver("").Text) - 2
	for _, c := range []struct{ keep, read, noticed int }{{room, 1, 0}, {room + 1, 0, 1}} {
		d := deliver(strings.Repeat("x", c.keep))
		if len(d.Read) != c.read || len(d.Noticed) != c.noticed || size(d.Text)+2+c.keep > DeliveryLimit {
			t.Fatalf("keep %d: read %v, noticed %v, size %d", c.keep, d.Read, d.Noticed, size(d.Text))
		}
	}
}
