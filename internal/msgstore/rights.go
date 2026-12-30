package msgstore

import (
	"database/sql"
	"errors"
)

// The rights between owners (the hub channel's part H4, docs/MESSAGES.md,
// "Rights between owners"). A right is one row: the name sender may write
// to the hub name name, which belongs to another owner. Its owner gives
// and withdraws it; the administrator lists and withdraws, and never
// gives. A right is keyed by names, never by a hub user: a name is never
// deleted and never changes its owner, so a removed hub user changes no
// right. The sender need not be registered when the right is given, so
// giving tells nothing about other owners' names.

// migrate11 adds version 11: the rights table, and the two records of a
// right's giving and withdrawal in a name's history. SQLite cannot change
// a CHECK, so name_events is rebuilt with its rows and its index, as step
// 7 did. On a machine's own store the table stays empty.
func migrate11(tx *sql.Tx) error {
	_, err := tx.Exec(`
CREATE TABLE rights(
 name TEXT NOT NULL REFERENCES names(name),
 sender TEXT NOT NULL,
 given_at TEXT NOT NULL,
 PRIMARY KEY(name, sender)
);
CREATE INDEX rights_by_sender ON rights(sender, name);
CREATE TABLE name_events_v11(
 id INTEGER PRIMARY KEY AUTOINCREMENT,
 name TEXT NOT NULL,
 at TEXT NOT NULL,
 actor TEXT NOT NULL,
 action TEXT NOT NULL CHECK(action IN ('registered','disabled','enabled','key_reissued','key_revoked','claimed','taken_over','claim_refused','released','replaced','allowed','disallowed')),
 detail TEXT NOT NULL
);
INSERT INTO name_events_v11(id, name, at, actor, action, detail) SELECT id, name, at, actor, action, detail FROM name_events;
DROP TABLE name_events;
ALTER TABLE name_events_v11 RENAME TO name_events;
CREATE INDEX name_events_by_name ON name_events(name, id);`)
	return err
}

// Right is one right as `rights` shows it to the name's owner or the
// administrator: the sender exactly as it was given, and when. It never
// says whether the sender is registered, whose it is or its state.
type Right struct {
	Name    string `json:"name"`
	Sender  string `json:"sender"`
	GivenAt string `json:"given_at"`
}

// errAdminGives is the administrator's one answer to giving a right.
var errAdminGives = refuse("owner_only", "the hub's administrator does not give a right: the name's owner does")

// rightArgs checks a right's two names: each a well-formed hub name, in
// either spelling, and not the same.
func (s *Store) rightArgs(name, sender string) (string, string, error) {
	if err := s.hubOnly(); err != nil {
		return "", "", err
	}
	if err := s.reg.ValidName(name); err != nil {
		return "", "", err
	}
	snd, err := s.reg.ParseName(sender)
	if err != nil {
		return "", "", err
	}
	if snd == name {
		return "", "", refuse("invalid", "a name does not need a right to itself")
	}
	return name, snd, nil
}

// HubAllow gives sender the right to write to name, for name's owner. A
// right that stands is given again with the same answer, so a rerun after
// a lost answer completes the call and changes nothing. The answer is the
// same whether sender is registered, and whoever's it is.
func (s *Store) HubAllow(name, sender string, by HubActor) (Right, error) {
	name, sender, err := s.rightArgs(name, sender)
	if err != nil {
		return Right{}, err
	}
	if by.Admin {
		return Right{}, errAdminGives
	}
	var out Right
	err = s.write(func(tx *sql.Tx) error {
		if err := s.rightOwner(tx, name, by, false); err != nil {
			return err
		}
		res, err := tx.Exec(`INSERT OR IGNORE INTO rights(name, sender, given_at) VALUES(?,?,?)`, name, sender, s.now())
		if err != nil {
			return err
		}
		if n, err := res.RowsAffected(); err != nil {
			return err
		} else if n == 1 {
			if err := s.step("allow"); err != nil {
				return err
			}
			if err := s.event(tx, name, by.record(), "allowed", "sender "+s.reg.Name(sender)); err != nil {
				return err
			}
		}
		out, err = readRight(tx, s.reg, name, sender)
		return err
	})
	return out, err
}

// HubDisallow withdraws sender's right to write to name, for name's owner
// or the administrator. A right that does not stand answers the same, so
// a rerun completes the call; what was sent under the right stays.
func (s *Store) HubDisallow(name, sender string, by HubActor) error {
	name, sender, err := s.rightArgs(name, sender)
	if err != nil {
		return err
	}
	return s.write(func(tx *sql.Tx) error {
		if err := s.rightOwner(tx, name, by, true); err != nil {
			return err
		}
		res, err := tx.Exec(`DELETE FROM rights WHERE name = ? AND sender = ?`, name, sender)
		if err != nil {
			return err
		}
		if n, err := res.RowsAffected(); err != nil {
			return err
		} else if n == 1 {
			if err := s.step("disallow"); err != nil {
				return err
			}
			return s.event(tx, name, by.record(), "disallowed", "sender "+s.reg.Name(sender))
		}
		return nil
	})
}

// HubRights lists the rights on name, or with name empty on every name by
// may read: the owner's own names, or every name for the administrator.
func (s *Store) HubRights(name string, by HubActor) ([]Right, error) {
	if err := s.hubOnly(); err != nil {
		return nil, err
	}
	if name != "" {
		if err := s.reg.ValidName(name); err != nil {
			return nil, err
		}
	}
	out := []Right{}
	err := s.read(func(tx *sql.Tx) error {
		q := `SELECT r.name, r.sender, r.given_at FROM rights r JOIN names n ON n.name = r.name AND n.registry = ?`
		args := []any{string(s.registry)}
		if name != "" {
			if err := s.rightOwner(tx, name, by, true); err != nil {
				return err
			}
			q += ` WHERE r.name = ?`
			args = append(args, name)
		} else if !by.Admin {
			if by.UserID == "" {
				return nil
			}
			q += ` WHERE n.owner = ?`
			args = append(args, by.UserID)
		}
		rows, err := tx.Query(q+` ORDER BY r.name, r.sender`, args...)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var r Right
			if err := rows.Scan(&r.Name, &r.Sender, &r.GivenAt); err != nil {
				return err
			}
			out = append(out, shownRight(s.reg, r))
		}
		return rows.Err()
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// rightOwner refuses by on name unless by owns it, or is the administrator
// where admin allows: one answer for a name that is not there and for one
// of another owner.
func (s *Store) rightOwner(tx *sql.Tx, name string, by HubActor, admin bool) error {
	owner, _, _, err := s.hubRow(tx, name)
	if err != nil {
		return err
	}
	if !mayAct(by, owner, admin) {
		return errHubUnknown(name)
	}
	return nil
}

func readRight(tx *sql.Tx, reg Reg, name, sender string) (Right, error) {
	r := Right{Name: name, Sender: sender}
	err := tx.QueryRow(`SELECT given_at FROM rights WHERE name = ? AND sender = ?`, name, sender).Scan(&r.GivenAt)
	if errors.Is(err, sql.ErrNoRows) {
		return Right{}, errors.New("a right just written is not there")
	}
	return shownRight(reg, r), err
}

func shownRight(reg Reg, r Right) Right {
	r.Name, r.Sender = reg.Name(r.Name), reg.Name(r.Sender)
	return r
}

// DirEntry is one name of a session's directory: its address, its role
// and whether it is enabled. Nothing else of a name is in it: never its
// holder, its claim, its key, its client, its owner or its times.
type DirEntry struct {
	Address string `json:"address"`
	Role    string `json:"role"`
	Enabled bool   `json:"enabled"`
	// Reports: this machine's record gives the session's name as the lead
	// of this one. Never on the wire, so no hub can say it.
	Reports bool `json:"-"`
}

// HubDirectory is the directory of the session that holds name with its
// claim's handle: the other names of name's owner, and the names of other
// owners that gave name the right to write to them. A failed read is an
// error, never a part of the list.
func (s *Store) HubDirectory(name, session, handle string, by HubActor) ([]DirEntry, error) {
	if err := s.hubOnly(); err != nil {
		return nil, err
	}
	if err := s.reg.ValidName(name); err != nil {
		return nil, err
	}
	out := []DirEntry{}
	err := s.read(func(tx *sql.Tx) error {
		if err := s.hubActAs(tx, name, holder{session: session, handle: handle, by: &by}); err != nil {
			return err
		}
		rows, err := tx.Query(`SELECT n.name, n.role, n.state FROM names n
 WHERE n.registry = ? AND n.name <> ? AND (n.owner = (SELECT owner FROM names WHERE name = ? AND registry = ?)
  OR n.name IN (SELECT r.name FROM rights r WHERE r.sender = ?))
 ORDER BY n.name`, string(s.registry), name, name, string(s.registry), name)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var n, role, state string
			if err := rows.Scan(&n, &role, &state); err != nil {
				return err
			}
			out = append(out, DirEntry{Address: s.reg.Name(n), Role: role, Enabled: state == "active"})
		}
		return rows.Err()
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// hasRight reports whether right (name, sender) stands; a failed read is
// an error, never an answer.
func hasRight(q querier, name, sender string) (bool, error) {
	var one int
	err := q.QueryRow(`SELECT 1 FROM rights WHERE name = ? AND sender = ?`, name, sender).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return err == nil, err
}
