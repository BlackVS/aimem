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
 generation INTEGER NOT NULL,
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
// a model request of a turn already begun (OpenCode's, TurnContext) clears
// nothing.
func turnBegins(tx *sql.Tx, name string, req DeliverRequest) error {
	switch {
	case req.Point == PointStart:
		_, err := tx.Exec(`DELETE FROM due_replies WHERE name = ?`, name)
		return err
	case req.Point == PointPrompt && req.Turn != TurnContext:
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
// the message's own moment already. For a name registered for OpenCode it
// marks only an ask its plugin labelled: an older plugin's asks do not say
// which begins a turn, so it gets no repeat. A mark is a start's only when
// the start comes before the person's prompt, as Claude Code's and Codex's
// do; every labelled ask is already in the person's turn, and so is a
// step. The mark records the generation of the name's claim, which Deliver
// has just found this session holding.
func markDue(tx *sql.Tx, m Message, name string, req DeliverRequest, client, now string) error {
	if req.Point == PointStop || !m.ReplyRequired || m.From == ServiceSender {
		return nil
	}
	if client == "opencode" && req.Turn == "" {
		return nil
	}
	point := PointPrompt
	if req.Point == PointStart && req.Turn == "" {
		point = PointStart
	}
	_, err := tx.Exec(`INSERT OR IGNORE INTO due_replies(conv, seq, name, generation, point, at)
SELECT ?, ?, name, generation, ?, ? FROM claims WHERE name = ?`, convNum(m), m.Seq, point, now, name)
	return err
}

// replyDue is the condition under which a message read by recipient r is
// still waiting for r's reply at the end of a turn: r has not replied (its
// status is still read), and the sender is a participant with an active name. It reads r (recipients), m (messages)
// and n (the sender's names row); dueAtEnd and a hub fetch asked again
// (hubRepeat) both use it.
const replyDue = `r.status = 'read' AND n.state = 'active'
 AND (SELECT s.action FROM admissions s WHERE s.conv = m.conv AND s.name = m.sender ORDER BY s.id DESC LIMIT 1) = 'added'`

// dueAtEnd ends the turn's marks: it gives the messages to bring back,
// oldest first, and deletes every mark of the name. A message is brought
// back only while this recipient has not replied (its status is still
// read), its sender is a participant with
// an active name, and this recipient is a participant whose admission
// still covers the message (the rule of waitingFor and of a reply), so
// that a reply can be given and can reach the sender. Only the marks of
// the claim's current generation are brought back: every claim that
// changes the holder advances it, so a session that took the name over,
// or took it back, did not have the turn in which the marks were written.
func dueAtEnd(tx *sql.Tx, reg Reg, name string) ([]Message, error) {
	out, err := dueWhere(tx, reg, name, ` AND a.action = 'added' AND m.seq >= a.from_seq AND `+replyDue)
	if err != nil {
		return nil, err
	}
	if _, err := tx.Exec(`DELETE FROM due_replies WHERE name = ?`, name); err != nil {
		return nil, err
	}
	return out, nil
}

// dueLater is every message that the end of this turn can still bring back:
// the marks of the claim's generation without this recipient's reply. A
// sender or a recipient that is out now can be back by then, so it counts.
func dueLater(tx *sql.Tx, reg Reg, name string) ([]Message, error) {
	return dueWhere(tx, reg, name, ` AND r.status = 'read'`)
}

// dueWhere reads the marks of the claim's current generation, oldest first.
// It gives the header's fields only, in the one query: a repeat is never
// more than its header (repeatText).
func dueWhere(tx *sql.Tx, reg Reg, name, and string) ([]Message, error) {
	rows, err := tx.Query(`SELECT d.conv, d.seq, m.sender, m.subject, m.reply_to, m.important, m.critical, m.reply_required, m.reply_by, m.at
FROM due_replies d
JOIN recipients r ON r.conv = d.conv AND r.seq = d.seq AND r.name = d.name
JOIN messages m ON m.conv = d.conv AND m.seq = d.seq
JOIN names n ON n.name = m.sender AND n.registry = ?
JOIN admissions a ON a.conv = d.conv AND a.name = d.name
 AND a.id = (SELECT MAX(id) FROM admissions b WHERE b.conv = a.conv AND b.name = a.name)
WHERE d.name = ? AND d.generation = (SELECT generation FROM claims c WHERE c.name = d.name)`+and+`
ORDER BY m.at, d.conv, d.seq`, string(reg), name)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Message
	for rows.Next() {
		var conv int64
		var m Message
		if err := rows.Scan(&conv, &m.Seq, &m.From, &m.Subject, &m.ReplyTo, &m.Important, &m.Critical, &m.ReplyRequired, &m.ReplyBy, &m.At); err != nil {
			return nil, err
		}
		m.Conversation, m.Address = reg.Conv(conv), reg.Msg(conv, m.Seq)
		out = append(out, m)
	}
	return out, rows.Err()
}

// repeatText is a message brought back: the header aimem writes above its
// text, and one sentence that it was put in earlier in this turn. Its text
// is not put in again.
func repeatText(m Message) string {
	return messageHeader(m) + "aimem put this message in whole earlier in this turn, and it has no reply from you yet; its text is above."
}
