package msgstore

// find by filters (docs/DESIGN-agent-messaging.md, section 7): a page of rows
// from the conversations a name is admitted to, newest first, over the
// full-text index of migrate3. A search reads and writes nothing else: it
// sets no status and moves no cursor.

import (
	"database/sql"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// SearchPage is the number of rows of one page of a search.
const SearchPage = 10

// FragmentLimit bounds a row's fragment, in characters, after its line
// breaks are folded: one word of a text can be as long as the text.
const FragmentLimit = 160

// The bounds of a search's text: its length, and the number of words.
const (
	queryLimit = 200
	queryWords = 16
	// a search's own filters are bounded before anything reads or repeats them
	timeBytes   = 64
	statusBytes = 16
)

// The statuses a search filters by. Each has one meaning, whatever else the
// search filters by.
const (
	// StatusUnanswered: a message that asks for a reply, the caller among its
	// recipients, and the caller's status not replied.
	StatusUnanswered = "unanswered"
	// StatusAwaiting: the caller's own message that asks for a reply, where a
	// recipient is neither replied nor undeliverable.
	StatusAwaiting = "awaiting"
	// StatusUnread: the caller among its recipients, and the caller's status
	// accepted, delivered or noticed: its text has not reached the caller.
	StatusUnread = "unread"
)

// The marks around a matching word in a fragment.
const (
	markOpen  = "«"
	markClose = "»"
)

// searching reports a request that searches: no message is named, and a
// filter is given.
func (r FindRequest) searching() bool {
	return r.Message == "" && r.Seq == 0 && (r.Conversation != "" || r.Text != "" || r.From != "" ||
		r.To != "" || r.Since != "" || r.Until != "" || r.Status != "")
}

// filters are a search's request, read and checked.
type filters struct {
	match, inBody string // the full-text expressions: every word, and any word in the text
	from, to      string
	since, until  string
	status        string
	conv          int64
}

// matchQuery makes the full-text expressions of a search's text. Each word
// is matched as a literal phrase, so no character of it is an operator: a
// word is quoted, a quote in it doubled. A word with no letter or digit
// holds no token of the index and is left out.
func matchQuery(text string) (all, any string, err error) {
	if err := validText("text", text, queryLimit, true, false); err != nil {
		return "", "", err
	}
	var phrases []string
	for _, w := range strings.Fields(text) {
		if !strings.ContainsFunc(w, wordRune) {
			continue
		}
		phrases = append(phrases, `"`+strings.ReplaceAll(w, `"`, `""`)+`"`)
	}
	if len(phrases) == 0 {
		return "", "", refuse("invalid", "the text %s has no word to search: a word holds a letter or a digit", quote(text))
	}
	if len(phrases) > queryWords {
		return "", "", refuse("invalid", "the text has %d words; a search takes at most %d", len(phrases), queryWords)
	}
	return strings.Join(phrases, " "), "body : (" + strings.Join(phrases, " OR ") + ")", nil
}

// wordRune reports a character that may make a word of the index: a letter
// or a digit, or a character unassigned in Go's Unicode tables (Cn), which
// the index's own tables may know as a letter (Garay, of Unicode 16, is
// one). A word the index finds no token in matches nothing alone and adds
// nothing beside other words.
func wordRune(r rune) bool {
	return unicode.IsLetter(r) || unicode.IsNumber(r) || unicode.Is(unicode.Cn, r)
}

// timeText is what a time filter is, by its whole text: a date, T, a time,
// a point with one to nine digits if any, then Z or an offset of hours and
// minutes, in ASCII digits with the hours and minutes ranged. Go's parser
// forgives more (a comma for the point, more than nine digits, which it
// cuts, a one-digit hour, an offset of 24 hours or 60 minutes), so nothing
// reaches it that it could read as another time. The calendar (a 30th of
// February) is the parser's to refuse.
var timeText = regexp.MustCompile(`^[0-9]{4}-[0-9]{2}-[0-9]{2}T([01][0-9]|2[0-3]):[0-5][0-9]:[0-5][0-9](\.[0-9]{1,9})?(Z|[+-]([01][0-9]|2[0-3]):[0-5][0-9])$`)

// searchTime reads a time filter as RFC 3339 into the store's layout. The
// store keeps microseconds, so a finer time is rounded up to the next one:
// for a stored time, at >= since and at < until then hold exactly as they
// would against the time given.
func searchTime(field, v string) (string, error) {
	if len(v) > timeBytes {
		return "", refuse("invalid", "the %s is at most %d bytes", field, timeBytes)
	}
	if !timeText.MatchString(v) {
		return "", refuse("invalid", "%s %s is not a time: give RFC 3339, such as 2026-12-03T10:00:00Z", field, quote(v))
	}
	t, err := time.Parse(time.RFC3339Nano, v)
	if err != nil {
		return "", refuse("invalid", "%s %s is not a time: give RFC 3339, such as 2026-12-03T10:00:00Z", field, quote(v))
	}
	// The store compares times as text in its layout, which holds four
	// digits of year. The time given and the time rounded up are each in
	// those years: the rounding must not carry a time from before year 1
	// into it.
	if err := searchYear(field, v, t); err != nil {
		return "", err
	}
	if r := t.Truncate(time.Microsecond); !r.Equal(t) {
		t = r.Add(time.Microsecond)
	}
	if err := searchYear(field, v, t); err != nil {
		return "", err
	}
	return t.UTC().Format(timeLayout), nil
}

func searchYear(field, v string, t time.Time) error {
	if y := t.UTC().Year(); y < 1 || y > 9999 {
		return refuse("invalid", "%s %s is year %d in UTC; a time is between the years 1 and 9999", field, quote(v), y)
	}
	return nil
}

func (r FindRequest) filters(reg Reg) (filters, error) {
	var f filters
	var err error
	if r.Thread {
		return f, refuse("invalid", "thread reads one message: give message, or conversation with seq; a search takes no thread")
	}
	if r.Text != "" {
		if f.match, f.inBody, err = matchQuery(r.Text); err != nil {
			return f, err
		}
	}
	if r.From != "" {
		if f.from, err = reg.ParseName(r.From); err != nil {
			return f, err
		}
	}
	if r.To != "" {
		if f.to, err = reg.ParseName(r.To); err != nil {
			return f, err
		}
	}
	if r.Since != "" {
		if f.since, err = searchTime("since", r.Since); err != nil {
			return f, err
		}
	}
	if r.Until != "" {
		if f.until, err = searchTime("until", r.Until); err != nil {
			return f, err
		}
	}
	if len(r.Status) > statusBytes {
		return f, refuse("invalid", "the status is at most %d bytes", statusBytes)
	}
	switch r.Status {
	case "", StatusUnanswered, StatusAwaiting, StatusUnread:
		f.status = r.Status
	default:
		return f, refuse("invalid", "status %s is not one a search takes: %s, %s or %s", quote(r.Status), StatusUnanswered, StatusAwaiting, StatusUnread)
	}
	return f, nil
}

// next is the request of a search's next page: each filter as the store
// read it, in canonical form, and after the given address. Its length so
// follows the bounds of the filters, whatever the caller's spelling.
func (f filters) next(reg Reg, text, after string) *FindRequest {
	n := &FindRequest{Text: text, Since: f.since, Until: f.until, Status: f.status, After: after}
	if f.from != "" {
		n.From = reg.Name(f.from)
	}
	if f.to != "" {
		n.To = reg.Name(f.to)
	}
	if f.conv > 0 {
		n.Conversation = reg.Conv(f.conv)
	}
	return n
}

// search is find by filters for a session that holds name: at most
// SearchPage rows, newest first by time, then conversation, then seq, each
// with its fragment where the text matched. Only messages of conversations
// the name is admitted to now, from the seq its admission gives, are read,
// and the admission is part of the query, so nothing else reaches a row, a
// fragment or whether more exist. After is the address of the last row of
// the page before: the search goes on below it, whether or not it matches.
func (s *Store) search(name string, h holder, req FindRequest) (Thread, error) {
	f, err := req.filters(s.reg)
	if err != nil {
		return Thread{}, err
	}
	var out Thread
	err = s.read(func(tx *sql.Tx) error {
		if err := s.actAs(tx, name, h); err != nil {
			return err
		}
		if req.Conversation != "" {
			num, _, err := openConversation(tx, s.reg, req.Conversation, name)
			if err != nil {
				return err
			}
			f.conv = num
		}
		q := searchQuery{reg: s.reg}
		if f.match != "" {
			// the index drives: each match is joined to its message by (conv, seq)
			q.from = `messages_text t CROSS JOIN messages m ON m.conv = t.conv AND m.seq = t.seq`
			q.where("messages_text MATCH ?", f.match)
		} else {
			q.from = `messages m`
		}
		q.where(`EXISTS (SELECT 1 FROM admissions a WHERE a.conv = m.conv AND a.name = ? AND a.action = 'added' AND m.seq >= a.from_seq
 AND a.id = (SELECT MAX(id) FROM admissions b WHERE b.conv = a.conv AND b.name = a.name))`, name)
		if f.conv > 0 {
			q.where("m.conv = ?", f.conv)
		}
		if f.from != "" {
			q.where("m.sender = ?", f.from)
		}
		if f.to != "" {
			q.where("EXISTS (SELECT 1 FROM recipients r WHERE r.conv = m.conv AND r.seq = m.seq AND r.name = ?)", f.to)
		}
		if f.since != "" {
			q.where("m.at >= ?", f.since)
		}
		if f.until != "" {
			q.where("m.at < ?", f.until)
		}
		switch f.status {
		case StatusUnanswered:
			q.where("m.reply_required = 1 AND EXISTS (SELECT 1 FROM recipients r WHERE r.conv = m.conv AND r.seq = m.seq AND r.name = ? AND r.status <> 'replied')", name)
		case StatusAwaiting:
			q.where("m.sender = ? AND m.reply_required = 1 AND EXISTS (SELECT 1 FROM recipients r WHERE r.conv = m.conv AND r.seq = m.seq AND r.status NOT IN ('replied','undeliverable'))", name)
		case StatusUnread:
			q.where("EXISTS (SELECT 1 FROM recipients r WHERE r.conv = m.conv AND r.seq = m.seq AND r.name = ? AND r.status IN ('accepted','delivered','noticed'))", name)
		}
		var after int64
		if req.After != "" {
			ac, as, err := s.reg.ParseMsg(req.After)
			if err != nil {
				return err
			}
			at, err := visibleAt(tx, s.reg, name, ac, as)
			if err != nil {
				return err
			}
			q.where("(m.at < ? OR (m.at = ? AND (m.conv < ? OR (m.conv = ? AND m.seq < ?))))", at, at, ac, ac, as)
			after = as
		}
		rows, err := q.run(tx, f)
		if err != nil {
			return err
		}
		more := len(rows) > SearchPage
		if more {
			rows = rows[:SearchPage]
		}
		out = Thread{Messages: rows, Search: true, More: more, After: after}
		if more {
			out.Next = f.next(s.reg, req.Text, rows[len(rows)-1].Address)
		}
		return nil
	})
	if err != nil {
		return Thread{}, err
	}
	return out, nil
}

// visibleAt is the time of a message the name may read now, for after. One
// it may not read answers as one that does not exist, and the reason names
// nothing beyond the address given.
func visibleAt(tx *sql.Tx, reg Reg, name string, conv, seq int64) (string, error) {
	hidden := refuse("not_found", "no message %s for %s", reg.Msg(conv, seq), reg.Name(name))
	a, err := admissionOf(tx, conv, name)
	if err != nil {
		return "", err
	}
	if !a.admitted || seq < a.fromSeq {
		return "", hidden
	}
	var at string
	err = tx.QueryRow(`SELECT at FROM messages WHERE conv = ? AND seq = ?`, conv, seq).Scan(&at)
	if errors.Is(err, sql.ErrNoRows) {
		return "", hidden
	}
	return at, err
}

// searchQuery is a search's statement, built from fixed fragments with
// every value bound as an argument.
type searchQuery struct {
	reg   Reg
	from  string
	conds []string
	args  []any
}

func (q *searchQuery) where(cond string, args ...any) {
	q.conds = append(q.conds, cond)
	q.args = append(q.args, args...)
}

// run reads one row past the page, so whether more exist is never a count.
// A fragment comes only from a text that holds a matching word.
func (q *searchQuery) run(tx *sql.Tx, f filters) ([]Message, error) {
	cols := `m.conv, m.seq, m.sender, m.at, m.subject, m.reply_to, ''`
	args := []any{}
	if f.match != "" {
		cols = fmt.Sprintf(`m.conv, m.seq, m.sender, m.at, m.subject, m.reply_to,
 CASE WHEN t.rowid IN (SELECT rowid FROM messages_text WHERE messages_text MATCH ?) THEN snippet(messages_text, 1, '%s', '%s', '…', 12) ELSE '' END`, markOpen, markClose)
		args = append(args, f.inBody)
	}
	stmt := "SELECT " + cols + " FROM " + q.from + " WHERE " + strings.Join(q.conds, " AND ") +
		fmt.Sprintf(" ORDER BY m.at DESC, m.conv DESC, m.seq DESC LIMIT %d", SearchPage+1)
	rows, err := tx.Query(stmt, append(args, q.args...)...)
	if err != nil {
		if f.match != "" {
			// the index refused the text: a reason, never the store's error
			return nil, refuse("invalid", "the text cannot be searched: %v", err)
		}
		return nil, err
	}
	defer rows.Close()
	var out []Message
	for rows.Next() {
		var m Message
		var conv int64
		var fragment string
		if err := rows.Scan(&conv, &m.Seq, &m.From, &m.At, &m.Subject, &m.ReplyTo, &fragment); err != nil {
			return nil, err
		}
		m.Conversation, m.Address = q.reg.Conv(conv), q.reg.Msg(conv, m.Seq)
		m.TextWithheld = true
		m.Fragment = Fragment(fragment)
		out = append(out, m)
	}
	if err := rows.Err(); err != nil && f.match != "" {
		return nil, refuse("invalid", "the text cannot be searched: %v", err)
	} else if err != nil {
		return nil, err
	}
	return out, nil
}

// Fragment folds every line break of a fragment to a space, by the rule
// that frames a text, then cuts it to FragmentLimit characters. A cut never
// leaves a mark open: when the last opening mark follows the last closing
// one, the cut's last character becomes a closing mark, or an opening mark
// that is itself the last character is dropped. A text that holds a mark
// character of its own may so get a spare closing mark.
func Fragment(s string) string {
	s = strings.Join(SplitLines(s), " ")
	if utf8.RuneCountInString(s) <= FragmentLimit {
		return s
	}
	r := []rune(s)[:FragmentLimit]
	if open, closed := lastRune(r, []rune(markOpen)[0]), lastRune(r, []rune(markClose)[0]); open > closed {
		if open == len(r)-1 {
			r = r[:open]
		} else {
			r[len(r)-1] = []rune(markClose)[0]
		}
	}
	return string(r)
}

func lastRune(r []rune, c rune) int {
	for i := len(r) - 1; i >= 0; i-- {
		if r[i] == c {
			return i
		}
	}
	return -1
}
