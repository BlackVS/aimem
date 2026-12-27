package server

// Local conversations between agents (docs/DESIGN-agent-messaging.md,
// sections 4.2 to 4.4 and 8). Like the names, these routes are served on the
// local socket only. The operator's routes (list, show, add, remove) and the
// agents' routes (send, find) share the socket; an agent's route names the
// name it acts as and its session, and the store checks inside the call's
// transaction that the session holds the name.

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"aimem/internal/msgstore"
)

// conversationRoutes are composed into localRoutes.
func (s *Server) conversationRoutes() []Route {
	return []Route{
		{"GET", "/v1/conversations", s.listConversations, false},
		{"GET", "/v1/conversations/{conv}", s.showConversation, false},
		{"POST", "/v1/conversations/{conv}/participants", s.addParticipant, false},
		{"DELETE", "/v1/conversations/{conv}/participants/{name}", s.removeParticipant, false},
		{"POST", "/v1/messages", s.sendMessage, false},
		{"POST", "/v1/messages/find", s.findMessages, false},
		// The delivery hook's: what is put into a session's context at its
		// start, at a new prompt, after a tool call and at the end of a turn.
		{"POST", "/v1/messages/deliver", s.deliverMessages, false},
		// The flood control's: the operator's commands, which no tool of
		// the MCP facade calls.
		{"GET", "/v1/bounds", s.listBounds, false},
		{"PUT", "/v1/bounds/{kind}/{window}", s.setBound, false},
		{"GET", "/v1/bounds/record", s.boundRecord, false},
		{"GET", "/v1/holds", s.listHolds, false},
		{"POST", "/v1/conversations/{conv}/release", s.releaseConversation, false},
	}
}

func (s *Server) listBounds(w http.ResponseWriter, r *http.Request) {
	db, ok := s.messages(w)
	if !ok {
		return
	}
	b, err := db.Rates()
	if err != nil {
		s.nameError(w, err)
		return
	}
	s.ok(w, b)
}

// setBound is an operator's command, guarded by rule W4 before anything is
// read. The refusal names no part of the request.
func (s *Server) setBound(w http.ResponseWriter, r *http.Request) {
	if !s.operatorOnly(w, r, "setting a rate bound", "they set it in their own terminal with `aimem conversations bound KIND WINDOW N`") {
		return
	}
	limit, err := rateBody(w, r, msgstore.LocalReg)
	if err != nil {
		s.nameError(w, err)
		return
	}
	db, ok := s.messages(w)
	if !ok {
		return
	}
	c, err := db.SetRate(r.PathValue("kind"), r.PathValue("window"), limit, localOwner())
	s.answerRate(w, c, err)
}

// rateBody reads {"limit": N} or {"limit": "default"}, N in the one spelling
// that ParseRate takes, for the bound the path names.
func rateBody(w http.ResponseWriter, r *http.Request, reg msgstore.Reg) (int, error) {
	b, err := msgstore.ParseBound(reg, r.PathValue("kind"), r.PathValue("window"))
	if err != nil {
		return 0, err
	}
	var req struct {
		Limit json.RawMessage `json:"limit"`
	}
	if err := decodeHubName(w, r, &req); err != nil {
		return 0, err
	}
	v := string(req.Limit)
	if v == `"`+msgstore.RateDefault+`"` {
		v = msgstore.RateDefault
	}
	return b.ParseRate(v)
}

func (s *Server) answerRate(w http.ResponseWriter, c msgstore.RateChange, err error) {
	if err != nil {
		s.nameError(w, err)
		return
	}
	s.log.Info("rate bound", "bound", c.Name, "limit", c.Limit, "was", c.Was, "by", c.SetBy)
	s.ok(w, c)
}

// boundRecord is a page of the flood control's record.
func (s *Server) boundRecord(w http.ResponseWriter, r *http.Request) {
	page, err := recordPage(r)
	if err != nil {
		s.nameError(w, err)
		return
	}
	db, ok := s.messages(w)
	if !ok {
		return
	}
	s.answerRecord(w, db, page)
}

// recordPage is hubPage with a page's size when none is given: the record
// is never answered whole.
func recordPage(r *http.Request) (msgstore.HubPage, error) {
	page, err := hubPage(r, "before")
	if err == nil && page.Rows == 0 {
		page.Rows = 50
	}
	return page, err
}

func (s *Server) answerRecord(w http.ResponseWriter, db *msgstore.Store, page msgstore.HubPage) {
	entries, next := []msgstore.BoundEntry{}, int64(0)
	if db != nil {
		var err error
		if entries, next, err = db.BoundLog(page); err != nil {
			s.nameError(w, err)
			return
		}
	}
	s.ok(w, map[string]any{"entries": entries, "next_cursor": next})
}

func (s *Server) listHolds(w http.ResponseWriter, r *http.Request) {
	db, ok := s.messages(w)
	if !ok {
		return
	}
	h, err := db.Held()
	if err != nil {
		s.nameError(w, err)
		return
	}
	s.ok(w, h)
}

// releaseConversation is an operator's command: rule W4's guard refuses it
// from an agent's session before anything is read.
func (s *Server) releaseConversation(w http.ResponseWriter, r *http.Request) {
	// The refusal names the address only in its normal form, never the
	// caller's own text.
	tell := "the conversation is held and that they release it in their own terminal with `aimem conversations release`"
	if n, err := msgstore.ParseConversation(r.PathValue("conv")); err == nil {
		addr := msgstore.ConversationAddress(n)
		tell = addr + " is held and that they release it in their own terminal with `aimem conversations release " + addr + "`"
	}
	if !s.operatorOnly(w, r, "releasing a held conversation", tell) {
		return
	}
	db, ok := s.messages(w)
	if !ok {
		return
	}
	h, err := db.Release(r.PathValue("conv"), localOwner())
	if err != nil {
		s.nameError(w, err)
		return
	}
	s.log.Info("conversation released", "conversation", h.Conversation, "bound", h.Bound, "refused", h.Refused)
	s.waits.signal()
	s.ok(w, h)
}

// ServiceSetFields are the fields of a message the service sets and a
// sender never gives. A request that carries one is refused, so none of
// them is ever taken from the sender.
var ServiceSetFields = []string{"from", "id", "seq", "address", "at", "status", "statuses", "recipients", "admitted", "participants", "repeated"}

// messageBodyLimit bounds an agent's request. The facade passes a client's
// arguments through as written, so the bound holds every documented field
// under \u escaping, where a character outside the BMP is 12 bytes and any
// other at most 6: a 6,000-character text 72,000; a 200-character subject
// 2,400; ten refs of 512 bytes 30,720; 32 names of 64 characters in to
// 12,288; the key (128 bytes), reply_by (64), the conversation and the
// claim's name and session a few thousand more. About 123,000 bytes in
// all, so 256 KiB leaves twice that.
const messageBodyLimit = 256 << 10

// decodeAgent reads an agent's request: the name and session it acts as,
// and the request itself into v. A field in reserved is refused by name.
func decodeAgent(w http.ResponseWriter, r *http.Request, v any, reserved []string) (name, session string, err error) {
	as, err := decodeCall(w, r, v, reserved, "name", "session")
	if err != nil {
		return "", "", err
	}
	n, err := msgstore.ParseAddress(as["name"])
	if err != nil {
		return "", "", err
	}
	return n, as["session"], nil
}

// decodeCall reads an agent's request: the string fields named in as, taken
// out of the body, and the rest into v. A field in reserved is refused by
// name. No refusal repeats a value: a field's name, or its type, only.
func decodeCall(w http.ResponseWriter, r *http.Request, v any, reserved []string, as ...string) (map[string]string, error) {
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, messageBodyLimit))
	if err != nil {
		return nil, &msgstore.Refusal{Kind: "invalid", Reason: "the request body is too large or unreadable"}
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return nil, &msgstore.Refusal{Kind: "invalid", Reason: "the request body is not a JSON object"}
	}
	var set []string
	for k := range fields {
		if slices.Contains(reserved, k) {
			set = append(set, k)
		}
	}
	if len(set) > 0 {
		slices.Sort(set)
		return nil, &msgstore.Refusal{Kind: "invalid", Reason: "the service sets " + strings.Join(set, ", ") + "; a sender never gives it"}
	}
	out := make(map[string]string, len(as))
	for _, k := range as {
		var val string
		json.Unmarshal(fields[k], &val)
		out[k] = val
		delete(fields, k)
	}
	rest, _ := json.Marshal(fields)
	dec := json.NewDecoder(bytes.NewReader(rest))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		// The decoder's errors for this request, by what they repeat of it:
		// an unknown field's name whole, which the refusals' rule quotes; a
		// wrong type, whose message holds a number's literal whole when the
		// field is an integer, so the refusal names only the field and its
		// type. Its syntax and end-of-input errors cannot occur: the request
		// is re-encoded above from an object already parsed, and no field of
		// the two requests decodes itself.
		msg := err.Error()
		var wrongType *json.UnmarshalTypeError
		if errors.As(err, &wrongType) {
			msg = fmt.Sprintf("the value of %s is not of type %s", wrongType.Field, wrongType.Type)
		} else if f, ok := strings.CutPrefix(msg, "json: unknown field "); ok {
			if name, uerr := strconv.Unquote(f); uerr == nil {
				f = name
			}
			msg = "json: unknown field " + msgstore.Quote(f)
		}
		return nil, &msgstore.Refusal{Kind: "invalid", Reason: "the request is not valid: " + msg}
	}
	return out, nil
}

func (s *Server) listConversations(w http.ResponseWriter, r *http.Request) {
	db, ok := s.messages(w)
	if !ok {
		return
	}
	cs, err := db.Conversations()
	if err != nil {
		s.nameError(w, err)
		return
	}
	if cs == nil {
		cs = []msgstore.Conversation{}
	}
	s.ok(w, map[string]any{"conversations": cs})
}

func (s *Server) showConversation(w http.ResponseWriter, r *http.Request) {
	db, ok := s.messages(w)
	if !ok {
		return
	}
	c, err := db.ShowConversation(r.PathValue("conv"))
	if err != nil {
		s.nameError(w, err)
		return
	}
	s.ok(w, c)
}

func (s *Server) addParticipant(w http.ResponseWriter, r *http.Request) {
	db, ok := s.messages(w)
	if !ok {
		return
	}
	var req struct {
		Name    string `json:"name"`
		History bool   `json:"history"`
	}
	if err := decodeName(w, r, &req); err != nil {
		s.nameError(w, err)
		return
	}
	c, err := db.Admit(r.PathValue("conv"), req.Name, req.History)
	if err != nil {
		s.nameError(w, err)
		return
	}
	s.log.Info("participant added", "conversation", c.Address, "name", req.Name, "history", req.History)
	s.waits.signal()
	s.ok(w, c)
}

func (s *Server) removeParticipant(w http.ResponseWriter, r *http.Request) {
	db, ok := s.messages(w)
	if !ok {
		return
	}
	c, err := db.Remove(r.PathValue("conv"), r.PathValue("name"))
	if err != nil {
		s.nameError(w, err)
		return
	}
	s.log.Info("participant removed", "conversation", c.Address, "name", r.PathValue("name"))
	s.ok(w, c)
}

// sendMessage stores an agent's message. The log names the message and its
// sender, never its text.
func (s *Server) sendMessage(w http.ResponseWriter, r *http.Request) {
	db, ok := s.messages(w)
	if !ok {
		return
	}
	var req msgstore.SendRequest
	name, session, err := decodeAgent(w, r, &req, ServiceSetFields)
	if err != nil {
		s.nameError(w, err)
		return
	}
	m, err := db.Send(name, session, req)
	if err != nil {
		s.refused.Note(name, "send", err)
		s.nameError(w, err)
		return
	}
	if !m.Repeated {
		s.log.Info("message sent", "message", m.Address, "from", m.From, "recipients", len(m.Recipients), "undeliverable", len(m.Undeliverable()))
	}
	s.refused.EndOf(name, session)
	s.waits.signal()
	s.ok(w, m)
}

func (s *Server) deliverMessages(w http.ResponseWriter, r *http.Request) {
	db, ok := s.messages(w)
	if !ok {
		return
	}
	var req msgstore.DeliverRequest
	name, session, err := decodeAgent(w, r, &req, nil)
	if err == nil {
		err = validMark("mark", req.Mark)
	}
	if err != nil {
		s.nameError(w, err)
		return
	}
	// A prompt's running is marked before its delivery, so a wake check
	// that starts once this request has reached the service reads it. A
	// delivery the store refuses for the session takes back a mark it set
	// (the session's wait is refused too); one that fails or comes too late
	// keeps it, since the turn began at the prompt whatever the delivery did.
	wasRunning := s.turns.running(name, session)
	if req.Mark == msgstore.MarkRunning {
		s.turns.set(name, session, msgstore.MarkRunning)
	}
	call, told := s.refused.Get(name)
	if told = told && call.Holder == session; told {
		req.Keep = call.Line(msgstore.Address(name))
	}
	// The request's context ends when the hook's process does.
	req.Gone = func() bool { return r.Context().Err() != nil }
	d, err := db.Deliver(name, session, req)
	if err != nil {
		var ref *msgstore.Refusal
		if req.Mark == msgstore.MarkRunning && !wasRunning && errors.As(err, &ref) {
			s.turns.set(name, session, msgstore.MarkIdle)
		}
		s.nameError(w, err)
		return
	}
	if told && !req.Gone() {
		s.refused.Tell(&d, name, session, req)
	}
	// A stop that refused the turn's end sets nothing: the turn goes on,
	// and the end of its continuation reaches the service only as the
	// idle of the waiter armed there.
	if !(req.Point == msgstore.PointStop && d.Refuse && d.Text != "") {
		s.turns.set(name, session, req.Mark)
	}
	s.ok(w, d)
}

func (s *Server) findMessages(w http.ResponseWriter, r *http.Request) {
	db, ok := s.messages(w)
	if !ok {
		return
	}
	var req msgstore.FindRequest
	name, session, err := decodeAgent(w, r, &req, nil)
	if err != nil {
		s.nameError(w, err)
		return
	}
	th, err := db.Find(name, session, req)
	if err != nil {
		s.refused.Note(name, "find", err)
		s.nameError(w, err)
		return
	}
	s.refused.EndOf(name, session)
	if th.Messages == nil {
		th.Messages = []msgstore.Message{}
	}
	s.ok(w, th)
}
