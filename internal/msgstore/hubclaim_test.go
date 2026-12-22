package msgstore

import (
	"bytes"
	"fmt"
	"os"
	"strings"
	"testing"
	"unicode/utf8"
)

// hubPair is a hub store with a and b claimed by "hs-a" and "hs-b", a's
// message to b in hub:c1, and each claim's handle.
func hubPair(t *testing.T) (*Store, string, map[string]string) {
	t.Helper()
	s, root := openHub(t)
	s.unbounded = true
	handles := claimHub(t, s, "a", "b")
	if _, err := s.HubSend("a", "hs-a", handles["a"], hubOwner, SendRequest{To: []string{"b"}, Subject: "first", Text: "t", IdempotencyKey: "first"}); err != nil {
		t.Fatal(err)
	}
	return s, root, handles
}

// hubActs runs a send, a fetch and a find as name with the session and the
// handle given, and returns each answer's error.
func hubActs(s *Store, name, session, handle string, by HubActor) []error {
	other := map[string]string{"a": "b", "b": "a"}[name]
	id := Digest(name + " " + session + " " + handle)[:16]
	_, e1 := s.HubSend(name, session, handle, by, SendRequest{Conversation: "hub:c1", To: []string{other}, Subject: "act " + id, Text: "t", IdempotencyKey: "act-" + id})
	_, e2 := s.HubDeliver(name, session, handle, by, DeliverRequest{Point: PointPrompt}, "act-key")
	_, e3 := s.HubFind(name, session, handle, by, FindRequest{Message: "hub:c1#1"})
	return []error{e1, e2, e3}
}

// mustAllRefuse fails unless every error is the one not-holder answer for
// name, word for word, so it never says why.
func mustAllRefuse(t *testing.T, label string, errs []error, name string) {
	t.Helper()
	want := errHubNotHolder(name).Error()
	for i, err := range errs {
		if refusalKind(err) != "not_holder" || err.Error() != want {
			t.Fatalf("%s, call %d: %v", label, i, err)
		}
	}
}

func mustAllAct(t *testing.T, label string, errs []error) {
	t.Helper()
	for i, err := range errs {
		if err != nil {
			t.Fatalf("%s, call %d: %v", label, i, err)
		}
	}
}

// TestHubHandleProvesTheClaim holds the rows of the acting name's state
// (comments 903, section 2, and 905, P1): only the session that holds the
// claim, with that claim's handle, acts; every other case gets one answer.
func TestHubHandleProvesTheClaim(t *testing.T) {
	t.Run("the live handle acts", func(t *testing.T) {
		s, _, h := hubPair(t)
		mustAllAct(t, "live", hubActs(s, "b", "hs-b", h["b"], hubOwner))
	})
	t.Run("a wrong, other, empty or misspelt handle", func(t *testing.T) {
		s, _, h := hubPair(t)
		rest := strings.TrimPrefix(h["b"], HandlePrefix)
		for label, handle := range map[string]string{
			"another name's handle": h["a"],
			"empty":                 "",
			"capitals":              strings.ToUpper(h["b"]),
			"without the prefix":    rest,
			"a trailing line break": h["b"] + "\n",
			"a trailing space":      h["b"] + " ",
			"a leading space":       " " + h["b"],
			"one character less":    h["b"][:len(h["b"])-1],
			"its digest":            Digest(h["b"]),
			"the name's key":        hubKey,
		} {
			mustAllRefuse(t, label, hubActs(s, "b", "hs-b", handle, hubOwner), "b")
		}
		// the right handle with another session, of the same owner
		mustAllRefuse(t, "another session", hubActs(s, "b", "hs-a", h["b"], hubOwner), "b")
		mustAllAct(t, "after the refusals", hubActs(s, "b", "hs-b", h["b"], hubOwner))
	})
	t.Run("the claim made again by its session rotates the handle", func(t *testing.T) {
		s, _, h := hubPair(t)
		n, err := s.HubClaim("b", hubKey, "hs-b", false, hubOwner)
		if err != nil || n.Handle == "" || n.Handle == h["b"] || n.Claim != 1 || n.HolderChanged {
			t.Fatalf("the repeated claim: %+v, %v", n, err)
		}
		mustAllRefuse(t, "the handle before", hubActs(s, "b", "hs-b", h["b"], hubOwner), "b")
		mustAllAct(t, "the new handle", hubActs(s, "b", "hs-b", n.Handle, hubOwner))
	})
	t.Run("taken over", func(t *testing.T) {
		s, _, h := hubPair(t)
		n, err := s.HubClaim("b", hubKey, "hs-b2", true, hubOwner)
		if err != nil || n.Claim != 2 {
			t.Fatalf("take-over: %+v, %v", n, err)
		}
		mustAllRefuse(t, "the old holder", hubActs(s, "b", "hs-b", h["b"], hubOwner), "b")
		mustAllRefuse(t, "the old handle with the new session", hubActs(s, "b", "hs-b2", h["b"], hubOwner), "b")
		mustAllAct(t, "the new holder", hubActs(s, "b", "hs-b2", n.Handle, hubOwner))
	})
	t.Run("released, then taken back", func(t *testing.T) {
		s, _, h := hubPair(t)
		n, err := s.HubRelease("b", hubKey, "hs-b", hubOwner)
		if err != nil || n.Handle != "" {
			t.Fatalf("release: %+v, %v", n, err)
		}
		mustAllRefuse(t, "released", hubActs(s, "b", "hs-b", h["b"], hubOwner), "b")
		var digest string
		s.db.QueryRow(`SELECT handle_digest FROM claims WHERE name = 'b'`).Scan(&digest)
		if digest != "" {
			t.Fatal("the release kept the handle's digest")
		}
		n, err = s.HubClaim("b", hubKey, "hs-b", false, hubOwner)
		if err != nil || n.Claim != 1 || n.Handle == h["b"] {
			t.Fatalf("take back: %+v, %v", n, err)
		}
		mustAllRefuse(t, "the handle before the release", hubActs(s, "b", "hs-b", h["b"], hubOwner), "b")
		mustAllAct(t, "taken back", hubActs(s, "b", "hs-b", n.Handle, hubOwner))
	})
	t.Run("disabled, and enabled again", func(t *testing.T) {
		s, _, h := hubPair(t)
		if _, err := s.HubSetState("b", "disabled", hubAdmin); err != nil {
			t.Fatal(err)
		}
		mustAllRefuse(t, "disabled", hubActs(s, "b", "hs-b", h["b"], hubOwner), "b")
		if _, err := s.HubSetState("b", "active", hubAdmin); err != nil {
			t.Fatal(err)
		}
		mustAllRefuse(t, "enabled: the claim stays ended", hubActs(s, "b", "hs-b", h["b"], hubOwner), "b")
	})
	t.Run("the key set again, or revoked", func(t *testing.T) {
		s, _, h := hubPair(t)
		if _, err := s.HubSetKey("b", Digest(hubKey2), hubOwner); err != nil {
			t.Fatal(err)
		}
		mustAllRefuse(t, "key set", hubActs(s, "b", "hs-b", h["b"], hubOwner), "b")
		n, err := s.HubClaim("b", hubKey2, "hs-b", false, hubOwner)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.HubRevokeKey("b", hubAdmin); err != nil {
			t.Fatal(err)
		}
		mustAllRefuse(t, "key revoked", hubActs(s, "b", "hs-b", n.Handle, hubOwner), "b")
	})
	t.Run("a claim with no handle digest, made before handles", func(t *testing.T) {
		s, _, h := hubPair(t)
		if _, err := s.db.Exec(`UPDATE claims SET handle_digest = '' WHERE name = 'b'`); err != nil {
			t.Fatal(err)
		}
		for _, handle := range []string{h["b"], "", Digest("")} {
			mustAllRefuse(t, "no digest", hubActs(s, "b", "hs-b", handle, hubOwner), "b")
		}
	})
	t.Run("a name the caller may not see", func(t *testing.T) {
		s, _, h := hubPair(t)
		for label, c := range map[string]struct {
			name string
			by   HubActor
		}{
			"never registered":  {"zz", hubOwner},
			"another owner's":   {"b", hubOther},
			"the administrator": {"b", hubAdmin},
		} {
			for i, err := range hubActs(s, c.name, "hs-b", h["b"], c.by) {
				if refusalKind(err) != "not_found" || err.Error() != errHubUnknown(c.name).Error() {
					t.Fatalf("%s, call %d: %v", label, i, err)
				}
			}
		}
	})
	t.Run("the acting name is checked before anything, and never repeated whole", func(t *testing.T) {
		s, _, h := hubPair(t)
		for label, name := range map[string]string{
			"100000 characters":  strings.Repeat("x", 100000),
			"a line break":       "x\ny",
			"text after a break": "b\r\nb",
			"capitals":           "B",
			"an address":         "hub:b",
			"a conversation":     "c12",
			"empty":              "",
		} {
			_, e1 := s.HubSend(name, "hs-b", h["b"], hubOwner, SendRequest{Conversation: "hub:c1", To: []string{"a"}, Subject: "s", Text: "t", IdempotencyKey: "n"})
			_, e2 := s.HubDeliver(name, "hs-b", h["b"], hubOwner, DeliverRequest{Point: PointPrompt}, "k")
			_, e3 := s.HubFind(name, "hs-b", h["b"], hubOwner, FindRequest{Message: "hub:c1#1"})
			for i, err := range []error{e1, e2, e3} {
				if refusalKind(err) != "invalid" || len(err.Error()) > 300 || strings.ContainsAny(err.Error(), "\r\n") {
					t.Fatalf("%s, call %d: %.200q", label, i, fmt.Sprint(err))
				}
			}
		}
		if _, err := s.HubDeliver("b", "hs-b", h["b"], hubOwner, DeliverRequest{Point: PointPrompt}, "after"); err != nil {
			t.Fatal(err)
		}
		if recipientStatus(t, s, 1, 1, "b") != "read" {
			t.Fatal("the refused names changed what waits")
		}
	})
	t.Run("a local call on the hub store, and a hub call on the local store", func(t *testing.T) {
		s, _, _ := hubPair(t)
		_, e1 := s.Send("b", "hs-b", SendRequest{Conversation: "hub:c1", To: []string{"a"}, Subject: "s", Text: "t", IdempotencyKey: "local"})
		_, e2 := s.Deliver("b", "hs-b", DeliverRequest{Point: PointPrompt})
		_, e3 := s.Find("b", "hs-b", FindRequest{Message: "hub:c1#1"})
		mustAllRefuse(t, "local calls", []error{e1, e2, e3}, "b")
		l, _ := open(t)
		if _, err := l.HubSend("b", "hs-b", "h", hubOwner, SendRequest{}); err == nil {
			t.Fatal("the local store took a hub send")
		}
		if _, err := l.HubDeliver("b", "hs-b", "h", hubOwner, DeliverRequest{Point: PointPrompt}, "k"); err == nil {
			t.Fatal("the local store took a hub fetch")
		}
		if _, err := l.HubFind("b", "hs-b", "h", hubOwner, FindRequest{}); err == nil {
			t.Fatal("the local store took a hub find")
		}
	})
	t.Run("a refused call marks nothing", func(t *testing.T) {
		s, _, h := hubPair(t)
		hubActs(s, "b", "hs-b", "wrong", hubOwner)
		d, err := s.HubDeliver("b", "hs-b", h["b"], hubOwner, DeliverRequest{Point: PointPrompt}, "after")
		if err != nil || len(d.Read) != 1 || d.Read[0] != "hub:c1#1" {
			t.Fatalf("the waiting message after the refusals: %+v, %v", d, err)
		}
	})
}

// TestHubHandleShownOnlyInItsClaim holds the handle to the places of H1's
// key table (comment 907, H2 and H3): only the answer of the claim that
// issued it shows it; the store keeps its digest; no other answer, refusal,
// record or file byte holds it; a session id that holds the handle's
// prefix, in any case, is refused on claim and release.
func TestHubHandleShownOnlyInItsClaim(t *testing.T) {
	s, root := openHub(t)
	keyedHub(t, s, "w1")
	var handles []string
	var texts []string
	note := func(n Name, err error) {
		if err != nil {
			texts = append(texts, err.Error())
			return
		}
		if n.Handle != "" {
			if !strings.HasPrefix(n.Handle, HandlePrefix) || len(n.Handle) != len(HandlePrefix)+43 || ValidKey(n.Handle) {
				t.Fatalf("a handle %q", n.Handle)
			}
			for _, h := range handles {
				if h == n.Handle {
					t.Fatal("a claim answered a handle given before")
				}
			}
			handles = append(handles, n.Handle)
		}
		n.Handle = ""
		texts = append(texts, fmt.Sprintf("%+v", n))
	}
	note(s.HubClaim("w1", hubKey, hubSess1, false, hubOwner))
	note(s.HubClaim("w1", hubKey, hubSess1, false, hubOwner))
	note(s.HubClaim("w1", hubKey, hubSess2, false, hubOwner))
	note(s.HubClaim("w1", hubKey, hubSess2, true, hubOwner))
	note(s.HubRelease("w1", hubKey, hubSess2, hubOwner))
	note(s.HubClaim("w1", hubKey, hubSess2, false, hubOwner))
	note(s.HubGet("w1", hubOwner))
	note(s.HubGet("w1", hubAdmin))
	if len(handles) != 4 {
		t.Fatalf("%d handles from four successful claims", len(handles))
	}
	last := handles[len(handles)-1]
	for _, session := range []string{HandlePrefix + "x", "s-" + strings.ToUpper(HandlePrefix), last, "x" + last} {
		for _, call := range []func() (Name, error){
			func() (Name, error) { return s.HubClaim("w1", hubKey, session, true, hubOwner) },
			func() (Name, error) { return s.HubRelease("w1", hubKey, session, hubOwner) },
		} {
			n, err := call()
			if err == nil || err.Error() != errSessionHandle.Error() {
				t.Fatalf("session %q: %+v, %v", session, n, err)
			}
			note(n, err)
		}
	}
	// The repeated claim records the rotation; no record names a handle.
	list, _, err := s.HubList(hubOwner, HubPage{})
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range list {
		texts = append(texts, fmt.Sprintf("%+v", n))
	}
	events, _, err := s.HubEvents("w1", hubAdmin, HubPage{})
	if err != nil {
		t.Fatal(err)
	}
	rotated := false
	for _, e := range events {
		texts = append(texts, e.Actor+" "+e.Action+" "+e.Detail)
		rotated = rotated || strings.Contains(e.Detail, "claims again")
	}
	if !rotated {
		t.Fatal("the history does not record the repeated claim")
	}
	var digest string
	s.db.QueryRow(`SELECT handle_digest FROM claims WHERE name = 'w1'`).Scan(&digest)
	if digest != Digest(last) {
		t.Fatalf("the claim keeps %q, not the live handle's digest", digest)
	}
	for _, text := range texts {
		for _, h := range handles {
			rest := strings.TrimPrefix(h, HandlePrefix)
			if strings.Contains(text, rest) || strings.Contains(text, Digest(h)) || strings.Contains(text, HandlePrefix) {
				t.Fatalf("an answer or a record holds a handle: %s", text)
			}
		}
	}
	s.Close()
	raw, err := os.ReadFile(HubPath(root))
	if err != nil {
		t.Fatal(err)
	}
	for _, h := range handles {
		if bytes.Contains(raw, []byte(strings.TrimPrefix(h, HandlePrefix))) {
			t.Fatal("hub.db holds a handle")
		}
	}
}

// recipientStatus is name's recipient status of hub:cCONV#SEQ.
func recipientStatus(t *testing.T, s *Store, conv, seq int64, name string) string {
	t.Helper()
	var st string
	if err := s.db.QueryRow(`SELECT status FROM recipients WHERE conv = ? AND seq = ? AND name = ?`, conv, seq, name).Scan(&st); err != nil {
		t.Fatal(err)
	}
	return st
}

// keptKey is the fetch key the name's claim keeps, "" for none.
func keptKey(t *testing.T, s *Store, name string) string {
	t.Helper()
	var k string
	if err := s.db.QueryRow(`SELECT fetch_key FROM claims WHERE name = ?`, name).Scan(&k); err != nil {
		t.Fatal(err)
	}
	return k
}

// TestHubFetchKey holds the rows of the fetch key (comment 905, P2 and the
// deadline row; comment 907, F1 to F3): the same key under the same claim
// and point answers the same messages again, rendered anew, and marks
// nothing; anything else is a new fetch, or refused with a fixed text.
func TestHubFetchKey(t *testing.T) {
	s, _, h := hubPair(t)
	sess := "hs-b" // the session that holds b; a take-over row moves it
	fetch := func(point, key string) (Delivery, error) {
		return s.HubDeliver("b", sess, h["b"], hubOwner, DeliverRequest{Point: point}, key)
	}
	mustFetch := func(point, key string) Delivery {
		t.Helper()
		d, err := fetch(point, key)
		if err != nil {
			t.Fatalf("fetch %s at %s: %v", key, point, err)
		}
		return d
	}
	send := func(req SendRequest) Message {
		t.Helper()
		req.IdempotencyKey = req.Subject
		m, err := s.HubSend("a", "hs-a", h["a"], hubOwner, req)
		if err != nil {
			t.Fatal(err)
		}
		return m
	}

	t.Run("refused fields and keys", func(t *testing.T) {
		for label, c := range map[string]struct {
			req  DeliverRequest
			key  string
			want string
		}{
			"a deadline":         {DeliverRequest{Point: PointPrompt, Deadline: "2026-12-16T12:00:00Z"}, "k", errHubDeadline.Error()},
			"a mark":             {DeliverRequest{Point: PointPrompt, Mark: MarkIdle}, "k", errHubMark.Error()},
			"no key":             {DeliverRequest{Point: PointPrompt}, "", "the fetch_key is required"},
			"a blank key":        {DeliverRequest{Point: PointPrompt}, "   ", "the fetch_key is required"},
			"129 bytes":          {DeliverRequest{Point: PointPrompt}, strings.Repeat("k", 129), "the fetch_key is at most 128 bytes"},
			"a line break":       {DeliverRequest{Point: PointPrompt}, "k\nk", "the fetch_key is one line of text"},
			"text after a break": {DeliverRequest{Point: PointPrompt}, "k\r\nfetch-2", "the fetch_key is one line of text"},
			"a control":          {DeliverRequest{Point: PointPrompt}, "k\x00", "the fetch_key is one line of text"},
			"a line separator":   {DeliverRequest{Point: PointPrompt}, "k k", "the fetch_key is one line of text"},
		} {
			_, err := s.HubDeliver("b", "hs-b", h["b"], hubOwner, c.req, c.key)
			if refusalKind(err) != "invalid" || err.Error() != c.want {
				t.Fatalf("%s: %v", label, err)
			}
		}
		if st := recipientStatus(t, s, 1, 1, "b"); st != "accepted" || keptKey(t, s, "b") != "" {
			t.Fatalf("a refused fetch changed the store: status %s, kept %q", st, keptKey(t, s, "b"))
		}
		if _, err := fetch(PointPrompt, strings.Repeat("k", 128)); err != nil {
			t.Fatalf("a key of 128 bytes: %v", err)
		}
	})

	// From here on each row starts with nothing waiting and a new claim,
	// so a row also runs alone.
	drained := 0
	again := func(t *testing.T) {
		t.Helper()
		for _, drain := range []bool{true, false} {
			n, err := s.HubClaim("b", hubKey, "hs-b", false, hubOwner)
			if err != nil {
				t.Fatal(err)
			}
			h["b"] = n.Handle
			if keptKey(t, s, "b") != "" {
				t.Fatal("a claim kept the fetch of the claim before")
			}
			if drain {
				drained++
				mustFetch(PointPrompt, fmt.Sprintf("drain-%d", drained))
			}
		}
	}

	t.Run("limit: a new fetch within it, a repeat ignores it, a bad one refused", func(t *testing.T) {
		again(t)
		var first Message
		for i := range 3 {
			m := send(SendRequest{Conversation: "hub:c1", To: []string{"b"}, Subject: fmt.Sprintf("lim-%d", i), Text: strings.Repeat("words ", 300)})
			if i == 0 {
				first = m
			}
		}
		low := MinDeliveryLimit(HubReg, "b", DeliverRequest{Point: PointPrompt}, "claude-code")
		for _, bad := range []int{0, -1, low - 1, DeliveryLimit + 1} {
			_, err := s.HubDeliver("b", sess, h["b"], hubOwner, DeliverRequest{Point: PointPrompt, Limit: &bad}, "lim-bad")
			if refusalKind(err) != "invalid" || !strings.Contains(err.Error(), "limit is from") {
				t.Fatalf("limit %d: %v", bad, err)
			}
		}
		if keptKey(t, s, "b") == "lim-bad" || recipientStatus(t, s, 1, first.Seq, "b") != "accepted" {
			t.Fatal("a refused limit marked or kept something")
		}
		limit := low + 2000
		d, err := s.HubDeliver("b", sess, h["b"], hubOwner, DeliverRequest{Point: PointPrompt, Limit: &limit}, "lim-1")
		if err != nil || d.Text == "" || utf8.RuneCountInString(d.Text) > limit || len(d.Counted) == 0 {
			t.Fatalf("a fetch within its limit: %d runes of %d, %v, counted %v", utf8.RuneCountInString(d.Text), limit, err, d.Counted)
		}
		// The repeat ignores limit, whatever its value.
		under, zero := low-1, 0
		r, err := s.HubDeliver("b", sess, h["b"], hubOwner, DeliverRequest{Point: PointPrompt, Limit: &under}, "lim-1")
		if err != nil || withoutStatuses(r.Text) != withoutStatuses(d.Text) {
			t.Fatalf("a repeat with another limit: %v\n%s\n---\n%s", err, d.Text, r.Text)
		}
		if r, err := s.HubDeliver("b", sess, h["b"], hubOwner, DeliverRequest{Point: PointPrompt, Limit: &zero}, "lim-1"); err != nil || withoutStatuses(r.Text) != withoutStatuses(d.Text) {
			t.Fatalf("a repeat with limit 0: %v", err)
		}
		// The local route takes no limit.
		for _, l := range []int{limit, 0} {
			if _, err := s.Deliver("b", sess, DeliverRequest{Point: PointPrompt, Limit: &l}); refusalKind(err) != "invalid" {
				t.Fatalf("a local delivery with limit %d: %v", l, err)
			}
		}
	})

	t.Run("the same key: the same messages, marked once", func(t *testing.T) {
		again(t)
		m := send(SendRequest{Conversation: "hub:c1", To: []string{"b"}, Subject: "asks", Text: "line one\nline two", ReplyRequired: true})
		first := mustFetch(PointPrompt, "f1")
		if len(first.Read) != 1 || first.Read[0] != m.Address {
			t.Fatalf("the first fetch: %+v", first)
		}
		var cursor int64
		s.db.QueryRow(`SELECT seq FROM cursors WHERE conv = 1 AND name = 'b'`).Scan(&cursor)
		var due int
		s.db.QueryRow(`SELECT COUNT(*) FROM due_replies WHERE name = 'b'`).Scan(&due)
		second := mustFetch(PointPrompt, "f1")
		if withoutStatuses(second.Text) != withoutStatuses(first.Text) || fmt.Sprint(second.Read) != fmt.Sprint(first.Read) {
			t.Fatalf("the repeat differs:\n%s\n---\n%s", first.Text, second.Text)
		}
		// Rendered anew from the store: the status line says what it is now.
		if !strings.Contains(first.Text, "statuses: hub:b accepted") || !strings.Contains(second.Text, "statuses: hub:b read") {
			t.Fatalf("the status lines:\n%s\n---\n%s", first.Text, second.Text)
		}
		var cursor2 int64
		s.db.QueryRow(`SELECT seq FROM cursors WHERE conv = 1 AND name = 'b'`).Scan(&cursor2)
		var due2 int
		s.db.QueryRow(`SELECT COUNT(*) FROM due_replies WHERE name = 'b'`).Scan(&due2)
		if cursor2 != cursor || due2 != due {
			t.Fatalf("the repeat moved the cursor %d -> %d or the marks %d -> %d", cursor, cursor2, due, due2)
		}
		// New messages after the first fetch: the same key brings only its
		// own, and the next key brings the new one.
		m2 := send(SendRequest{Conversation: "hub:c1", To: []string{"b"}, Subject: "later", Text: "t"})
		if d := mustFetch(PointPrompt, "f1"); d.Text != second.Text {
			t.Fatalf("the repeat after a new message:\n%s", d.Text)
		}
		if st := recipientStatus(t, s, 1, m2.Seq, "b"); st != "accepted" {
			t.Fatalf("the repeat marked the new message %s", st)
		}
		// At another point the same key is refused, and marks nothing.
		if _, err := fetch(PointStop, "f1"); refusalKind(err) != "invalid" || err.Error() != errFetchPoint.Error() {
			t.Fatalf("the same key at another point: %v", err)
		}
		if st := recipientStatus(t, s, 1, m2.Seq, "b"); st != "accepted" {
			t.Fatalf("the refused point marked %s", st)
		}
		if d := mustFetch(PointPrompt, "f2"); len(d.Read) != 1 || d.Read[0] != m2.Address {
			t.Fatalf("the next key: %+v", d)
		}
		// The key before the last one is a new fetch: nothing waits now.
		if d := mustFetch(PointPrompt, "f1"); d.Text != "" {
			t.Fatalf("an older key answered:\n%s", d.Text)
		}
		if keptKey(t, s, "b") != "f1" {
			t.Fatalf("the kept key is %q", keptKey(t, s, "b"))
		}
	})

	t.Run("a message read in between is rendered again from the store", func(t *testing.T) {
		again(t)
		send(SendRequest{Conversation: "hub:c1", To: []string{"all"}, Subject: "to all", Text: "for everyone"})
		first := mustFetch(PointPrompt, "n1")
		if len(first.Noticed) != 1 {
			t.Fatalf("the line: %+v", first)
		}
		if _, err := s.HubFind("b", "hs-b", h["b"], hubOwner, FindRequest{Message: first.Noticed[0]}); err != nil {
			t.Fatal(err)
		}
		if d := mustFetch(PointPrompt, "n1"); d.Text != first.Text || fmt.Sprint(d.Noticed) != fmt.Sprint(first.Noticed) {
			t.Fatalf("the repeat of a line read since:\n%s", d.Text)
		}
	})

	t.Run("F1: a conversation the name was removed from is left out", func(t *testing.T) {
		again(t)
		c2 := send(SendRequest{To: []string{"b"}, Subject: "in c2", Text: "t"})
		c1 := send(SendRequest{Conversation: "hub:c1", To: []string{"b"}, Subject: "in c1", Text: "t"})
		first := mustFetch(PointPrompt, "r1")
		if len(first.Read) != 2 {
			t.Fatalf("the first fetch: %+v", first)
		}
		if _, err := s.Remove(c2.Conversation, "b"); err != nil {
			t.Fatal(err)
		}
		d := mustFetch(PointPrompt, "r1")
		if len(d.Read) != 1 || d.Read[0] != c1.Address || strings.Contains(d.Text, c2.Address) || strings.Contains(d.Text, "in c2") {
			t.Fatalf("the repeat after the removal: %+v", d)
		}
		if _, err := s.Admit(c2.Conversation, "b", false); err != nil {
			t.Fatal(err)
		}
		if d := mustFetch(PointPrompt, "r1"); strings.Contains(d.Text, "in c2") {
			t.Fatalf("admitted again from now, the earlier message came back:\n%s", d.Text)
		}
	})

	t.Run("F3: a fetch that put nothing in answers nothing again", func(t *testing.T) {
		again(t)
		if d := mustFetch(PointPrompt, "e1"); d.Text != "" {
			t.Fatalf("nothing waits, yet:\n%s", d.Text)
		}
		m := send(SendRequest{Conversation: "hub:c1", To: []string{"b"}, Subject: "after the empty fetch", Text: "t"})
		if d := mustFetch(PointPrompt, "e1"); d.Text != "" {
			t.Fatalf("the repeat of an empty fetch:\n%s", d.Text)
		}
		if st := recipientStatus(t, s, 1, m.Seq, "b"); st != "accepted" {
			t.Fatalf("the repeat of an empty fetch marked %s", st)
		}
		if d := mustFetch(PointPrompt, "e2"); len(d.Read) != 1 || d.Read[0] != m.Address {
			t.Fatalf("the next key: %+v", d)
		}
	})

	t.Run("the end of a turn: the repeated header is given again", func(t *testing.T) {
		again(t)
		send(SendRequest{Conversation: "hub:c1", To: []string{"b"}, Subject: "answer me", Text: "t", ReplyRequired: true})
		mustFetch(PointPrompt, "t1")
		first := mustFetch(PointStop, "t2")
		if len(first.Repeated) != 1 || !first.Refuse {
			t.Fatalf("the end of the turn: %+v", first)
		}
		if d := mustFetch(PointStop, "t2"); withoutStatuses(d.Text) != withoutStatuses(first.Text) || !d.Refuse || fmt.Sprint(d.Repeated) != fmt.Sprint(first.Repeated) {
			t.Fatalf("the repeat at the end of the turn:\n%s", d.Text)
		}
	})

	t.Run("the end of a turn: a message answered since is not brought back", func(t *testing.T) {
		again(t)
		m := send(SendRequest{Conversation: "hub:c1", To: []string{"b"}, Subject: "answer me too", Text: "t", ReplyRequired: true})
		mustFetch(PointPrompt, "u1")
		first := mustFetch(PointStop, "u2")
		if len(first.Repeated) != 1 || first.Repeated[0] != m.Address || !first.Refuse {
			t.Fatalf("the end of the turn: %+v", first)
		}
		if _, err := s.HubSend("b", "hs-b", h["b"], hubOwner, SendRequest{Conversation: "hub:c1", ReplyTo: m.Seq, Subject: "re: answer me too", Text: "done", IdempotencyKey: "reply-u"}); err != nil {
			t.Fatal(err)
		}
		if st := recipientStatus(t, s, 1, m.Seq, "b"); st != "replied" {
			t.Fatalf("after the reply the status is %s", st)
		}
		if d := mustFetch(PointStop, "u2"); d.Text != "" || d.Refuse || len(d.Repeated) != 0 {
			t.Fatalf("the repeat brought back a message answered since: %+v", d)
		}
	})

	// The disposition of the first external return of pull request 499:
	// a reminder repeated at the end of a turn is left out once no reply
	// can be given, by dueAtEnd's own condition, for each change between
	// the lost answer and the repeat.
	for label, change := range map[string]struct{ do, undo func(conv string) }{
		"the sender disabled": {
			do: func(string) {
				if _, err := s.HubSetState("a", "disabled", hubAdmin); err != nil {
					t.Fatal(err)
				}
			},
			undo: func(string) {
				if _, err := s.HubSetState("a", "active", hubAdmin); err != nil {
					t.Fatal(err)
				}
				n, err := s.HubClaim("a", hubKey, "hs-a", false, hubOwner)
				if err != nil {
					t.Fatal(err)
				}
				h["a"] = n.Handle
			},
		},
		"the sender removed": {
			do: func(conv string) {
				if _, err := s.Remove(conv, "a"); err != nil {
					t.Fatal(err)
				}
			},
			undo: func(conv string) {
				if _, err := s.Admit(conv, "a", true); err != nil {
					t.Fatal(err)
				}
			},
		},
		"the conversation held": {
			do: func(conv string) {
				s.unbounded = false
				for i := 0; i < 7; i++ {
					s.HubSend("a", "hs-a", h["a"], hubOwner, SendRequest{Conversation: conv, To: []string{"b"}, Subject: fmt.Sprintf("burst %d", i), Text: "t", IdempotencyKey: fmt.Sprintf("burst-%s-%d", conv, i)})
				}
				s.unbounded = true
				if held, err := s.Held(); err != nil || len(held) != 1 {
					t.Fatalf("no hold: %+v, %v", held, err)
				}
			},
			undo: func(conv string) {
				if _, err := s.Release(conv, "operator"); err != nil {
					t.Fatal(err)
				}
			},
		},
	} {
		t.Run("the end of a turn: "+label+" since, the reminder is not brought back", func(t *testing.T) {
			again(t)
			m := send(SendRequest{To: []string{"b"}, Subject: "remind " + label, Text: "t", ReplyRequired: true})
			mustFetch(PointPrompt, "v1 "+label)
			first := mustFetch(PointStop, "v2 "+label)
			if len(first.Repeated) != 1 || first.Repeated[0] != m.Address || !first.Refuse {
				t.Fatalf("the end of the turn: %+v", first)
			}
			change.do(m.Conversation)
			defer change.undo(m.Conversation)
			d := mustFetch(PointStop, "v2 "+label)
			if strings.Contains(d.Text, "remind "+label) || len(d.Repeated) != 0 {
				t.Fatalf("the repeat brought back a reminder that cannot be answered: %+v", d)
			}
			if d.Text != "" || d.Refuse {
				t.Fatalf("a repeat with nothing left: %+v", d)
			}
			if st := recipientStatus(t, s, convOf(t, m), m.Seq, "b"); st != "read" {
				t.Fatalf("the repeat changed the status to %s", st)
			}
		})
	}

	t.Run("counted messages: the same key gives the same addresses in their order, and drops a conversation the name left", func(t *testing.T) {
		again(t)
		subject := strings.Repeat("s", 110)
		var conv2 string
		for i := 0; i < 70; i++ {
			req := SendRequest{To: []string{"b"}, Subject: fmt.Sprintf("%s %02d", subject, i), Text: "t"}
			if i%2 == 0 {
				req.Conversation = "hub:c1"
			} else if conv2 != "" {
				req.Conversation = conv2
			}
			m := send(req)
			if i == 1 {
				conv2 = m.Conversation
			}
		}
		first := mustFetch(PointPrompt, "n1")
		if len(first.Counted) < 4 {
			t.Fatalf("the fetch counted %d messages; the row needs a full fetch", len(first.Counted))
		}
		second := mustFetch(PointPrompt, "n1")
		if fmt.Sprint(second.Counted) != fmt.Sprint(first.Counted) || fmt.Sprint(second.Noticed) != fmt.Sprint(first.Noticed) || fmt.Sprint(second.Read) != fmt.Sprint(first.Read) {
			t.Fatalf("the repeat changed what it gives:\n%v\n%v", first.Counted, second.Counted)
		}
		if want := fmt.Sprintf("%d more messages wait for hub:b", len(first.Counted)); !strings.Contains(second.Text, want) {
			t.Fatalf("the repeat's count line: no %q", want)
		}
		if _, err := s.Remove(conv2, "b"); err != nil {
			t.Fatal(err)
		}
		third := mustFetch(PointPrompt, "n1")
		var kept []string
		for _, a := range first.Counted {
			if !strings.HasPrefix(a, conv2+"#") {
				kept = append(kept, a)
			}
		}
		if len(kept) == len(first.Counted) || fmt.Sprint(third.Counted) != fmt.Sprint(kept) {
			t.Fatalf("after the removal the repeat counted %v, want %v", third.Counted, kept)
		}
		if want := fmt.Sprintf("%d more messages wait for hub:b", len(kept)); !strings.Contains(third.Text, want) || strings.Contains(third.Text, conv2+"#") {
			t.Fatalf("after the removal the repeat's text:\n%s", third.Text)
		}
		if _, err := s.Admit(conv2, "b", false); err != nil {
			t.Fatal(err)
		}
	})

	t.Run("every new claim forgets the kept fetch", func(t *testing.T) {
		for label, claim := range map[string]func() string{
			"made again": func() string {
				n, err := s.HubClaim("b", hubKey, "hs-b", false, hubOwner)
				if err != nil {
					t.Fatal(err)
				}
				return n.Handle
			},
			"taken over": func() string {
				n, err := s.HubClaim("b", hubKey, "hs-b3", true, hubOwner)
				if err != nil || !n.HolderChanged {
					t.Fatalf("take-over: %+v, %v", n, err)
				}
				sess = "hs-b3"
				return n.Handle
			},
			"released and taken back": func() string {
				if _, err := s.HubRelease("b", hubKey, "hs-b", hubOwner); err != nil {
					t.Fatal(err)
				}
				n, err := s.HubClaim("b", hubKey, "hs-b", false, hubOwner)
				if err != nil {
					t.Fatal(err)
				}
				return n.Handle
			},
			"the key set again": func() string {
				if _, err := s.HubSetKey("b", Digest(hubKey), hubOwner); err != nil {
					t.Fatal(err)
				}
				n, err := s.HubClaim("b", hubKey, "hs-b", false, hubOwner)
				if err != nil {
					t.Fatal(err)
				}
				return n.Handle
			},
		} {
			again(t)
			send(SendRequest{Conversation: "hub:c1", To: []string{"b"}, Subject: "before " + label, Text: "t"})
			if d := mustFetch(PointPrompt, "g1"); len(d.Read) != 1 {
				t.Fatalf("%s: the fetch before: %+v", label, d)
			}
			h["b"] = claim()
			if keptKey(t, s, "b") != "" {
				t.Fatalf("%s: the claim kept the fetch", label)
			}
			if d := mustFetch(PointPrompt, "g1"); d.Text != "" {
				t.Fatalf("%s: the old key answered under the new claim:\n%s", label, d.Text)
			}
			if sess != "hs-b" { // the next row claims as hs-b again
				n, err := s.HubClaim("b", hubKey, "hs-b", true, hubOwner)
				if err != nil {
					t.Fatal(err)
				}
				h["b"], sess = n.Handle, "hs-b"
			}
		}
	})

	t.Run("a kept fetch of another generation is not answered", func(t *testing.T) {
		again(t)
		send(SendRequest{Conversation: "hub:c1", To: []string{"b"}, Subject: "generation", Text: "t"})
		mustFetch(PointPrompt, "x1")
		if _, err := s.db.Exec(`UPDATE claims SET fetch_generation = generation + 1 WHERE name = 'b'`); err != nil {
			t.Fatal(err)
		}
		if d := mustFetch(PointPrompt, "x1"); d.Text != "" {
			t.Fatalf("a fetch of another generation answered:\n%s", d.Text)
		}
	})
}

// withoutStatuses is a delivery's text without its status lines, which a
// repeated fetch renders as they are now.
func withoutStatuses(text string) string {
	var keep []string
	for _, line := range strings.Split(text, "\n") {
		if !strings.HasPrefix(line, "statuses: ") {
			keep = append(keep, line)
		}
	}
	return strings.Join(keep, "\n")
}

// convOf is the number of a message's conversation.
func convOf(t *testing.T, m Message) int64 {
	t.Helper()
	n, err := HubReg.ParseConv(m.Conversation)
	if err != nil {
		t.Fatal(err)
	}
	return n
}
