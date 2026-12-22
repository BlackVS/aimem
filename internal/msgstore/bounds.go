package msgstore

// The flood control of the local service (docs/DESIGN-agent-messaging.md,
// section 6): bounds on the rate of accepted messages, a conversation held
// when a send would pass one, and the operator's release. An agent in a loop
// does not see its own loop, so the bounds are the service's, and no tool an
// agent has releases a hold. The depth of a chain of replies was a bound
// until 2026-12-22; it held real work and is gone (endChainHolds).

import (
	"database/sql"
	"errors"
	"fmt"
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
// sender, pair or conversation), over which window, and its number.
type Bound struct {
	Name   string        `json:"name"`
	Kind   string        `json:"kind"`
	Window time.Duration `json:"-"`
	Limit  int           `json:"limit"`
	Per    string        `json:"per,omitempty"`
}

// Bounds are the start values, cautious as the design asks; tuning them
// from real use comes later. The message that would make a count pass its
// number within the window is refused: the one that makes it equal passes.
var Bounds = []Bound{
	{Name: "sender per minute", Kind: "sender", Window: time.Minute, Limit: 6, Per: "minute"},
	{Name: "sender per hour", Kind: "sender", Window: time.Hour, Limit: 60, Per: "hour"},
	{Name: "conversation per minute", Kind: "conversation", Window: time.Minute, Limit: 10, Per: "minute"},
	{Name: "conversation per hour", Kind: "conversation", Window: time.Hour, Limit: 120, Per: "hour"},
	{Name: "pair per minute", Kind: "pair", Window: time.Minute, Limit: 4, Per: "minute"},
	{Name: "pair per hour", Kind: "pair", Window: time.Hour, Limit: 40, Per: "hour"},
}

// Hold is a conversation held at a bound, as the operator's list shows it.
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

func holdReason(reg Reg, conv int64, bound string, limit int) string {
	return fmt.Sprintf("%s is held: the bound %s (%d) was reached; %s",
		reg.Conv(conv), bound, limit, reg.releaseHint(conv))
}

// openHold is the conversation's hold that is not released, if any.
func openHold(q querier, conv int64) (id int64, bound string, limit int, err error) {
	err = q.QueryRow(`SELECT id, bound, lim FROM holds WHERE conv = ? AND released_at = ''`, conv).Scan(&id, &bound, &limit)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, "", 0, nil
	}
	return id, bound, limit, err
}

// countFrom gives the two ends a count of a key reads from: the window's
// start, and the time of the release that freed the key, if any.
//
// The two ends compare differently: a message counts when it is younger
// than the window (at > start) and not older than the release (at >=
// released). A send stored in the same microsecond as the release came
// after it, so it counts; a message stored before the release in that same
// microsecond counts too, which can only hold early. released is "" when
// no release freed the key, and every message is at >= "".
func countFrom(q querier, now time.Time, kind, key string, window time.Duration) (start, released string, err error) {
	start = now.Add(-window).UTC().Format(timeLayout)
	err = q.QueryRow(`SELECT at FROM count_starts WHERE kind = ? AND key = ?`, kind, key).Scan(&released)
	if errors.Is(err, sql.ErrNoRows) {
		err = nil
	}
	return start, released, err
}

// passed is the first bound the send would pass, with the key it counts;
// "" when it passes none. conv is 0 for a new conversation, recipients the
// names the message reaches, now the send's one reading of the clock.
func (s *Store) passed(q querier, now string, from string, conv int64, recipients []string) (b Bound, key string, err error) {
	if s.unbounded {
		return Bound{}, "", nil
	}
	at, err := time.Parse(timeLayout, now)
	if err != nil {
		return Bound{}, "", err
	}
	for _, b := range Bounds {
		var keys []string
		switch b.Kind {
		case "sender":
			keys = []string{from}
		case "conversation":
			if conv == 0 {
				continue
			}
			keys = []string{strconv.FormatInt(conv, 10)}
		case "pair":
			for _, r := range recipients {
				keys = append(keys, from+">"+r)
			}
		}
		for _, key := range keys {
			start, released, err := countFrom(q, at, b.Kind, key, b.Window)
			if err != nil {
				return Bound{}, "", err
			}
			var n int
			switch b.Kind {
			case "sender":
				err = q.QueryRow(`SELECT COUNT(*) FROM messages WHERE sender = ? AND at > ? AND at >= ?`, from, start, released).Scan(&n)
			case "conversation":
				err = q.QueryRow(`SELECT COUNT(*) FROM messages WHERE conv = ? AND sender != ? AND at > ? AND at >= ?`, conv, ServiceSender, start, released).Scan(&n)
			case "pair":
				err = q.QueryRow(`SELECT COUNT(*) FROM messages m JOIN recipients r ON r.conv = m.conv AND r.seq = m.seq
WHERE m.sender = ? AND m.at > ? AND m.at >= ? AND r.name = ? AND r.status != 'undeliverable'`, from, start, released, key[len(from)+1:]).Scan(&n)
			}
			if err != nil {
				return Bound{}, "", err
			}
			if n >= b.Limit {
				return b, key, nil
			}
		}
	}
	return Bound{}, "", nil
}

// hold puts conv on hold at bound b, hit by from, and writes the one
// notice to its participants: both in the caller's transaction.
func (s *Store) hold(tx *sql.Tx, now string, conv int64, b Bound, key, from string) error {
	res, err := tx.Exec(`INSERT INTO holds(conv, bound, kind, key, lim, by_name, held_at, refused, last_refused, released_at, released_by, released_seq)
VALUES(?,?,?,?,?,?,?,1,?,'','',0)`, conv, b.Name, b.Kind, key, b.Limit, from, now, now)
	if err != nil {
		return err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return err
	}
	if _, err := tx.Exec(`INSERT INTO hold_refused(hold, name) VALUES(?, ?)`, id, from); err != nil {
		return err
	}
	if err := s.step("hold"); err != nil {
		return err
	}
	var seq int64
	if err := tx.QueryRow(`SELECT next_seq FROM conversations WHERE num = ?`, conv).Scan(&seq); err != nil {
		return err
	}
	text := fmt.Sprintf("This conversation is held: %s reached the bound %s (%d). Every send to it is refused until %s. Reading is not held. Do not answer this notice.",
		s.reg.Name(from), b.Name, b.Limit, s.reg.releaseHint(conv))
	if _, err := tx.Exec(`INSERT INTO messages(conv, seq, id, sender, to_all, subject, body, reply_to, important, reply_required, reply_by, refs, retry_key, content_digest, at)
VALUES(?,?,?,?,1,?,?,0,1,0,'','[]',?,'',?)`, conv, seq, uuidv7.New(), ServiceSender, "conversation held", text, holdNoticeKey(id), now); err != nil {
		return err
	}
	names, err := participants(tx, conv)
	if err != nil {
		return err
	}
	for _, n := range names {
		if _, err := tx.Exec(`INSERT INTO recipients(conv, seq, name, status, reason, updated_at) VALUES(?,?,?,'accepted','',?)`, conv, seq, n, now); err != nil {
			return err
		}
	}
	_, err = tx.Exec(`UPDATE conversations SET next_seq = next_seq + 1 WHERE num = ?`, conv)
	return err
}

// countRefused records one more send refused by the hold id, and that
// from's send was refused, for the notice of the release. Its error is the
// write's, which rolls the transaction back; the refusal itself is the
// caller's to return after the commit.
func (s *Store) countRefused(tx *sql.Tx, id int64, from string) error {
	if _, err := tx.Exec(`UPDATE holds SET refused = refused + 1, last_refused = ? WHERE id = ?`, s.now(), id); err != nil {
		return err
	}
	if _, err := tx.Exec(`INSERT INTO hold_refused(hold, name) VALUES(?, ?) ON CONFLICT DO NOTHING`, id, from); err != nil {
		return err
	}
	return s.step("refused") // after the write, so a failure here proves the rollback
}

// Release ends a conversation's hold. It is the operator's: no tool an
// agent has calls it. The minute and the hour counts of the key that held
// start from here; no other count is touched. The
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
		id, _, _, err := openHold(tx, num)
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
	var kind, key string
	if err := tx.QueryRow(`SELECT kind, key FROM holds WHERE id = ?`, id).Scan(&kind, &key); err != nil {
		return err
	}
	if _, err := tx.Exec(`UPDATE holds SET released_at = ?, released_by = ?, released_seq = (SELECT next_seq - 1 FROM conversations WHERE num = ?) WHERE id = ?`, now, actor, conv, id); err != nil {
		return err
	}
	if kind != "chain" {
		if _, err := tx.Exec(`INSERT INTO count_starts(kind, key, at) VALUES(?,?,?) ON CONFLICT(kind, key) DO UPDATE SET at = excluded.at`, kind, key, now); err != nil {
			return err
		}
	}
	if _, err := tx.Exec(`UPDATE recipients SET status = 'expired', reason = ?, updated_at = ?
WHERE conv = ? AND seq = (SELECT seq FROM messages WHERE conv = ? AND sender = ? AND retry_key = ?) AND status IN ('accepted','delivered','noticed')`,
		"the hold was released", now, conv, conv, ServiceSender, holdNoticeKey(id)); err != nil {
		return err
	}
	return releaseNotice(tx, now, conv, id)
}

// endChainHolds ends every open hold at the bound on the depth of a chain of
// replies, which versions up to 0.28.0 had: this version has no such bound,
// so the hold protects nothing. openStore calls it at each opening. A hold
// ends as the operator's release ends one, notices included, and is recorded
// as the service's. It is the upgrade's act with no choice in it, so it does
// not matter which process opens the store, and no agent can ask for it.
//
// A store without such a hold is only read. Two openers are safe: the holds
// are read again inside the write, under its lock.
func (s *Store) endChainHolds() error {
	var n int
	if err := s.db.QueryRow(`SELECT COUNT(*)` + openChainHolds).Scan(&n); err != nil || n == 0 {
		return err
	}
	return s.endChainHoldsNow()
}

// openChainHolds is the rest of a query for the holds endChainHolds ends.
const openChainHolds = ` FROM holds WHERE kind = 'chain' AND released_at = ''`

func (s *Store) endChainHoldsNow() error {
	return s.write(func(tx *sql.Tx) error {
		rows, err := tx.Query(`SELECT id, conv` + openChainHolds + ` ORDER BY id`)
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
			if err := s.step("chain hold"); err != nil {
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
// writes nothing. The notice is the service's, outside every bound: Send's
// check of the bounds is the only place a hold is made, and the counts of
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
