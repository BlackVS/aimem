package msgstore

// Waking an idle session (docs/DESIGN-agent-messaging.md, section 6a, rules
// W1 to W3). A waiter asks whether a message that may wake waits for its
// name; the answer is only yes or no, and it delivers nothing and changes
// no status. A message may wake when it is reply_required or important
// (W1), no delivery point has given it to the name yet (status accepted),
// the name is admitted to its conversation, the conversation is not held,
// waking is on for the name (W2), and it has not woken the name or stayed
// over the bound before. A yes covers every such message at that moment:
// each gets a record, and together they count as one wake toward the
// name's bound in a sliding hour (W3). At the bound, each gets a record
// marked over the bound and never wakes later. A message that meets its
// recipient's session in a turn, or waking turned off, gets a record that
// says so; it counts toward nothing and may still wake later.

import (
	"database/sql"
	"errors"
	"time"
)

// WakeBound is a name's bound of wakes in an hour until the operator sets
// another (W3).
const WakeBound = 20

// WakeBoundMax is the highest bound the operator may set.
const WakeBoundMax = 360

// WakeSetting is the operator's setting for one name. A name without a
// stored setting has waking off and the default bound.
type WakeSetting struct {
	Name      string `json:"name"`
	Address   string `json:"address"`
	On        bool   `json:"on"`
	PerHour   int    `json:"per_hour"`
	UpdatedAt string `json:"updated_at,omitempty"`
	UpdatedBy string `json:"updated_by,omitempty"`
}

// WakeRecord is one message's record for one name, its latest outcome:
// Reason is one of the Wake* reasons below. It holds no subject and no
// text.
type WakeRecord struct {
	Name         string `json:"name"`
	Conversation string `json:"conversation"`
	Message      string `json:"message"`
	At           string `json:"at"`
	Wake         int64  `json:"wake,omitempty"`
	Over         bool   `json:"over"`
	Reason       string `json:"reason"`
}

// The reasons of a record. Only WakeWoke counts toward the bound (W3).
// WakeWoke and WakeOver are final: such a message never wakes the name
// again. A record WakeInTurn or WakeOffReason is replaced when the message
// later wakes the name or stays over the bound.
const (
	WakeWoke      = "woke"    // the message woke the name
	WakeOver      = "over"    // the name was at its bound; the message waits for an ordinary point
	WakeInTurn    = "in_turn" // the name's session was in a turn, whose end gives the message
	WakeOffReason = "off"     // waking was off for the name
)

// WakeAnswer is what one check finds.
type WakeAnswer int

const (
	// WakeNothing: nothing may wake now; a waiter keeps waiting.
	WakeNothing WakeAnswer = iota
	// WakeYes: something waits; its wake is recorded.
	WakeYes
	// WakeOff: waking is off for the name; a waiter ends.
	WakeOff
)

// migrate6 adds version 6: the operator's waking settings per name and the
// record of wakes. A store from version 5 has waking off for every name.
func migrate6(tx *sql.Tx) error {
	_, err := tx.Exec(`
CREATE TABLE wake_settings(
 name TEXT PRIMARY KEY REFERENCES names(name),
 enabled INTEGER NOT NULL CHECK(enabled IN (0,1)),
 per_hour INTEGER NOT NULL,
 updated_at TEXT NOT NULL,
 updated_by TEXT NOT NULL
);
CREATE TABLE wakes(
 conv INTEGER NOT NULL,
 seq INTEGER NOT NULL,
 name TEXT NOT NULL,
 at TEXT NOT NULL,
 wake INTEGER NOT NULL,
 over INTEGER NOT NULL CHECK(over IN (0,1)),
 PRIMARY KEY(conv, seq, name),
 FOREIGN KEY(conv, seq) REFERENCES messages(conv, seq)
);
CREATE INDEX wakes_by_name ON wakes(name, at);`)
	return err
}

// migrate8 adds version 8: the reason of each record of a wake, and the
// names whose sends a hold refused, for the notice of its release. A
// record from version 7 is a wake, or a stay over the bound; a hold from
// version 7 knows the name that hit its bound.
func migrate8(tx *sql.Tx) error {
	_, err := tx.Exec(`
ALTER TABLE wakes ADD COLUMN reason TEXT NOT NULL DEFAULT 'woke' CHECK(reason IN ('woke','over','in_turn','off'));
UPDATE wakes SET reason = 'over' WHERE over = 1;
CREATE TABLE hold_refused(
 hold INTEGER NOT NULL REFERENCES holds(id),
 name TEXT NOT NULL,
 PRIMARY KEY(hold, name)
);
INSERT INTO hold_refused(hold, name) SELECT id, by_name FROM holds;`)
	return err
}

// wakeSetting reads a name's setting, the default when none is stored.
func wakeSetting(q querier, reg Reg, name string) (WakeSetting, error) {
	ws := WakeSetting{Name: name, Address: reg.Name(name), PerHour: WakeBound}
	var on int
	err := q.QueryRow(`SELECT enabled, per_hour, updated_at, updated_by FROM wake_settings WHERE name = ?`, name).Scan(&on, &ws.PerHour, &ws.UpdatedAt, &ws.UpdatedBy)
	if errors.Is(err, sql.ErrNoRows) {
		return ws, nil
	}
	ws.On = on == 1
	return ws, err
}

// SetWake turns waking on or off for a registered name; by is who did it.
func (s *Store) SetWake(name string, on bool, by string) (WakeSetting, error) {
	return s.putWake(name, by, func(ws *WakeSetting) { ws.On = on })
}

// SetWakeBound sets a registered name's bound of wakes in an hour.
func (s *Store) SetWakeBound(name string, perHour int, by string) (WakeSetting, error) {
	if perHour < 1 || perHour > WakeBoundMax {
		return WakeSetting{}, refuse("invalid", "the bound of wakes is from 1 to %d in an hour; to stop waking a name, turn it off", WakeBoundMax)
	}
	return s.putWake(name, by, func(ws *WakeSetting) { ws.PerHour = perHour })
}

func (s *Store) putWake(name, by string, edit func(*WakeSetting)) (WakeSetting, error) {
	var out WakeSetting
	err := s.write(func(tx *sql.Tx) error {
		if err := s.reg.ValidName(name); err != nil {
			return err
		}
		var n int
		if err := tx.QueryRow(`SELECT COUNT(*) FROM names WHERE name = ? AND registry = ?`, name, s.registry).Scan(&n); err != nil {
			return err
		}
		if n == 0 {
			return refuse("not_found", "no name %s is registered", s.reg.Name(name))
		}
		ws, err := wakeSetting(tx, s.reg, name)
		if err != nil {
			return err
		}
		edit(&ws)
		ws.UpdatedAt, ws.UpdatedBy = s.now(), by
		on := 0
		if ws.On {
			on = 1
		}
		if _, err := tx.Exec(`INSERT INTO wake_settings(name, enabled, per_hour, updated_at, updated_by) VALUES(?, ?, ?, ?, ?)
ON CONFLICT(name) DO UPDATE SET enabled = excluded.enabled, per_hour = excluded.per_hour, updated_at = excluded.updated_at, updated_by = excluded.updated_by`,
			name, on, ws.PerHour, ws.UpdatedAt, ws.UpdatedBy); err != nil {
			return err
		}
		out = ws
		return nil
	})
	return out, err
}

// WakeSettings is every registered name's setting, or one name's.
func (s *Store) WakeSettings(name string) ([]WakeSetting, error) {
	var out []WakeSetting
	err := s.read(func(tx *sql.Tx) error {
		rows, err := tx.Query(`SELECT name FROM names WHERE registry = ? AND (? = '' OR name = ?) ORDER BY name`, s.registry, name, name)
		if err != nil {
			return err
		}
		var names []string
		for rows.Next() {
			var n string
			if err := rows.Scan(&n); err != nil {
				rows.Close()
				return err
			}
			names = append(names, n)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		if name != "" && len(names) == 0 {
			return refuse("not_found", "no name %s is registered", s.reg.Name(name))
		}
		for _, n := range names {
			ws, err := wakeSetting(tx, s.reg, n)
			if err != nil {
				return err
			}
			out = append(out, ws)
		}
		return nil
	})
	return out, err
}

// Wakes lists the records, newest first, of every name or of one.
func (s *Store) Wakes(name string) ([]WakeRecord, error) {
	var out []WakeRecord
	err := s.read(func(tx *sql.Tx) error {
		rows, err := tx.Query(`SELECT name, conv, seq, at, wake, over, reason FROM wakes WHERE ? = '' OR name = ? ORDER BY at DESC, conv DESC, seq DESC`, name, name)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var r WakeRecord
			var conv, seq int64
			if err := rows.Scan(&r.Name, &conv, &seq, &r.At, &r.Wake, &r.Over, &r.Reason); err != nil {
				return err
			}
			r.Conversation, r.Message = s.reg.Conv(conv), s.reg.Msg(conv, seq)
			out = append(out, r)
		}
		return rows.Err()
	})
	return out, err
}

// Wake is one check of a waiter: the session must hold the name's claim,
// refused as every call of an agent is before any message is read. Then,
// in the same transaction, it records what it finds. inTurn is the
// service's reading of the session's turn, asked inside the transaction,
// after the messages are chosen, so a check that writes after a prompt's
// mark reads it: in a turn nothing wakes and nothing counts, since the
// turn's end gives the messages; each gets a record that says so.
func (s *Store) Wake(name, session string, inTurn func() bool) (WakeAnswer, error) {
	var out WakeAnswer
	err := s.write(func(tx *sql.Tx) error {
		if err := s.actAs(tx, name, holder{session: session}); err != nil {
			return err
		}
		ws, err := wakeSetting(tx, s.reg, name)
		if err != nil {
			return err
		}
		keys, err := mayWake(tx, name)
		if err != nil {
			return err
		}
		now := s.clockNow().UTC()
		at := now.Format(timeLayout)
		running := ws.On && inTurn()
		if !ws.On || running {
			reason := WakeInTurn
			out = WakeNothing
			if !ws.On {
				reason, out = WakeOffReason, WakeOff
			}
			for _, k := range keys {
				if _, err := tx.Exec(`INSERT INTO wakes(conv, seq, name, at, wake, over, reason) VALUES(?, ?, ?, ?, 0, 0, ?)
ON CONFLICT(conv, seq, name) DO UPDATE SET at = excluded.at, reason = excluded.reason WHERE wakes.reason IN ('in_turn','off') AND wakes.reason != excluded.reason`, k[0], k[1], name, at, reason); err != nil {
					return err
				}
			}
			return nil
		}
		if len(keys) == 0 {
			out = WakeNothing
			return nil
		}
		var woken int
		if err := tx.QueryRow(`SELECT COUNT(DISTINCT wake) FROM wakes WHERE name = ? AND reason = 'woke' AND at > ?`,
			name, now.Add(-time.Hour).Format(timeLayout)).Scan(&woken); err != nil {
			return err
		}
		var wake int64
		over, reason := 1, WakeOver
		if woken < ws.PerHour {
			if err := tx.QueryRow(`SELECT COALESCE(MAX(wake), 0) + 1 FROM wakes WHERE name = ?`, name).Scan(&wake); err != nil {
				return err
			}
			over, reason = 0, WakeWoke
		}
		for _, k := range keys {
			if _, err := tx.Exec(`INSERT INTO wakes(conv, seq, name, at, wake, over, reason) VALUES(?, ?, ?, ?, ?, ?, ?)
ON CONFLICT(conv, seq, name) DO UPDATE SET at = excluded.at, wake = excluded.wake, over = excluded.over, reason = excluded.reason`, k[0], k[1], name, at, wake, over, reason); err != nil {
				return err
			}
		}
		if over == 0 {
			out = WakeYes
		}
		return nil
	})
	return out, err
}

// mayWake is every message that may wake the name now, oldest first: by
// the admission rule of waitingFor, not yet given at a delivery point, not
// in a held conversation, not the service's notice of a hold (a release
// expires it, but one that a release of 0.18.0 or earlier left unread is
// still accepted), and with no final record (woke, or over the bound) for
// the name yet.
func mayWake(tx *sql.Tx, name string) ([][2]int64, error) {
	rows, err := tx.Query(`SELECT m.conv, m.seq FROM recipients r
JOIN messages m ON m.conv = r.conv AND m.seq = r.seq
JOIN admissions a ON a.conv = m.conv AND a.name = r.name
 AND a.id = (SELECT MAX(id) FROM admissions b WHERE b.conv = a.conv AND b.name = a.name)
WHERE r.name = ? AND r.status = 'accepted' AND a.action = 'added' AND m.seq >= a.from_seq
 AND (m.reply_required = 1 OR m.important = 1)
 AND NOT EXISTS (SELECT 1 FROM holds h WHERE h.conv = m.conv AND h.released_at = '')
 AND NOT (m.sender = ? AND m.retry_key LIKE 'hold-%')
 AND NOT EXISTS (SELECT 1 FROM wakes w WHERE w.conv = m.conv AND w.seq = m.seq AND w.name = r.name AND w.reason IN ('woke','over'))
ORDER BY m.at, m.conv, m.seq`, name, ServiceSender)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out [][2]int64
	for rows.Next() {
		var k [2]int64
		if err := rows.Scan(&k[0], &k[1]); err != nil {
			return nil, err
		}
		out = append(out, k)
	}
	return out, rows.Err()
}
