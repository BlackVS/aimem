package msgstore

import (
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// Versions up to 0.28.0 held a conversation at the depth of a chain of
// replies. This version has no such bound, and ends such a hold when it
// opens the store. Each row runs on the local store and on the hub's.

// chainStore is a store of either registry with the names a and b in one
// conversation, its root, how to open it again and how either name sends.
type chainStore struct {
	*Store
	root string
	open func(root string) (*Store, error)
	send func(s *Store, from string, req SendRequest) (Message, error)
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
	return chainStore{s, root, Open, trySend}
}

func onBothStores(t *testing.T, f func(t *testing.T, c chainStore)) {
	t.Run("local", func(t *testing.T) { f(t, localChain(t)) })
	t.Run("hub", func(t *testing.T) {
		s, root, h := hubPair(t)
		f(t, chainStore{s, root, OpenHub, func(s *Store, from string, req SendRequest) (Message, error) {
			req.IdempotencyKey = from + "-" + req.Subject
			return s.HubSend(from, "hs-"+from, h[from], hubOwner, req)
		}})
	})
}

func (c chainStore) conv() string { return c.reg.Conv(1) }

// holdAs holds the conversation as the version before did, with refused as
// the names whose sends were refused.
func (c chainStore) holdAs(t *testing.T, b Bound, key string, refused ...string) {
	t.Helper()
	if err := c.write(func(tx *sql.Tx) error { return c.hold(tx, c.now(), 1, b, key, refused[0]) }); err != nil {
		t.Fatal(err)
	}
	for _, n := range refused[1:] {
		_, err := c.send(c.Store, n, SendRequest{Conversation: c.conv(), To: []string{map[string]string{"a": "b", "b": "a"}[n]}, Subject: "while held", Text: "t"})
		mustRefuse(t, err, "on_hold")
	}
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

const chainEnded = `hold chain depth 20 by a released by "_service" at 1
conversation held to a expired
conversation held to b expired
`

func TestOpeningEndsAChainHold(t *testing.T) {
	onBothStores(t, func(t *testing.T, c chainStore) {
		c.holdAs(t, chainBound, "1", "a", "b")
		c.reopen(t)
		want := chainEnded + "conversation released to a accepted\nconversation released to b accepted"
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

func TestOpeningLeavesOtherHolds(t *testing.T) {
	onBothStores(t, func(t *testing.T, c chainStore) {
		if c.reopen(t); c.state(t) != "" {
			t.Fatalf("an opening with no hold wrote:\n%s", c.state(t))
		}
		c.holdAs(t, chainBound, "1", "a")
		if _, err := c.release(c.conv(), "operator", 0); err != nil {
			t.Fatal(err)
		}
		c.holdAs(t, boundNamed("pair per hour"), "a>b", "a", "b")
		before := c.state(t)
		if c.reopen(t); c.state(t) != before || !strings.Contains(before, `released by "operator" at 1`) || !strings.Contains(before, `hold pair per hour 40 by a released by "" at 0`) {
			t.Fatalf("before:\n%s\nafter the opening:\n%s", before, c.state(t))
		}
	})
}

func TestOpeningEndsAChainHoldOfNamesThatLeft(t *testing.T) {
	onBothStores(t, func(t *testing.T, c chainStore) {
		c.holdAs(t, chainBound, "1", "a")
		// The last admission of a name is what counts.
		if _, err := c.db.Exec(`INSERT INTO admissions(conv, name, action, from_seq, actor, at) VALUES(1,'a','removed',0,'b',?)`, c.now()); err != nil {
			t.Fatal(err)
		}
		if c.reopen(t); c.state(t)+"\n" != chainEnded {
			t.Fatalf("after the opening:\n%s", c.state(t))
		}
	})
}

// Every such hold ends at one opening, and one at a rate between them stays.
func TestOpeningEndsEveryChainHold(t *testing.T) {
	onBothStores(t, func(t *testing.T, c chainStore) {
		for i := range 2 {
			if _, err := c.send(c.Store, "a", SendRequest{To: []string{"b"}, Subject: fmt.Sprintf("another %d", i), Text: "t"}); err != nil {
				t.Fatal(err)
			}
		}
		for conv, b := range []Bound{chainBound, boundNamed("pair per hour"), chainBound} {
			if err := c.write(func(tx *sql.Tx) error { return c.hold(tx, c.now(), int64(conv+1), b, "k", "a") }); err != nil {
				t.Fatal(err)
			}
		}
		c.reopen(t)
		h := held(t, c.Store)
		if len(h) != 1 || h[0].Conversation != c.reg.Conv(2) || h[0].Bound != "pair per hour" || strings.Count(c.state(t), "conversation released to a") != 2 {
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
	c.holdAs(t, chainBound, "1", "a")
	if _, err := c.db.Exec(rollBack8 + `PRAGMA user_version = 7`); err != nil {
		t.Fatal(err)
	}
	if c.reopen(t); c.state(t) != chainEnded+"conversation released to a accepted" {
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
	onBothStores(t, func(t *testing.T, c chainStore) {
		c.holdAs(t, chainBound, "1", "a", "b")
		before := c.state(t)
		boom := errors.New("injected")
		c.fault = func(at string) error {
			if at == "chain hold" {
				return boom
			}
			return nil
		}
		if err := c.endChainHolds(); !errors.Is(err, boom) || c.state(t) != before {
			t.Fatalf("%v; after the interruption:\n%s", err, c.state(t))
		}
		if c.reopen(t); !strings.HasPrefix(c.state(t), chainEnded) {
			t.Fatalf("after the next opening:\n%s", c.state(t))
		}
	})
}

// Two processes that open the store at once: one ends the hold, and each
// refused name gets one notice.
func TestTwoOpenersEndAChainHoldOnce(t *testing.T) {
	onBothStores(t, func(t *testing.T, c chainStore) {
		c.holdAs(t, chainBound, "1", "a", "b")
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
		if got := c.state(t); got != chainEnded+"conversation released to a accepted\nconversation released to b accepted" {
			t.Fatalf("after eight openings:\n%s", got)
		}
	})
}

// The one that reads the hold before the other's commit and writes after it
// finds nothing left: the read inside the write decides.
func TestSecondOpenerReadsAgainUnderTheLock(t *testing.T) {
	onBothStores(t, func(t *testing.T, c chainStore) {
		c.holdAs(t, chainBound, "1", "a")
		if err := c.endChainHolds(); err != nil {
			t.Fatal(err)
		}
		after := c.state(t)
		if err := c.endChainHoldsNow(); err != nil || c.state(t) != after {
			t.Fatalf("%v; the second write:\n%s", err, c.state(t))
		}
	})
}

// A store that cannot be written at the opening still opens; the hold stays
// until an opening that can write.
func TestOpeningThatCannotWriteLeavesTheHold(t *testing.T) {
	onBothStores(t, func(t *testing.T, c chainStore) {
		c.holdAs(t, chainBound, "1", "a")
		if _, err := c.db.Exec(`CREATE TRIGGER no_write BEFORE UPDATE ON holds BEGIN SELECT RAISE(ABORT, 'no write'); END`); err != nil {
			t.Fatal(err)
		}
		before := c.state(t)
		if c.reopen(t); c.state(t) != before {
			t.Fatalf("after an opening that could not write:\n%s", c.state(t))
		}
		if _, err := c.db.Exec(`DROP TRIGGER no_write`); err != nil {
			t.Fatal(err)
		}
		if c.reopen(t); !strings.HasPrefix(c.state(t), chainEnded) {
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

// A fast exchange is held by a rate, made of replies or of new messages: two
// names in turn, the ninth message within a minute is the fifth from one to
// the other.
func TestAFastExchangeIsHeldByARate(t *testing.T) {
	for _, replies := range []bool{true, false} {
		t.Run(fmt.Sprintf("replies %v", replies), func(t *testing.T) {
			onBothStores(t, func(t *testing.T, c chainStore) {
				now := time.Now().Add(2 * time.Hour) // the first message is out of every window
				c.clock = func() time.Time { return now }
				c.unbounded = false
				for i := int64(1); i <= 9; i++ {
					from, to := "b", "a"
					if i%2 == 0 {
						from, to = to, from
					}
					req := SendRequest{Conversation: c.conv(), To: []string{to}, Subject: fmt.Sprintf("x%d", i), Text: "t"}
					if replies {
						req.To, req.ReplyTo = nil, i
					}
					_, err := c.send(c.Store, from, req)
					if i < 9 && err != nil {
						t.Fatalf("message %d: %v", i, err)
					}
					if i == 9 && !strings.Contains(mustRefuse(t, err, "on_hold"), "the bound pair per minute (4) was reached") {
						t.Fatal(err)
					}
				}
			})
		})
	}
}
