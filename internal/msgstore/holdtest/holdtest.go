// Package holdtest puts into a messages database the hold that aimem made up
// to version 0.29.0, when a bound held its conversation. No later version
// makes one, so the tests of what a hold left behind does write it here.
// Only tests import it.
package holdtest

import (
	"database/sql"
	"fmt"
	"net/url"
	"path/filepath"
	"strings"
	"time"

	"aimem/internal/uuidv7"

	_ "modernc.org/sqlite"
)

// Hold is a hold at the bound Bound, whose limit is Limit, on the
// conversation Conv of the registry Reg ("local" or "hub"). Refused are the
// names whose sends it refused, the first the one that reached the bound.
type Hold struct {
	Reg         string
	Conv        int64
	Bound, Kind string
	Key         string
	Limit       int
	At          time.Time
	Refused     []string
}

// Insert writes the hold and its notice to every participant, as 0.28.0 did.
func Insert(tx *sql.Tx, h Hold) error {
	at := h.At.UTC().Format("2006-01-02T15:04:05.000000Z")
	res, err := tx.Exec(`INSERT INTO holds(conv, bound, kind, key, lim, by_name, held_at, refused, last_refused, released_at, released_by, released_seq)
VALUES(?,?,?,?,?,?,?,?,?,'','',0)`, h.Conv, h.Bound, h.Kind, h.Key, h.Limit, h.Refused[0], at, len(h.Refused), at)
	if err != nil {
		return err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return err
	}
	for _, n := range h.Refused {
		if _, err := tx.Exec(`INSERT INTO hold_refused(hold, name) VALUES(?, ?)`, id, n); err != nil {
			return err
		}
	}
	var seq int64
	if err := tx.QueryRow(`SELECT next_seq FROM conversations WHERE num = ?`, h.Conv).Scan(&seq); err != nil {
		return err
	}
	who := fmt.Sprintf("the operator releases it with `aimem conversations release local:c%d`", h.Conv)
	if h.Reg == "hub" {
		who = fmt.Sprintf("the hub's administrator releases it with `aimem conversations hub release hub:c%d --hold N`, N from `aimem conversations hub held`", h.Conv)
	}
	text := fmt.Sprintf("This conversation is held: %s:%s reached the bound %s (%d). Every send to it is refused until %s. Reading is not held. Do not answer this notice.",
		h.Reg, h.Refused[0], h.Bound, h.Limit, who)
	if _, err := tx.Exec(`INSERT INTO messages(conv, seq, id, sender, to_all, subject, body, reply_to, important, reply_required, reply_by, refs, retry_key, content_digest, at)
VALUES(?,?,?,'_service',1,'conversation held',?,0,1,0,'','[]',?,'',?)`, h.Conv, seq, uuidv7.New(), text, fmt.Sprintf("hold-%d", id), at); err != nil {
		return err
	}
	if _, err := tx.Exec(`INSERT INTO recipients(conv, seq, name, status, reason, updated_at)
SELECT a.conv, ?, a.name, 'accepted', '', ? FROM admissions a
WHERE a.conv = ? AND a.action = 'added' AND a.id = (SELECT MAX(id) FROM admissions b WHERE b.conv = a.conv AND b.name = a.name)`, seq, at, h.Conv); err != nil {
		return err
	}
	_, err = tx.Exec(`UPDATE conversations SET next_seq = next_seq + 1 WHERE num = ?`, h.Conv)
	return err
}

// Write is Insert into the database file at path, also while a service has
// it open.
func Write(path string, h Hold) error {
	p := filepath.ToSlash(path)
	if !strings.HasPrefix(p, "/") {
		p = "/" + p
	}
	db, err := sql.Open("sqlite", (&url.URL{Scheme: "file", Path: p}).String()+"?_txlock=immediate&_pragma=busy_timeout(5000)&_pragma=foreign_keys(ON)")
	if err != nil {
		return err
	}
	defer db.Close()
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := Insert(tx, h); err != nil {
		return err
	}
	return tx.Commit()
}
