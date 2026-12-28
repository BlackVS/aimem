package msgstore

// The flood control of a store (docs/DESIGN-agent-messaging.md, section 6):
// bounds on the rate of accepted messages. A send past a bound is refused
// with the time after which one passes, and nothing else happens: the window
// frees the count by itself. The operator sets the rates (rates.go).
//
// Versions up to 0.29.0 held the conversation at a bound until a person
// released it. The holds here are only what such a version left behind.

import (
	"database/sql"
	"errors"
	"slices"
	"strconv"
	"sync/atomic"
	"time"

	"aimem/internal/uuidv7"
)

// ServiceSender is the sender of the service's notice of a hold. '_' is
// outside the name grammar, so no agent can register, claim or address it.
const ServiceSender = "_service"

// liftBounds is set only through LiftBoundsForTests.
var liftBounds atomic.Bool

// LiftBoundsForTests makes the stores opened from now on run without the
// bounds, until the returned function is called. Only tests call it: tests
// of other packages that send faster than an agent can, to test something
// else. No command, route or tool reaches it.
func LiftBoundsForTests() (restore func()) {
	liftBounds.Store(true)
	return func() { liftBounds.Store(false) }
}

// testClock is set only through ClockForTests.
var testClock atomic.Pointer[func() time.Time]

// ClockForTests makes the stores opened from now on read clock instead of
// the system's, until the returned function is called. Only tests call it:
// a scenario through the real service that must move the windows on. No
// command, route or tool reaches it.
func ClockForTests(clock func() time.Time) (restore func()) {
	testClock.Store(&clock)
	return func() { testClock.Store(nil) }
}

// Bound is one bound of the flood control: what it counts (Kind:
// sender, pair, conversation or critical), over which window, and its number.
type Bound struct {
	Name   string        `json:"name"`
	Kind   string        `json:"kind"`
	Window time.Duration `json:"-"`
	Limit  int           `json:"limit"`
	Per    string        `json:"per,omitempty"`
	// Start is the start value; SetAt and SetBy say when and by whom the
	// rate in force was set, and are empty for the start value.
	Start int    `json:"start,omitempty"`
	SetAt string `json:"set_at,omitempty"`
	SetBy string `json:"set_by,omitempty"`
}

// Bounds are the start values, cautious as the design asks. The message that would make a count pass its
// number within the window is refused: the one that makes it equal passes.
var Bounds = []Bound{
	{Name: "sender per minute", Kind: "sender", Window: time.Minute, Limit: 6, Per: "minute"},
	{Name: "sender per hour", Kind: "sender", Window: time.Hour, Limit: 60, Per: "hour"},
	{Name: "conversation per minute", Kind: "conversation", Window: time.Minute, Limit: 10, Per: "minute"},
	{Name: "conversation per hour", Kind: "conversation", Window: time.Hour, Limit: 120, Per: "hour"},
	{Name: "pair per minute", Kind: "pair", Window: time.Minute, Limit: 4, Per: "minute"},
	{Name: "pair per hour", Kind: "pair", Window: time.Hour, Limit: 40, Per: "hour"},
	{Name: "critical pair per hour", Kind: kindCritical, Window: time.Hour, Limit: criticalStart, Per: "hour"},
}

// kindCritical counts the critical messages from one sender to one recipient.
const kindCritical = "critical"

// boundsOf is the bounds of a registry's store: a hub takes no critical
// message, so it has no rate for them.
func boundsOf(reg Reg) []Bound {
	out := slices.Clone(Bounds)
	if reg == HubReg {
		out = slices.DeleteFunc(out, func(b Bound) bool { return b.Kind == kindCritical })
	}
	return out
}

// Hold is a conversation an earlier version held at a bound, as the
// operator's list shows it.
type Hold struct {
	Conversation string `json:"conversation"`
	Bound        string `json:"bound"`
	Limit        int    `json:"limit"`
	By           string `json:"by"`
	HeldAt       string `json:"held_at"`
	Refused      int64  `json:"refused"`
	LastRefused  string `json:"last_refused,omitempty"`
	ReleasedAt   string `json:"released_at,omitempty"`
	// Number is the hold's number, in the hub's answers only: the
	// administrator's release names it, so a repeated release never takes
	// a newer hold. The local answers leave it out.
	Number int64 `json:"hold,omitempty"`
}

// openHold is the conversation's hold that is not released, 0 for none.
func openHold(q querier, conv int64) (id int64, err error) {
	err = q.QueryRow(`SELECT id FROM holds WHERE conv = ? AND released_at = ''`, conv).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	return id, err
}

// passed is the bound the send would pass, and nil when it passes none. When
// it would pass several, it is the one that frees last, so a send after that
// time passes them all. conv is 0 for a new conversation, recipients the
// names the message reaches, now the send's one reading of the clock.
//
// A message counts when it is younger than the window. The count falls below
// the limit when its limit-th newest message leaves the window. A rate of 0
// never frees, so it is the one named.
func (s *Store) passed(q querier, now string, from string, conv int64, recipients []string, critical bool) (*over, error) {
	if s.unbounded {
		return nil, nil
	}
	at, err := time.Parse(timeLayout, now)
	if err != nil {
		return nil, err
	}
	bounds, err := rates(q, s.reg)
	if err != nil {
		return nil, err
	}
	var last *over
	for _, b := range bounds {
		if b.Kind == kindCritical && !critical {
			continue
		}
		if b.Limit == 0 {
			return &over{Bound: b}, nil // recipients is empty when each is disabled
		}
		start := at.Add(-b.Window).Format(timeLayout)
		check := func(to, query string, args ...any) error {
			var newest string
			err := q.QueryRow(query+` AND m.at > ? ORDER BY m.at DESC LIMIT 1 OFFSET ?`, append(args, start, b.Limit-1)...).Scan(&newest)
			if errors.Is(err, sql.ErrNoRows) {
				return nil
			} else if err != nil {
				return err
			}
			t, err := time.Parse(timeLayout, newest)
			if err != nil {
				return err
			}
			if free := t.Add(b.Window); last == nil || free.After(last.free) {
				last = &over{Bound: b, free: free, to: to}
			}
			return nil
		}
		switch b.Kind {
		case "sender":
			err = check("", `SELECT m.at FROM messages m WHERE m.sender = ?`, from)
		case "conversation":
			if conv != 0 {
				err = check("", `SELECT m.at FROM messages m WHERE m.conv = ? AND m.sender != ?`, conv, ServiceSender)
			}
		case "pair", kindCritical:
			for _, to := range recipients {
				if err = check(to, `SELECT m.at FROM messages m JOIN recipients r ON r.conv = m.conv AND r.seq = m.seq
WHERE m.sender = ? AND r.name = ? AND r.status != 'undeliverable' AND m.critical >= ?`, from, to, b.Kind == kindCritical); err != nil {
					break
				}
			}
		}
		if err != nil {
			return nil, err
		}
	}
	return last, nil
}

// Release ends a hold that an earlier version left and that the opening
// could not end. It is the operator's: no tool an agent has calls it. The
// hold's notice is no longer true, so where it was not read it expires;
// each name whose send the hold refused, and that is still a participant,
// gets the notice of the release.
func (s *Store) Release(addr, actor string) (Hold, error) {
	return s.release(addr, actor, 0)
}

// release ends the conversation's open hold. With a number (the hub's), it
// ends only that hold, compared inside the release's own transaction: a
// hold already released, a hold of another conversation and a number that
// does not exist are refused as not held, and no other hold is touched.
func (s *Store) release(addr, actor string, number int64) (Hold, error) {
	num, err := s.reg.ParseConv(addr)
	if err != nil {
		return Hold{}, err
	}
	var out Hold
	err = s.write(func(tx *sql.Tx) error {
		if _, err := s.conversation(tx, num, false); err != nil {
			return err
		}
		id, err := openHold(tx, num)
		if err != nil {
			return err
		}
		if number != 0 && id != number {
			var conv int64
			var releasedAt string
			err := tx.QueryRow(`SELECT conv, released_at FROM holds WHERE id = ?`, number).Scan(&conv, &releasedAt)
			if err != nil && !errors.Is(err, sql.ErrNoRows) {
				return err
			}
			if err == nil && conv == num && releasedAt != "" {
				return refuse("not_found", "the hold %d of %s is not held: it was released at %s", number, s.reg.Conv(num), releasedAt)
			}
			return refuse("not_found", "%s has no open hold %d", s.reg.Conv(num), number)
		}
		if id == 0 {
			return refuse("not_found", "%s is not held", s.reg.Conv(num))
		}
		if err := endHold(tx, s.now(), num, id, actor); err != nil {
			return err
		}
		out, err = scanHold(s.reg, tx.QueryRow(`SELECT `+holdColumns+` FROM holds WHERE id = ?`, id))
		return err
	})
	return out, err
}

// endHold ends the open hold id of conv, recorded as actor's.
func endHold(tx *sql.Tx, now string, conv, id int64, actor string) error {
	if _, err := tx.Exec(`UPDATE holds SET released_at = ?, released_by = ?, released_seq = (SELECT next_seq - 1 FROM conversations WHERE num = ?) WHERE id = ?`, now, actor, conv, id); err != nil {
		return err
	}
	if _, err := tx.Exec(`UPDATE recipients SET status = 'expired', reason = ?, updated_at = ?
WHERE conv = ? AND seq = (SELECT seq FROM messages WHERE conv = ? AND sender = ? AND retry_key = ?) AND status IN ('accepted','delivered','noticed')`,
		"the hold was released", now, conv, conv, ServiceSender, holdNoticeKey(id)); err != nil {
		return err
	}
	return releaseNotice(tx, now, conv, id)
}

// endHolds ends every open hold. Versions up to 0.29.0 held a conversation
// at a bound; this version holds none, so a hold protects nothing. openStore
// calls it at each opening. A hold ends as the operator's release ends one,
// notices included, and is recorded as the service's. It is the upgrade's act
// with no choice in it, so it does not matter which process opens the store,
// and no agent can ask for it.
//
// A store without a hold is only read. Two openers are safe: the holds are
// read again inside the write, under its lock.
func (s *Store) endHolds() error {
	var n int
	if err := s.db.QueryRow(`SELECT COUNT(*)` + openHolds).Scan(&n); err != nil || n == 0 {
		return err
	}
	return s.endHoldsNow()
}

// openHolds is the rest of a query for the holds endHolds ends.
const openHolds = ` FROM holds WHERE released_at = ''`

func (s *Store) endHoldsNow() error {
	return s.write(func(tx *sql.Tx) error {
		rows, err := tx.Query(`SELECT id, conv` + openHolds + ` ORDER BY id`)
		if err != nil {
			return err
		}
		defer rows.Close()
		var holds [][2]int64
		for rows.Next() {
			var h [2]int64
			if err := rows.Scan(&h[0], &h[1]); err != nil {
				return err
			}
			holds = append(holds, h)
		}
		if err := rows.Err(); err != nil {
			return err
		}
		for _, h := range holds {
			if err := endHold(tx, s.now(), h[1], h[0], ServiceSender); err != nil {
				return err
			}
			if err := s.step("end hold"); err != nil {
				return err
			}
		}
		return nil
	})
}

// HubReleaseHold is Release on the hub, the administrator's (the server's
// rule), recorded with the administrator's credential. It names the hold
// it ends, so the same request again, after a lost answer, never ends a
// hold that came after it.
func (s *Store) HubReleaseHold(addr string, number int64, by HubActor) (Hold, error) {
	if err := s.hubOnly(); err != nil {
		return Hold{}, err
	}
	if number <= 0 {
		return Hold{}, refuse("invalid", "give the number of the hold to release; `aimem conversations hub held` shows it")
	}
	return s.release(addr, by.record(), number)
}

// Held is every conversation on hold now, the oldest hold first.
func (s *Store) Held() ([]Hold, error) {
	out := []Hold{}
	err := s.read(func(tx *sql.Tx) error {
		rows, err := tx.Query(`SELECT ` + holdColumns + ` FROM holds WHERE released_at = '' ORDER BY id`)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			h, err := scanHold(s.reg, rows)
			if err != nil {
				return err
			}
			out = append(out, h)
		}
		return rows.Err()
	})
	return out, err
}

const holdColumns = `conv, bound, lim, by_name, held_at, refused, last_refused, released_at, id`

func scanHold(reg Reg, r scanner) (Hold, error) {
	var h Hold
	var conv, id int64
	if err := r.Scan(&conv, &h.Bound, &h.Limit, &h.By, &h.HeldAt, &h.Refused, &h.LastRefused, &h.ReleasedAt, &id); err != nil {
		return Hold{}, err
	}
	if reg == HubReg {
		h.Number = id
	}
	h.Conversation = reg.Conv(conv)
	h.By = reg.Name(h.By)
	return h, nil
}

// migrate4 adds version 4: the depth of each message's chain, the holds
// and where a count starts after a release. A message stored before has
// depth 0: the upgrade counts as a release, so a long chain from before
// the bounds is not held at its first reply after the upgrade.
func migrate4(tx *sql.Tx) error {
	_, err := tx.Exec(`
ALTER TABLE messages ADD COLUMN depth INTEGER NOT NULL DEFAULT 0;
CREATE INDEX messages_by_sender_at ON messages(sender, at);
CREATE INDEX messages_by_conv_at ON messages(conv, at);
CREATE TABLE holds(
 id INTEGER PRIMARY KEY AUTOINCREMENT,
 conv INTEGER NOT NULL REFERENCES conversations(num),
 bound TEXT NOT NULL,
 kind TEXT NOT NULL CHECK(kind IN ('chain','sender','conversation','pair')),
 key TEXT NOT NULL,
 lim INTEGER NOT NULL,
 by_name TEXT NOT NULL,
 held_at TEXT NOT NULL,
 refused INTEGER NOT NULL,
 last_refused TEXT NOT NULL,
 released_at TEXT NOT NULL,
 released_by TEXT NOT NULL,
 released_seq INTEGER NOT NULL
);
CREATE UNIQUE INDEX holds_open ON holds(conv) WHERE released_at = '';
CREATE INDEX holds_by_conv ON holds(conv, released_seq);
CREATE TABLE count_starts(
 kind TEXT NOT NULL,
 key TEXT NOT NULL,
 at TEXT NOT NULL,
 PRIMARY KEY(kind, key)
);`)
	return err
}

// holdNoticeKey and releaseNoticeKey are the retry keys of the service's
// notices of hold id: they tell the notices apart from each other and from
// every agent's message, whose sender is never ServiceSender.
func holdNoticeKey(id int64) string    { return "hold-" + strconv.FormatInt(id, 10) }
func releaseNoticeKey(id int64) string { return "release-" + strconv.FormatInt(id, 10) }

// releaseNotice writes the notice of hold id's release to each name whose
// send the hold refused and that is still a participant; with none, it
// writes nothing. The notice is the service's, outside every bound: the counts of
// a sender, a pair and a conversation leave ServiceSender out. It is
// important, so it wakes by W1 and W2 within the name's bound (W3).
func releaseNotice(tx *sql.Tx, now string, conv, id int64) error {
	rows, err := tx.Query(`SELECT name FROM hold_refused WHERE hold = ? ORDER BY name`, id)
	if err != nil {
		return err
	}
	var refused []string
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			rows.Close()
			return err
		}
		refused = append(refused, n)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	current, err := participants(tx, conv)
	if err != nil {
		return err
	}
	var to []string
	for _, n := range refused {
		if slices.Contains(current, n) {
			to = append(to, n)
		}
	}
	if len(to) == 0 {
		return nil
	}
	var seq int64
	if err := tx.QueryRow(`SELECT next_seq FROM conversations WHERE num = ?`, conv).Scan(&seq); err != nil {
		return err
	}
	const text = "This conversation is released: sends to it are accepted again. Your send to it was refused while it was held and was not delivered; send it again if it is still needed. Do not answer this notice."
	if _, err := tx.Exec(`INSERT INTO messages(conv, seq, id, sender, to_all, subject, body, reply_to, important, reply_required, reply_by, refs, retry_key, content_digest, at)
VALUES(?,?,?,?,0,?,?,0,1,0,'','[]',?,'',?)`, conv, seq, uuidv7.New(), ServiceSender, "conversation released", text, releaseNoticeKey(id), now); err != nil {
		return err
	}
	for _, n := range to {
		if _, err := tx.Exec(`INSERT INTO recipients(conv, seq, name, status, reason, updated_at) VALUES(?,?,?,'accepted','',?)`, conv, seq, n, now); err != nil {
			return err
		}
	}
	_, err = tx.Exec(`UPDATE conversations SET next_seq = next_seq + 1 WHERE num = ?`, conv)
	return err
}
