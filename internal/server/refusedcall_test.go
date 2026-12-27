package server

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"unicode/utf8"

	"aimem/internal/msgstore"
)

const holdsPhrase = ", the name this session holds"

// refusedLine is how b's line begins for tool.
func refusedLine(tool string) string {
	return "aimem: a call of `" + tool + "` as local:b was refused at "
}

// callAs makes b's call of tool as session, and checks its code.
func callAs(t *testing.T, s *Server, tool, session string, code int) {
	t.Helper()
	path, args := "/v1/messages/find", `"status":"unread"`
	if tool == "send" {
		path, args = "/v1/messages", `"to":["a"],"subject":"s","text":"t","idempotency_key":"k-`+session+`"`
	}
	if w := local(s, "POST", path, fmt.Sprintf(`{"name":"b","session":%q,%s}`, session, args)); w.Code != code {
		t.Fatalf("%s as %q: %d %s", tool, session, w.Code, w.Body)
	}
}

// told is the text b's delivery gives session at point.
func told(t *testing.T, s *Server, session, point string) msgstore.Delivery {
	t.Helper()
	w := deliverAt(s, session, point, "")
	var d msgstore.Delivery
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &d) != nil {
		t.Fatalf("deliver: %d %s", w.Code, w.Body)
	}
	return d
}

// Rows A1, A2, A4 and B1 to B6: after a refused send or find the holder's next
// point that shows a text carries the line, once.
func TestRefusedCallToldAtTheNextPoint(t *testing.T) {
	for _, tool := range []string{"send", "find"} {
		for _, caller := range []string{"older", "a b"} {
			for _, c := range []struct {
				point   string
				waiting bool
			}{{"start", true}, {"start", false}, {"prompt", true}, {"prompt", false}, {"stop", true}} {
				t.Run(fmt.Sprint(tool, "/", caller, "/", c.point, "/", c.waiting), func(t *testing.T) {
					s, _ := wakeWorld(t)
					callAs(t, s, tool, caller, 403)
					if c.waiting {
						ask2b(t, s, "q")
					}
					d := told(t, s, "s-b", c.point)
					at := strings.Index(d.Text, refusedLine(tool))
					if at < 0 || strings.Contains(d.Text, holdsPhrase) || strings.Contains(d.Text, caller) || strings.Contains(d.Text[at:], "\n") {
						t.Fatalf("%q", d.Text)
					}
					if c.waiting != (at > 0) || c.waiting != strings.Contains(d.Text[:at], "| secret text\n\n") {
						t.Fatalf("the line is not after the messages: %q", d.Text)
					}
					if d.Refuse != (c.point == "stop") {
						t.Fatalf("refuse %v", d.Refuse)
					}
					ask2b(t, s, "later")
					if d := told(t, s, "s-b", "prompt"); strings.Contains(d.Text, "was refused at") || !strings.Contains(d.Text, holdsPhrase) {
						t.Fatalf("said twice, or the opening stays changed: %q", d.Text)
					}
				})
			}
		}
	}
}

// The route keeps room for the line: messages that fill the delivery
// alone leave the output within its limit when the line comes too.
func TestRefusedCallKeepsRoomAtTheRoute(t *testing.T) {
	deliver := func(n int, entry bool) string {
		t.Helper()
		s, db := wakeWorld(t)
		for i, size := range []int{5000, n} { // one message holds at most 6000
			if _, err := db.Send("a", "s-a", msgstore.SendRequest{To: []string{"b"}, Subject: "s", Text: strings.Repeat("x", size), IdempotencyKey: fmt.Sprint("k", i)}); err != nil {
				t.Fatal(err)
			}
		}
		if entry {
			callAs(t, s, "send", "older", 403)
		}
		return told(t, s, "s-b", "prompt").Text
	}
	n := 1 + msgstore.DeliveryLimit - utf8.RuneCountInString(deliver(1, false))
	if full := deliver(n, false); utf8.RuneCountInString(full) != msgstore.DeliveryLimit || !strings.Contains(full, strings.Repeat("x", n)) {
		t.Fatalf("%d characters do not fill the delivery: %d", n, utf8.RuneCountInString(full))
	}
	if d := deliver(n, true); utf8.RuneCountInString(d) > msgstore.DeliveryLimit || !strings.Contains(d, refusedLine("send")) {
		t.Fatalf("%d characters: %q", utf8.RuneCountInString(d), d)
	}
}

// Row B6: an end of a turn that nothing refuses says nothing, and the entry
// waits for the prompt.
func TestRefusedCallNeverRefusesAStop(t *testing.T) {
	s, _ := wakeWorld(t)
	callAs(t, s, "send", "older", 403)
	if d := told(t, s, "s-b", "stop"); d.Text != "" || d.Refuse {
		t.Fatalf("%+v", d)
	}
	if d := told(t, s, "s-b", "prompt"); !strings.HasPrefix(d.Text, refusedLine("send")) {
		t.Fatalf("%+v", d)
	}
}

// Row B8: past the hook's deadline nothing is said, and the entry stays.
func TestRefusedCallPastTheDeadline(t *testing.T) {
	s, _ := wakeWorld(t)
	callAs(t, s, "send", "older", 403)
	w := local(s, "POST", "/v1/messages/deliver", `{"name":"b","session":"s-b","point":"prompt","deadline":"2000-01-01T00:00:00Z"}`)
	if w.Code != 200 || strings.Contains(w.Body.String(), "refused") {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	if d := told(t, s, "s-b", "prompt"); d.Text == "" {
		t.Fatal("the entry went unsaid")
	}
}

// Row B9: a session that does not hold the name gets its refusal, and the
// holder is told after it.
func TestRefusedCallOnlyToItsHolder(t *testing.T) {
	s, _ := wakeWorld(t)
	callAs(t, s, "find", "older", 403)
	if w := deliverAt(s, "older", "prompt", ""); w.Code != 403 || strings.Contains(w.Body.String(), "was refused at") {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	if d := told(t, s, "s-b", "prompt"); d.Text == "" {
		t.Fatal("the holder was not told")
	}
}

// Rows A5, A6 and A8: these refusals make no entry.
func TestRefusedCallNoEntry(t *testing.T) {
	for label, call := range map[string]func(*testing.T, *Server, *msgstore.Store){
		"no session id": func(t *testing.T, s *Server, _ *msgstore.Store) { callAs(t, s, "send", "", 403) },
		"an empty name": func(t *testing.T, s *Server, _ *msgstore.Store) {
			local(s, "POST", "/v1/messages/find", `{"name":"","session":"older","status":"unread"}`)
		},
		"no such name": func(t *testing.T, s *Server, _ *msgstore.Store) {
			local(s, "POST", "/v1/messages/find", `{"name":"zz","session":"older","status":"unread"}`)
		},
		"an odd field": func(t *testing.T, s *Server, _ *msgstore.Store) {
			local(s, "POST", "/v1/messages/find", `{"name":"b","session":"older","odd":1}`)
		},
		"a wait":     func(t *testing.T, s *Server, _ *msgstore.Store) { waitOnce(s, "older", "") },
		"a delivery": func(t *testing.T, s *Server, _ *msgstore.Store) { deliverAt(s, "older", "prompt", "") },
		"nobody's name": func(t *testing.T, s *Server, db *msgstore.Store) {
			if _, err := db.EndClaim("b", "k-b", "s-b"); err != nil {
				t.Fatal(err)
			}
			callAs(t, s, "send", "older", 403)
			if _, err := db.Claim("b", "k-b", "s-b", false); err != nil {
				t.Fatal(err)
			}
		},
	} {
		t.Run(label, func(t *testing.T) {
			s, db := wakeWorld(t)
			call(t, s, db)
			if d := told(t, s, "s-b", "prompt"); d.Text != "" {
				t.Fatalf("%q", d.Text)
			}
		})
	}
}

// Section 5: what ends the entry, and what does not.
func TestRefusedCallEnds(t *testing.T) {
	const claim = `{"key":"k-b","session":%q,"take_over":true}`
	post := func(path, body string) func(*testing.T, *Server) {
		return func(t *testing.T, s *Server) {
			t.Helper()
			if w := local(s, "POST", path, body); w.Code != 200 {
				t.Fatalf("%s: %d %s", path, w.Code, w.Body)
			}
		}
	}
	back := post("/v1/names/b/claim", fmt.Sprintf(claim, "s-b"))
	for _, c := range []struct {
		label string
		do    []func(*testing.T, *Server)
		stays bool
	}{
		{"the holder's send", []func(*testing.T, *Server){func(t *testing.T, s *Server) { callAs(t, s, "send", "s-b", 200) }}, false},
		{"the holder's find", []func(*testing.T, *Server){func(t *testing.T, s *Server) { callAs(t, s, "find", "s-b", 200) }}, false},
		{"a take-over, and back", []func(*testing.T, *Server){post("/v1/names/b/claim", fmt.Sprintf(claim, "s-c")), back}, false},
		{"a release", []func(*testing.T, *Server){post("/v1/names/b/release", `{"key":"k-b","session":"s-b"}`), back}, false},
		{"disabled and enabled", []func(*testing.T, *Server){func(t *testing.T, s *Server) {
			for _, st := range []string{"disabled", "active"} {
				if w := local(s, "PUT", "/v1/names/b/state", `{"state":"`+st+`"}`); w.Code != 200 {
					t.Fatalf("%s: %d %s", st, w.Code, w.Body)
				}
			}
		}, back}, false},
		{"a reissued key", []func(*testing.T, *Server){func(t *testing.T, s *Server) {
			if w := local(s, "PUT", "/v1/names/b/key", `{"key_digest":"`+msgstore.Digest("k-b")+`"}`); w.Code != 200 {
				t.Fatalf("%d %s", w.Code, w.Body)
			}
		}, back}, false},
		{"a revoked key", []func(*testing.T, *Server){func(t *testing.T, s *Server) {
			if w := local(s, "DELETE", "/v1/names/b/key", ""); w.Code != 200 {
				t.Fatalf("%d %s", w.Code, w.Body)
			}
			// the new key past its route, which would end the entry too
			db, _ := s.messages(httptest.NewRecorder())
			if _, err := db.SetKey("b", msgstore.Digest("k-b")); err != nil {
				t.Fatal(err)
			}
		}, back}, false},
		{"the same session claims again", []func(*testing.T, *Server){back}, true},
	} {
		t.Run(c.label, func(t *testing.T) {
			s, _ := wakeWorld(t)
			callAs(t, s, "find", "older", 403)
			for _, do := range c.do {
				do(t, s)
			}
			if d := told(t, s, "s-b", "start"); (d.Text != "") != c.stays {
				t.Fatalf("stays %v, but: %q", c.stays, d.Text)
			}
		})
	}
}

// After a take-over the new holder is told of a call the old one makes
// (row A3), and nothing of a call refused before it.
func TestRefusedCallAfterATakeOver(t *testing.T) {
	s, db := wakeWorld(t)
	callAs(t, s, "find", "older", 403)
	// past the route, so that no event ends the entry
	if _, err := db.Claim("b", "k-b", "s-c", true); err != nil {
		t.Fatal(err)
	}
	if d := told(t, s, "s-c", "start"); d.Text != "" {
		t.Fatalf("another session's entry: %q", d.Text)
	}
	// It changes nothing of a delivery either: one that begins with no
	// entry of its session is as it always was.
	ask2b(t, s, "q")
	if d := told(t, s, "s-c", "prompt"); !strings.Contains(d.Text, holdsPhrase) || strings.Contains(d.Text, "was refused at") {
		t.Fatalf("another session's entry: %q", d.Text)
	}
	callAs(t, s, "send", "s-b", 403)
	if d := told(t, s, "s-c", "prompt"); !strings.HasPrefix(d.Text, refusedLine("send")) {
		t.Fatalf("%q", d.Text)
	}
}

// Many refusals are one line, a later refusal is said again (C5, C6), and
// refusals made while a delivery runs never silence it: with an entry there
// when it begins, it gives one line.
func TestRefusedCallsManyAndAtOnce(t *testing.T) {
	s, _ := wakeWorld(t)
	for range 2 {
		for range 20 {
			callAs(t, s, "send", "older", 403)
		}
		if d := told(t, s, "s-b", "prompt"); strings.Count(d.Text, "was refused at") != 1 {
			t.Fatalf("%q", d.Text)
		}
		if d := told(t, s, "s-b", "prompt"); d.Text != "" {
			t.Fatalf("%q", d.Text)
		}
	}
	stop := make(chan struct{})
	var wg sync.WaitGroup
	end := sync.OnceFunc(func() { close(stop); wg.Wait() })
	t.Cleanup(end) // on every way out: a failed call ends the test at once
	for range 3 {
		wg.Go(func() {
			for {
				select {
				case <-stop:
					return
				default:
					local(s, "POST", "/v1/messages/find", `{"name":"b","session":"older","status":"unread"}`)
				}
			}
		})
	}
	for i := range 40 {
		callAs(t, s, "send", "older", 403)
		if w := deliverAt(s, "s-b", "prompt", ""); w.Code != 200 || strings.Count(w.Body.String(), "was refused at") != 1 {
			t.Errorf("round %d: %d %s", i, w.Code, w.Body)
			break
		}
	}
	end()
	told(t, s, "s-b", "prompt")
	callAs(t, s, "find", "older", 403)
	if d := told(t, s, "s-b", "prompt"); strings.Count(d.Text, "was refused at") != 1 {
		t.Fatalf("%q", d.Text)
	}
}

// No request carries the line the service keeps room for.
func TestDeliverTakesNoKeep(t *testing.T) {
	s, _ := wakeWorld(t)
	for _, k := range []string{"keep", "Keep"} {
		if w := local(s, "POST", "/v1/messages/deliver", `{"name":"b","session":"s-b","point":"prompt","`+k+`":"x"}`); w.Code != 400 {
			t.Fatalf("%s: %d %s", k, w.Code, w.Body)
		}
	}
}

// onLog runs do once, when the service logs msg: an event of another
// session inside a handler, after the store's commit.
type onLog struct {
	slog.Handler
	msg string
	do  func()
}

func (h *onLog) Enabled(context.Context, slog.Level) bool { return true }

func (h *onLog) Handle(_ context.Context, r slog.Record) error {
	if do := h.do; do != nil && r.Message == h.msg {
		h.do = nil
		do()
	}
	return nil
}

// An entry made for the new holder while the handler of another session's
// take-over, release or successful send still runs stays, and is told.
func TestRefusedCallOfTheNewHolderStays(t *testing.T) {
	const take = `{"key":"k-b","session":"s-c","take_over":true}`
	for _, c := range []struct{ label, msg, path, body string }{
		{"the take-over itself", "name claimed", "/v1/names/b/claim", take},
		{"the former holder's release", "name released", "/v1/names/b/release", `{"key":"k-b","session":"s-b"}`},
		{"the former holder's send", "message sent", "/v1/messages", `{"name":"b","session":"s-b","to":["a"],"subject":"s","text":"t","idempotency_key":"k"}`},
	} {
		t.Run(c.label, func(t *testing.T) {
			s, _ := wakeWorld(t)
			ran := false
			s.log = slog.New(&onLog{Handler: s.log.Handler(), msg: c.msg, do: func() {
				if ran = true; c.msg != "name claimed" {
					if w := local(s, "POST", "/v1/names/b/claim", take); w.Code != 200 {
						t.Errorf("claim: %d %s", w.Code, w.Body)
					}
				}
				callAs(t, s, "find", "older", 403)
			}})
			if w := local(s, "POST", c.path, c.body); w.Code != 200 || !ran {
				t.Fatalf("%d %s, ran %v", w.Code, w.Body, ran)
			}
			if d := told(t, s, "s-c", "prompt"); !strings.HasPrefix(d.Text, refusedLine("find")) {
				t.Fatalf("the new holder was not told: %q", d.Text)
			}
		})
	}
}

// The same for a former holder's find that succeeds late. Its handler logs
// nothing to run the take-over at, so the store alone is set back to the
// former holder, past the route: the find then ends as a late one does, as
// a success of s-b with the entry already naming s-c.
func TestRefusedCallLateLocalFind(t *testing.T) {
	s, db := wakeWorld(t)
	claim := func(session string) {
		t.Helper()
		if _, err := db.Claim("b", "k-b", session, true); err != nil {
			t.Fatal(err)
		}
	}
	claim("s-c")
	callAs(t, s, "find", "older", 403)
	claim("s-b")
	callAs(t, s, "find", "s-b", 200)
	claim("s-c")
	if d := told(t, s, "s-c", "prompt"); !strings.HasPrefix(d.Text, refusedLine("find")) {
		t.Fatalf("the new holder was not told: %q", d.Text)
	}
}

// Two deliveries of the holder at once: the line comes once over both
// answers together.
func TestRefusedCallOnceOverTwoDeliveries(t *testing.T) {
	s, _ := wakeWorld(t)
	for i := range 50 {
		callAs(t, s, "send", "older", 403)
		texts := make([]string, 2)
		var wg sync.WaitGroup
		for j := range texts {
			wg.Go(func() { texts[j] = deliverAt(s, "s-b", "prompt", "").Body.String() })
		}
		wg.Wait()
		if n := strings.Count(texts[0]+texts[1], "was refused at"); n != 1 {
			t.Fatalf("round %d: said %d times: %q", i, n, texts)
		}
	}
}

// A hook that is gone does not use up the line, which is said once.
func TestRefusedCallNotToldToAHookThatIsGone(t *testing.T) {
	s, _ := wakeWorld(t)
	callAs(t, s, "send", "older", 403)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	r := httptest.NewRequest("POST", "/v1/messages/deliver", strings.NewReader(`{"name":"b","session":"s-b","point":"prompt"}`)).WithContext(ctx)
	r.Header.Set("Content-Type", "application/json")
	s.LocalHandler().ServeHTTP(httptest.NewRecorder(), r)
	if d := told(t, s, "s-b", "prompt"); !strings.Contains(d.Text, refusedLine("send")) {
		t.Fatalf("%q", d.Text)
	}
}
