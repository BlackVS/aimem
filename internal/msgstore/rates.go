package msgstore

// The rates an operator sets, and the record of the flood control
// (docs/MESSAGES.md, "Rate bounds"): each burst of sends refused at a bound,
// and each change of a rate. The record holds no message's subject or text,
// and nothing but its own bounds takes an entry out.

import (
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
)

const (
	// RateMax is the highest rate an operator sets. The lowest is 1: a rate
	// of 0 would stop every send until a person changes it. The critical
	// rate alone takes 0, which refuses the mark and nothing else.
	RateMax = 10000
	// RateStart is RateDefault as a number.
	RateStart = -1
	// RateDefault is the word that returns a bound to its start value.
	RateDefault = "default"
	// boundLogRows and boundLogAge bound the record: the newest entries of
	// each sender, and apart from them the newest changes of a rate.
	boundLogRows = 200
	boundLogAge  = 30 * 24 * time.Hour
	// boundLogNames is the most recipients an entry names; Reached counts all.
	boundLogNames = 32
)

// migrate13 adds version 13: the rates an operator set, and the record.
func migrate13(tx *sql.Tx) error {
	_, err := tx.Exec(`
CREATE TABLE rates(
 bound TEXT PRIMARY KEY,
 lim INTEGER NOT NULL,
 set_at TEXT NOT NULL,
 set_by TEXT NOT NULL
);
CREATE TABLE bound_log(
 id INTEGER PRIMARY KEY AUTOINCREMENT,
 kind TEXT NOT NULL CHECK(kind IN ('refused','rate')),
 actor TEXT NOT NULL,
 bound TEXT NOT NULL,
 lim INTEGER NOT NULL,
 first_at TEXT NOT NULL,
 last_at TEXT NOT NULL,
 count INTEGER NOT NULL,
 conv INTEGER NOT NULL,
 recipients TEXT NOT NULL,
 recipients_sum TEXT NOT NULL,
 reached INTEGER NOT NULL,
 free_at TEXT NOT NULL,
 was INTEGER NOT NULL,
 lim_start INTEGER NOT NULL,
 was_start INTEGER NOT NULL
);
CREATE INDEX bound_log_by_actor ON bound_log(kind, actor, last_at);`)
	return err
}

// rates is the bounds in force: the start values, with the operator's.
func rates(q querier, reg Reg) ([]Bound, error) {
	out := boundsOf(reg)
	for i := range out {
		b := &out[i]
		b.Start = b.Limit
		err := q.QueryRow(`SELECT lim, set_at, set_by FROM rates WHERE bound = ?`, b.Name).Scan(&b.Limit, &b.SetAt, &b.SetBy)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return nil, err
		}
	}
	return out, nil
}

// StartRates is the bounds of a registry's store in which nobody set a rate.
func StartRates(reg Reg) []Bound {
	out := boundsOf(reg)
	for i := range out {
		out[i].Start = out[i].Limit
	}
	return out
}

// Rates is the bounds in force in this store.
func (s *Store) Rates() (out []Bound, err error) {
	err = s.read(func(tx *sql.Tx) error {
		out, err = rates(tx, s.reg)
		return err
	})
	return out, err
}

// lowest is the lowest rate the bound takes.
func (b Bound) lowest() int {
	if b.Kind == kindCritical {
		return 0
	}
	return 1
}

// ParseRate reads a rate of the bound in its one spelling, or RateDefault
// as RateStart. The refusal does not repeat what was given.
func (b Bound) ParseRate(v string) (int, error) {
	if v == RateDefault {
		return RateStart, nil
	}
	if v == "0" {
		return 0, b.validRate(0)
	}
	n, ok := PositiveNumber(v)
	if !ok || n > RateMax {
		n = RateMax + 1
	}
	return int(n), b.validRate(int(n))
}

func (b Bound) validRate(n int) error {
	if n == RateStart || n >= b.lowest() && n <= RateMax {
		return nil
	}
	return refuse("invalid", "a rate is a whole number from %d to %d, or the word %s for the start value", b.lowest(), RateMax, RateDefault)
}

// ParseBound finds a bound of the registry by its kind and window. The
// refusal lists the bounds and does not repeat what was given.
func ParseBound(reg Reg, kind, window string) (Bound, error) {
	var all []string
	for _, b := range boundsOf(reg) {
		if b.Kind == kind && b.Per == window {
			return b, nil
		}
		all = append(all, b.Kind+" "+b.Per)
	}
	return Bound{}, refuse("invalid", "the bounds are: %s", strings.Join(all, ", "))
}

// RateChange is what a setting of a rate did.
type RateChange struct {
	Bound
	Was int `json:"was"`
	// Decides is the other rate of the same kind when it is the lower one
	// and so decides, for a minute's rate above its hour's.
	Decides string `json:"decides,omitempty"`
}

// SetRate sets a bound's rate for the whole store, for by; RateStart returns
// it to the start value. Only the operator's and the administrator's routes call
// it. A rate that is already so writes nothing.
func (s *Store) SetRate(kind, window string, limit int, by string) (RateChange, error) {
	b, err := ParseBound(s.reg, kind, window)
	if err != nil {
		return RateChange{}, err
	}
	if err := b.validRate(limit); err != nil {
		return RateChange{}, err
	}
	var out RateChange
	err = s.write(func(tx *sql.Tx) error {
		before, err := rates(tx, s.reg)
		if err != nil {
			return err
		}
		at := slices.IndexFunc(before, func(o Bound) bool { return o.Name == b.Name })
		was := before[at]
		now := s.now()
		same := was.SetAt == "" && limit == RateStart || was.SetAt != "" && limit == was.Limit
		if !same {
			lim := limit
			if limit == RateStart {
				lim = was.Start
				_, err = tx.Exec(`DELETE FROM rates WHERE bound = ?`, b.Name)
			} else {
				_, err = tx.Exec(`INSERT INTO rates(bound, lim, set_at, set_by) VALUES(?,?,?,?)
ON CONFLICT(bound) DO UPDATE SET lim = excluded.lim, set_at = excluded.set_at, set_by = excluded.set_by`, b.Name, limit, now, by)
			}
			if err != nil {
				return err
			}
			if err := s.step("rate"); err != nil {
				return err
			}
			if _, err := tx.Exec(`INSERT INTO bound_log(kind, actor, bound, lim, first_at, last_at, count, conv, recipients, recipients_sum, reached, free_at, was, lim_start, was_start)
VALUES('rate',?,?,?,?,?,1,0,'[]','',0,'',?,?,?)`, by, b.Name, lim, now, now, was.Limit, limit == RateStart, was.SetAt == ""); err != nil {
				return err
			}
			if err := trimBoundLog(tx, now, "rate", ""); err != nil {
				return err
			}
		}
		after, err := rates(tx, s.reg)
		if err != nil {
			return err
		}
		out = RateChange{Bound: after[at], Was: was.Limit}
		for _, o := range after {
			if o.Kind == b.Kind && o.Window != b.Window {
				minute, hour := after[at], o
				if o.Window < b.Window {
					minute, hour = o, after[at]
				}
				if minute.Limit > hour.Limit {
					out.Decides = hour.Name
				}
			}
		}
		return nil
	})
	return out, err
}

// HubSetRate is SetRate on the hub, the administrator's (the server's rule),
// recorded with the administrator's credential.
func (s *Store) HubSetRate(kind, window string, limit int, by HubActor) (RateChange, error) {
	if err := s.hubOnly(); err != nil {
		return RateChange{}, err
	}
	return s.SetRate(kind, window, limit, by.record())
}

// BoundEntry is one entry of the record: a burst of refused sends, or a
// change of a rate.
type BoundEntry struct {
	ID   int64  `json:"id"`
	Kind string `json:"kind"` // "refused" or "rate"
	// By is the sender of the refused sends, or who set the rate.
	By    string `json:"by"`
	Bound string `json:"bound"`
	Limit int    `json:"limit"`
	First string `json:"first"`
	Last  string `json:"last"`
	Count int64  `json:"count,omitempty"`
	// FreeAt is empty for a refusal at a rate of 0, which never frees.
	FreeAt string `json:"free_at,omitempty"`
	// Conversation is empty for a send that would have started one.
	Conversation string `json:"conversation,omitempty"`
	// To is at most 32 of the Reached names the message would have reached.
	To      []string `json:"to,omitempty"`
	Reached int      `json:"reached,omitempty"`
	// Was is the rate before a change; the two flags mark a start value.
	Was        int  `json:"was,omitempty"`
	LimitStart bool `json:"limit_is_start,omitempty"`
	WasStart   bool `json:"was_start,omitempty"`
}

// recordRefused puts a refused send into the record. It joins the last
// burst of the same sender, conversation, recipients, bound and rate while
// that burst's last refusal is younger than the bound's window.
func (s *Store) recordRefused(tx *sql.Tx, now, from string, conv int64, names []string, o over) error {
	to := slices.Clone(names)
	slices.Sort(to)
	// The burst is matched on all the names, of which the entry keeps 32. No
	// name holds a line break (Reg.ValidName).
	hash := sha256.Sum256([]byte(strings.Join(to, "\n")))
	sum := hex.EncodeToString(hash[:])
	to = to[:min(len(to), boundLogNames)]
	raw, err := json.Marshal(to)
	if err != nil {
		return err
	}
	since, err := timeBefore(now, o.Window)
	if err != nil {
		return err
	}
	free := "" // a rate of 0 never frees
	if o.Limit > 0 {
		free = o.free.Format(timeLayout)
	}
	res, err := tx.Exec(`UPDATE bound_log SET last_at = ?, count = count + 1, free_at = ? WHERE id = (
 SELECT id FROM bound_log WHERE kind = 'refused' AND actor = ? AND last_at > ? AND conv = ? AND recipients_sum = ? AND bound = ? AND lim = ? ORDER BY id DESC LIMIT 1)`,
		now, free, from, since, conv, sum, o.Name, o.Limit)
	if err != nil {
		return err
	}
	if err := s.step("refused"); err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil || n > 0 {
		return err
	}
	if _, err := tx.Exec(`INSERT INTO bound_log(kind, actor, bound, lim, first_at, last_at, count, conv, recipients, recipients_sum, reached, free_at, was, lim_start, was_start)
VALUES('refused',?,?,?,?,?,1,?,?,?,?,?,0,0,0)`, from, o.Name, o.Limit, now, now, conv, string(raw), sum, len(names), free); err != nil {
		return err
	}
	return trimBoundLog(tx, now, "refused", from)
}

// trimBoundLog keeps the record within its bounds after an entry of kind
// was added: by age for all, by number for this sender's refusals, or for
// the changes of every rate together (actor "").
func trimBoundLog(tx *sql.Tx, now, kind, actor string) error {
	since, err := timeBefore(now, boundLogAge)
	if err != nil {
		return err
	}
	if _, err := tx.Exec(`DELETE FROM bound_log WHERE last_at <= ?`, since); err != nil {
		return err
	}
	_, err = tx.Exec(`DELETE FROM bound_log WHERE kind = ? AND (? = '' OR actor = ?) AND id NOT IN (
 SELECT id FROM bound_log WHERE kind = ? AND (? = '' OR actor = ?) ORDER BY last_at DESC, id DESC LIMIT ?)`,
		kind, actor, actor, kind, actor, actor, boundLogRows)
	return err
}

func timeBefore(now string, d time.Duration) (string, error) {
	t, err := time.Parse(timeLayout, now)
	return t.Add(-d).Format(timeLayout), err
}

// BoundLog is a page of the record, the newest entry first. next is what
// the next page's Before is, 0 when no older entry is left.
func (s *Store) BoundLog(page HubPage) (out []BoundEntry, next int64, err error) {
	since, err := timeBefore(s.now(), boundLogAge)
	if err != nil {
		return nil, 0, err
	}
	err = s.read(func(tx *sql.Tx) error {
		rows, err := tx.Query(`SELECT id, kind, actor, bound, lim, first_at, last_at, count, conv, recipients, reached, free_at, was, lim_start, was_start
FROM bound_log WHERE last_at > ? AND (? = 0 OR id < ?) ORDER BY id DESC LIMIT ?`, since, page.Before, page.Before, page.sqlRows())
		if err != nil {
			return err
		}
		var more bool
		out, more, err = hubRows(rows, page, func() (BoundEntry, error) {
			var e BoundEntry
			var conv int64
			var to string
			if err := rows.Scan(&e.ID, &e.Kind, &e.By, &e.Bound, &e.Limit, &e.First, &e.Last, &e.Count, &conv, &to, &e.Reached, &e.FreeAt, &e.Was, &e.LimitStart, &e.WasStart); err != nil {
				return e, err
			}
			if e.Kind == "rate" {
				e.Count = 0
				return e, nil
			}
			e.By = s.reg.Name(e.By)
			if conv != 0 {
				e.Conversation = s.reg.Conv(conv)
			}
			if err := json.Unmarshal([]byte(to), &e.To); err != nil {
				return e, err
			}
			for i, n := range e.To {
				e.To[i] = s.reg.Name(n)
			}
			return e, nil
		})
		if more {
			next = out[len(out)-1].ID
		}
		return err
	})
	return out, next, err
}

// over is a bound a send would pass, when it frees (never at a rate of 0),
// and for a pair the recipient whose count it is.
type over struct {
	Bound
	free time.Time
	to   string
}

// refusal is what the sender is told: the bound, and when a send passes.
// Nothing wakes a session when a wait ends, so a long one says so.
func (o over) refusal(reg Reg, from string, conv int64, now string) error {
	at, err := time.Parse(timeLayout, now)
	if err != nil {
		return err
	}
	if o.Limit == 0 {
		return refuse("bound", "the operator has turned critical messages off on this machine (the bound %s is 0). Nothing was stored. Send it as important instead.", o.Name)
	}
	where := ""
	switch o.Kind {
	case "pair", kindCritical:
		where = " to " + reg.Name(o.to)
	case "conversation":
		where = " in " + reg.Conv(conv)
	}
	wait := int64((o.free.Sub(at) + time.Second - 1) / time.Second)
	next := fmt.Sprintf("Wait %d seconds in this turn, then send it again with the same idempotency_key.", wait)
	if wait > 60 {
		free := o.free.Add(time.Second - 1).Truncate(time.Second)
		next = fmt.Sprintf("A send will pass in %d seconds, at %s. Nothing wakes this session at that time. Send it again then with the same idempotency_key.", wait, free.Format(time.RFC3339))
	}
	if o.Kind == kindCritical {
		next += " Without critical, this bound does not count it."
	}
	return refuse("bound", "%s reached the bound %s (%d messages per %s%s). Nothing was stored. %s", reg.Name(from), o.Name, o.Limit, o.Per, where, next)
}
