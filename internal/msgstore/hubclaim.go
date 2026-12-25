package msgstore

// A hub claim's handle and a hub fetch that can be asked again
// (docs/DESIGN-agent-messaging.md, section 10, part H2). On the hub, the
// holder's session id is shown to every token of the name's owner, so the
// session alone proves nothing there: a claim answers a handle once, and
// every send, fetch and find of the hub carries the session and the handle.
// The hub keeps only the handle's digest, on the claim, and it dies with the
// claim. A fetch over the network can lose its answer after the hub marked
// what it put in, so a hub fetch carries a key, and the last fetch of a name
// is kept on its claim: the same key under the same claim answers the same
// messages again and marks nothing.

import (
	"crypto/rand"
	"crypto/subtle"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"strings"
)

// migrate10 adds version 10: a claim's handle digest and the name's last
// fetch, on the claims row. Both stay empty in the local store. A version 9
// binary reads a version 10 file as newer and refuses it, so the step is
// one-way.
func migrate10(tx *sql.Tx) error {
	_, err := tx.Exec(`
ALTER TABLE claims ADD COLUMN handle_digest TEXT NOT NULL DEFAULT '';
ALTER TABLE claims ADD COLUMN fetch_key TEXT NOT NULL DEFAULT '';
ALTER TABLE claims ADD COLUMN fetch_generation INTEGER NOT NULL DEFAULT 0;
ALTER TABLE claims ADD COLUMN fetch_point TEXT NOT NULL DEFAULT '';
ALTER TABLE claims ADD COLUMN fetch_items TEXT NOT NULL DEFAULT '';`)
	return err
}

// claimCleared ends what a claim proves: its holder process, its handle
// and its kept fetch. Every statement that ends or replaces a claim sets
// it, except the end of a local name's session (EndClaim), which sets
// handleCleared and keeps the process on record.
const claimCleared = noProcess + `, ` + handleCleared

// handleCleared is claimCleared without the holder process.
const handleCleared = `handle_digest = '', ` + fetchCleared

// fetchCleared forgets the kept fetch.
const fetchCleared = `fetch_key = '', fetch_generation = 0, fetch_point = '', fetch_items = ''`

// HandlePrefix opens every claim handle. It differs from KeyPrefix, so a
// handle is never read as a key, and a session id holding it is refused.
const HandlePrefix = "aimem-claim-handle-"

// newHandle is a new claim handle: the prefix and 32 random bytes in
// unpadded base64url.
func newHandle() (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return HandlePrefix + base64.RawURLEncoding.EncodeToString(b), nil
}

// errSessionHandle is the one answer for a session id that holds a claim
// handle's prefix: the id is stored, recorded and repeated back.
var errSessionHandle = refuse("invalid", "a session id must not hold a claim handle; nothing was changed")

// sessionHoldsNoHandle refuses a session id that holds the handle prefix,
// in any case. A handle is random and never stored, so there is no run to
// compare it with.
func sessionHoldsNoHandle(session string) error {
	if strings.Contains(strings.ToLower(session), strings.ToLower(HandlePrefix)) {
		return errSessionHandle
	}
	return nil
}

// errHubNotHolder is the one answer for a hub call whose session and handle
// do not prove the live claim of a name: held by another session, released,
// taken over, ended by a key set or revoke or a disable, a claim made before
// handles, or a wrong, old, empty or missing handle. It does not say which.
func errHubNotHolder(name string) error {
	return refuse("not_holder", "this session does not hold the hub name %s with this claim's handle; its session claims it again with the name's key", name)
}

// hubActAs checks inside tx that h proves the live claim of the hub name:
// the owner's token, the session that holds the claim, and the handle whose
// digest the claim keeps, compared in constant time. The administrator and
// another owner's token get the answer for a name that is not there.
func (s *Store) hubActAs(tx *sql.Tx, name string, h holder) error {
	if h.by == nil {
		return errHubNotHolder(name)
	}
	owner, state, keyDigest, err := s.hubRow(tx, name)
	if err != nil {
		return err
	}
	if h.by.Admin || !mayAct(*h.by, owner, false) {
		return errHubUnknown(name)
	}
	var session, handleDigest string
	if err := tx.QueryRow(`SELECT holder, handle_digest FROM claims WHERE name = ?`, name).Scan(&session, &handleDigest); err != nil {
		return err
	}
	match := subtle.ConstantTimeCompare([]byte(Digest(h.handle)), []byte(handleDigest)) == 1
	if state != "active" || keyDigest == "" || session == "" || session != h.session || handleDigest == "" || h.handle == "" || !match {
		return errHubNotHolder(name)
	}
	return nil
}

// HubSend is Send on the hub, for the session that holds from with its
// claim's handle.
func (s *Store) HubSend(from, session, handle string, by HubActor, req SendRequest) (Message, error) {
	if err := s.hubOnly(); err != nil {
		return Message{}, err
	}
	if err := s.reg.ValidName(from); err != nil {
		return Message{}, err
	}
	return s.send(from, holder{session: session, handle: handle, by: &by}, req)
}

// HubFind is Find on the hub, for the session that holds name with its
// claim's handle.
func (s *Store) HubFind(name, session, handle string, by HubActor, req FindRequest) (Thread, error) {
	if err := s.hubOnly(); err != nil {
		return Thread{}, err
	}
	if err := s.reg.ValidName(name); err != nil {
		return Thread{}, err
	}
	return s.find(name, holder{session: session, handle: handle, by: &by}, req)
}

// The fixed refusals of a hub fetch's fields.
var (
	errHubDeadline = refuse("invalid", "the hub's fetch takes no deadline: the client's clock and the hub's are two clocks; a client that stopped waiting drops the answer and fetches it again with the same fetch_key")
	errHubMark     = refuse("invalid", "the hub's fetch takes no mark: waking through the hub is not offered")
	errFetchPoint  = refuse("invalid", "this fetch key was used at another point; take a new key")
)

// HubDeliver is Deliver on the hub, for the session that holds name with its
// claim's handle, under the fetch key key. The same key as the name's last
// fetch, under the same claim and at the same point, answers that fetch's
// messages again, rendered anew, and changes no status (hubRepeat). Any
// other key is a new fetch and is kept in place of the last. The fields
// deadline and mark are refused.
func (s *Store) HubDeliver(name, session, handle string, by HubActor, req DeliverRequest, key string) (Delivery, error) {
	if err := s.hubOnly(); err != nil {
		return Delivery{}, err
	}
	if err := s.reg.ValidName(name); err != nil {
		return Delivery{}, err
	}
	if req.Deadline != "" {
		return Delivery{}, errHubDeadline
	}
	if req.Mark != "" {
		return Delivery{}, errHubMark
	}
	if err := validLine("fetch_key", key, 128, true); err != nil {
		return Delivery{}, err
	}
	return s.deliver(name, holder{session: session, handle: handle, by: &by}, req, key)
}

// fetchItem is one message a fetch put in, and its form: read (whole),
// noticed (its line), counted, or repeated (its header at the end of a
// turn).
type fetchItem struct {
	Conv int64  `json:"c"`
	Seq  int64  `json:"s"`
	Form string `json:"f"`
}

// keptFetch is the name's last fetch when its key is key and it was made
// under the claim's current generation.
func keptFetch(tx *sql.Tx, name, key string) (point string, items []fetchItem, ok bool, err error) {
	var kept, raw string
	var gen, claimGen int64
	if err := tx.QueryRow(`SELECT fetch_key, fetch_generation, fetch_point, fetch_items, generation FROM claims WHERE name = ?`, name).
		Scan(&kept, &gen, &point, &raw, &claimGen); err != nil {
		return "", nil, false, err
	}
	if kept == "" || kept != key || gen != claimGen {
		return "", nil, false, nil
	}
	if err := json.Unmarshal([]byte(raw), &items); err != nil {
		return "", nil, false, errors.New("the kept fetch of " + name + " is unreadable")
	}
	return point, items, true, nil
}

// keepFetch records a fetch as the name's last, in place of the one kept.
func keepFetch(tx *sql.Tx, name, key, point string, items []fetchItem) error {
	if items == nil {
		items = []fetchItem{}
	}
	raw, err := json.Marshal(items)
	if err != nil {
		return err
	}
	_, err = tx.Exec(`UPDATE claims SET fetch_key = ?, fetch_generation = generation, fetch_point = ?, fetch_items = ? WHERE name = ?`, key, point, string(raw), name)
	return err
}

// hubRepeat answers a kept fetch again: each item the name may still read,
// by the admission rule at this time, in its form and its place, rendered
// anew from the store. A message brought back at the end of a turn is left
// out once a reply is no longer due (replyDue, dueAtEnd's condition): it
// was answered, its conversation was held, or its sender was disabled or
// removed since. No status, cursor or mark changes. A fetch that put
// nothing in, or whose items are all left out, answers nothing.
func (s *Store) hubRepeat(tx *sql.Tx, name string, req DeliverRequest, items []fetchItem) (Delivery, error) {
	var out Delivery
	var parts []string
	counted := 0
	for _, it := range items {
		a, err := admissionOf(tx, it.Conv, name)
		if err != nil {
			return Delivery{}, err
		}
		if !a.admitted || it.Seq < a.fromSeq {
			continue
		}
		m, err := message(tx, s.reg, it.Conv, it.Seq, true)
		if err != nil {
			return Delivery{}, err
		}
		switch it.Form {
		case "read":
			text, err := wholeText(tx, waiting{m: m, from: a.fromSeq})
			if err != nil {
				return Delivery{}, err
			}
			parts = append(parts, text)
			out.Read = append(out.Read, m.Address)
		case "noticed":
			parts = append(parts, noticeLine(waiting{m: m}))
			out.Noticed = append(out.Noticed, m.Address)
		case "repeated":
			due, err := answerDue(tx, s.reg, it.Conv, it.Seq, name)
			if err != nil {
				return Delivery{}, err
			}
			if !due {
				continue
			}
			parts = append(parts, repeatText(m))
			out.Repeated = append(out.Repeated, m.Address)
		default:
			counted++
			out.Counted = append(out.Counted, m.Address)
		}
	}
	if counted > 0 {
		parts = append(parts, countLine(s.reg, counted, name))
	}
	if len(parts) == 0 {
		return Delivery{}, nil
	}
	out.Text = deliveryHead(s.reg, name, req) + "\n\n" + strings.Join(parts, "\n\n")
	out.Refuse = req.Point == PointStop
	return out, nil
}

// answerDue reports whether the message conv#seq still waits for name's
// reply, by dueAtEnd's own condition (replyDue).
func answerDue(tx *sql.Tx, reg Reg, conv, seq int64, name string) (bool, error) {
	var one int
	err := tx.QueryRow(`SELECT 1 FROM recipients r
JOIN messages m ON m.conv = r.conv AND m.seq = r.seq
JOIN names n ON n.name = m.sender AND n.registry = ?
WHERE r.conv = ? AND r.seq = ? AND r.name = ? AND `+replyDue, string(reg), conv, seq, name).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return err == nil, err
}
