package msgstore

import (
	"fmt"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

// worldOf is world with every name registered for client.
func worldOf(t *testing.T, client string, names ...string) *Store {
	t.Helper()
	s := world(t, names...)
	for _, n := range names {
		if _, err := s.db.Exec(`UPDATE names SET client = ? WHERE name = ?`, client, n); err != nil {
			t.Fatal(err)
		}
	}
	at := time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC)
	s.clock = func() time.Time { return at }
	return s
}

// For a name of Codex, a delivery is counted in UTF-8 bytes: Codex cuts a
// hook's text past 10,000 of them (2,500 of its tokens), and 9,500
// characters of Cyrillic are 19,000. A message whose delivery is exactly
// DeliveryLimit bytes is put in whole; one character more and it is its
// line, and it stays unread.
func TestDeliverCodexCountsBytes(t *testing.T) {
	for _, c := range []struct {
		script string
		r      string
	}{{"Cyrillic", "ж"}, {"three-byte", "中"}} {
		t.Run(c.script, func(t *testing.T) {
			// The frame around the text, in bytes, from a one-byte text.
			probe := worldOf(t, "codex", "a", "b")
			send(t, probe, "a", SendRequest{To: []string{"b"}, Subject: "full", Text: "e"})
			frame := len(deliver(t, probe, "b", PointPrompt).Text) - 1
			w := len(c.r)
			k, pad := (DeliveryLimit-frame)/w, (DeliveryLimit-frame)%w
			text := strings.Repeat(c.r, k) + strings.Repeat("e", pad)

			s := worldOf(t, "codex", "a", "b")
			m := send(t, s, "a", SendRequest{To: []string{"b"}, Subject: "full", Text: text})
			d := deliver(t, s, "b", PointPrompt)
			if len(d.Text) != DeliveryLimit || statusOf(t, s, m, "b") != "read" || !strings.Contains(d.Text, text) {
				t.Fatalf("%d bytes, status %s; want the whole text in exactly %d bytes", len(d.Text), statusOf(t, s, m, "b"), DeliveryLimit)
			}

			s = worldOf(t, "codex", "a", "b")
			m = send(t, s, "a", SendRequest{To: []string{"b"}, Subject: "full", Text: text + c.r})
			d = deliver(t, s, "b", PointPrompt)
			if len(d.Text) > DeliveryLimit || strings.Contains(d.Text, text) || !strings.Contains(d.Text, "(too long to show here)") {
				t.Fatalf("one character more: %d bytes, %q", len(d.Text), d.Text[:min(len(d.Text), 300)])
			}
			if st := statusOf(t, s, m, "b"); st != "noticed" {
				t.Fatalf("status %s, want noticed (unread)", st)
			}
		})
	}
}

// Many messages in Cyrillic for a name of Codex: the whole delivery, its
// count line included, stays within DeliveryLimit bytes at every point.
func TestDeliverCodexWithinTheLimit(t *testing.T) {
	for _, point := range []string{PointStart, PointPrompt, PointStop} {
		s := worldOf(t, "codex", "a", "b")
		long := strings.Repeat("ж", 1500)
		n := 0
		for i := range 8 {
			send(t, s, "a", SendRequest{To: []string{"b"}, Subject: fmt.Sprintf("длинное %d", i), Text: long, ReplyRequired: true, IdempotencyKey: fmt.Sprintf("l%d", i)})
			n++
		}
		for i := range 200 {
			send(t, s, "a", SendRequest{Conversation: "local:c1", To: []string{"all"}, Subject: fmt.Sprintf("заметка %d %s", i, strings.Repeat("ы", 100)), Text: "т", IdempotencyKey: fmt.Sprintf("n%d", i)})
			n++
		}
		d := deliver(t, s, "b", point)
		if len(d.Text) > DeliveryLimit {
			t.Fatalf("%s: %d bytes", point, len(d.Text))
		}
		if point == PointStop {
			// Only the eight that ask for a reply refuse a stop.
			if len(d.Read) == 0 || len(d.Read)+len(d.Noticed)+len(d.Counted) != 8 || !d.Refuse {
				t.Fatalf("stop: read %d, noticed %d, counted %d", len(d.Read), len(d.Noticed), len(d.Counted))
			}
			continue
		}
		if len(d.Read) == 0 || len(d.Counted) == 0 || !strings.Contains(d.Text, fmt.Sprintf("%d more messages wait for local:b", len(d.Counted))) ||
			len(d.Read)+len(d.Noticed)+len(d.Counted) != n {
			t.Fatalf("%s: read %d, noticed %d, counted %d of %d", point, len(d.Read), len(d.Noticed), len(d.Counted), n)
		}
	}
}

// The other clients keep counting characters: a Cyrillic message of 6,000
// characters, the most a text may hold (12,000 bytes, past the bound in
// bytes), is still put in whole for them.
func TestDeliverOtherClientsCountCharacters(t *testing.T) {
	for _, client := range []string{"claude-code", "opencode"} {
		s := worldOf(t, client, "a", "b")
		text := strings.Repeat("ж", 6000)
		m := send(t, s, "a", SendRequest{To: []string{"b"}, Subject: "full", Text: text})
		d := deliver(t, s, "b", PointPrompt)
		if !strings.Contains(d.Text, text) || statusOf(t, s, m, "b") != "read" || utf8.RuneCountInString(d.Text) > DeliveryLimit {
			t.Fatalf("%s: not whole within %d characters (%d)", client, DeliveryLimit, utf8.RuneCountInString(d.Text))
		}
	}
}
