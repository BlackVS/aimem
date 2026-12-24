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
	// Many refusals are one entry, the last; one made since the line was
	// composed stays, also within the same second.
	for range 100 {
		r.Note("a", "send", other)
	}
	if len(r.calls) != 1 {
		t.Fatalf("%d entries", len(r.calls))
	}
	r.Take("a", first)
	if _, ok := r.Get("a"); !ok {
		t.Fatal("a later refusal went with the earlier one")
	}
	last, _ := r.Get("a")
	r.Take("a", last)
	if _, ok := r.Get("a"); ok {
		t.Fatal("said, and still there")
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
