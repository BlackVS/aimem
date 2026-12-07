package server

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"aimem/internal/msgstore"
)

// wakeWorld is a service with two claimed names, a and b, and its store.
func wakeWorld(t *testing.T) (*Server, *msgstore.Store) {
	t.Helper()
	s, _ := testServer(t)
	db, ok := s.messages(httptest.NewRecorder())
	if !ok {
		t.Fatal("no messages store")
	}
	for _, n := range []string{"a", "b"} {
		if _, err := db.Register(msgstore.NewName{Name: n, Client: "claude-code", Role: "r", KeyDigest: msgstore.Digest("k-" + n)}, "op", "box"); err != nil {
			t.Fatal(err)
		}
		if _, err := db.Claim(n, "k-"+n, "s-"+n, false); err != nil {
			t.Fatal(err)
		}
	}
	return s, db
}

// local runs one request on the socket's handler.
func local(s *Server, method, path, body string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	w := httptest.NewRecorder()
	s.LocalHandler().ServeHTTP(w, r)
	return w
}

// waitAsync starts b's wait and gives its answer when it ends.
func waitAsync(s *Server, session string, seconds int) <-chan *httptest.ResponseRecorder {
	done := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		done <- local(s, "POST", "/v1/messages/wait", `{"name":"b","session":"`+session+`","wait_seconds":`+strconv.Itoa(seconds)+`}`)
	}()
	return done
}

// answered is the open wait's answer within d, or nil.
func answered(done <-chan *httptest.ResponseRecorder, d time.Duration) *httptest.ResponseRecorder {
	select {
	case w := <-done:
		return w
	case <-time.After(d):
		return nil
	}
}

func ask2b(t *testing.T, s *Server, subject string) {
	t.Helper()
	w := local(s, "POST", "/v1/messages", `{"name":"a","session":"s-a","to":["b"],"subject":"`+subject+`","text":"secret text","reply_required":true,"idempotency_key":"`+subject+`"}`)
	if w.Code != 200 {
		t.Fatalf("send: %d %s", w.Code, w.Body)
	}
}

// parked waits until n waits are open between two checks, so a test acts
// on an open wait rather than after a guessed delay.
func parked(t *testing.T, s *Server, n int32) {
	t.Helper()
	// The deadline is read before each look, so the look after it has
	// passed still counts: a pause of the test never ends it unlooked.
	for end := time.Now().Add(time.Minute); ; time.Sleep(5 * time.Millisecond) {
		expired := !time.Now().Before(end)
		if s.waits.parked.Load() == n {
			return
		}
		if expired {
			break
		}
	}
	t.Fatalf("%d waits open, want %d", s.waits.parked.Load(), n)
}

// noRecheck makes an open wait look again only on a signal, so a test
// shows the signal works.
func noRecheck(t *testing.T) {
	old := waitRecheck
	waitRecheck = time.Hour
	t.Cleanup(func() { waitRecheck = old })
}

// TestWaitAnswers: the whole body is {"waits":true} or {"waits":false},
// and nothing of the message is in it.
func TestWaitAnswers(t *testing.T) {
	s, db := wakeWorld(t)
	ask2b(t, s, "early")
	// Waking off: the request stays open to its time, then answers false.
	start := time.Now()
	if w := local(s, "POST", "/v1/messages/wait", `{"name":"b","session":"s-b","wait_seconds":1}`); w.Code != 200 || w.Body.String() != "{\"waits\":false}\n" || time.Since(start) < time.Second {
		t.Fatalf("waking off: %d %q after %v", w.Code, w.Body, time.Since(start))
	}
	if rs, _ := db.Wakes("b"); len(rs) != 0 {
		t.Fatalf("recorded while off: %v", rs)
	}
	db.SetWake("b", true, "op")
	ask2b(t, s, "the subject")
	w := local(s, "POST", "/v1/messages/wait", `{"name":"b","session":"s-b","wait_seconds":1}`)
	if w.Code != 200 || w.Body.String() != "{\"waits\":true}\n" {
		t.Fatalf("something waits: %d %q", w.Code, w.Body)
	}
	for _, bad := range []string{`{"name":"b","session":"s-b","wait_seconds":0}`, `{"name":"b","session":"s-b","wait_seconds":601}`, `{"name":"b","session":"s-b"}`} {
		if w := local(s, "POST", "/v1/messages/wait", bad); w.Code != 400 || !strings.Contains(w.Body.String(), "wait_seconds is from 1 to 600") {
			t.Fatalf("%s: %d %s", bad, w.Code, w.Body)
		}
	}
}

// TestWaitRefusedAsDeliver: a session that does not hold the name gets
// deliver's refusal, whether something waits or not.
func TestWaitRefusedAsDeliver(t *testing.T) {
	s, db := wakeWorld(t)
	db.SetWake("b", true, "op")
	for _, waiting := range []bool{false, true} {
		if waiting {
			ask2b(t, s, "q")
		}
		for _, session := range []string{"s-a", "nobody"} {
			wt := local(s, "POST", "/v1/messages/wait", `{"name":"b","session":"`+session+`","wait_seconds":1}`)
			dl := local(s, "POST", "/v1/messages/deliver", `{"name":"b","session":"`+session+`","point":"prompt"}`)
			if wt.Code != dl.Code || wt.Code == 200 || wt.Body.String() != dl.Body.String() {
				t.Fatalf("waiting %v, session %s: wait %d %s, deliver %d %s", waiting, session, wt.Code, wt.Body, dl.Code, dl.Body)
			}
		}
	}
	if rs, _ := db.Wakes("b"); len(rs) != 0 {
		t.Fatalf("a refused wait recorded %v", rs)
	}
}

// TestWaitWhileOpen: the open request answers on a signal: a message that
// arrives, waking turned on, the claim taken over, the service stopping;
// waking turned off does not end it early.
func TestWaitWhileOpen(t *testing.T) {
	noRecheck(t)
	t.Run("a message arrives", func(t *testing.T) {
		s, db := wakeWorld(t)
		db.SetWake("b", true, "op")
		done := waitAsync(s, "s-b", 60)
		parked(t, s, 1)
		ask2b(t, s, "q")
		if w := answered(done, time.Minute); w == nil || w.Body.String() != "{\"waits\":true}\n" {
			t.Fatalf("after the send: %v", w)
		}
	})
	t.Run("waking turned off: stays open, false at its time", func(t *testing.T) {
		s, db := wakeWorld(t)
		db.SetWake("b", true, "op")
		// The wait outlasts a slow runner's pause before the off and
		// the send; it must still end only at its time.
		start := time.Now()
		done := waitAsync(s, "s-b", 35)
		parked(t, s, 1)
		if w := local(s, "POST", "/v1/names/b/wake/off", ""); w.Code != 200 {
			t.Fatalf("off: %d %s", w.Code, w.Body)
		}
		ask2b(t, s, "q")
		w := answered(done, time.Minute)
		if w == nil || w.Body.String() != "{\"waits\":false}\n" || time.Since(start) < 35*time.Second {
			t.Fatalf("after off: %v after %v", w, time.Since(start))
		}
		if rs, _ := db.Wakes("b"); len(rs) != 0 {
			t.Fatalf("recorded while off: %v", rs)
		}
	})
	t.Run("waking off: the claim lost and the stop still end it at once", func(t *testing.T) {
		s, _ := wakeWorld(t)
		done := waitAsync(s, "s-b", 600)
		parked(t, s, 1)
		if w := local(s, "POST", "/v1/names/b/claim", `{"key":"k-b","session":"s-new","take_over":true}`); w.Code != 200 {
			t.Fatalf("take-over: %d %s", w.Code, w.Body)
		}
		if w := answered(done, time.Minute); w == nil || w.Body.String() != "{\"waits\":false}\n" {
			t.Fatalf("after the take-over: %v", w)
		}
		done = waitAsync(s, "s-new", 600)
		parked(t, s, 1)
		s.waits.stop()
		if w := answered(done, time.Minute); w == nil || w.Body.String() != "{\"waits\":false}\n" {
			t.Fatalf("after the stop: %v", w)
		}
	})
	for _, c := range []struct{ name, method, path, body string }{
		{"disable", "PUT", "/v1/names/b/state", `{"state":"disabled"}`},
		{"reissue-key", "PUT", "/v1/names/b/key", `{"key_digest":"` + msgstore.Digest("k-new") + `"}`},
		{"revoke-key", "DELETE", "/v1/names/b/key", ""},
	} {
		t.Run("waking off: "+c.name+" ends it at once", func(t *testing.T) {
			s, _ := wakeWorld(t)
			done := waitAsync(s, "s-b", 600)
			parked(t, s, 1)
			if w := local(s, c.method, c.path, c.body); w.Code != 200 {
				t.Fatalf("%s: %d %s", c.name, w.Code, w.Body)
			}
			if w := answered(done, time.Minute); w == nil || w.Body.String() != "{\"waits\":false}\n" {
				t.Fatalf("after %s: %v", c.name, w)
			}
		})
	}
	t.Run("waking turned on in an open wait", func(t *testing.T) {
		s, db := wakeWorld(t)
		ask2b(t, s, "q")
		done := waitAsync(s, "s-b", 60)
		parked(t, s, 1)
		if w := asPerson(s, "POST", "/v1/names/b/wake/on", ""); w.Code != 200 {
			t.Fatalf("on: %d %s", w.Code, w.Body)
		}
		if w := answered(done, time.Minute); w == nil || w.Body.String() != "{\"waits\":true}\n" {
			t.Fatalf("after on: %v", w)
		}
		if rs, _ := db.Wakes("b"); len(rs) != 1 {
			t.Fatalf("records %v", rs)
		}
	})
	t.Run("the claim taken over", func(t *testing.T) {
		s, db := wakeWorld(t)
		db.SetWake("b", true, "op")
		done := waitAsync(s, "s-b", 600) // longer than the guard: its false must come from the take-over
		parked(t, s, 1)
		if w := local(s, "POST", "/v1/names/b/claim", `{"key":"k-b","session":"s-new","take_over":true}`); w.Code != 200 {
			t.Fatalf("take-over: %d %s", w.Code, w.Body)
		}
		if w := answered(done, time.Minute); w == nil || w.Body.String() != "{\"waits\":false}\n" {
			t.Fatalf("after the take-over: %v", w)
		}
		if w := local(s, "POST", "/v1/messages/wait", `{"name":"b","session":"s-b","wait_seconds":1}`); w.Code != http.StatusForbidden {
			t.Fatalf("the old session's next wait: %d %s", w.Code, w.Body)
		}
	})
	t.Run("the service stops", func(t *testing.T) {
		s, db := wakeWorld(t)
		db.SetWake("b", true, "op")
		done := waitAsync(s, "s-b", 600) // longer than the guard: its false must come from the stop
		parked(t, s, 1)
		s.waits.stop()
		if w := answered(done, time.Minute); w == nil || w.Body.String() != "{\"waits\":false}\n" {
			t.Fatalf("after the stop: %v", w)
		}
		if rs, _ := db.Wakes("b"); len(rs) != 0 {
			t.Fatalf("recorded at the stop: %v", rs)
		}
	})
	t.Run("two waits open for one name", func(t *testing.T) {
		s, db := wakeWorld(t)
		db.SetWake("b", true, "op")
		// The send must come while both are open: 35 s outlasts a slow
		// runner's pause; the wait that does not wake ends at its time.
		one, two := waitAsync(s, "s-b", 35), waitAsync(s, "s-b", 35)
		parked(t, s, 2)
		ask2b(t, s, "q")
		a, b := answered(one, time.Minute), answered(two, time.Minute)
		if a == nil || b == nil {
			t.Fatal("a wait did not end")
		}
		trues := strings.Count(a.Body.String()+b.Body.String(), `"waits":true`)
		if rs, _ := db.Wakes("b"); trues != 1 || len(rs) != 1 {
			t.Fatalf("%d true answers, records %v", trues, rs)
		}
	})
	t.Run("a release lets a held message wake", func(t *testing.T) {
		s, db := wakeWorld(t)
		db.SetWake("b", true, "op")
		var held bool
		for i := 0; i < 20 && !held; i++ {
			body := `{"name":"a","session":"s-a","to":["b"],"subject":"q","text":"t","reply_required":true,"idempotency_key":"h` + strconv.Itoa(i) + `"}`
			if i > 0 {
				body = strings.Replace(body, `"to"`, `"conversation":"local:c1","to"`, 1)
			}
			held = local(s, "POST", "/v1/messages", body).Code == http.StatusConflict
		}
		if !held {
			t.Fatal("the conversation was not held")
		}
		done := waitAsync(s, "s-b", 60)
		parked(t, s, 1)
		if rs, _ := db.Wakes("b"); len(rs) != 0 {
			t.Fatalf("recorded while held: %v", rs)
		}
		if w := asPerson(s, "POST", "/v1/conversations/c1/release", ""); w.Code != 200 {
			t.Fatalf("release: %d %s", w.Code, w.Body)
		}
		if w := answered(done, time.Minute); w == nil || w.Body.String() != "{\"waits\":true}\n" {
			t.Fatalf("after the release: %v", w)
		}
	})
}

// asPerson runs one request as a person on a terminal, through the guard.
func asPerson(s *Server, method, path, body string) *httptest.ResponseRecorder {
	conn, other := net.Pipe()
	defer conn.Close()
	defer other.Close()
	old := callerProcs
	callerProcs = fakeProcs{peer: 10, procs: person()}
	defer func() { callerProcs = old }()
	r := httptest.NewRequest(method, path, strings.NewReader(body)).WithContext(withConn(context.Background(), conn))
	w := httptest.NewRecorder()
	s.LocalHandler().ServeHTTP(w, r)
	return w
}

// TestWakeCommandsByCaller: on and bound go through the guard of rule W4;
// off and the list are open to a session, and off keeps who did it.
func TestWakeCommandsByCaller(t *testing.T) {
	s, db := wakeWorld(t)
	conn, other := net.Pipe()
	defer conn.Close()
	defer other.Close()
	agent := fakeProcs{peer: 10, procs: with(person(), 9, func(p *proc) { p.names = []string{"claude"} })}
	call := func(src procReader, method, path, body string) *httptest.ResponseRecorder {
		t.Helper()
		old := callerProcs
		callerProcs = src
		defer func() { callerProcs = old }()
		r := httptest.NewRequest(method, path, strings.NewReader(body)).WithContext(withConn(context.Background(), conn))
		w := httptest.NewRecorder()
		s.LocalHandler().ServeHTTP(w, r)
		return w
	}
	person := fakeProcs{peer: 10, procs: person()}
	for _, c := range []struct{ method, path, body, action, command string }{
		{"POST", "/v1/names/b/wake/on", "", "turning waking on for a name", "`aimem names wake on b`"},
		{"PUT", "/v1/names/b/wake/bound", `{"per_hour":5}`, "changing a name's bound of wakes", "`aimem names wake bound b N`"},
	} {
		w := call(agent, c.method, c.path, c.body)
		if w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), "refused: "+c.action+" is the operator's command, and this request comes from an agent's session (process 10 runs under claude (process 9))") || !strings.Contains(w.Body.String(), c.command+"; do not look for another way") {
			t.Fatalf("%s from a session: %d %s", c.path, w.Code, w.Body)
		}
		if w := call(person, c.method, c.path, c.body); w.Code != 200 {
			t.Fatalf("%s from a person: %d %s", c.path, w.Code, w.Body)
		}
	}
	ws, _ := db.WakeSettings("b")
	if !ws[0].On || ws[0].PerHour != 5 || ws[0].UpdatedBy != localOwner() {
		t.Fatalf("after the person's commands: %+v", ws[0])
	}
	if w := call(agent, "POST", "/v1/names/b/wake/off", ""); w.Code != 200 {
		t.Fatalf("off from a session: %d %s", w.Code, w.Body)
	}
	ws, _ = db.WakeSettings("b")
	if ws[0].On || ws[0].UpdatedBy != localOwner()+", an agent's session (process 10 runs under claude (process 9))" {
		t.Fatalf("after a session's off: %+v", ws[0])
	}
	if w := call(agent, "GET", "/v1/wakes", ""); w.Code != 200 || !strings.Contains(w.Body.String(), `"settings"`) {
		t.Fatalf("the list from a session: %d %s", w.Code, w.Body)
	}
	if w := call(person, "POST", "/v1/names/nobody/wake/on", ""); w.Code != http.StatusNotFound {
		t.Fatalf("an unknown name: %d %s", w.Code, w.Body)
	}
}

// TestWakesListHasNoText: the list names the messages by address only.
func TestWakesListHasNoText(t *testing.T) {
	s, db := wakeWorld(t)
	db.SetWake("b", true, "op")
	ask2b(t, s, "the subject")
	local(s, "POST", "/v1/messages/wait", `{"name":"b","session":"s-b","wait_seconds":1}`)
	w := local(s, "GET", "/v1/wakes?name=b", "")
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"message":"local:c1#1"`) || strings.Contains(w.Body.String(), "subject") || strings.Contains(w.Body.String(), "secret text") {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
}
