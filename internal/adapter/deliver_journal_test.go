package adapter

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"aimem/internal/msgstore"
)

// The message delivery and the journal (docs/DESIGN-agent-messaging.md,
// section 5): a delivered text is never recorded as the person's request.
func TestDeliveredTextIsNotAPrompt(t *testing.T) {
	str := func(v string) string { b, _ := json.Marshal(v); return string(b) }
	user := func(text string, meta bool) string {
		m := ""
		if meta {
			m = `,"isMeta":true`
		}
		return `{"type":"user"` + m + `,"message":{"role":"user","content":` + str(text) + `}}`
	}
	assistant := func(uuid, text string) string {
		return `{"type":"assistant","uuid":"` + uuid + `","message":{"role":"assistant","content":[{"type":"text","text":` + str(text) + `}]}}`
	}
	delivery := stopFeedback + "\n" + msgstore.DeliveryOpening + "\naimem delivered them to local:arch, ...\n| a message text"
	cases := []struct {
		name      string
		lines     []string
		wantUser  string
		wantReply string
	}{
		{
			// A refused stop that brings only the hub's delivery (or the
			// line that settled a fetch, which opens the same way).
			name: "refused stop from the hub",
			lines: []string{user("fix the build", false), assistant("a1", "done"),
				user(stopFeedback+"\n"+msgstore.HubDeliveryOpening+"\nMessages for hub:w1 were fetched and are not shown here", true), assistant("a2", "read them")},
			wantUser: "fix the build", wantReply: "read them",
		},
		{
			// The refused stop's reason arrives as a user turn (isMeta, a
			// string): the turn it starts is still the person's request.
			name: "refused stop",
			lines: []string{user("fix the build", false), assistant("a1", "done"),
				user(delivery, true), assistant("a2", "answered the message")},
			wantUser: "fix the build", wantReply: "answered the message",
		},
		{
			// The one repeat at the end of a turn is a refused stop too, with
			// the same opening and no message text (task 01a2474c).
			name: "refused stop with a repeat",
			lines: []string{user("fix the build", false), assistant("a1", "done"),
				user(stopFeedback+"\n"+msgstore.DeliveryOpening+"\naimem delivered them to local:b, the name this session holds, at the end of your turn, ...\n\n"+
					"local:c1#3 from local:a at 2026-12-06T10:00:00.000000Z\nreply required\nsubject: which port\n"+
					"aimem put this message in whole earlier in this turn, and it has no reply from you yet; its text is above.", true),
				assistant("a2", "replied to it")},
			wantUser: "fix the build", wantReply: "replied to it",
		},
		{
			// The text put in at a start or a prompt is an attachment, which
			// the journal never reads (seen in a real transcript: type
			// "attachment", attachment.type "hook_additional_context").
			name: "added context",
			lines: []string{
				`{"type":"attachment","attachment":{"type":"hook_additional_context","content":[` + str(msgstore.DeliveryOpening+"\n| text") + `]}}`,
				user("next task", false), assistant("a1", "ok")},
			wantUser: "next task", wantReply: "ok",
		},
		{
			// A person's prompt that opens with both lines exactly is skipped
			// too: the journal cannot tell it apart by its text.
			name:     "person's prompt with both lines",
			lines:    []string{user("first", false), assistant("a1", "one"), user(delivery, false), assistant("a2", "two")},
			wantUser: "first", wantReply: "two",
		},
		{
			// The same reason with the client's line ended by CRLF.
			name: "refused stop, CRLF",
			lines: []string{user("fix the build", false), assistant("a1", "done"),
				user(strings.Replace(delivery, "\n", "\r\n", 1), true), assistant("a2", "answered the message")},
			wantUser: "fix the build", wantReply: "answered the message",
		},
		{
			// A person's one-line prompt that names both texts is not the
			// client's shape: it is the turn's request.
			name: "person's one-line prompt",
			lines: []string{user("first", false), assistant("a1", "one"),
				user(stopFeedback+" "+msgstore.DeliveryOpening+" Explain that message.", false), assistant("a2", "two")},
			wantUser: stopFeedback + " " + msgstore.DeliveryOpening + " Explain that message.", wantReply: "two",
		},
		{
			// A person's two-line prompt whose second line goes on past the
			// fixed line is not the client's shape either.
			name: "person's prompt continuing the second line",
			lines: []string{user("first", false), assistant("a1", "one"),
				user(stopFeedback+"\n"+msgstore.DeliveryOpening+" What does that mean?", false), assistant("a2", "two")},
			wantUser: stopFeedback + "\n" + msgstore.DeliveryOpening + " What does that mean?", wantReply: "two",
		},
		{
			// The two lines alone, with nothing after them, are skipped.
			name:     "both lines and nothing more",
			lines:    []string{user("first", false), assistant("a1", "one"), user(stopFeedback+"\r\n"+msgstore.DeliveryOpening, false), assistant("a2", "two")},
			wantUser: "first", wantReply: "two",
		},
		{
			// Another hook's stop feedback is the turn's request as before,
			// also when a line of it holds the delivery's opening: only the
			// opening right after the client's line counts.
			name:     "other stop feedback",
			lines:    []string{user("first", false), assistant("a1", "one"), user(stopFeedback+"\nlint failed\n| "+msgstore.DeliveryOpening, true), assistant("a2", "two")},
			wantUser: stopFeedback + "\nlint failed\n| " + msgstore.DeliveryOpening, wantReply: "two",
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			p := writeTranscript(t, c.lines)
			u, r, _, _, _, err := parseTranscript(p, time.Now().Add(time.Minute))
			if err != nil {
				t.Fatal(err)
			}
			if u != c.wantUser || r != c.wantReply {
				t.Fatalf("request %q, reply %q; want %q, %q", u, r, c.wantUser, c.wantReply)
			}
		})
	}
}
