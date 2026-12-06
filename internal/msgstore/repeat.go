package msgstore

// The one repeat at the end of a turn (docs/MESSAGES.md, "The repeat at
// the end of a turn"). A message that asks for a reply and that a delivery
// put in whole in a turn is marked due; when that turn ends unanswered,
// the end of the turn brings it back once, as its header and one sentence,
// never its text again. The mark is a row of due_replies: a delivery sets
// it when it raises the message to read, which happens once in its life,
// and the next end of a turn, start or person's prompt deletes it, so a
// message is brought back at most once and never at a later turn.

import (
	"database/sql"
	"strings"
)

// migrate5 adds version 5: the messages due for the repeat at the end of
// the turn that put them in. A store from version 4 gets an empty table,
// so a message read before the upgrade is never brought back.
func migrate5(tx *sql.Tx) error {
	_, err := tx.Exec(`
CREATE TABLE due_replies(
 conv INTEGER NOT NULL,
 seq INTEGER NOT NULL,
 name TEXT NOT NULL,
 point TEXT NOT NULL CHECK(point IN ('start','prompt')),
 at TEXT NOT NULL,
 PRIMARY KEY(conv, seq, name),
 FOREIGN KEY(conv, seq) REFERENCES messages(conv, seq)
);
CREATE INDEX due_replies_by_name ON due_replies(name, point);`)
	return err
}

// turnBegins clears the marks a new turn ends. A start is a new session:
// every mark of the name goes. A person's prompt ends the turn before it:
// the marks set at a prompt go, and those set at a start are adopted,
// since a start's delivery is read with the first prompt. The ask before
// a model request of a turn already begun (OpenCode's, Context) clears
// nothing.
func turnBegins(tx *sql.Tx, name string, req DeliverRequest) error {
	switch {
	case req.Point == PointStart:
		_, err := tx.Exec(`DELETE FROM due_replies WHERE name = ?`, name)
		return err
	case req.Point == PointPrompt && !req.Context:
		if _, err := tx.Exec(`DELETE FROM due_replies WHERE name = ? AND point = 'prompt'`, name); err != nil {
			return err
		}
		_, err := tx.Exec(`UPDATE due_replies SET point = 'prompt' WHERE name = ? AND point = 'start'`, name)
		return err
	}
	return nil
}

// markDue marks a message a delivery has just raised to read, when it
// asks for a reply and the delivery is not the end of a turn, which is
// the message's own moment already.
func markDue(tx *sql.Tx, m Message, name, point, now string) error {
	if point == PointStop || !m.ReplyRequired || m.From == ServiceSender {
		return nil
	}
	if point != PointStart {
		point = PointPrompt
	}
	_, err := tx.Exec(`INSERT OR IGNORE INTO due_replies(conv, seq, name, point, at) VALUES(?,?,?,?,?)`, convNum(m), m.Seq, name, point, now)
	return err
}

// dueAtEnd ends the turn's marks: it gives the messages to bring back,
// oldest first, and deletes every mark of the name. A message is brought
// back only while this recipient has not replied (its status is still
// read), its conversation is not held, and its sender and this recipient
// are participants and the sender's name is active, so that a reply can
// reach the sender.
func dueAtEnd(tx *sql.Tx, name string) ([]Message, error) {
	const added = `(SELECT action FROM admissions a WHERE a.conv = d.conv AND a.name = %s ORDER BY a.id DESC LIMIT 1) = 'added'`
	rows, err := tx.Query(`SELECT d.conv, d.seq FROM due_replies d
JOIN recipients r ON r.conv = d.conv AND r.seq = d.seq AND r.name = d.name
JOIN messages m ON m.conv = d.conv AND m.seq = d.seq
JOIN names n ON n.name = m.sender
WHERE d.name = ? AND r.status = 'read' AND n.state = 'active'
 AND NOT EXISTS (SELECT 1 FROM holds h WHERE h.conv = d.conv AND h.released_at = '')
 AND `+strings.Replace(added, "%s", "m.sender", 1)+`
 AND `+strings.Replace(added, "%s", "d.name", 1)+`
ORDER BY m.at, d.conv, d.seq`, name)
	if err != nil {
		return nil, err
	}
	type key struct{ conv, seq int64 }
	var keys []key
	for rows.Next() {
		var k key
		if err := rows.Scan(&k.conv, &k.seq); err != nil {
			rows.Close()
			return nil, err
		}
		keys = append(keys, k)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	out := make([]Message, 0, len(keys))
	for _, k := range keys {
		m, err := message(tx, k.conv, k.seq, false)
		if err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	if _, err := tx.Exec(`DELETE FROM due_replies WHERE name = ?`, name); err != nil {
		return nil, err
	}
	return out, nil
}

// repeatText is a message brought back: the header aimem writes above its
// text, and one sentence that it was put in earlier in this turn. Its text
// is not put in again.
func repeatText(m Message) string {
	return messageHeader(m) + "aimem put this message in whole earlier in this turn, and it has no reply from you yet; its text is above."
}
