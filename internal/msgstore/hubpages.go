package msgstore

import (
	"database/sql"
	"encoding/json"
	"math"
	"strconv"
	"strings"
)

// The bounds of the hub's answers for a name's history and for the list of
// names: a page holds at most HubPageRows rows and about HubPageBytes of
// them, and an answer without pages at most HubAnswerBytes, which is what
// the commands of every release read.
const (
	HubPageRows    = 200
	HubPageBytes   = 512 << 10
	HubAnswerBytes = 1 << 20
)

// HubPage says which rows a read of hub names gives.
type HubPage struct {
	// Rows is the most rows of a page, 1 to HubPageRows. 0 asks for every
	// row, and is refused when they pass HubAnswerBytes.
	Rows int
	// Before is the event a page of a history ends before; 0 starts at the
	// newest one.
	Before int64
	// After is the name a page of the list starts after.
	After string
}

// ErrHubTooLarge is the refusal of a whole answer above HubAnswerBytes. A
// command of an earlier release, which asks for no page, shows this text.
var ErrHubTooLarge = &Refusal{Kind: "page_required", Reason: "the whole answer is larger than the 1 MiB the hub gives at once. A newer aimem reads it in pages: upgrade aimem on the machine this command ran on (a program gives the parameter limit)"}

// ValidHubAfter checks the name a page of the list starts after. It is a
// position, so a name no longer accepted by a register is one too.
func ValidHubAfter(name string) error {
	if name == "" || len(name) > 64 {
		return refuse("invalid", "after is a name of 1 to 64 characters")
	}
	if strings.Trim(name, "abcdefghijklmnopqrstuvwxyz0123456789-.") != "" {
		return refuse("invalid", "after is not a name: %s", quote(name))
	}
	return nil
}

// PositiveNumber reads a number above 0 in its one spelling: digits, no
// sign, no leading zero.
func PositiveNumber(v string) (int64, bool) {
	n, err := strconv.ParseInt(v, 10, 64)
	return n, err == nil && n > 0 && strconv.FormatInt(n, 10) == v
}

// hubRows reads rows up to the page's end. more reports a row left out.
func hubRows[T any](rows *sql.Rows, page HubPage, scan func() (T, error)) (out []T, more bool, err error) {
	defer rows.Close()
	limit := HubPageBytes
	if page.Rows == 0 {
		limit = HubAnswerBytes
	}
	out = []T{}
	size := 0
	for rows.Next() {
		v, err := scan()
		if err != nil {
			return nil, false, err
		}
		raw, err := json.Marshal(v)
		if err != nil {
			return nil, false, err
		}
		size += len(raw) + 1
		if len(out) > 0 && (size > limit || len(out) == page.Rows) {
			if page.Rows == 0 {
				return nil, false, ErrHubTooLarge
			}
			return out, true, nil
		}
		out = append(out, v)
	}
	return out, false, rows.Err()
}

// sqlRows is a page's LIMIT: one row more than the page, which tells a last
// page from another, or no limit.
func (p HubPage) sqlRows() int {
	if p.Rows == 0 {
		return -1
	}
	return p.Rows + 1
}

// HubList lists the hub names by may read, in name order: every one for the
// administrator, a hub user's own for their token. next is the name the
// next page starts after, empty when none is left.
func (s *Store) HubList(by HubActor, page HubPage) (names []Name, next string, err error) {
	if err := s.hubOnly(); err != nil {
		return nil, "", err
	}
	if !by.Admin && by.UserID == "" {
		return []Name{}, "", nil
	}
	rows, err := s.db.Query(`SELECT `+nameColumns+` FROM names n JOIN claims c USING(name) WHERE n.registry = ? AND (? OR n.owner = ?) AND n.name > ? ORDER BY n.name LIMIT ?`,
		s.registry, by.Admin, by.UserID, page.After, page.sqlRows())
	if err != nil {
		return nil, "", err
	}
	names, more, err := hubRows(rows, page, func() (Name, error) { return scanName(rows) })
	if more {
		next = names[len(names)-1].Name
	}
	return names, next, err
}

// HubEvents is a hub name's history for by, as HubGet decides who reads it:
// a page newest first, or the whole history oldest first. next is what the
// next page's Before is, 0 when no older event is left.
func (s *Store) HubEvents(name string, by HubActor, page HubPage) (events []Event, next int64, err error) {
	if _, err := s.HubGet(name, by); err != nil {
		return nil, 0, err
	}
	before := page.Before
	if before == 0 {
		before = math.MaxInt64
	}
	order := "DESC"
	if page.Rows == 0 {
		order = "ASC"
	}
	rows, err := s.db.Query(`SELECT id, at, actor, action, detail FROM name_events WHERE name = ? AND id < ? ORDER BY id `+order+` LIMIT ?`,
		name, before, page.sqlRows())
	if err != nil {
		return nil, 0, err
	}
	var ids []int64
	events, more, err := hubRows(rows, page, func() (e Event, err error) {
		var id int64
		err = rows.Scan(&id, &e.At, &e.Actor, &e.Action, &e.Detail)
		ids = append(ids, id)
		return e, err
	})
	if more {
		next = ids[len(events)-1]
	}
	return events, next, err
}
