package msgstore

// Waking a session for a message through the hub (docs/MESSAGES.md, "Waking
// through the hub"). The hub says which messages may wake a hub name and
// records nothing (HubWaiting, on the hub's store). The machine whose
// session is woken decides: its local store keeps the operator's setting,
// the bound and the record of each hub name (HubWake), by the hub's address
// and the name, apart from a local name of the same spelling.

import (
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"time"
)

const (
	// HubWaitMax is the longest wait_seconds of a wait at the hub.
	HubWaitMax = 60
	// HubWaitItems is the most messages one answer of the hub names, the
	// newest ones.
	HubWaitItems = 100
	// hubWakeRows and hubWakeAge bound the record of each hub name. The
	// rows are more than HubWaitItems, so the record of a message that an
	// answer still names is not trimmed for its number.
	hubWakeRows = 200
	hubWakeAge  = 30 * 24 * time.Hour
)

// HubWait is the hub's answer to a wait: the newest messages that may wake
// the name, and the mark of the whole set. It holds no subject, no text and
// no sender. The answer of a wait that ended with nothing new is empty.
type HubWait struct {
	Messages []string `json:"messages"`
	Mark     string   `json:"mark"`
}

// Valid reports whether the answer has the hub's form: at most
// HubWaitItems messages, each the address of a hub message, and a mark
// exactly when there are any.
func (w HubWait) Valid() bool {
	if len(w.Messages) > HubWaitItems || (len(w.Messages) > 0) != (w.Mark != "") || w.Mark != "" && !ValidHubMark(w.Mark) {
		return false
	}
	for _, m := range w.Messages {
		if _, _, err := HubReg.ParseMsg(m); err != nil {
			return false
		}
	}
	return true
}

// ValidHubMark is the form of a mark.
func ValidHubMark(v string) bool {
	if len(v) != 32 {
		return false
	}
	for _, r := range v {
		if !(r >= '0' && r <= '9' || r >= 'a' && r <= 'f') {
			return false
		}
	}
	return true
}

// HubWaiting is the messages that may wake the hub name now, by the rule of
// a local name (mayWake), for the session that holds its claim. It writes
// nothing.
func (s *Store) HubWaiting(name, session, handle string, by HubActor) (HubWait, error) {
	out := HubWait{Messages: []string{}}
	if err := s.hubOnly(); err != nil {
		return out, err
	}
	if err := s.reg.ValidName(name); err != nil {
		return out, err
	}
	err := s.read(func(tx *sql.Tx) error {
		if err := s.hubActAs(tx, name, holder{session: session, handle: handle, by: &by}); err != nil {
			return err
		}
		keys, err := mayWake(tx, name)
		if err != nil || len(keys) == 0 {
			return err
		}
		all := sha256.New()
		for i, k := range keys {
			addr := s.reg.Msg(k[0], k[1])
			fmt.Fprintln(all, addr)
			if i >= len(keys)-HubWaitItems {
				out.Messages = append(out.Messages, addr)
			}
		}
		out.Mark = hex.EncodeToString(all.Sum(nil)[:16])
		return nil
	})
	return out, err
}

// HubWaitAsk is one wait of the local service at the hub: for the hub name
// Name on the hub at Base, which the checkout is bound to, and the session.
type HubWaitAsk struct {
	Checkout, Session string
	Base, Name        string
	Known             string
	Seconds           int
}

// HubWaitAnswer is how a wait at the hub ended: State, and with it the
// refusal's code or the hub's answer.
type HubWaitAnswer struct {
	State string
	Code  string
	Wait  HubWait
}

// The ends of a wait at the hub.
const (
	HubWaitAnswered  = "answered"
	HubWaitNoAnswer  = "no_answer"
	HubWaitOldHub    = "old_hub"   // the hub's release has no wait
	HubWaitRefused   = "refused"   // by the hub, or by this machine for its hub entry
	HubWaitUnclaimed = "unclaimed" // this session holds no claim of the name: the hub was not asked, or its answer came after the claim ended
)

// migrate14 adds version 14: the waking settings and the record of wakes of
// the hub names whose sessions run on this machine.
func migrate14(tx *sql.Tx) error {
	_, err := tx.Exec(`
CREATE TABLE hub_wake_settings(
 base TEXT NOT NULL,
 name TEXT NOT NULL,
 enabled INTEGER NOT NULL CHECK(enabled IN (0,1)),
 per_hour INTEGER NOT NULL,
 updated_at TEXT NOT NULL,
 updated_by TEXT NOT NULL,
 PRIMARY KEY(base, name)
);
CREATE TABLE hub_wakes(
 base TEXT NOT NULL,
 name TEXT NOT NULL,
 message TEXT NOT NULL,
 at TEXT NOT NULL,
 wake INTEGER NOT NULL,
 reason TEXT NOT NULL CHECK(reason IN ('woke','over')),
 PRIMARY KEY(base, name, message)
);
CREATE INDEX hub_wakes_by_name ON hub_wakes(base, name, at);`)
	return err
}

// ValidHubBase refuses an address of a hub that is not in the one form
// HubBase gives.
func ValidHubBase(base string) error {
	if base == "" || HubBase(base) != base {
		return refuse("invalid", "hub_base is the hub's address, https:// and its host")
	}
	return nil
}

func hubWakeSetting(q querier, base, name string) (WakeSetting, error) {
	ws := WakeSetting{Name: name, Address: HubReg.Name(name), PerHour: WakeBound}
	var on int
	err := q.QueryRow(`SELECT enabled, per_hour, updated_at, updated_by FROM hub_wake_settings WHERE base = ? AND name = ?`, base, name).
		Scan(&on, &ws.PerHour, &ws.UpdatedAt, &ws.UpdatedBy)
	if errors.Is(err, sql.ErrNoRows) {
		return ws, nil
	}
	ws.On = on == 1
	return ws, err
}

// validHubWakeName refuses a call of the local store's hub wakes on a hub's
// store, and a base or a name out of form.
func (s *Store) validHubWakeName(base, name string) error {
	if s.registry != RegistryLocal {
		return errors.New("the wakes of hub names are kept by the machine that is woken")
	}
	if err := ValidHubBase(base); err != nil {
		return err
	}
	return HubReg.ValidName(name)
}

// HubWakeSetting is the setting of the hub name on the hub at base.
func (s *Store) HubWakeSetting(base, name string) (ws WakeSetting, err error) {
	if err := s.validHubWakeName(base, name); err != nil {
		return ws, err
	}
	err = s.read(func(tx *sql.Tx) error {
		ws, err = hubWakeSetting(tx, base, name)
		return err
	})
	return ws, err
}

// SetHubWake turns waking on or off for a hub name on this machine.
func (s *Store) SetHubWake(base, name string, on bool, by string) (WakeSetting, error) {
	return s.putHubWake(base, name, by, func(ws *WakeSetting) { ws.On = on })
}

// SetHubWakeBound sets a hub name's bound of wakes in an hour here.
func (s *Store) SetHubWakeBound(base, name string, perHour int, by string) (WakeSetting, error) {
	if perHour < 1 || perHour > WakeBoundMax {
		return WakeSetting{}, refuse("invalid", "the bound of wakes is from 1 to %d in an hour; to stop waking a name, turn it off", WakeBoundMax)
	}
	return s.putHubWake(base, name, by, func(ws *WakeSetting) { ws.PerHour = perHour })
}

func (s *Store) putHubWake(base, name, by string, edit func(*WakeSetting)) (out WakeSetting, err error) {
	if err := s.validHubWakeName(base, name); err != nil {
		return out, err
	}
	err = s.write(func(tx *sql.Tx) error {
		ws, err := hubWakeSetting(tx, base, name)
		if err != nil {
			return err
		}
		edit(&ws)
		ws.UpdatedAt, ws.UpdatedBy = s.now(), by
		if _, err := tx.Exec(`INSERT INTO hub_wake_settings(base, name, enabled, per_hour, updated_at, updated_by) VALUES(?, ?, ?, ?, ?, ?)
ON CONFLICT(base, name) DO UPDATE SET enabled = excluded.enabled, per_hour = excluded.per_hour, updated_at = excluded.updated_at, updated_by = excluded.updated_by`,
			base, name, ws.On, ws.PerHour, ws.UpdatedAt, ws.UpdatedBy); err != nil {
			return err
		}
		out = ws
		return nil
	})
	return out, err
}

// HubWakes is the record of a hub name's wakes here, newest first.
func (s *Store) HubWakes(base, name string) (out []WakeRecord, err error) {
	if err := s.validHubWakeName(base, name); err != nil {
		return nil, err
	}
	err = s.read(func(tx *sql.Tx) error {
		rows, err := tx.Query(`SELECT message, at, wake, reason FROM hub_wakes WHERE base = ? AND name = ? ORDER BY at DESC, rowid DESC`, base, name)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			r := WakeRecord{Name: name}
			if err := rows.Scan(&r.Message, &r.At, &r.Wake, &r.Reason); err != nil {
				return err
			}
			conv, _, err := HubReg.ParseMsg(r.Message)
			if err != nil {
				return err
			}
			r.Conversation, r.Over = HubReg.Conv(conv), r.Reason == WakeOver
			out = append(out, r)
		}
		return rows.Err()
	})
	return out, err
}

// HubWake decides on the hub's answer for a hub name: WakeYes when a
// message without a record here waits, waking is on, may allows it and the
// name is under its bound. Every such message gets one record, and together
// they are one wake; at the bound each is recorded as over it, and never
// wakes later. may is asked inside the transaction, after the messages are
// chosen: false (a turn runs) records nothing.
func (s *Store) HubWake(base, name string, waiting []string, may func() bool) (out WakeAnswer, err error) {
	if err := s.validHubWakeName(base, name); err != nil {
		return out, err
	}
	err = s.write(func(tx *sql.Tx) error {
		ws, err := hubWakeSetting(tx, base, name)
		if err != nil {
			return err
		}
		if !ws.On {
			out = WakeOff
			return nil
		}
		var fresh []string
		for _, m := range waiting {
			var n int
			if err := tx.QueryRow(`SELECT COUNT(*) FROM hub_wakes WHERE base = ? AND name = ? AND message = ?`, base, name, m).Scan(&n); err != nil {
				return err
			}
			if n == 0 {
				fresh = append(fresh, m)
			}
		}
		if len(fresh) == 0 || !may() {
			return nil
		}
		now := s.clockNow().UTC()
		at := now.Format(timeLayout)
		var woken int
		if err := tx.QueryRow(`SELECT COUNT(DISTINCT wake) FROM hub_wakes WHERE base = ? AND name = ? AND reason = 'woke' AND at > ?`,
			base, name, now.Add(-time.Hour).Format(timeLayout)).Scan(&woken); err != nil {
			return err
		}
		var wake int64
		reason := WakeOver
		if woken < ws.PerHour {
			if err := tx.QueryRow(`SELECT COALESCE(MAX(wake), 0) + 1 FROM hub_wakes WHERE base = ? AND name = ?`, base, name).Scan(&wake); err != nil {
				return err
			}
			reason = WakeWoke
		}
		for _, m := range fresh {
			if _, err := tx.Exec(`INSERT INTO hub_wakes(base, name, message, at, wake, reason) VALUES(?, ?, ?, ?, ?, ?)`,
				base, name, m, at, wake, reason); err != nil {
				return err
			}
		}
		// The wakes of the last hour stay whatever their number: the bound
		// counts them.
		if _, err := tx.Exec(`DELETE FROM hub_wakes WHERE base = ? AND name = ? AND (at < ? OR at <= ? AND rowid NOT IN
(SELECT rowid FROM hub_wakes WHERE base = ? AND name = ? ORDER BY at DESC, rowid DESC LIMIT ?))`,
			base, name, now.Add(-hubWakeAge).Format(timeLayout), now.Add(-time.Hour).Format(timeLayout), base, name, hubWakeRows); err != nil {
			return err
		}
		if reason == WakeWoke {
			out = WakeYes
		}
		return nil
	})
	return out, err
}
