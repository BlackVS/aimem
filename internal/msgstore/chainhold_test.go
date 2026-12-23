package msgstore

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// Versions up to 0.29.0 held a conversation at a bound: the depth of a chain
// of replies or a rate. This version holds none, and ends such a hold when it
// opens the store. Each row runs on the local store and on the hub's, with a
// hold at the depth and one at a rate.

// chainStore is a store of either registry with the names a and b in one
// conversation, its root, how to open it again and how either name sends.
type chainStore struct {
	*Store
	root string
	open func(root string) (*Store, error)
	send func(s *Store, from string, req SendRequest) (Message, error)
	// bound is the one the conversation was held at.
	bound Bound
}

func localChain(t *testing.T) chainStore {
	t.Helper()
	s, root := open(t)
	for _, n := range []string{"a", "b"} {
		register(t, s, n, "k-"+n)
		if _, err := s.Claim(n, "k-"+n, "s-"+n, false); err != nil {
			t.Fatal(err)
		}
	}
	send(t, s, "a", SendRequest{To: []string{"b"}, Subject: "first", Text: "t"})
	return chainStore{s, root, Open, trySend, chainBound}
}

func hubChain(t *testing.T) chainStore {
	t.Helper()
	s, root, h := hubPair(t)
	return chainStore{s, root, OpenHub, func(s *Store, from string, req SendRequest) (Message, error) {
		if req.IdempotencyKey == "" {
			req.IdempotencyKey = from + "-" + req.Subject
		}
		return s.HubSend(from, "hs-"+from, h[from], hubOwner, req)
	}, chainBound}
}

func onBothStores(t *testing.T, f func(t *testing.T, c chainStore)) {
	t.Run("local", func(t *testing.T) { f(t, localChain(t)) })
	t.Run("hub", func(t *testing.T) { f(t, hubChain(t)) })
}

// atBothBounds is onBothStores for each kind of hold an upgrade meets.
func atBothBounds(t *testing.T, f func(t *testing.T, c chainStore)) {
	onBothStores(t, f)
	for name, open := range map[string]func(*testing.T) chainStore{"local": localChain, "hub": hubChain} {
		t.Run(name+" at a rate", func(t *testing.T) {
			c := open(t)
			c.bound = boundNamed("pair per hour")
			f(t, c)
		})
	}
}

func (c chainStore) conv() string { return c.reg.Conv(1) }

// holdAs holds the conversation as the version before did, with refused as
// the names whose sends were refused.
func (c chainStore) holdAs(t *testing.T, refused ...string) {
	t.Helper()
	oldHold(t, c.Store, 1, c.bound, "a>b", refused...)
}

// reopen closes the store and opens it as the next start of a service does.
func (c *chainStore) reopen(t *testing.T) {
	t.Helper()
	c.Close()
	s, err := c.open(c.root)
	if err != nil {
		t.Fatal(err)
	}
	c.Store = s
	t.Cleanup(func() { s.Close() })
}

// state is every hold with its releaser, and every notice of the service
// with each recipient's status.
func (c chainStore) state(t *testing.T) string {
	t.Helper()
	var out []string
	for _, q := range []string{
		`SELECT 'hold ' || bound || ' ' || lim || ' by ' || by_name || ' released by "' || released_by || '" at ' || (released_at != '') FROM holds ORDER BY id`,
		`SELECT m.subject || ' to ' || r.name || ' ' || r.status FROM messages m JOIN recipients r ON r.conv = m.conv AND r.seq = m.seq WHERE m.sender = '_service' ORDER BY m.conv, m.seq, r.name`,
	} {
		rows, err := c.db.Query(q)
		if err != nil {
			t.Fatal(err)
		}
		for rows.Next() {
			var l string
			if err := rows.Scan(&l); err != nil {
				t.Fatal(err)
			}
			out = append(out, l)
		}
		rows.Close()
	}
	return strings.Join(out, "\n")
}

var chainBound = Bound{Name: "chain depth", Kind: "chain", Limit: 20}

func (c chainStore) ended() string {
	return fmt.Sprintf("hold %s %d by a released by \"_service\" at 1\nconversation held to a expired\nconversation held to b expired\n", c.bound.Name, c.bound.Limit)
}

func TestOpeningEndsAChainHold(t *testing.T) {
	atBothBounds(t, func(t *testing.T, c chainStore) {
		c.holdAs(t, "a", "b")
		c.reopen(t)
		want := c.ended() + "conversation released to a accepted\nconversation released to b accepted"
		if got := c.state(t); got != want {
			t.Fatalf("after the opening:\n%s\nwant:\n%s", got, want)
		}
		if count(t, c.Store, "count_starts") != 0 {
			t.Fatal("a rate's count starts again")
		}
		if _, err := c.send(c.Store, "a", SendRequest{Conversation: c.conv(), To: []string{"b"}, Subject: "goes on", Text: "t"}); err != nil {
			t.Fatal(err)
		}
		c.reopen(t)
		if got := c.state(t); got != want {
			t.Fatalf("after a second opening:\n%s", got)
		}
	})
}

func TestOpeningLeavesReleasedHolds(t *testing.T) {
	atBothBounds(t, func(t *testing.T, c chainStore) {
		if c.reopen(t); c.state(t) != "" {
			t.Fatalf("an opening with no hold wrote:\n%s", c.state(t))
		}
		c.holdAs(t, "a")
		if _, err := c.release(c.conv(), "operator", 0); err != nil {
			t.Fatal(err)
		}
		before := c.state(t)
		if c.reopen(t); c.state(t) != before || !strings.Contains(before, `released by "operator" at 1`) {
			t.Fatalf("before:\n%s\nafter the opening:\n%s", before, c.state(t))
		}
	})
}

func TestOpeningEndsAChainHoldOfNamesThatLeft(t *testing.T) {
	atBothBounds(t, func(t *testing.T, c chainStore) {
		c.holdAs(t, "a")
		// The last admission of a name is what counts.
		if _, err := c.db.Exec(`INSERT INTO admissions(conv, name, action, from_seq, actor, at) VALUES(1,'a','removed',0,'b',?)`, c.now()); err != nil {
			t.Fatal(err)
		}
		if c.reopen(t); c.state(t)+"\n" != c.ended() {
			t.Fatalf("after the opening:\n%s", c.state(t))
		}
	})
}

// Every hold ends at one opening, whatever its bound.
func TestOpeningEndsEveryChainHold(t *testing.T) {
	onBothStores(t, func(t *testing.T, c chainStore) {
		for i := range 2 {
			if _, err := c.send(c.Store, "a", SendRequest{To: []string{"b"}, Subject: fmt.Sprintf("another %d", i), Text: "t"}); err != nil {
				t.Fatal(err)
			}
		}
		for conv, b := range []Bound{chainBound, boundNamed("pair per hour"), chainBound} {
			oldHold(t, c.Store, int64(conv+1), b, "k", "a")
		}
		c.reopen(t)
		if h := held(t, c.Store); len(h) != 0 || strings.Count(c.state(t), "conversation released to a") != 3 {
			t.Fatalf("held: %+v\n%s", h, c.state(t))
		}
	})
}

// The upgrade can come from any version since the bound: a store of schema 7
// kept no list of refused names, and the one that reached the bound is told.
// A hub's store began at schema 9, which has the list.
// With waking on, that notice wakes its idle session once.
func TestOpeningEndsAChainHoldOfAnOlderSchema(t *testing.T) {
	c := localChain(t)
	wakeOn(t, c.Store, "a", 0)
	wakeOn(t, c.Store, "b", 0)
	c.holdAs(t, "a")
	if _, err := c.db.Exec(rollBack8 + `PRAGMA user_version = 7`); err != nil {
		t.Fatal(err)
	}
	if c.reopen(t); c.state(t) != c.ended()+"conversation released to a accepted" {
		t.Fatalf("after the opening:\n%s", c.state(t))
	}
	if a, b := woken(t, c.Store, "a"), woken(t, c.Store, "b"); a != WakeYes || b != WakeNothing {
		t.Fatalf("a: %v, b: %v", a, b)
	}
	if a := woken(t, c.Store, "a"); a != WakeNothing {
		t.Fatalf("a second wake: %v", a)
	}
}

// An interruption before the commit leaves every hold whole, and the next
// opening ends them all.
func TestInterruptedEndOfAChainHold(t *testing.T) {
	atBothBounds(t, func(t *testing.T, c chainStore) {
		c.holdAs(t, "a", "b")
		before := c.state(t)
		boom := errors.New("injected")
		c.fault = func(at string) error {
			if at == "end hold" {
				return boom
			}
			return nil
		}
		if err := c.endHolds(); !errors.Is(err, boom) || c.state(t) != before {
			t.Fatalf("%v; after the interruption:\n%s", err, c.state(t))
		}
		if c.reopen(t); !strings.HasPrefix(c.state(t), c.ended()) {
			t.Fatalf("after the next opening:\n%s", c.state(t))
		}
	})
}

// Two processes that open the store at once: one ends the hold, and each
// refused name gets one notice.
func TestTwoOpenersEndAChainHoldOnce(t *testing.T) {
	atBothBounds(t, func(t *testing.T, c chainStore) {
		c.holdAs(t, "a", "b")
		c.Close()
		var wg sync.WaitGroup
		start := make(chan struct{})
		stores, errs := make([]*Store, 8), make([]error, 8)
		for i := range stores {
			wg.Add(1)
			go func() { defer wg.Done(); <-start; stores[i], errs[i] = c.open(c.root) }()
		}
		close(start)
		wg.Wait()
		for i, s := range stores {
			if errs[i] != nil {
				t.Fatal(errs[i])
			}
			c.Store = s
			t.Cleanup(func() { s.Close() })
		}
		if got := c.state(t); got != c.ended()+"conversation released to a accepted\nconversation released to b accepted" {
			t.Fatalf("after eight openings:\n%s", got)
		}
	})
}

// The one that reads the hold before the other's commit and writes after it
// finds nothing left: the read inside the write decides.
func TestSecondOpenerReadsAgainUnderTheLock(t *testing.T) {
	atBothBounds(t, func(t *testing.T, c chainStore) {
		c.holdAs(t, "a")
		if err := c.endHolds(); err != nil {
			t.Fatal(err)
		}
		after := c.state(t)
		if err := c.endHoldsNow(); err != nil || c.state(t) != after {
			t.Fatalf("%v; the second write:\n%s", err, c.state(t))
		}
	})
}

// A store that cannot be written at the opening still opens; the hold stays
// until an opening that can write, and stops no send meanwhile.
func TestOpeningThatCannotWriteLeavesTheHold(t *testing.T) {
	atBothBounds(t, func(t *testing.T, c chainStore) {
		c.holdAs(t, "a")
		if _, err := c.db.Exec(`CREATE TRIGGER no_write BEFORE UPDATE ON holds BEGIN SELECT RAISE(ABORT, 'no write'); END`); err != nil {
			t.Fatal(err)
		}
		before := c.state(t)
		if c.reopen(t); c.state(t) != before {
			t.Fatalf("after an opening that could not write:\n%s", c.state(t))
		}
		for _, n := range []string{"a", "b"} {
			if _, err := c.send(c.Store, n, SendRequest{Conversation: c.conv(), To: []string{"all"}, Subject: "beside a hold", Text: "t"}); err != nil {
				t.Fatalf("%s: %v", n, err)
			}
		}
		if _, err := c.db.Exec(`DROP TRIGGER no_write`); err != nil {
			t.Fatal(err)
		}
		if c.reopen(t); !strings.HasPrefix(c.state(t), c.ended()) {
			t.Fatalf("after the next opening:\n%s", c.state(t))
		}
	})
}

// A chain of replies is stored whatever its length, and each is delivered;
// the clock keeps every rate below its bound.
func TestALongChainOfRepliesIsNotHeld(t *testing.T) {
	onBothStores(t, func(t *testing.T, c chainStore) {
		now := time.Now()
		c.clock = func() time.Time { return now }
		c.unbounded = false
		for i := int64(1); i <= 45; i++ {
			now = now.Add(2 * time.Minute)
			from := []string{"a", "b"}[i%2]
			m, err := c.send(c.Store, from, SendRequest{Conversation: c.conv(), ReplyTo: i, Subject: fmt.Sprintf("r%d", i), Text: "t"})
			if err != nil || m.Seq != i+1 || !slices.ContainsFunc(m.Recipients, func(r Recipient) bool { return r.Status == "accepted" }) {
				t.Fatalf("reply %d: %v %+v", i, err, m)
			}
		}
		if h := held(t, c.Store); len(h) != 0 {
			t.Fatalf("held: %+v", h)
		}
	})
}
