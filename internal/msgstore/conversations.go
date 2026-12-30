package msgstore

// Local conversations (docs/DESIGN-agent-messaging.md, sections 4.2 to 4.4
// and 8). A conversation is an append-only log of messages with the names
// admitted to it. Admission is recorded as additions and removals, so its
// history stays; each recipient of a message has one status, written only
// here; each participant has a cursor. A session acts under a name only
// while it holds the name, checked inside the transaction of each call.

import (
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"aimem/internal/uuidv7"
)

// TextLimit is the bound on a message's text, in characters: one message
// fits one hook output (design section 4.3).
const TextLimit = 6000

// AnswerLimit is the bound on one find answer as the tools render it, in
// characters. The asked message always comes whole; the others of a thread
// come whole nearest first (the message it answers, its replies oldest
// first, then further up) while they fit, then as rows without text while
// those fit, and the rest are only counted. An answer stays within the
// bound unless the asked message with the tools' short notice alone passes
// it; the asked message is never cut (sent to "all" in a conversation of
// very many participants, its statuses alone can be that long).
const AnswerLimit = 32000

// The fixed parts of a rendered answer, in characters, beside the fields
// fullSize and rowSize count: a full message's header line (an address of
// two 19-digit numbers, a 64-character name, the time, the reply), its
// labels and the line that frames its text; a row's line; the notice.
// TestLargestThreadAnswer renders the largest thread the store accepts and
// holds these to what the tools print.
const (
	messageAllowance = 600
	rowAllowance     = 300
	NoticeAllowance  = 700
)

// fullSize is a message's size as find renders it whole: its fields, each
// recipient's status, each line of its text after "| ", and the allowance.
func fullSize(m Message) int {
	n := messageAllowance + utf8.RuneCountInString(m.Subject) + utf8.RuneCountInString(m.ReplyBy)
	for _, r := range m.Refs {
		n += utf8.RuneCountInString(r) + 2
	}
	for _, r := range m.Recipients {
		n += len(regOf(m.Address)) + len(": , ") + utf8.RuneCountInString(r.Name) + len(r.Status)
	}
	for _, l := range SplitLines(m.Text) {
		n += utf8.RuneCountInString(l) + len("| \n")
	}
	if m.LeadProject != "" {
		n += utf8.RuneCountInString(leadLine(m.LeadProject))
	}
	if m.AnswerDue {
		n += utf8.RuneCountInString(criticalNote(m))
	}
	return n
}

// rowSize is a message's size as a row: its subject, its fragment and the
// allowance.
func rowSize(m Message) int {
	return rowAllowance + utf8.RuneCountInString(m.Subject) + utf8.RuneCountInString(m.Fragment)
}

// Row is a message as find shows it without its text: its address, sender,
// time, subject and what it answers, and nothing else, so the local route
// answers what the tools print.
func Row(m Message) Message {
	return Message{Address: m.Address, Conversation: m.Conversation, Seq: m.Seq, From: m.From, At: m.At,
		Subject: m.Subject, ReplyTo: m.ReplyTo, TextWithheld: true}
}

// SubjectLimit is the bound on a subject, in characters.
const SubjectLimit = 200

// conversationLike is the lexical form of a conversation's number, c and
// one or more ASCII digits, whatever their value (c0 and a number past
// int64 included): registration refuses every such name.
func conversationLike(s string) bool {
	if len(s) < 2 || s[0] != 'c' {
		return false
	}
	for _, r := range s[1:] {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

// IsLineBreak reports a character at which find ends a line of a text: a
// class, not a list, since readers differ in what they break at or act on.
// It is every control character but the tab (LF, CR, VT, FF, NEL, the
// separators U+001C to U+001F, ESC and the rest) and LINE SEPARATOR and
// PARAGRAPH SEPARATOR. A one-line field refuses all of them, the tab too.
func IsLineBreak(r rune) bool {
	return (unicode.IsControl(r) && r != '\t') || r == '\u2028' || r == '\u2029'
}

// SplitLines splits a text at every character IsLineBreak names, CRLF
// counting as one; the character itself is not kept.
func SplitLines(s string) []string {
	var lines []string
	start := 0
	for i, r := range s {
		if i < start || !IsLineBreak(r) {
			continue
		}
		lines = append(lines, s[start:i])
		start = i + utf8.RuneLen(r)
		if r == '\r' && start < len(s) && s[start] == '\n' {
			start++
		}
	}
	return append(lines, s[start:])
}

// conversationNumber is N of a name or address "cN", or 0 when it is not
// of that form.
func conversationNumber(s string) int64 {
	if len(s) < 2 || s[0] != 'c' {
		return 0
	}
	for _, r := range s[1:] {
		if r < '0' || r > '9' {
			return 0
		}
	}
	n, err := strconv.ParseInt(s[1:], 10, 64)
	if err != nil || n <= 0 {
		return 0
	}
	return n
}

// ConversationAddress is how a tool shows a local conversation: local:cN.
func ConversationAddress(num int64) string { return LocalReg.Conv(num) }

// MessageAddress is how a local message is named from outside its
// conversation: local:cN#SEQ.
func MessageAddress(num, seq int64) string { return LocalReg.Msg(num, seq) }

// ParseConversation reads "local:cN" or "cN".
func ParseConversation(addr string) (int64, error) { return LocalReg.ParseConv(addr) }

// ParseMessage reads "local:cN#SEQ" or "cN#SEQ".
func ParseMessage(addr string) (int64, int64, error) { return LocalReg.ParseMsg(addr) }

// SendRequest is a message as its sender gives it. id, seq, from, the
// statuses and the admitted names are the service's and are not fields.
type SendRequest struct {
	Conversation   string   `json:"conversation,omitempty"`
	To             []string `json:"to,omitempty"`
	Subject        string   `json:"subject"`
	Text           string   `json:"text"`
	ReplyTo        int64    `json:"reply_to,omitempty"`
	Important      bool     `json:"important,omitempty"`
	Critical       bool     `json:"critical,omitempty"`
	ReplyRequired  bool     `json:"reply_required,omitempty"`
	ReplyBy        string   `json:"reply_by,omitempty"`
	Refs           []string `json:"refs,omitempty"`
	IdempotencyKey string   `json:"idempotency_key"`
}

// Recipient is one recipient's status of a message.
type Recipient struct {
	Name      string `json:"name"`
	Status    string `json:"status"`
	Reason    string `json:"reason,omitempty"`
	UpdatedAt string `json:"updated_at"`
}

// Message is a stored message with its statuses.
type Message struct {
	Address       string      `json:"address"`
	Conversation  string      `json:"conversation"`
	Seq           int64       `json:"seq"`
	ID            string      `json:"id,omitempty"`
	From          string      `json:"from"`
	ToAll         bool        `json:"to_all,omitempty"`
	Subject       string      `json:"subject"`
	Text          string      `json:"text,omitempty"`
	ReplyTo       int64       `json:"reply_to,omitempty"`
	Important     bool        `json:"important,omitempty"`
	Critical      bool        `json:"critical,omitempty"`
	ReplyRequired bool        `json:"reply_required,omitempty"`
	ReplyBy       string      `json:"reply_by,omitempty"`
	Refs          []string    `json:"refs,omitempty"`
	At            string      `json:"at"`
	Recipients    []Recipient `json:"recipients,omitempty"`
	// Repeated is set when a retry with the same key returned this
	// message instead of storing another.
	Repeated bool `json:"repeated,omitempty"`
	// TextWithheld is set on a row (Row): a message of a thread that find
	// returned without its text and statuses, past what AnswerLimit leaves
	// for whole messages or as the asked message of a page of replies. It
	// set no status and moved no cursor.
	TextWithheld bool `json:"text_withheld,omitempty"`
	// Fragment is a search's row's matching part of the text, its line
	// breaks folded and at most FragmentLimit characters: empty when the
	// text holds no matching word.
	Fragment string `json:"fragment,omitempty"`
	// LeadProject is set on a whole message that the reader's recorded lead
	// sent to the reader (leader.mark): the project of the record. Only this
	// machine's service sets it, never a sender or a hub.
	LeadProject string `json:"lead_project,omitempty"`
	// AnswerDue is set on a whole critical message that find gives to a
	// recipient which has sent no reply to it (markAnswerDue): it then stands
	// under criticalNote, as in a delivery. Set by the service alone, too.
	AnswerDue bool `json:"answer_due,omitempty"`
}

// Undeliverable lists the recipients the message did not reach, with their
// reasons.
func (m Message) Undeliverable() []Recipient {
	var out []Recipient
	for _, r := range m.Recipients {
		if r.Status == "undeliverable" {
			out = append(out, r)
		}
	}
	return out
}

// wideAll is the reason a wider "all" is refused locally; Reg.wideAll
// gives the registry's own.
const wideAll = "\"all\" of the registered agents of a project, a team or an owner needs a hub's rights; in a local conversation \"all\" means its participants, so it needs a conversation"

// hubWideAll is the same reason on the hub, where those rights come in a
// later part.
const hubWideAll = "\"all\" of the registered agents of a project, a team or an owner is not offered through the hub yet; in a hub conversation \"all\" means its participants, so it needs a conversation"

// wideAll is the reason a wider "all" is refused in the registry.
func (r Reg) wideAll() string {
	if r == HubReg {
		return hubWideAll
	}
	return wideAll
}

func validText(field, v string, max int, oneLine, required bool) error {
	if required && strings.TrimSpace(v) == "" {
		return refuse("invalid", "the %s is required", field)
	}
	if !utf8.ValidString(v) {
		return refuse("invalid", "the %s is not valid UTF-8", field)
	}
	if n := utf8.RuneCountInString(v); n > max {
		return refuse("invalid", "the %s is %d characters; the bound is %d", field, n, max)
	}
	if oneLine {
		return validLine(field, v, 4*max, false)
	}
	return nil
}

// validate checks a request's own fields, before anything is read.
func (r *SendRequest) validate(reg Reg) error {
	if err := validLine("idempotency_key", r.IdempotencyKey, 128, true); err != nil {
		return err
	}
	if err := validText("subject", r.Subject, SubjectLimit, true, true); err != nil {
		return err
	}
	if err := validText("text", r.Text, TextLimit, false, true); err != nil {
		return err
	}
	if r.ReplyTo < 0 {
		return refuse("invalid", "reply_to is the seq of a message, 1 or more")
	}
	if r.ReplyTo > 0 && r.Conversation == "" {
		return refuse("invalid", "a reply names its conversation: reply_to is a seq inside it")
	}
	if r.ReplyBy != "" {
		if err := validLine("reply_by", r.ReplyBy, 64, false); err != nil {
			return err
		}
		if !r.ReplyRequired {
			return refuse("invalid", "reply_by is a deadline for reply_required")
		}
		if _, err := time.Parse(time.RFC3339, r.ReplyBy); err != nil {
			return refuse("invalid", "reply_by is a time such as 2026-12-31T18:00:00Z")
		}
	}
	if err := r.validCritical(reg); err != nil {
		return err
	}
	if len(r.Refs) > 10 {
		return refuse("invalid", "a message carries at most 10 refs")
	}
	for _, ref := range r.Refs {
		if err := validLine("ref", ref, 512, true); err != nil {
			return err
		}
	}
	if len(r.To) == 0 && r.ReplyTo == 0 {
		return refuse("invalid", "to is required: one or more names, or \"all\" for the conversation's participants")
	}
	if len(r.To) > 32 {
		return refuse("invalid", "a message has at most 32 recipients")
	}
	for _, t := range r.To {
		if t == "all" {
			if len(r.To) > 1 {
				return refuse("invalid", "\"all\" stands alone in to")
			}
			if r.Conversation == "" {
				return refuse("invalid", "%s", reg.wideAll())
			}
			continue
		}
		if strings.HasPrefix(t, "all:") || strings.HasPrefix(t, "all@") {
			return refuse("invalid", "%s", reg.wideAll())
		}
	}
	return nil
}

// digest is the identity of a request's content, the retry key aside: the
// same key with other content is refused.
func (r SendRequest) digest() string {
	r.IdempotencyKey = ""
	b, _ := json.Marshal(r)
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// holder is what a call proves its claim with: the session, and on a hub
// the claim's handle and the credential that sent the call (by is nil for
// a local call).
type holder struct {
	session, handle string
	by              *HubActor
}

// actAs checks inside tx that the caller holds name: no call acts without
// a live claim. A hub store checks the handle (hubActAs), so a local call,
// which has none, never acts on a hub name.
func (s *Store) actAs(tx *sql.Tx, name string, h holder) error {
	if s.registry == RegistryHub {
		return s.hubActAs(tx, name, h)
	}
	ok, reason, other, err := s.holds(tx, name, h.session)
	if err != nil {
		return err
	}
	if !ok {
		if other != "" {
			reason += ".\n" + ReconnectStep
		}
		return &Refusal{Kind: "not_holder", Reason: fmt.Sprintf("this session does not act as %s: %s", s.reg.Name(name), reason), Holder: other}
	}
	return nil
}

// admission is a name's latest admission record in a conversation.
type admission struct {
	admitted bool
	fromSeq  int64
}

func admissionOf(q querier, conv int64, name string) (admission, error) {
	var action string
	var from int64
	err := q.QueryRow(`SELECT action, from_seq FROM admissions WHERE conv = ? AND name = ? ORDER BY id DESC LIMIT 1`, conv, name).Scan(&action, &from)
	if errors.Is(err, sql.ErrNoRows) {
		return admission{}, nil
	}
	if err != nil {
		return admission{}, err
	}
	return admission{admitted: action == "added", fromSeq: from}, nil
}

// participants are the names admitted to a conversation now, in name order.
func participants(tx *sql.Tx, conv int64) ([]string, error) {
	rows, err := tx.Query(`SELECT a.name FROM admissions a WHERE a.conv = ? AND a.id = (SELECT MAX(id) FROM admissions b WHERE b.conv = a.conv AND b.name = a.name) AND a.action = 'added' ORDER BY a.name`, conv)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			return nil, err
		}
		out = append(out, n)
	}
	return out, rows.Err()
}

// openConversation is the conversation a name acts in: it exists, and the
// name is admitted to it now. A removed name is refused at its next call.
func openConversation(tx *sql.Tx, reg Reg, addr, name string) (int64, admission, error) {
	num, err := reg.ParseConv(addr)
	if err != nil {
		return 0, admission{}, err
	}
	var one int
	if err := tx.QueryRow(`SELECT 1 FROM conversations WHERE num = ?`, num).Scan(&one); errors.Is(err, sql.ErrNoRows) {
		return 0, admission{}, refuse("not_found", "no conversation %s", reg.Conv(num))
	} else if err != nil {
		return 0, admission{}, err
	}
	a, err := admissionOf(tx, num, name)
	if err != nil {
		return 0, admission{}, err
	}
	if reg == HubReg {
		// On the hub a conversation of another owner answers as one that
		// does not exist, byte for byte, unless the name is admitted to it
		// now (the reply path, H4): a removal is the newest row of its
		// admissions, and a send that did not complete left none.
		same, err := sameOwner(tx, reg, num, name)
		if err != nil {
			return 0, admission{}, err
		}
		if !same && !a.admitted {
			return 0, admission{}, refuse("not_found", "no conversation %s", reg.Conv(num))
		}
	}
	if !a.admitted {
		return 0, admission{}, refuse("not_admitted", "%s is not a participant of %s; %s", reg.Name(name), reg.Conv(num), reg.addHint())
	}
	return num, a, nil
}

// convOwner is the owner of a conversation: the owner of the name that
// created it by a send. No statement deletes a name or changes its owner,
// so it stays the conversation's owner, also when every name was removed.
func convOwner(q querier, reg Reg, conv int64) (string, error) {
	var owner string
	err := q.QueryRow(`SELECT n.owner FROM conversations c JOIN names n ON n.name = c.creator AND n.registry = ? WHERE c.num = ?`, string(reg), conv).Scan(&owner)
	return owner, err
}

// sameOwner reports whether name belongs to the owner of the conversation.
func sameOwner(q querier, reg Reg, conv int64, name string) (bool, error) {
	owner, err := convOwner(q, reg, conv)
	if err != nil {
		return false, err
	}
	var one int
	err = q.QueryRow(`SELECT 1 FROM names WHERE name = ? AND registry = ? AND owner = ?`, name, string(reg), owner).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return err == nil, err
}

func admit(tx *sql.Tx, conv int64, name, action string, fromSeq int64, actor, at string) error {
	_, err := tx.Exec(`INSERT INTO admissions(conv, name, action, from_seq, actor, at) VALUES(?,?,?,?,?,?)`, conv, name, action, fromSeq, actor, at)
	return err
}

// Send stores a message from name, for a session that holds it. A new
// conversation (no Conversation) admits the sender and every registered
// recipient; a name that is not registered is undeliverable and not
// admitted. In a conversation, a recipient that is not admitted, or is
// disabled, is undeliverable. A message with no admitted recipient is
// refused and nothing is stored. The same retry key with the same content
// returns the stored message; with other content it is refused.
func (s *Store) Send(from, session string, req SendRequest) (Message, error) {
	return s.send(from, holder{session: session}, req)
}

func (s *Store) send(from string, h holder, req SendRequest) (Message, error) {
	if err := req.validate(s.reg); err != nil {
		return Message{}, err
	}
	digest := req.digest()
	var out Message
	// A refusal at a bound is returned after its record commits.
	var pending error
	err := s.write(func(tx *sql.Tx) error {
		if err := s.actAs(tx, from, h); err != nil {
			return err
		}
		var conv, seq int64
		var stored string
		switch err := tx.QueryRow(`SELECT conv, seq, content_digest FROM messages WHERE sender = ? AND retry_key = ?`, from, req.IdempotencyKey).Scan(&conv, &seq, &stored); {
		case err == nil:
			if stored != digest {
				return refuse("exists", "the idempotency_key %q was used for another message by %s; a retry sends the same content, a new message takes a new key", req.IdempotencyKey, s.reg.Name(from))
			}
			// A retry reads the stored message: a name removed since is refused it
			// by the gate of any send (on the hub, a conversation of another
			// owner answers as one that does not exist), and a name added again
			// reads only from its new admission, as any read.
			if _, a, err := openConversation(tx, s.reg, s.reg.Conv(conv), from); err != nil {
				return err
			} else if seq < a.fromSeq {
				return refuse("not_found", "no message %s for %s", s.reg.Msg(conv, seq), s.reg.Name(from))
			}
			m, err := message(tx, s.reg, conv, seq, true)
			if err != nil {
				return err
			}
			m.Repeated = true
			out = m
			return nil
		case !errors.Is(err, sql.ErrNoRows):
			return err
		}

		var current []string
		if req.Conversation != "" {
			num, a, err := openConversation(tx, s.reg, req.Conversation, from)
			if err != nil {
				return err
			}
			conv = num
			if current, err = participants(tx, conv); err != nil {
				return err
			}
			if req.ReplyTo > 0 {
				// The answered message exists and the replier, a participant,
				// can see it: a late joiner answers only what it can read.
				var one int
				if err := tx.QueryRow(`SELECT 1 FROM messages WHERE conv = ? AND seq = ?`, conv, req.ReplyTo).Scan(&one); errors.Is(err, sql.ErrNoRows) || req.ReplyTo < a.fromSeq {
					return refuse("not_found", "no message %s for %s to answer", s.reg.Msg(conv, req.ReplyTo), s.reg.Name(from))
				} else if err != nil {
					return err
				}
			}
		}

		to := req.To
		if len(to) == 0 { // a reply's to defaults to the author of the original, checked above
			var author string
			if err := tx.QueryRow(`SELECT sender FROM messages WHERE conv = ? AND seq = ?`, conv, req.ReplyTo).Scan(&author); err != nil {
				return err
			}
			if author == from {
				return refuse("invalid", "a reply to %s's own message names its recipients in to", s.reg.Name(from))
			}
			if author == ServiceSender {
				return refuse("invalid", "a reply to the service's notice names its recipients in to")
			}
			to = []string{author}
		}
		var names []string
		toAll := len(to) == 1 && to[0] == "all"
		if toAll {
			for _, p := range current {
				if p != from {
					names = append(names, p)
				}
			}
		} else {
			for _, t := range to {
				n, err := s.reg.ParseName(t)
				if err != nil {
					return err
				}
				if n == from {
					return refuse("invalid", "%s does not send to itself", s.reg.Name(from))
				}
				if !slices.Contains(names, n) {
					names = append(names, n)
				}
			}
		}

		// Each recipient's status at the send, and who a new conversation admits.
		type rcpt struct{ name, status, reason string }
		var rcpts []rcpt
		var admitNew []string
		reached := 0
		fromOwner, ownerOfConv := "", ""
		newOwners := map[string]bool{}
		if s.registry == RegistryHub {
			f, err := s.get(tx, from)
			if err != nil {
				return err
			}
			fromOwner = f.Owner
			ownerOfConv = fromOwner
			if req.Conversation != "" {
				if ownerOfConv, err = convOwner(tx, s.reg, conv); err != nil {
					return err
				}
			}
			newOwners[fromOwner] = true
		}
		for _, n := range names {
			r := rcpt{name: n, status: "accepted"}
			nm, err := s.get(tx, n)
			if err == nil && s.registry == RegistryHub && nm.Owner != fromOwner && (nm.Owner != ownerOfConv || !slices.Contains(current, n)) {
				// On the hub a name of another owner is one that is not
				// registered, unless its owner gave the sender the right to
				// write to it (H4). A reply to a participant of the
				// conversation's owner needs none: that owner opened it. A
				// name of that owner outside the conversation answers as one
				// never registered, so a replier learns of no other name.
				var ok bool
				if ok, err = hasRight(tx, n, from); err == nil && !ok {
					err = refuse("not_found", "no name %s is registered", n)
				}
			}
			var ref *Refusal
			switch {
			case errors.As(err, &ref):
				r.status, r.reason = "undeliverable", "no name "+n+" is registered"
			case err != nil:
				return err
			case req.Conversation != "" && !slices.Contains(current, n):
				r.status, r.reason = "undeliverable", n+" is not a participant of "+s.reg.Conv(conv)
			default:
				if req.Conversation == "" {
					admitNew = append(admitNew, n)
					if s.registry == RegistryHub {
						newOwners[nm.Owner] = true
					}
				}
				reached++
				if nm.State != "active" {
					r.status, r.reason = "undeliverable", "the name "+n+" is disabled"
				}
			}
			rcpts = append(rcpts, r)
		}
		if len(newOwners) > 2 {
			// At most two hub users (the owner's decision on P2, H4).
			return refuse("invalid", "a new hub conversation's names belong to at most two hub users; send to these recipients in separate conversations")
		}
		if reached == 0 {
			why := make([]string, 0, len(rcpts))
			for _, r := range rcpts {
				why = append(why, r.reason)
			}
			if len(why) == 0 {
				why = append(why, "the conversation has no other participant")
			}
			return refuse("undeliverable", "no recipient can be reached, so nothing was stored: %s", strings.Join(why, "; "))
		}

		// The bounds, last: the pair counts need the names the message reaches.
		var reachedNames []string
		for _, r := range rcpts {
			if r.status != "undeliverable" {
				reachedNames = append(reachedNames, r.name)
			}
		}
		now := s.now()
		if o, err := s.passed(tx, now, from, conv, reachedNames, req.Critical); err != nil {
			return err
		} else if o != nil {
			if err := s.recordRefused(tx, now, from, conv, reachedNames, *o); err != nil {
				return err
			}
			pending = o.refusal(s.reg, from, conv, now)
			return nil
		}

		if req.Conversation == "" {
			res, err := tx.Exec(`INSERT INTO conversations(id, creator, created_at, next_seq) VALUES(?,?,?,1)`, uuidv7.New(), from, now)
			if err != nil {
				return err
			}
			if conv, err = res.LastInsertId(); err != nil {
				return err
			}
			for _, n := range append([]string{from}, admitNew...) {
				if err := admit(tx, conv, n, "added", 1, from, now); err != nil {
					return err
				}
			}
		}
		if err := tx.QueryRow(`SELECT next_seq FROM conversations WHERE num = ?`, conv).Scan(&seq); err != nil {
			return err
		}
		refs, _ := json.Marshal(req.Refs)
		if _, err := tx.Exec(`INSERT INTO messages(conv, seq, id, sender, to_all, subject, body, reply_to, important, critical, reply_required, reply_by, refs, retry_key, content_digest, at)
VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`, conv, seq, uuidv7.New(), from, toAll, req.Subject, req.Text, req.ReplyTo, req.Important || req.Critical, req.Critical, req.ReplyRequired, req.ReplyBy, string(refs), req.IdempotencyKey, digest, now); err != nil {
			return err
		}
		if err := s.step("send"); err != nil {
			return err
		}
		for _, r := range rcpts {
			if _, err := tx.Exec(`INSERT INTO recipients(conv, seq, name, status, reason, updated_at) VALUES(?,?,?,?,?,?)`, conv, seq, r.name, r.status, r.reason, now); err != nil {
				return err
			}
		}
		if _, err := tx.Exec(`UPDATE conversations SET next_seq = next_seq + 1 WHERE num = ?`, conv); err != nil {
			return err
		}
		if req.ReplyTo > 0 {
			// The replier's own status on the original, when it was a recipient.
			if _, err := tx.Exec(`UPDATE recipients SET status = 'replied', updated_at = ? WHERE conv = ? AND seq = ? AND name = ? AND status IN ('accepted','delivered','noticed','read')`, now, conv, req.ReplyTo, from); err != nil {
				return err
			}
		}
		m, err := message(tx, s.reg, conv, seq, true)
		out = m
		return err
	})
	if err != nil {
		return Message{}, err
	}
	if pending != nil {
		return Message{}, pending
	}
	return out, nil
}

// message reads one stored message with its recipients' statuses.
func message(q interface {
	querier
	Query(query string, args ...any) (*sql.Rows, error)
}, reg Reg, conv, seq int64, withText bool) (Message, error) {
	m := Message{Conversation: reg.Conv(conv), Seq: seq, Address: reg.Msg(conv, seq)}
	var refs, text string
	err := q.QueryRow(`SELECT id, sender, to_all, subject, body, reply_to, important, critical, reply_required, reply_by, refs, at FROM messages WHERE conv = ? AND seq = ?`, conv, seq).
		Scan(&m.ID, &m.From, &m.ToAll, &m.Subject, &text, &m.ReplyTo, &m.Important, &m.Critical, &m.ReplyRequired, &m.ReplyBy, &refs, &m.At)
	if errors.Is(err, sql.ErrNoRows) {
		return Message{}, refuse("not_found", "no message %s", m.Address)
	}
	if err != nil {
		return Message{}, err
	}
	if withText {
		m.Text = text
	}
	json.Unmarshal([]byte(refs), &m.Refs)
	rows, err := q.Query(`SELECT name, status, reason, updated_at FROM recipients WHERE conv = ? AND seq = ? ORDER BY name`, conv, seq)
	if err != nil {
		return Message{}, err
	}
	defer rows.Close()
	for rows.Next() {
		var r Recipient
		if err := rows.Scan(&r.Name, &r.Status, &r.Reason, &r.UpdatedAt); err != nil {
			return Message{}, err
		}
		m.Recipients = append(m.Recipients, r)
	}
	return m, rows.Err()
}

// FindRequest names a message by its conversation and seq, or by its
// address; Thread adds what it answered and its replies. After, with
// Thread, is a position: the address of a reply to the asked message, or
// of the asked message itself, and the answer is a page of the replies
// after it.
//
// Without a message or a seq it searches (search): Conversation, Text, From,
// To, Since, Until and Status are filters, and After is the address of the
// last row of the page before.
type FindRequest struct {
	Conversation string `json:"conversation,omitempty"`
	Seq          int64  `json:"seq,omitempty"`
	Message      string `json:"message,omitempty"`
	Thread       bool   `json:"thread,omitempty"`
	After        string `json:"after,omitempty"`
	Text         string `json:"text,omitempty"`
	From         string `json:"from,omitempty"`
	To           string `json:"to,omitempty"`
	Since        string `json:"since,omitempty"`
	Until        string `json:"until,omitempty"`
	Status       string `json:"status,omitempty"`
}

// Find returns a message's full text with its statuses to a session that
// holds name, and with Thread the messages it answered (oldest first) and
// its replies, within AnswerLimit (bound). Only a conversation the name is
// admitted to is read, and only from the seq its admission gives. Each full
// text returned to a recipient sets its status to read, and moves the
// name's cursor; a row sets nothing.
func (s *Store) Find(name, session string, req FindRequest) (Thread, error) {
	return s.find(name, holder{session: session}, req)
}

func (s *Store) find(name string, h holder, req FindRequest) (Thread, error) {
	if req.searching() {
		return s.search(name, h, req)
	}
	if req.Text != "" || req.From != "" || req.To != "" || req.Since != "" || req.Until != "" || req.Status != "" {
		return Thread{}, refuse("invalid", "give message, or conversation with seq, to read one message; the filters search, without them")
	}
	conv, seq := int64(0), req.Seq
	addr := req.Conversation
	if req.Message != "" {
		if req.Conversation != "" || req.Seq != 0 {
			return Thread{}, refuse("invalid", "give message, or conversation with seq, not both")
		}
		c, sq, err := s.reg.ParseMsg(req.Message)
		if err != nil {
			return Thread{}, err
		}
		conv, seq, addr = c, sq, s.reg.Conv(c)
	}
	if addr == "" || seq <= 0 {
		return Thread{}, refuse("invalid", "find names a message (message %s:cN#SEQ, or conversation with seq) or searches with a filter", string(s.reg))
	}
	if req.After != "" && !req.Thread {
		return Thread{}, refuse("invalid", "after is a position among a thread's replies: give it with thread")
	}
	var out Thread
	err := s.writeFor(h.gone(), func(tx *sql.Tx) error {
		if err := s.actAs(tx, name, h); err != nil {
			return err
		}
		num, a, err := openConversation(tx, s.reg, addr, name)
		if err != nil {
			return err
		}
		conv = num
		visible := func(sq int64) bool { return sq >= a.fromSeq }
		lead := s.leadOf(tx, name)
		whole := func(sq int64) (Message, error) {
			m, err := message(tx, s.reg, conv, sq, true)
			lead.mark(&m)
			markAnswerDue(&m, name)
			return m, err
		}
		if !visible(seq) {
			return refuse("not_found", "no message %s for %s", s.reg.Msg(conv, seq), s.reg.Name(name))
		}
		m, err := whole(seq)
		if err != nil {
			return err
		}
		// after is a position only: a message the name may not read answers
		// as one that does not exist, and the reasons below name nothing of
		// a message beyond what its own address says.
		after := int64(0)
		if req.After != "" {
			ac, as, err := s.reg.ParseMsg(req.After)
			if err != nil {
				return err
			}
			if ac != conv {
				return refuse("invalid", "after names a message of another conversation than %s", s.reg.Msg(conv, seq))
			}
			hidden := refuse("not_found", "no message %s for %s", s.reg.Msg(ac, as), s.reg.Name(name))
			if !visible(as) {
				return hidden
			}
			if as != seq {
				var to int64
				err := tx.QueryRow(`SELECT reply_to FROM messages WHERE conv = ? AND seq = ?`, conv, as).Scan(&to)
				if errors.Is(err, sql.ErrNoRows) {
					return hidden
				}
				if err != nil {
					return err
				}
				if to != seq {
					return refuse("invalid", "after names %s, which is not a reply to %s", s.reg.Msg(conv, as), s.reg.Msg(conv, seq))
				}
			}
			after = as
		}
		var thread []Message
		asked, upBeyond, repliesBeyond := 0, 0, 0 // past the 50 messages up and the 50 replies read
		if req.Thread && req.After == "" {        // a page of replies lists no messages up
			up := m.ReplyTo
			for ; up > 0 && visible(up) && len(thread) < 50; up = thread[0].ReplyTo {
				p, err := whole(up)
				if err != nil {
					return err
				}
				thread = append([]Message{p}, thread...)
			}
			for ; up > 0 && visible(up); upBeyond++ {
				if err := tx.QueryRow(`SELECT reply_to FROM messages WHERE conv = ? AND seq = ?`, conv, up).Scan(&up); err != nil {
					return err
				}
			}
			asked = len(thread)
		}
		thread = append(thread, m)
		if req.Thread {
			var total int
			if err := tx.QueryRow(`SELECT COUNT(*) FROM messages WHERE conv = ? AND reply_to = ? AND seq >= ? AND seq > ?`, conv, seq, a.fromSeq, after).Scan(&total); err != nil {
				return err
			}
			repliesBeyond = max(total-50, 0)
			rows, err := tx.Query(`SELECT seq FROM messages WHERE conv = ? AND reply_to = ? AND seq >= ? AND seq > ? ORDER BY seq LIMIT 50`, conv, seq, a.fromSeq, after)
			if err != nil {
				return err
			}
			var replies []int64
			for rows.Next() {
				var r int64
				if err := rows.Scan(&r); err != nil {
					rows.Close()
					return err
				}
				replies = append(replies, r)
			}
			rows.Close()
			for _, r := range replies {
				p, err := whole(r)
				if err != nil {
					return err
				}
				thread = append(thread, p)
			}
		}
		thread, upLeft, repliesLeft := bound(thread, asked, req.After == "")
		now := s.now()
		var last int64
		for i, t := range thread {
			if t.TextWithheld {
				continue
			}
			// read: the full text reached a recipient; a sender or a
			// participant who was not a recipient sets nothing by reading.
			res, err := tx.Exec(`UPDATE recipients SET status = 'read', updated_at = ? WHERE conv = ? AND seq = ? AND name = ? AND status IN ('accepted','delivered','noticed')`, now, conv, t.Seq, name)
			if err != nil {
				return err
			}
			if n, _ := res.RowsAffected(); n > 0 {
				if thread[i], err = whole(t.Seq); err != nil {
					return err
				}
			}
			last = max(last, t.Seq)
		}
		if _, err := tx.Exec(`INSERT INTO cursors(conv, name, seq) VALUES(?,?,?) ON CONFLICT(conv, name) DO UPDATE SET seq = MAX(seq, excluded.seq)`, conv, name, last); err != nil {
			return err
		}
		out = Thread{Messages: thread, Asked: seq, After: after, UpNotListed: upLeft + upBeyond, RepliesNotListed: repliesLeft + repliesBeyond}
		return nil
	})
	if err != nil {
		return Thread{}, err
	}
	return out, nil
}

// Thread is find's answer: the messages it lists, the asked message's seq,
// the position of a page of replies (After, 0 for a thread read), and how
// many more of the thread it does not list, past AnswerLimit or past the 50
// messages up and the 50 replies it reads: messages further up the asked
// message's chain, and later replies to the asked message.
//
// A search's answer sets Search: its Messages are rows, newest first, More
// says that more rows match after the last, and After is the seq of the
// position it started below.
type Thread struct {
	Messages         []Message `json:"messages"`
	Search           bool      `json:"search,omitempty"`
	More             bool      `json:"more,omitempty"`
	Asked            int64     `json:"asked"`
	After            int64     `json:"after,omitempty"`
	UpNotListed      int       `json:"up_not_listed"`
	RepliesNotListed int       `json:"replies_not_listed"`
	// Next is a search's next page when More: its filters as the store
	// read them, in canonical form, never as the caller spelled them.
	Next *FindRequest `json:"next,omitempty"`
}

// bound keeps thread within AnswerLimit: the asked message (at index asked)
// whole, or as a row on a page of replies (whole false), then the others
// nearest first whole while they fit, then as rows while those fit. It
// returns the messages kept, in thread order, and how many it left out
// further up and among the replies.
func bound(thread []Message, asked int, whole bool) (kept []Message, up, replies int) {
	order := []int{}
	if asked > 0 {
		order = append(order, asked-1)
	}
	for i := asked + 1; i < len(thread); i++ {
		order = append(order, i)
	}
	for i := asked - 2; i >= 0; i-- {
		order = append(order, i)
	}
	keep := make([]bool, len(thread))
	keep[asked] = true
	used := NoticeAllowance + fullSize(thread[asked])
	if !whole {
		thread[asked] = Row(thread[asked])
		used = NoticeAllowance + rowSize(thread[asked])
	}
	full := true
	for k, i := range order {
		if n := fullSize(thread[i]); full && used+n <= AnswerLimit {
			used, keep[i] = used+n, true
			continue
		}
		full = false
		n := rowSize(thread[i])
		if used+n > AnswerLimit {
			for _, j := range order[k:] {
				if j < asked {
					up++
				} else {
					replies++
				}
			}
			break
		}
		used, keep[i] = used+n, true
		thread[i] = Row(thread[i])
	}
	for i, m := range thread {
		if keep[i] {
			kept = append(kept, m)
		}
	}
	return kept, up, replies
}

// Admission is one record of a conversation's admitted names.
type Admission struct {
	Name    string `json:"name"`
	Action  string `json:"action"`
	FromSeq int64  `json:"from_seq"`
	Actor   string `json:"actor"`
	At      string `json:"at"`
}

// Participant is a name admitted now, the first seq it reads, and its
// cursor.
type Participant struct {
	Name    string `json:"name"`
	FromSeq int64  `json:"from_seq"`
	Cursor  int64  `json:"cursor"`
}

// Conversation is a conversation as the operator sees it.
type Conversation struct {
	Address      string        `json:"address"`
	Creator      string        `json:"creator"`
	CreatedAt    string        `json:"created_at"`
	Messages     int64         `json:"messages"`
	Participants []Participant `json:"participants"`
	Admissions   []Admission   `json:"admissions,omitempty"`
	// History holds the messages without their texts: the operator's view
	// of who wrote to whom and each recipient's status.
	History []Message `json:"history,omitempty"`
}

func (s *Store) conversation(tx *sql.Tx, num int64, full bool) (Conversation, error) {
	c := Conversation{Address: s.reg.Conv(num)}
	var next int64
	err := tx.QueryRow(`SELECT creator, created_at, next_seq FROM conversations WHERE num = ?`, num).Scan(&c.Creator, &c.CreatedAt, &next)
	if errors.Is(err, sql.ErrNoRows) {
		return Conversation{}, refuse("not_found", "no conversation %s", c.Address)
	}
	if err != nil {
		return Conversation{}, err
	}
	c.Messages = next - 1
	names, err := participants(tx, num)
	if err != nil {
		return Conversation{}, err
	}
	for _, n := range names {
		a, err := admissionOf(tx, num, n)
		if err != nil {
			return Conversation{}, err
		}
		p := Participant{Name: n, FromSeq: a.fromSeq}
		if err := tx.QueryRow(`SELECT seq FROM cursors WHERE conv = ? AND name = ?`, num, n).Scan(&p.Cursor); err != nil && !errors.Is(err, sql.ErrNoRows) {
			return Conversation{}, err
		}
		c.Participants = append(c.Participants, p)
	}
	if !full {
		return c, nil
	}
	rows, err := tx.Query(`SELECT name, action, from_seq, actor, at FROM admissions WHERE conv = ? ORDER BY id`, num)
	if err != nil {
		return Conversation{}, err
	}
	for rows.Next() {
		var a Admission
		if err := rows.Scan(&a.Name, &a.Action, &a.FromSeq, &a.Actor, &a.At); err != nil {
			rows.Close()
			return Conversation{}, err
		}
		c.Admissions = append(c.Admissions, a)
	}
	rows.Close()
	for sq := int64(1); sq < next; sq++ {
		m, err := message(tx, s.reg, num, sq, false)
		if err != nil {
			return Conversation{}, err
		}
		c.History = append(c.History, m)
	}
	return c, nil
}

// Conversations lists every conversation, newest first: the operator's
// directory.
func (s *Store) Conversations() ([]Conversation, error) {
	var out []Conversation
	err := s.read(func(tx *sql.Tx) error {
		rows, err := tx.Query(`SELECT num FROM conversations ORDER BY num DESC`)
		if err != nil {
			return err
		}
		var nums []int64
		for rows.Next() {
			var n int64
			if err := rows.Scan(&n); err != nil {
				rows.Close()
				return err
			}
			nums = append(nums, n)
		}
		rows.Close()
		for _, n := range nums {
			c, err := s.conversation(tx, n, false)
			if err != nil {
				return err
			}
			out = append(out, c)
		}
		return nil
	})
	return out, err
}

// ShowConversation is one conversation with its admission record and its
// messages without their texts.
func (s *Store) ShowConversation(addr string) (Conversation, error) {
	num, err := s.reg.ParseConv(addr)
	if err != nil {
		return Conversation{}, err
	}
	var out Conversation
	err = s.read(func(tx *sql.Tx) error {
		out, err = s.conversation(tx, num, true)
		return err
	})
	return out, err
}

// Admit adds a registered name to a conversation, the operator's command.
// With history it reads from the first message; without, from the next.
func (s *Store) Admit(addr, name string, history bool) (Conversation, error) {
	return s.admitName(addr, name, history, Operator)
}

// HubAdmit is Admit on the hub, the administrator's (the server's rule),
// recorded with the administrator's credential. A name of another owner
// than the conversation's is admitted only under its owner's right to the
// conversation's creator, and never as a third hub user's (H4). A refusal
// names its reason: only the administrator reaches it, so the reason
// discloses nothing.
func (s *Store) HubAdmit(addr, name string, history bool, by HubActor) (Conversation, error) {
	if err := s.hubOnly(); err != nil {
		return Conversation{}, err
	}
	return s.admitName(addr, name, history, by.record())
}

func (s *Store) admitName(addr, name string, history bool, actor string) (Conversation, error) {
	num, err := s.reg.ParseConv(addr)
	if err != nil {
		return Conversation{}, err
	}
	if name, err = s.reg.ParseName(name); err != nil {
		return Conversation{}, err
	}
	var out Conversation
	err = s.write(func(tx *sql.Tx) error {
		c, err := s.conversation(tx, num, false)
		if err != nil {
			return err
		}
		nm, err := s.get(tx, name)
		if err != nil {
			return err
		}
		if s.registry == RegistryHub {
			if err := s.hubAdmitRule(tx, num, c.Address, nm); err != nil {
				return err
			}
		}
		a, err := admissionOf(tx, num, name)
		if err != nil {
			return err
		}
		if a.admitted {
			return refuse("exists", "%s is already a participant of %s", s.reg.Name(name), c.Address)
		}
		from := c.Messages + 1
		if history {
			from = 1
		}
		if err := admit(tx, num, name, "added", from, actor, s.now()); err != nil {
			return err
		}
		out, err = s.conversation(tx, num, true)
		return err
	})
	return out, err
}

// Remove takes a name out of a conversation, the operator's command. The
// name is refused both the send and the read at its next call.
func (s *Store) Remove(addr, name string) (Conversation, error) {
	return s.removeName(addr, name, Operator)
}

// HubRemove is Remove on the hub, the administrator's (the server's rule),
// recorded with the administrator's credential.
func (s *Store) HubRemove(addr, name string, by HubActor) (Conversation, error) {
	if err := s.hubOnly(); err != nil {
		return Conversation{}, err
	}
	return s.removeName(addr, name, by.record())
}

func (s *Store) removeName(addr, name, actor string) (Conversation, error) {
	num, err := s.reg.ParseConv(addr)
	if err != nil {
		return Conversation{}, err
	}
	if name, err = s.reg.ParseName(name); err != nil {
		return Conversation{}, err
	}
	var out Conversation
	err = s.write(func(tx *sql.Tx) error {
		c, err := s.conversation(tx, num, false)
		if err != nil {
			return err
		}
		a, err := admissionOf(tx, num, name)
		if err != nil {
			return err
		}
		if !a.admitted {
			return refuse("not_found", "%s is not a participant of %s", s.reg.Name(name), c.Address)
		}
		if err := admit(tx, num, name, "removed", a.fromSeq, actor, s.now()); err != nil {
			return err
		}
		out, err = s.conversation(tx, num, true)
		return err
	})
	return out, err
}

// read runs fn in one transaction that writes nothing, so a listing is one
// consistent state.
func (s *Store) read(fn func(tx *sql.Tx) error) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	return fn(tx)
}

// hubAdmitRule is the administrator's admit of nm to a hub conversation
// (H4): a name of the conversation's owner is admitted as before; a name
// of another owner needs that owner's right to the conversation's creator,
// and a conversation holds the names of at most two hub users over its
// life, counted over its owner and every name ever admitted to it.
func (s *Store) hubAdmitRule(tx *sql.Tx, num int64, addr string, nm Name) error {
	owner, err := convOwner(tx, s.reg, num)
	if err != nil {
		return err
	}
	if nm.Owner == owner {
		return nil
	}
	// Over the conversation's life: the owner of every name ever
	// admitted, a removed one included, since what it wrote stays.
	owners := map[string]bool{owner: true}
	rows, err := tx.Query(`SELECT DISTINCT n.owner FROM admissions a JOIN names n ON n.name = a.name AND n.registry = ? WHERE a.conv = ?`, string(s.registry), num)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var o string
		if err := rows.Scan(&o); err != nil {
			return err
		}
		owners[o] = true
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if !owners[nm.Owner] && len(owners) >= 2 {
		return refuse("invalid", "a hub conversation's names belong to at most two hub users, and %s would add a third to %s", s.reg.Name(nm.Name), addr)
	}
	var creator string
	if err := tx.QueryRow(`SELECT creator FROM conversations WHERE num = ?`, num).Scan(&creator); err != nil {
		return err
	}
	ok, err := hasRight(tx, nm.Name, creator)
	if err != nil {
		return err
	}
	if !ok {
		return refuse("invalid", "the name %s belongs to another hub user than %s's, and its owner gave %s no right to write to it", s.reg.Name(nm.Name), addr, s.reg.Name(creator))
	}
	return nil
}
