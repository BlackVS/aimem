package server

import (
	"errors"
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"

	"aimem/internal/msgstore"
)

// deliverAt asks b's delivery at point with mark, as b's session.
func deliverAt(s *Server, session, point, mark string) *httptest.ResponseRecorder {
	body := fmt.Sprintf(`{"name":"b","session":%q,"point":%q`, session, point)
	if mark != "" {
		body += fmt.Sprintf(`,"mark":%q`, mark)
	}
	return local(s, "POST", "/v1/messages/deliver", body+"}")
}

// waitOnce asks b's wait for one second, with the waiter's turn if any.
func waitOnce(s *Server, session, turn string) *httptest.ResponseRecorder {
	body := fmt.Sprintf(`{"name":"b","session":%q,"wait_seconds":1`, session)
	if turn != "" {
		body += fmt.Sprintf(`,"turn":%q`, turn)
	}
	return local(s, "POST", "/v1/messages/wait", body+"}")
}

const waitsTrue, waitsFalse = "{\"waits\":true}\n", "{\"waits\":false}\n"

// reasons is b's records' reasons, newest first.
func reasons(t *testing.T, db *msgstore.Store) []string {
	t.Helper()
	rs, err := db.Wakes("b")
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, r := range rs {
		out = append(out, r.Reason)
	}
	return out
}

// Criterion 2 at the service: a prompt's mark puts b's session in a turn,
// and more messages than the hourly bound meet it there: none is answered
// and none counts. The turn's end gives them; the next message, with the
// session idle, wakes it.
func TestWaitInATurnCountsNothing(t *testing.T) {
	// More messages than the flood control lets a send in a minute: the
	// bounds have their own tests.
	t.Cleanup(msgstore.LiftBoundsForTests())
	s, db := wakeWorld(t)
	db.SetWake("b", true, "op")
	if w := deliverAt(s, "s-b", "prompt", msgstore.MarkRunning); w.Code != 200 {
		t.Fatalf("prompt: %d %s", w.Code, w.Body)
	}
	for i := range msgstore.WakeBound + 1 {
		ask2b(t, s, fmt.Sprintf("q%d", i))
		if w := waitOnce(s, "s-b", ""); w.Code != 200 || w.Body.String() != waitsFalse {
			t.Fatalf("message %d in a turn: %d %s", i, w.Code, w.Body)
		}
	}
	rs := reasons(t, db)
	if len(rs) != msgstore.WakeBound+1 {
		t.Fatalf("records: %v", rs)
	}
	for _, r := range rs {
		if r != msgstore.WakeInTurn {
			t.Fatalf("records: %v", rs)
		}
	}
	// The end of the turn: a stop that gives them refuses the end, so the
	// turn goes on and nothing is marked; its continuation's end reaches
	// the service as the next waiter's idle.
	if w := deliverAt(s, "s-b", "stop", msgstore.MarkIdle); w.Code != 200 || !strings.Contains(w.Body.String(), `"refuse":true`) {
		t.Fatalf("stop: %d %s", w.Code, w.Body)
	}
	ask2b(t, s, "in the continuation")
	if w := waitOnce(s, "s-b", ""); w.Body.String() != waitsFalse {
		t.Fatalf("after the refused end, still in the turn: %s", w.Body)
	}
	if w := waitOnce(s, "s-b", msgstore.MarkIdle); w.Body.String() != waitsTrue {
		t.Fatalf("idle, the message of the continuation: %s", w.Body)
	}
	if rs := reasons(t, db); rs[0] != msgstore.WakeWoke {
		t.Fatalf("records: %v", rs)
	}
}

// Row 1 for Codex: a woken turn begins with a prompt point, so a message
// in it is not answered even when a wait is open.
func TestWaitInAWokenTurn(t *testing.T) {
	s, db := wakeWorld(t)
	db.SetWake("b", true, "op")
	ask2b(t, s, "wakes")
	if w := waitOnce(s, "s-b", msgstore.MarkIdle); w.Body.String() != waitsTrue {
		t.Fatalf("the wake: %s", w.Body)
	}
	if w := deliverAt(s, "s-b", "prompt", msgstore.MarkRunning); w.Code != 200 { // the woken turn's UserPromptSubmit
		t.Fatalf("prompt: %d %s", w.Code, w.Body)
	}
	ask2b(t, s, "in the woken turn")
	if w := waitOnce(s, "s-b", ""); w.Body.String() != waitsFalse {
		t.Fatalf("in the woken turn: %s", w.Body)
	}
	if rs := reasons(t, db); len(rs) != 2 || rs[0] != msgstore.WakeInTurn || rs[1] != msgstore.WakeWoke {
		t.Fatalf("records: %v", rs)
	}
}

// A turn whose end the service did not hear (an interrupted turn, a stop
// that failed) ends at the waiter's next asking that says idle; a waiter
// that says running keeps it.
func TestWaitTurnFromTheWaiter(t *testing.T) {
	s, db := wakeWorld(t)
	db.SetWake("b", true, "op")
	deliverAt(s, "s-b", "prompt", msgstore.MarkRunning)
	ask2b(t, s, "q")
	if w := waitOnce(s, "s-b", msgstore.MarkRunning); w.Body.String() != waitsFalse {
		t.Fatalf("running: %s", w.Body)
	}
	if w := waitOnce(s, "s-b", msgstore.MarkIdle); w.Body.String() != waitsTrue {
		t.Fatalf("idle: %s", w.Body)
	}
}

// A mark binds to the session that gave it: one from a session that does
// not hold the name is refused with its request, and the holder's turn is
// untouched; a new claim reads idle.
func TestWaitTurnPerSession(t *testing.T) {
	s, db := wakeWorld(t)
	db.SetWake("b", true, "op")
	if w := waitOnce(s, "s-other", msgstore.MarkRunning); w.Code != 403 {
		t.Fatalf("a session without the claim: %d %s", w.Code, w.Body)
	}
	if w := deliverAt(s, "s-other", "prompt", msgstore.MarkRunning); w.Code != 403 {
		t.Fatalf("a delivery without the claim: %d %s", w.Code, w.Body)
	}
	if len(s.turns.m) != 0 {
		t.Fatalf("a refused session left a mark: %v", s.turns.m)
	}
	ask2b(t, s, "q")
	if w := waitOnce(s, "s-b", ""); w.Body.String() != waitsTrue {
		t.Fatalf("the holder: %s", w.Body)
	}
}

// Only running, idle or nothing is a mark.
func TestWaitTurnRefusesOtherValues(t *testing.T) {
	s, _ := wakeWorld(t)
	for _, w := range []*httptest.ResponseRecorder{
		waitOnce(s, "s-b", "busy"),
		deliverAt(s, "s-b", "prompt", "busy"),
		local(s, "POST", "/v1/messages/wait", `{"name":"b","session":"s-b","wait_seconds":1,"turn":1}`),
	} {
		if w.Code != 400 {
			t.Fatalf("%d %s", w.Code, w.Body)
		}
	}
}

// The board holds only sessions in a turn: idle takes a session out, so it
// does not grow with every session the service has seen.
func TestTurnBoardHoldsOnlyTurns(t *testing.T) {
	var b turnBoard
	b.set("b", "s1", msgstore.MarkRunning)
	b.set("b", "s2", msgstore.MarkRunning)
	b.set("b", "s1", msgstore.MarkIdle)
	b.set("b", "s3", msgstore.MarkIdle)
	b.set("b", "s2", "")
	if b.running("b", "s1") || !b.running("b", "s2") || b.running("b", "s3") || len(b.m) != 1 {
		t.Fatalf("board: %v", b.m)
	}
}

// A session that loses the name leaves no mark: a new claim drops the old
// session's turn, so the board does not keep sessions that ended in a turn.
func TestWaitTurnDroppedAtANewClaim(t *testing.T) {
	s, db := wakeWorld(t)
	db.SetWake("b", true, "op")
	deliverAt(s, "s-b", "prompt", msgstore.MarkRunning)
	if !s.turns.running("b", "s-b") {
		t.Fatal("the prompt did not mark the turn")
	}
	if w := local(s, "POST", "/v1/names/b/claim", `{"key":"k-b","session":"s-new","take_over":true}`); w.Code != 200 {
		t.Fatalf("claim: %d %s", w.Code, w.Body)
	}
	if len(s.turns.m) != 0 {
		t.Fatalf("after the new claim: %v", s.turns.m)
	}
	ask2b(t, s, "q")
	if w := waitOnce(s, "s-new", ""); w.Body.String() != waitsTrue {
		t.Fatalf("the new session: %s", w.Body)
	}
}

// X2 of the first external review: a prompt's running is marked before its
// delivery reaches the store, so a wake check that starts once the request
// has reached the service reads it; Wake asks the board inside its own
// transaction.
func TestWaitTurnMarkedBeforeTheDelivery(t *testing.T) {
	s, db := wakeWorld(t)
	db.SetWake("b", true, "op")
	var during bool
	db.FaultForTests(func(at string) error {
		if at == "deliver" {
			during = s.turns.running("b", "s-b")
		}
		return nil
	})
	t.Cleanup(func() { db.FaultForTests(nil) })
	ask2b(t, s, "to deliver") // the delivery reaches its step only with something to give
	if w := deliverAt(s, "s-b", "prompt", msgstore.MarkRunning); w.Code != 200 {
		t.Fatalf("prompt: %d %s", w.Code, w.Body)
	}
	if !during {
		t.Fatal("the delivery ran before the prompt's running was marked")
	}
}

// Y1 and Y2 of the second external review: a prompt's delivery that fails
// in the store, or comes too late and is rolled back, keeps the running it
// marked, since the turn began at the prompt whatever the delivery did; only
// a delivery the store refuses for the session takes it back
// (TestWaitTurnPerSession).
func TestWaitTurnFailedDeliveryKeepsTheTurn(t *testing.T) {
	s, db := wakeWorld(t)
	db.SetWake("b", true, "op")
	ask2b(t, s, "to deliver") // a delivery reaches its step only with something to give
	db.FaultForTests(func(at string) error {
		if at == "deliver" {
			return errors.New("the store failed")
		}
		return nil
	})
	if w := deliverAt(s, "s-b", "prompt", msgstore.MarkRunning); w.Code == 200 {
		t.Fatalf("the failed delivery answered %d %s", w.Code, w.Body)
	}
	db.FaultForTests(nil)
	if !s.turns.running("b", "s-b") {
		t.Fatal("a failed delivery took back the turn its prompt began")
	}
	s.turns.set("b", "s-b", msgstore.MarkIdle)
	// Past its deadline the delivery is rolled back and answers empty.
	w := local(s, "POST", "/v1/messages/deliver", `{"name":"b","session":"s-b","point":"prompt","mark":"running","deadline":"2000-01-01T00:00:00Z"}`)
	if w.Code != 200 {
		t.Fatalf("the late delivery: %d %s", w.Code, w.Body)
	}
	if !s.turns.running("b", "s-b") {
		t.Fatal("a late delivery took back the turn its prompt began")
	}
	ask2b(t, s, "in the turn")
	if w := waitOnce(s, "s-b", ""); w.Body.String() != waitsFalse {
		t.Fatalf("in the turn after a late delivery: %s", w.Body)
	}
}

// Y3 of the second external review: every end of a claim drops the name's
// marks, so a later claim, by the same session or another, starts idle.
func TestWaitTurnDroppedWhereAClaimEnds(t *testing.T) {
	for _, c := range []struct{ name, method, path, body string }{
		{"the session's end", "POST", "/v1/names/b/release", `{"key":"k-b","session":"s-b"}`},
		{"a disable", "PUT", "/v1/names/b/state", `{"state":"disabled"}`},
		{"a key reissue", "PUT", "/v1/names/b/key", `{"key_digest":"` + msgstore.Digest("k-b2") + `"}`},
		{"a key revoke", "DELETE", "/v1/names/b/key", ``},
	} {
		t.Run(c.name, func(t *testing.T) {
			s, db := wakeWorld(t)
			db.SetWake("b", true, "op")
			deliverAt(s, "s-b", "prompt", msgstore.MarkRunning)
			if !s.turns.running("b", "s-b") {
				t.Fatal("the prompt did not mark the turn")
			}
			if w := local(s, c.method, c.path, c.body); w.Code != 200 {
				t.Fatalf("%s: %d %s", c.name, w.Code, w.Body)
			}
			if len(s.turns.m) != 0 {
				t.Fatalf("after %s: %v", c.name, s.turns.m)
			}
		})
	}
	// The session's end, then the same session takes the claim back at the
	// same generation: it starts idle and is woken.
	s, db := wakeWorld(t)
	db.SetWake("b", true, "op")
	deliverAt(s, "s-b", "prompt", msgstore.MarkRunning)
	local(s, "POST", "/v1/names/b/release", `{"key":"k-b","session":"s-b"}`)
	if w := local(s, "POST", "/v1/names/b/claim", `{"key":"k-b","session":"s-b"}`); w.Code != 200 {
		t.Fatalf("take-back: %d %s", w.Code, w.Body)
	}
	ask2b(t, s, "q")
	if w := waitOnce(s, "s-b", ""); w.Body.String() != waitsTrue {
		t.Fatalf("after the take-back: %s", w.Body)
	}
}

// Return 3: an enable of a name that is already active leaves its holder
// and its turn as they are; a message in that turn is not woken and
// spends nothing.
func TestWaitTurnKeptAtAnEnable(t *testing.T) {
	s, db := wakeWorld(t)
	db.SetWake("b", true, "op")
	deliverAt(s, "s-b", "prompt", msgstore.MarkRunning)
	if w := local(s, "PUT", "/v1/names/b/state", `{"state":"active"}`); w.Code != 200 {
		t.Fatalf("enable: %d %s", w.Code, w.Body)
	}
	if !s.turns.running("b", "s-b") {
		t.Fatal("an enable of an active name dropped its holder's turn")
	}
	ask2b(t, s, "in the turn")
	if w := waitOnce(s, "s-b", ""); w.Body.String() != waitsFalse {
		t.Fatalf("in the turn after an enable: %s", w.Body)
	}
	if rs := reasons(t, db); len(rs) != 1 || rs[0] != msgstore.WakeInTurn {
		t.Fatalf("an enable's turn recorded %v, want one in_turn and no woke", rs)
	}
	// A disable still drops the turn.
	if w := local(s, "PUT", "/v1/names/b/state", `{"state":"disabled"}`); w.Code != 200 {
		t.Fatalf("disable: %d %s", w.Code, w.Body)
	}
	if len(s.turns.m) != 0 {
		t.Fatalf("after a disable: %v", s.turns.m)
	}
}

// After a restart the board is empty; a prompt marks the turn, and the
// holder's repeat claim (a compaction's start claims again) keeps it.
func TestWaitTurnRepeatClaimAfterARestart(t *testing.T) {
	s, db := wakeWorld(t)
	db.SetWake("b", true, "op")
	s.turns.m = nil // a restarted service's board
	deliverAt(s, "s-b", "prompt", msgstore.MarkRunning)
	if w := local(s, "POST", "/v1/names/b/claim", `{"key":"k-b","session":"s-b"}`); w.Code != 200 {
		t.Fatalf("repeat claim: %d %s", w.Code, w.Body)
	}
	if !s.turns.running("b", "s-b") {
		t.Fatal("the holder's repeat claim dropped its turn")
	}
}

// X3 of the first external review: the same session claiming the name
// again after the operator disabled and enabled it is a new claim, so its
// old turn is gone; the same holder claiming again at the same generation
// keeps it.
func TestWaitTurnNewGenerationSameSession(t *testing.T) {
	s, db := wakeWorld(t)
	db.SetWake("b", true, "op")
	claim := func() {
		t.Helper()
		if w := local(s, "POST", "/v1/names/b/claim", `{"key":"k-b","session":"s-b"}`); w.Code != 200 {
			t.Fatalf("claim: %d %s", w.Code, w.Body)
		}
	}
	claim() // the board sees the claim's generation
	deliverAt(s, "s-b", "prompt", msgstore.MarkRunning)
	claim() // the same holder at the same generation
	if !s.turns.running("b", "s-b") {
		t.Fatal("an unchanged claim dropped the turn")
	}
	if _, err := db.SetState("b", "disabled"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.SetState("b", "active"); err != nil {
		t.Fatal(err)
	}
	claim()
	if s.turns.running("b", "s-b") {
		t.Fatal("the claim of a new generation kept the old turn")
	}
	ask2b(t, s, "q")
	if w := waitOnce(s, "s-b", ""); w.Body.String() != waitsTrue {
		t.Fatalf("the new claim, idle: %s", w.Body)
	}
}

// The local route refuses any given limit, 0 included, before anything is
// marked; a JSON null is no limit (return 1 of #504, B2).
func TestLocalDeliverRefusesLimit(t *testing.T) {
	s, _ := wakeWorld(t)
	ask2b(t, s, "limit-q")
	for _, l := range []string{"0", "9000"} {
		w := local(s, "POST", "/v1/messages/deliver", `{"name":"b","session":"s-b","point":"prompt","limit":`+l+`}`)
		if w.Code != 400 || !strings.Contains(w.Body.String(), "limit is given only to the hub's fetch") {
			t.Fatalf("limit %s: %d %s", l, w.Code, w.Body)
		}
	}
	w := local(s, "POST", "/v1/messages/deliver", `{"name":"b","session":"s-b","point":"prompt","limit":null}`)
	if w.Code != 200 || !strings.Contains(w.Body.String(), "limit-q") {
		t.Fatalf("limit null: %d %s", w.Code, w.Body)
	}
}
