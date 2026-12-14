package msgstore

import (
	"database/sql"

	"aimem/internal/procid"
)

// holderState looks at a holder's recorded client process. A claim with
// none recorded (a person's command, or a claim made before version 7)
// cannot be told gone.
func (s *Store) holderState(rec procid.Process) procid.State {
	if rec.PID <= 0 {
		return procid.Unknown
	}
	if s.checkProcess != nil {
		return s.checkProcess(rec)
	}
	return procid.Check(rec)
}

// migrate7 adds version 7: the holder's client process on its claim, the
// session whose end released a claim, and the two records of a claim's
// end and of its automatic replacement. A claim from version 6 has no
// process recorded, so it is never replaced automatically. SQLite cannot
// change a CHECK, so name_events is rebuilt with its rows and its index;
// it has no trigger and no table refers to it. The migration's one
// transaction leaves version 6 whole if it stops.
func migrate7(tx *sql.Tx) error {
	_, err := tx.Exec(`
ALTER TABLE claims ADD COLUMN holder_pid INTEGER NOT NULL DEFAULT 0;
ALTER TABLE claims ADD COLUMN holder_start TEXT NOT NULL DEFAULT '';
ALTER TABLE claims ADD COLUMN holder_exe TEXT NOT NULL DEFAULT '';
ALTER TABLE claims ADD COLUMN released_by TEXT NOT NULL DEFAULT '';
ALTER TABLE claims ADD COLUMN released_at TEXT NOT NULL DEFAULT '';
CREATE TABLE name_events_v7(
 id INTEGER PRIMARY KEY AUTOINCREMENT,
 name TEXT NOT NULL,
 at TEXT NOT NULL,
 actor TEXT NOT NULL,
 action TEXT NOT NULL CHECK(action IN ('registered','disabled','enabled','key_reissued','key_revoked','claimed','taken_over','claim_refused','released','replaced')),
 detail TEXT NOT NULL
);
INSERT INTO name_events_v7(id, name, at, actor, action, detail) SELECT id, name, at, actor, action, detail FROM name_events;
DROP TABLE name_events;
ALTER TABLE name_events_v7 RENAME TO name_events;
CREATE INDEX name_events_by_name ON name_events(name, id);`)
	return err
}
