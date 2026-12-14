package msgstore

import (
	"slices"
	"strings"
	"testing"
	"time"
)

// woken is the check of b's waiter in a test.
func woken(t *testing.T, s *Store, name string) WakeAnswer {
	t.Helper()
	a, err := s.Wake(name, "s-"+name, func() bool { return false })
	if err != nil {
		t.Fatalf("wake check of %s: %v", name, err)
	}
	return a
}

func wakeOn(t *testing.T, s *Store, name string, perHour int) {
	t.Helper()
	if _, err := s.SetWake(name, true, "op"); err != nil {
		t.Fatal(err)
	}
	if perHour > 0 {
		if _, err := s.SetWakeBound(name, perHour, "op"); err != nil {
			t.Fatal(err)
		}
	}
}

// records is b's records as "<message> <reason>": woke, over, in_turn or
// off. A record's over agrees with its reason.
func records(t *testing.T, s *Store, name string) []string {
	t.Helper()
	rs, err := s.Wakes(name)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, r := range rs {
		if r.Over != (r.Reason == WakeOver) {
			t.Fatalf("record %+v: over and reason disagree", r)
		}
		out = append(out, r.Message+" "+r.Reason)
	}
	return out
}

func TestWakeTable(t *testing.T) {
	t.Run("off: no wake, a record that says so, once", func(t *testing.T) {
		s := world(t, "a", "b")
		m := ask(t, s, "a", "b", "q")
		for range 2 {
			if a := woken(t, s, "b"); a != WakeOff || !slices.Equal(records(t, s, "b"), []string{m.Address + " off"}) {
				t.Fatalf("%v %v", a, records(t, s, "b"))
			}
		}
		// Turned on, the same message wakes: an off record is not final,
		// and counts toward nothing.
		wakeOn(t, s, "b", 1)
		if a := woken(t, s, "b"); a != WakeYes || !slices.Equal(records(t, s, "b"), []string{m.Address + " woke"}) {
			t.Fatalf("%v %v", a, records(t, s, "b"))
		}
	})
	t.Run("on, nothing for the name", func(t *testing.T) {
		s := world(t, "a", "b")
		wakeOn(t, s, "b", 0)
		ask(t, s, "b", "a", "to a")
		if a := woken(t, s, "b"); a != WakeNothing {
			t.Fatal(a)
		}
	})
	t.Run("on, an ordinary message", func(t *testing.T) {
		s := world(t, "a", "b")
		wakeOn(t, s, "b", 0)
		send(t, s, "a", SendRequest{To: []string{"b"}, Subject: "fyi", Text: "t"})
		if a := woken(t, s, "b"); a != WakeNothing || len(records(t, s, "b")) != 0 {
			t.Fatal(a)
		}
	})
	t.Run("on, reply_required: one wake, once", func(t *testing.T) {
		s := world(t, "a", "b")
		wakeOn(t, s, "b", 0)
		m := ask(t, s, "a", "b", "q")
		if a := woken(t, s, "b"); a != WakeYes {
			t.Fatal(a)
		}
		if a := woken(t, s, "b"); a != WakeNothing {
			t.Fatalf("asked again: %v", a)
		}
		if r := records(t, s, "b"); len(r) != 1 || r[0] != MessageAddress(convNum(m), m.Seq)+" woke" {
			t.Fatal(r)
		}
	})
	t.Run("on, important", func(t *testing.T) {
		s := world(t, "a", "b")
		wakeOn(t, s, "b", 0)
		send(t, s, "a", SendRequest{To: []string{"b"}, Subject: "imp", Text: "t", Important: true})
		if a := woken(t, s, "b"); a != WakeYes || len(records(t, s, "b")) != 1 {
			t.Fatal(a)
		}
	})
	t.Run("already given at a delivery point", func(t *testing.T) {
		s := world(t, "a", "b")
		wakeOn(t, s, "b", 0)
		ask(t, s, "a", "b", "q")
		deliver(t, s, "b", PointPrompt)
		if a := woken(t, s, "b"); a != WakeNothing || len(records(t, s, "b")) != 0 {
			t.Fatal(a)
		}
	})
	t.Run("three at once: one wake, three records", func(t *testing.T) {
		s := world(t, "a", "b")
		wakeOn(t, s, "b", 2)
		for _, q := range []string{"q1", "q2", "q3"} {
			ask(t, s, "a", "b", q)
		}
		if a := woken(t, s, "b"); a != WakeYes || len(records(t, s, "b")) != 3 {
			t.Fatal(a, records(t, s, "b"))
		}
		// one wake counted of a bound of 2: the next still wakes
		ask(t, s, "a", "b", "q4")
		if a := woken(t, s, "b"); a != WakeYes {
			t.Fatalf("the second wake under a bound of 2: %v", a)
		}
	})
	t.Run("another session or no claim: refused as deliver refuses", func(t *testing.T) {
		s := world(t, "a", "b")
		wakeOn(t, s, "b", 0)
		ask(t, s, "a", "b", "q")
		for _, session := range []string{"s-a", "nobody", ""} {
			_, werr := s.Wake("b", session, func() bool { return false })
			_, derr := s.Deliver("b", session, DeliverRequest{Point: PointPrompt})
			if werr == nil || derr == nil || werr.Error() != derr.Error() {
				t.Fatalf("session %q: wake %v, deliver %v", session, werr, derr)
			}
		}
		if len(records(t, s, "b")) != 0 {
			t.Fatal("a refused check recorded")
		}
	})
	t.Run("the claim taken over: the old session is refused", func(t *testing.T) {
		s := world(t, "a", "b")
		wakeOn(t, s, "b", 0)
		if _, err := s.Claim("b", "k-b", "s-new", true); err != nil {
			t.Fatal(err)
		}
		ask(t, s, "a", "b", "q")
		if _, err := s.Wake("b", "s-b", func() bool { return false }); mustRefuse(t, err, "not_holder") == "" {
			t.Fatal("no reason")
		}
	})
}

// TestWakeBound: at the bound a message stays, recorded once as over the
// bound, and never wakes later; an hour on, a new message wakes.
func TestWakeBound(t *testing.T) {
	s, now := bounded(t, "a", "b")
	wakeOn(t, s, "b", 1)
	ask(t, s, "a", "b", "q1")
	if a := woken(t, s, "b"); a != WakeYes {
		t.Fatal(a)
	}
	*now = now.Add(time.Minute)
	ask(t, s, "a", "b", "q2")
	for range 2 {
		if a := woken(t, s, "b"); a != WakeNothing {
			t.Fatalf("at the bound: %v", a)
		}
	}
	if r := records(t, s, "b"); len(r) != 2 || !strings.HasSuffix(r[0], " over") || !strings.HasSuffix(r[1], " woke") {
		t.Fatal(r)
	}
	*now = now.Add(time.Hour)
	if a := woken(t, s, "b"); a != WakeNothing {
		t.Fatalf("the message that stayed woke later: %v", a)
	}
	ask(t, s, "a", "b", "q3")
	if a := woken(t, s, "b"); a != WakeYes {
		t.Fatalf("a new message an hour later: %v", a)
	}
	if r := records(t, s, "b"); len(r) != 3 {
		t.Fatal(r)
	}
}

// TestWakeHold: a held conversation wakes nobody and records nothing;
// after the release a message not given meanwhile wakes once.
func TestWakeHold(t *testing.T) {
	s, _ := bounded(t, "a", "b")
	wakeOn(t, s, "b", 0)
	m := ask(t, s, "a", "b", "q0")
	conv := ConversationAddress(convNum(m))
	var err error
	for i := 1; err == nil && i < 20; i++ {
		_, err = trySend(s, "a", SendRequest{Conversation: conv, To: []string{"b"}, Subject: "q" + string(rune('0'+i)), Text: "t", ReplyRequired: true})
	}
	mustRefuse(t, err, "on_hold")
	if a := woken(t, s, "b"); a != WakeNothing || len(records(t, s, "b")) != 0 {
		t.Fatalf("held: %v %v", a, records(t, s, "b"))
	}
	if _, err := s.Release(conv, "op"); err != nil {
		t.Fatal(err)
	}
	if a := woken(t, s, "b"); a != WakeYes {
		t.Fatalf("after the release: %v", a)
	}
	if a := woken(t, s, "b"); a != WakeNothing {
		t.Fatalf("a second time: %v", a)
	}
}

// TestWakeSettings: off and 20 by default; a bound outside 1 to 360 and an
// unknown name are refused; the setting keeps who changed it.
func TestWakeSettings(t *testing.T) {
	s := world(t, "a", "b")
	ws, err := s.WakeSettings("")
	if err != nil || len(ws) != 2 || ws[0].On || ws[0].PerHour != WakeBound {
		t.Fatal(ws, err)
	}
	for _, n := range []int{0, -1, WakeBoundMax + 1} {
		_, err := s.SetWakeBound("b", n, "op")
		mustRefuse(t, err, "invalid")
	}
	_, err = s.SetWake("nobody", true, "op")
	mustRefuse(t, err, "not_found")
	if w, err := s.SetWake("b", false, "who"); err != nil || w.On || w.UpdatedBy != "who" || w.PerHour != WakeBound {
		t.Fatal(w, err)
	}
}

// TestMigrationToVersion6: a version 5 file gets the two tables with
// waking off for every name, and a migration that did not commit (an
// interrupted run) leaves version 5, which the next open completes.
func TestMigrationToVersion6(t *testing.T) {
	s, root := open(t)
	register(t, s, "a", "k-a")
	if _, err := s.db.Exec(rollBack6 + `PRAGMA user_version = 5`); err != nil {
		t.Fatal(err)
	}
	// An interrupted run: the migration's transaction never commits.
	tx, err := s.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	if err := migrate6(tx); err != nil {
		t.Fatal(err)
	}
	tx.Rollback()
	var v int
	s.db.QueryRow("PRAGMA user_version").Scan(&v)
	var n int
	s.db.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE name IN ('wakes','wake_settings')`).Scan(&n)
	if v != 5 || n != 0 {
		t.Fatalf("after the interrupted run: version %d, %d tables", v, n)
	}
	s.Close()
	s, err = Open(root)
	if err != nil {
		t.Fatalf("open of a version 5 file: %v", err)
	}
	t.Cleanup(func() { s.Close() })
	s.db.QueryRow("PRAGMA user_version").Scan(&v)
	ws, err := s.WakeSettings("a")
	if v != schemaVersion || err != nil || len(ws) != 1 || ws[0].On {
		t.Fatalf("version %d, %v %v", v, ws, err)
	}
}
