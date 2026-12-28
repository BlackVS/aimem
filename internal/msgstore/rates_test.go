package msgstore

import (
	"database/sql"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

// rateStore is a store of either registry with the bounds on, a clock the
// test moves and the names a to d, each with its session.
type rateStore struct {
	*Store
	root string
	now  *time.Time
	open func(root string) (*Store, error)
	send func(s *Store, from string, req SendRequest) (Message, error)
}

func onBothRates(t *testing.T, f func(t *testing.T, c *rateStore)) {
	names := []string{"a", "b", "c", "d"}
	start := func(c *rateStore) *rateStore {
		at := time.Date(2026, 12, 22, 10, 0, 0, 0, time.UTC)
		c.now, c.unbounded = &at, false
		c.clock = func() time.Time { return at }
		return c
	}
	t.Run("local", func(t *testing.T) {
		s, root := open(t)
		for _, n := range names {
			register(t, s, n, "k-"+n)
			if _, err := s.Claim(n, "k-"+n, "s-"+n, false); err != nil {
				t.Fatal(err)
			}
		}
		f(t, start(&rateStore{Store: s, root: root, open: Open, send: trySend}))
	})
	t.Run("hub", func(t *testing.T) {
		s, root := openHub(t)
		h := claimHub(t, s, names...)
		f(t, start(&rateStore{Store: s, root: root, open: OpenHub, send: func(s *Store, from string, req SendRequest) (Message, error) {
			if req.IdempotencyKey == "" {
				req.IdempotencyKey = from + "-" + req.Subject
			}
			return s.HubSend(from, "hs-"+from, h[from], hubOwner, req)
		}}))
	})
}

func (c *rateStore) name(n string) string { return c.reg.Name(n) }

// try sends from one name to others: in the first conversation, or in a new
// one when conv is 0.
func (c *rateStore) try(from string, conv int64, subject string, to ...string) (Message, error) {
	req := SendRequest{To: to, Subject: subject, Text: "the text"}
	if conv != 0 {
		req.Conversation = c.reg.Conv(conv)
	}
	return c.send(c.Store, from, req)
}

func (c *rateStore) must(t *testing.T, from string, conv int64, subject string, to ...string) Message {
	t.Helper()
	m, err := c.try(from, conv, subject, to...)
	if err != nil {
		t.Fatalf("%s: %v", subject, err)
	}
	return m
}

func (c *rateStore) rate(t *testing.T, kind, window string, n int) RateChange {
	t.Helper()
	ch, err := c.SetRate(kind, window, n, "op")
	if err != nil {
		t.Fatal(err)
	}
	return ch
}

// only leaves one bound at its rate and puts the others out of the way.
func (c *rateStore) only(t *testing.T, name string) Bound {
	t.Helper()
	for _, b := range boundsOf(c.reg) {
		if b.Name != name {
			c.rate(t, b.Kind, b.Per, RateMax)
		}
	}
	return boundNamed(name)
}

func (c *rateStore) log(t *testing.T, kind string) []BoundEntry {
	t.Helper()
	all, _, err := c.BoundLog(HubPage{Rows: HubPageRows})
	if err != nil {
		t.Fatal(err)
	}
	return slices.DeleteFunc(all, func(e BoundEntry) bool { return e.Kind != kind })
}

// Each bound at its start value, by the caller's state: the send that makes
// the count equal passes; the next is refused with the time to wait, and so
// is a repeat, with a shorter one; one second before that time a send is
// still refused, and at it one passes, with no command from anybody. No
// conversation is held and nobody gets a notice.
func TestEachRateRefusesUntilItsWindowFrees(t *testing.T) {
	for _, b := range boundsOf(HubReg) { // the critical rate has its own test
		t.Run(b.Name, func(t *testing.T) {
			onBothRates(t, func(t *testing.T, c *rateStore) {
				c.only(t, b.Name)
				first := *c.now
				c.must(t, "a", 0, "open", "b")
				step := b.Window / time.Duration(2*b.Limit)
				from, to := "a", "b"
				for i := 1; i < b.Limit; i++ {
					*c.now = c.now.Add(step)
					if b.Kind == "conversation" {
						from, to = to, from
					}
					c.must(t, from, 1, fmt.Sprintf("m%d", i), to)
				}
				free := first.Add(b.Window)
				refused := func() {
					t.Helper()
					_, err := c.try(from, 1, "over", to)
					reason := mustRefuse(t, err, "bound")
					where := map[string]string{"sender": "", "conversation": " in " + c.reg.Conv(1), "pair": " to " + c.name("b")}[b.Kind]
					want := fmt.Sprintf("%s reached the bound %s (%d messages per %s%s). Nothing was stored. ", c.name(from), b.Name, b.Limit, b.Per, where)
					wait := int((free.Sub(*c.now) + time.Second - 1) / time.Second)
					if wait <= 60 {
						want += fmt.Sprintf("Wait %d seconds in this turn, then send it again with the same idempotency_key.", wait)
					} else {
						want += fmt.Sprintf("A send will pass in %d seconds, at %s. Nothing wakes this session at that time. Send it again then with the same idempotency_key.", wait, free.Format(time.RFC3339))
					}
					if reason != want {
						t.Fatalf("reason:\n%s\nwant:\n%s", reason, want)
					}
				}
				refused()
				*c.now = c.now.Add(1500 * time.Millisecond)
				refused()
				*c.now = free.Add(-time.Second)
				refused()
				if e := c.log(t, "refused"); len(e) != 1 || e[0].Count != 3 {
					t.Fatalf("record: %+v", e)
				}
				// A retry of a stored message is that message, before any bound.
				if m := c.must(t, "a", 0, "open", "b"); !m.Repeated {
					t.Fatalf("a retry: %+v", m)
				}
				*c.now = free
				c.must(t, from, 1, "over", to)
				if len(held(t, c.Store)) != 0 || count(t, c.Store, "holds") != 0 {
					t.Fatal("a conversation is held")
				}
				var own int
				if err := c.db.QueryRow(`SELECT COUNT(*) FROM messages WHERE sender = ?`, ServiceSender).Scan(&own); err != nil || own != 0 {
					t.Fatalf("%d notices, %v", own, err)
				}
			})
		})
	}
}

// Several bounds or recipients over at once: the refusal names the one that
// frees last, and a send then passes them all. A message for a name over
// its rate and one that is not is refused whole.
func TestTheRefusalNamesTheBoundThatFreesLast(t *testing.T) {
	onBothRates(t, func(t *testing.T, c *rateStore) {
		for _, b := range boundsOf(c.reg) {
			c.rate(t, b.Kind, b.Per, RateMax)
		}
		c.rate(t, "pair", "minute", 1)
		c.must(t, "a", 0, "to b", "b")
		*c.now = c.now.Add(10 * time.Second)
		c.must(t, "a", 0, "to c", "c")
		*c.now = c.now.Add(10 * time.Second)
		_, err := c.try("a", 0, "to all", "b", "c", "d")
		if r := mustRefuse(t, err, "bound"); !strings.Contains(r, " to "+c.name("c")+")") || !strings.Contains(r, "Wait 50 seconds in this turn") {
			t.Fatal(r)
		}
		var stored int
		if err := c.db.QueryRow(`SELECT COUNT(*) FROM messages WHERE subject = 'to all'`).Scan(&stored); err != nil || stored != 0 {
			t.Fatalf("stored %d, %v", stored, err)
		}
		c.must(t, "a", 0, "to d alone", "d")
		c.rate(t, "sender", "hour", 3)
		_, err = c.try("a", 0, "again", "b")
		if r := mustRefuse(t, err, "bound"); !strings.Contains(r, "the bound sender per hour (3 messages per hour)") || !strings.Contains(r, "in 3580 seconds, at 2026-12-22T11:00:00Z") {
			t.Fatal(r)
		}
		*c.now = c.now.Add(3580 * time.Second)
		c.must(t, "a", 0, "again", "b")
	})
}

// The word for a wait changes at one minute.
func TestALongWaitSaysThatNothingWakesTheSession(t *testing.T) {
	at := time.Date(2026, 12, 22, 10, 0, 0, 0, time.UTC)
	for wait, want := range map[time.Duration]string{
		time.Microsecond:               "Wait 1 seconds in this turn",
		time.Minute:                    "Wait 60 seconds in this turn",
		time.Minute + time.Microsecond: "in 61 seconds, at 2026-12-22T10:01:01Z. Nothing wakes this session",
	} {
		err := over{Bound: Bounds[0], free: at.Add(wait)}.refusal(LocalReg, "a", 1, at.Format(timeLayout))
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Fatalf("%v: %v", wait, err)
		}
	}
}

// A message that reaches nobody is refused before the bounds and leaves no
// record; one that reaches some counts and records only those.
func TestOnlyReachedNamesAreCountedAndRecorded(t *testing.T) {
	onBothRates(t, func(t *testing.T, c *rateStore) {
		c.only(t, "pair per minute")
		c.rate(t, "pair", "minute", 1)
		c.must(t, "a", 0, "open", "b")
		_, err := c.try("a", 1, "to nobody", "d")
		mustRefuse(t, err, "undeliverable")
		if e := c.log(t, "refused"); len(e) != 0 {
			t.Fatalf("record: %+v", e)
		}
		_, err = c.try("a", 1, "to two", "d", "b")
		mustRefuse(t, err, "bound")
		if e := c.log(t, "refused"); len(e) != 1 || !slices.Equal(e[0].To, []string{c.name("b")}) || e[0].Reached != 1 {
			t.Fatalf("record: %+v", e)
		}
	})
}

// A change is in force at the next send. A count two above a lowered rate
// waits until it is below the rate, not until the oldest message leaves.
func TestARateIsInForceAtTheNextSend(t *testing.T) {
	onBothRates(t, func(t *testing.T, c *rateStore) {
		c.only(t, "pair per minute")
		for i := range 4 {
			c.must(t, "a", 0, fmt.Sprint(i), "b") // at 0, 5, 10 and 15 seconds
			*c.now = c.now.Add(5 * time.Second)
		}
		_, err := c.try("a", 0, "x", "b")
		if r := mustRefuse(t, err, "bound"); !strings.Contains(r, "Wait 40 seconds") {
			t.Fatal(r)
		}
		c.rate(t, "pair", "minute", 2)
		_, err = c.try("a", 0, "x", "b")
		if r := mustRefuse(t, err, "bound"); !strings.Contains(r, "(2 messages per minute") || !strings.Contains(r, "Wait 50 seconds") {
			t.Fatal(r)
		}
		*c.now = c.now.Add(49 * time.Second)
		_, err = c.try("a", 0, "x", "b")
		mustRefuse(t, err, "bound")
		*c.now = c.now.Add(time.Second)
		c.must(t, "a", 0, "x", "b")
		_, err = c.try("a", 0, "y", "b")
		mustRefuse(t, err, "bound")
		c.rate(t, "pair", "minute", RateStart) // 4
		c.must(t, "a", 0, "y", "b")

		// It is kept across a restart.
		c.rate(t, "pair", "minute", 1)
		c.Close()
		s, err := c.open(c.root)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { s.Close() })
		s.clock, s.unbounded = c.clock, false
		c.Store = s
		_, err = c.try("a", 0, "z", "b")
		mustRefuse(t, err, "bound")
	})
}

// The values a rate takes, and the bounds it names. A refusal repeats
// neither.
func TestTheValuesOfARate(t *testing.T) {
	pair := boundNamed("pair per hour")
	for v, want := range map[string]int{"1": 1, "4": 4, "10000": 10000, "default": RateStart} {
		if n, err := pair.ParseRate(v); err != nil || n != want {
			t.Fatalf("%q: %d, %v", v, n, err)
		}
	}
	for _, v := range []string{"", "0", "-1", "10001", "99999999999999999999", "+5", "007", " 5", "5 ", "5.5", "5.0", "1e3", "null", `"5"`, "Default", "٥", "none"} {
		_, err := pair.ParseRate(v)
		if r := mustRefuse(t, err, "invalid"); r != "a rate is a whole number from 1 to 10000, or the word default for the start value" {
			t.Fatalf("%q: %s", v, r)
		}
	}
	for _, b := range Bounds {
		if got, err := ParseBound(LocalReg, b.Kind, b.Per); err != nil || got.Name != b.Name {
			t.Fatalf("%s: %+v, %v", b.Name, got, err)
		}
	}
	for _, v := range [][2]string{{"", ""}, {"pair", ""}, {"", "hour"}, {"Pair", "hour"}, {"pair", "HOUR"}, {"chain", ""}, {"chain", "depth"}, {"pair", "day"}, {"pair ", "hour"}, {"critical", "minute"}, {"critical pair", "hour"}, {"Critical", "hour"}} {
		_, err := ParseBound(LocalReg, v[0], v[1])
		if r := mustRefuse(t, err, "invalid"); r != "the bounds are: sender minute, sender hour, conversation minute, conversation hour, pair minute, pair hour, critical hour" {
			t.Fatalf("%q: %s", v, r)
		}
	}
}

// Setting a rate: what it answers and what it records.
func TestSettingARate(t *testing.T) {
	onBothRates(t, func(t *testing.T, c *rateStore) {
		for _, n := range []int{0, -2, RateMax + 1} {
			_, err := c.SetRate("pair", "hour", n, "op")
			mustRefuse(t, err, "invalid")
		}
		_, err := c.SetRate("chain", "depth", 5, "op")
		mustRefuse(t, err, "invalid")
		if got, err := c.Rates(); err != nil || !reflect.DeepEqual(got, StartRates(c.reg)) {
			t.Fatalf("%+v, %v", got, err)
		}
		var want []string
		for _, step := range []struct {
			n, limit, was int
			set           bool
			decides, log  string
		}{
			{RateStart, 40, 40, false, "", ""},                        // the start value, already in force
			{20, 20, 40, true, "", "20 false was 40 true"},            // set
			{20, 20, 20, true, "", ""},                                // the same again
			{3, 3, 20, true, "pair per hour", "3 false was 20 false"}, // below the minute's 4
			{40, 40, 3, true, "", "40 false was 3 false"},             // the operator's own 40
			{RateStart, 40, 40, false, "", "40 true was 40 false"},    // back to the start value
		} {
			*c.now = c.now.Add(time.Second)
			ch := c.rate(t, "pair", "hour", step.n)
			if ch.Name != "pair per hour" || ch.Limit != step.limit || ch.Was != step.was || ch.Start != 40 || (ch.SetAt != "") != step.set || (ch.SetBy == "op") != step.set || ch.Decides != step.decides {
				t.Fatalf("set %d: %+v", step.n, ch)
			}
			if step.log != "" {
				want = append([]string{step.log + " by op at " + c.now.Format(timeLayout)}, want...)
			}
		}
		var got []string
		for _, e := range c.log(t, "rate") {
			got = append(got, fmt.Sprintf("%d %v was %d %v by %s at %s", e.Limit, e.LimitStart, e.Was, e.WasStart, e.By, e.First))
			if e.Bound != "pair per hour" || e.Count != 0 || e.To != nil || e.Conversation != "" || e.FreeAt != "" {
				t.Fatalf("%+v", e)
			}
		}
		if !slices.Equal(got, want) {
			t.Fatalf("record:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
		}
		// The minute's rate set above the hour's names the hour's too.
		if ch := c.rate(t, "pair", "minute", 41); ch.Decides != "pair per hour" {
			t.Fatalf("%+v", ch)
		}
		if ch := c.rate(t, "pair", "minute", 40); ch.Decides != "" {
			t.Fatalf("%+v", ch)
		}
	})
}

// A change of a rate and its entry are one write, and so are a refusal and
// its entry: after a failure neither is there.
func TestInterruptedRateAndRefusal(t *testing.T) {
	onBothRates(t, func(t *testing.T, c *rateStore) {
		boom := errors.New("injected")
		at := ""
		c.fault = func(step string) error {
			if step == at {
				return boom
			}
			return nil
		}
		at = "rate"
		if _, err := c.SetRate("pair", "minute", 1, "op"); !errors.Is(err, boom) {
			t.Fatal(err)
		}
		if r, err := c.Rates(); err != nil || !reflect.DeepEqual(r, StartRates(c.reg)) || count(t, c.Store, "bound_log") != 0 {
			t.Fatalf("%+v, %v", r, err)
		}
		at = ""
		c.rate(t, "pair", "minute", 1)
		c.must(t, "a", 0, "open", "b")
		c.try("a", 0, "over", "b")
		at = "refused"
		if _, err := c.try("a", 0, "over", "b"); !errors.Is(err, boom) {
			t.Fatalf("%v", err)
		}
		if e := c.log(t, "refused"); len(e) != 1 || e[0].Count != 1 {
			t.Fatalf("%+v", e)
		}
	})
}

// One entry for a burst, with each of its fields and no word of the message.
func TestTheRecordOfARefusal(t *testing.T) {
	onBothRates(t, func(t *testing.T, c *rateStore) {
		c.only(t, "pair per minute")
		c.rate(t, "pair", "minute", 1)
		first := *c.now
		c.must(t, "a", 0, "open", "c", "b")
		over := func(conv int64, to ...string) {
			t.Helper()
			_, err := c.try("a", conv, "secret subject", to...)
			mustRefuse(t, err, "bound")
		}
		*c.now = first.Add(10 * time.Second)
		over(1, "c", "b")
		*c.now = first.Add(20 * time.Second)
		over(1, "b", "c") // the same names in another order
		want := BoundEntry{Kind: "refused", By: c.name("a"), Bound: "pair per minute", Limit: 1, Count: 2, Conversation: c.reg.Conv(1),
			First: first.Add(10 * time.Second).Format(timeLayout), Last: first.Add(20 * time.Second).Format(timeLayout),
			FreeAt: first.Add(time.Minute).Format(timeLayout), To: []string{c.name("b"), c.name("c")}, Reached: 2}
		e := c.log(t, "refused")
		if len(e) != 1 {
			t.Fatalf("%+v", e)
		}
		want.ID = e[0].ID
		if !reflect.DeepEqual(e[0], want) {
			t.Fatalf("%+v\nwant\n%+v", e[0], want)
		}
		over(0, "b", "c") // a new conversation
		over(1, "b")      // fewer recipients
		over(1, "c")      // as many, but another
		e = c.log(t, "refused")
		if len(e) != 4 || e[2].Conversation != "" || !slices.Equal(e[1].To, []string{c.name("b")}) || !slices.Equal(e[0].To, []string{c.name("c")}) || e[3].Count != 2 {
			t.Fatalf("%+v", e)
		}
		// A minute without a refusal ends the burst.
		*c.now = first.Add(time.Minute)
		c.must(t, "a", 1, "passes", "b", "c")
		*c.now = first.Add(80 * time.Second)
		over(1, "b", "c")
		if e = c.log(t, "refused"); len(e) != 5 || e[0].Count != 1 {
			t.Fatalf("%+v", e)
		}
		var text int
		if err := c.db.QueryRow(`SELECT COUNT(*) FROM bound_log WHERE actor || bound || recipients || free_at LIKE '%secret%' OR actor || recipients LIKE '%the text%'`).Scan(&text); err != nil || text != 0 {
			t.Fatalf("%d, %v", text, err)
		}
	})
}

// The record's bounds: the 200 newest entries of a sender, which push out no
// other sender's and no change of a rate; the 200 newest changes; 30 days,
// also when nothing was written since; and its pages.
func TestTheRecordIsBounded(t *testing.T) {
	onBothRates(t, func(t *testing.T, c *rateStore) {
		c.rate(t, "pair", "minute", 1)
		entry := func(from string, conv int64) {
			t.Helper()
			err := c.write(func(tx *sql.Tx) error {
				return c.recordRefused(tx, c.Store.now(), from, conv, []string{"b"}, over{Bound: Bounds[0], free: *c.now})
			})
			if err != nil {
				t.Fatal(err)
			}
		}
		entry("c", 7)
		for i := range int64(203) {
			*c.now = c.now.Add(time.Second)
			entry("a", i+1)
		}
		rows := func(where string) int {
			t.Helper()
			var n int
			if err := c.db.QueryRow(`SELECT COUNT(*) FROM bound_log WHERE ` + where).Scan(&n); err != nil {
				t.Fatal(err)
			}
			return n
		}
		if rows(`actor = 'a'`) != 200 || rows(`actor = 'a' AND conv <= 3`) != 0 || rows(`actor = 'c'`) != 1 || rows(`kind = 'rate'`) != 1 {
			t.Fatalf("%d of a, %d of c, %d changes", rows(`actor = 'a'`), rows(`actor = 'c'`), rows(`kind = 'rate'`))
		}
		for i := range 203 {
			*c.now = c.now.Add(time.Second)
			c.rate(t, "pair", "minute", 1+(i+1)%2)
		}
		if rows(`kind = 'rate'`) != 200 || rows(`actor = 'a'`) != 200 {
			t.Fatalf("%d changes, %d of a", rows(`kind = 'rate'`), rows(`actor = 'a'`))
		}
		seen, before := 0, int64(0)
		for {
			page, next, err := c.BoundLog(HubPage{Rows: 150, Before: before})
			if err != nil {
				t.Fatal(err)
			}
			for _, e := range page {
				if before != 0 && e.ID >= before {
					t.Fatalf("entry %d after %d", e.ID, before)
				}
				before = e.ID
			}
			if seen += len(page); next == 0 {
				break
			}
		}
		if seen != 401 {
			t.Fatalf("the pages gave %d", seen)
		}
		*c.now = c.now.Add(30 * 24 * time.Hour)
		if e, next, err := c.BoundLog(HubPage{Rows: 50}); err != nil || len(e) != 0 || next != 0 {
			t.Fatalf("after 30 days: %d entries, %v", len(e), err)
		}
		entry("d", 1)
		if n := count(t, c.Store, "bound_log"); n != 1 {
			t.Fatalf("%d rows are left", n)
		}
		if r, err := c.Rates(); err != nil || r[4].SetBy != "op" {
			t.Fatalf("the rate in force: %+v, %v", r, err)
		}
	})
}

// An entry names at most 32 of the names a message would have reached.
func TestTheRecordNamesAtMost32(t *testing.T) {
	onBothRates(t, func(t *testing.T, c *rateStore) {
		var names []string
		for i := range 40 {
			names = append(names, fmt.Sprintf("n%02d", i))
		}
		if err := c.write(func(tx *sql.Tx) error {
			return c.recordRefused(tx, c.Store.now(), "a", 1, names, over{Bound: Bounds[0], free: *c.now})
		}); err != nil {
			t.Fatal(err)
		}
		if e := c.log(t, "refused"); len(e) != 1 || len(e[0].To) != 32 || e[0].Reached != 40 {
			t.Fatalf("%+v", e)
		}
	})
}

// A burst is matched on all its names, also past the 32 that the entry keeps.
func TestABurstIsMatchedOnEveryName(t *testing.T) {
	onBothRates(t, func(t *testing.T, c *rateStore) {
		group := func(n int, last string) []string {
			var names []string
			for i := range n - 1 {
				names = append(names, fmt.Sprintf("n%02d", i))
			}
			return append(names, last)
		}
		refused := func(names []string) {
			t.Helper()
			if err := c.write(func(tx *sql.Tx) error {
				return c.recordRefused(tx, c.Store.now(), "a", 1, names, over{Bound: Bounds[0], free: *c.now})
			}); err != nil {
				t.Fatal(err)
			}
		}
		for i, n := range []int{32, 33} {
			refused(group(n, "x"))
			other := group(n, "x")
			slices.Reverse(other)
			refused(other)
			refused(group(n, "y"))
			e := c.log(t, "refused")
			if len(e) != 2*(i+1) || e[0].Count != 1 || e[1].Count != 2 || e[0].Reached != n || e[1].Reached != n || len(e[0].To) != 32 {
				t.Fatalf("%d names: %+v", n, e)
			}
		}
	})
}

// A store of version 12 gets the start values and an empty record.
func TestMigrationToVersion13(t *testing.T) {
	onBothRates(t, func(t *testing.T, c *rateStore) {
		c.must(t, "a", 0, "old", "b")
		if _, err := c.db.Exec(rollBack13 + `PRAGMA user_version = 12`); err != nil {
			t.Fatal(err)
		}
		c.Close()
		s, err := c.open(c.root)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { s.Close() })
		r, err := s.Rates()
		if err != nil || !reflect.DeepEqual(r, StartRates(s.reg)) || count(t, s, "bound_log") != 0 || count(t, s, "messages") != 1 {
			t.Fatalf("%+v, %v", r, err)
		}
	})
}
