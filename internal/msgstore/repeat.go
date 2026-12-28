package msgstore

// The one repeat at the end of a turn (docs/MESSAGES.md, "The repeat at
// the end of a turn"). A message that asks for a reply and that a delivery
// put in whole in a turn is marked due; when that turn ends unanswered,
// the end of the turn brings it back once, as its header and one sentence,
// never its text again. The mark is a row of due_replies: a delivery sets
// it when it raises the message to read, which happens once in its life,
// and the next end of a turn, start or person's prompt deletes it, so a
// message is brought back at most once and never at a later turn.
//
// A critical message's mark is a debt of the name, not of the turn: the next
// of those points brings it back, whichever it is and whichever session holds
// the name by then. No event deletes that mark without the header, except
// where no reply can be given (canReply). OpenCode is outside this rule
// (owedMark).

import (
	"database/sql"
	"slices"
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

// currentMark is true for a mark d of the claim's current generation.
const currentMark = `d.generation = (SELECT generation FROM claims c WHERE c.name = d.name)`

// owedMark is true for a mark d of a critical message, for a name of client.
// OpenCode's plugin has no step, and its marks keep the rule of the others.
func owedMark(client string) string {
	if client == "opencode" {
		return `0`
	}
	return `(SELECT critical FROM messages o WHERE o.conv = d.conv AND o.seq = d.seq) = 1`
}

// endMarks ends the marks that end at this point, and gives the messages it
// is to bring back for them, oldest first.
//
// The end of a turn and a start end every mark. A person's prompt ends the
// turn before it: the marks set at a prompt go, and those set at a start are
// adopted, since a start's delivery is read with the first prompt. The ask
// before a model request of a turn already begun (OpenCode's, TurnContext)
// and a step end nothing.
//
// The end of a turn brings back the marks of the claim's current generation:
// every claim that changes the holder advances it, so a session that took
// the name over, or took it back, did not have the turn in which the marks
// were written. A critical message is brought back at each of the points and
// from any generation; a prompt does not wait with one of an older
// generation, whose start is not this session's.
func endMarks(tx *sql.Tx, reg Reg, name string, req DeliverRequest, client string) ([]Message, error) {
	owed := owedMark(client)
	ends, back := `1`, owed
	switch {
	case req.Point == PointStop:
		back = `(` + currentMark + ` OR ` + owed + `)`
	case req.Point == PointStart:
	case req.Point == PointPrompt && req.Turn != TurnContext:
		ends = `(d.point = 'prompt' OR ` + owed + ` AND NOT ` + currentMark + `)`
	default:
		return nil, nil
	}
	out, err := dueWhere(tx, reg, name, ends+` AND `+back+canReply)
	if err != nil {
		return nil, err
	}
	if _, err := tx.Exec(`DELETE FROM due_replies AS d WHERE d.name = ? AND `+ends, name); err != nil {
		return nil, err
	}
	if req.Point == PointPrompt {
		if _, err := tx.Exec(`UPDATE due_replies SET point = 'prompt' WHERE name = ? AND point = 'start'`, name); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// stillOwed marks again the critical messages among repeats whose header
// found no room in the delivery d, for the next point.
func stillOwed(tx *sql.Tx, name, client, now string, repeats []Message, d Delivery) error {
	for _, m := range repeats {
		if !m.Critical || client == "opencode" || slices.Contains(d.Repeated, m.Address) {
			continue
		}
		if err := setMark(tx, m, name, PointPrompt, now); err != nil {
			return err
		}
	}
	return nil
}

// markDue marks a message a delivery has just raised to read, when it
// asks for a reply and the delivery is not the end of a turn, which is
// the message's own moment already; a critical one is marked there too, for
// the next start or prompt. For a name registered for OpenCode it
// marks only an ask its plugin labelled: an older plugin's asks do not say
// which begins a turn, so it gets no repeat. A mark is a start's only when
// the start comes before the person's prompt, as Claude Code's and Codex's
// do; every labelled ask is already in the person's turn, and so is a
// step. The mark records the generation of the name's claim, which Deliver
// has just found this session holding.
func markDue(tx *sql.Tx, m Message, name string, req DeliverRequest, client, now string) error {
	if !m.ReplyRequired || m.From == ServiceSender {
		return nil
	}
	if req.Point == PointStop && !m.Critical {
		return nil
	}
	if client == "opencode" && req.Turn == "" {
		return nil
	}
	point := PointPrompt
	if req.Point == PointStart && req.Turn == "" {
		point = PointStart
	}
	return setMark(tx, m, name, point, now)
}

func setMark(tx *sql.Tx, m Message, name, point, now string) error {
	_, err := tx.Exec(`INSERT OR IGNORE INTO due_replies(conv, seq, name, generation, point, at)
SELECT ?, ?, name, generation, ?, ? FROM claims WHERE name = ?`, convNum(m), m.Seq, point, now, name)
	return err
}

// replyDue is the condition under which a message read by recipient r is
// still waiting for r's reply at the end of a turn: r has not replied (its
// status is still read), and the sender is a participant with an active name. It reads r (recipients), m (messages)
// and n (the sender's names row); canReply and a hub fetch asked again
// (hubRepeat) both use it.
const replyDue = `r.status = 'read' AND n.state = 'active'
 AND (SELECT s.action FROM admissions s WHERE s.conv = m.conv AND s.name = m.sender ORDER BY s.id DESC LIMIT 1) = 'added'`

// canReply is replyDue, and that this recipient is a participant whose
// admission still covers the message (the rule of waitingFor and of a
// reply), so that a reply can be given and can reach the sender.
const canReply = ` AND a.action = 'added' AND m.seq >= a.from_seq AND ` + replyDue

// dueLater is every message that a later point can still bring back: the
// marks of the claim's generation, and those of critical messages, without
// this recipient's reply. A sender or a recipient that is out now can be
// back by then, so it counts.
func dueLater(tx *sql.Tx, reg Reg, name, client string) ([]Message, error) {
	return dueWhere(tx, reg, name, `(`+currentMark+` OR `+owedMark(client)+`) AND r.status = 'read'`)
}

// dueWhere reads the marks for which cond holds, oldest first. It gives the
// header's fields only, in the one query: a repeat is never more than its
// header (repeatText).
func dueWhere(tx *sql.Tx, reg Reg, name, cond string) ([]Message, error) {
	rows, err := tx.Query(`SELECT d.conv, d.seq, m.sender, m.subject, m.reply_to, m.important, m.critical, m.reply_required, m.reply_by, m.at
FROM due_replies d
JOIN recipients r ON r.conv = d.conv AND r.seq = d.seq AND r.name = d.name
JOIN messages m ON m.conv = d.conv AND m.seq = d.seq
JOIN names n ON n.name = m.sender AND n.registry = ?
JOIN admissions a ON a.conv = d.conv AND a.name = d.name
 AND a.id = (SELECT MAX(id) FROM admissions b WHERE b.conv = a.conv AND b.name = a.name)
WHERE d.name = ? AND `+cond+`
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
// text, and one sentence that it was put in earlier. Its text is not put in
// again. A critical message can be brought back in a later turn, in another
// session, or because its text never came, so its sentence says how to read
// it.
func repeatText(m Message) string {
	if m.Critical {
		return messageHeader(m) + "aimem put this critical message in whole earlier, and it has no reply from you yet; if its text is not above, find reads it by its address."
	}
	return messageHeader(m) + "aimem put this message in whole earlier in this turn, and it has no reply from you yet; its text is above."
}
