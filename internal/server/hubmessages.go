package server

// The hub's conversations (docs/DESIGN-agent-messaging.md, sections 4, 6
// and 10, part H2). A session that holds a hub name sends, fetches and
// finds through the hub with its owner's token, its session and its
// claim's handle; the hub's administrator lists the conversations and the
// holds, admits and removes a name and releases a held conversation. The
// store is messages/hub.db, with the rules of the local service's store:
// none is implemented here a second time.
//
// Every route passes the hub names' gate (hubNames): TLS first, then the
// credential, before the body is read and before the store is opened. The
// store opens with create false, so a hub with no hub name has no hub.db,
// creates none, and answers as for a name or a conversation that is not
// there. No log line holds a message's text or a handle.

import (
	"errors"
	"net/http"

	"aimem/internal/msgstore"
)

const (
	hubMessagesPrefix      = "/v1/hub/messages"
	hubConversationsPrefix = "/v1/hub/conversations"
	hubHoldsPath           = "/v1/hub/holds"
	hubBoundsPath          = "/v1/hub/bounds"
)

// hubMessageRoutes are the hub's conversation routes. Every one is in
// ordinaryRoutes: the handler decides each credential itself.
func (s *Server) hubMessageRoutes() []Route {
	return []Route{
		{"POST", hubMessagesPrefix, s.hubNames(s.hubSendMessage), false},
		{"POST", hubMessagesPrefix + "/deliver", s.hubNames(s.hubDeliverMessages), false},
		{"POST", hubMessagesPrefix + "/find", s.hubNames(s.hubFindMessages), false},
		{"POST", hubMessagesPrefix + "/wait", s.hubNames(s.hubWaitMessages), false},
		{"GET", hubConversationsPrefix, s.hubNames(s.hubListConversations), false},
		{"GET", hubConversationsPrefix + "/{conv}", s.hubNames(s.hubShowConversation), false},
		{"POST", hubConversationsPrefix + "/{conv}/participants", s.hubNames(s.hubAddParticipant), false},
		{"DELETE", hubConversationsPrefix + "/{conv}/participants/{name}", s.hubNames(s.hubRemoveParticipant), false},
		{"GET", hubHoldsPath, s.hubNames(s.hubListHolds), false},
		{"GET", hubBoundsPath, s.hubNames(s.hubListBounds), false},
		{"PUT", hubBoundsPath + "/{kind}/{window}", s.hubNames(s.hubSetBound), false},
		{"GET", hubBoundsPath + "/record", s.hubNames(s.hubBoundRecord), false},
		{"POST", hubConversationsPrefix + "/{conv}/release", s.hubNames(s.hubReleaseConversation), false},
	}
}

// hubMessageOrdinaryRoutes is the patterns of hubMessageRoutes, for the
// ordinary-token gate.
var hubMessageOrdinaryRoutes = map[string]bool{
	"POST " + hubMessagesPrefix:                                        true,
	"POST " + hubMessagesPrefix + "/deliver":                           true,
	"POST " + hubMessagesPrefix + "/find":                              true,
	"POST " + hubMessagesPrefix + "/wait":                              true,
	"GET " + hubConversationsPrefix:                                    true,
	"GET " + hubConversationsPrefix + "/{conv}":                        true,
	"POST " + hubConversationsPrefix + "/{conv}/participants":          true,
	"DELETE " + hubConversationsPrefix + "/{conv}/participants/{name}": true,
	"GET " + hubHoldsPath:                                              true,
	"GET " + hubBoundsPath:                                             true,
	"PUT " + hubBoundsPath + "/{kind}/{window}":                        true,
	"GET " + hubBoundsPath + "/record":                                 true,
	"POST " + hubConversationsPrefix + "/{conv}/release":               true,
}

// hubAgentOnly refuses the administrator a session's route, before the
// body is read: the administrator holds no name.
func (s *Server) hubAgentOnly(w http.ResponseWriter, by msgstore.HubActor) bool {
	if !by.Admin {
		return true
	}
	s.failCode(w, http.StatusForbidden, errors.New("the hub's administrator is not a session: a hub name sends, fetches and finds with its owner's token, its session and its claim's handle"), "owner_only")
	return false
}

// hubConversationsAdminOnly refuses a user's token the administrator's
// routes, before the body is read and before any lookup, so the token
// learns nothing of a conversation.
func (s *Server) hubConversationsAdminOnly(w http.ResponseWriter, by msgstore.HubActor) bool {
	if by.Admin {
		return true
	}
	s.failCode(w, http.StatusForbidden, errors.New("only the hub's administrator lists hub conversations and their holds, admits and removes a name, releases a held conversation, and reads and sets the rate bounds and reads their record"), "admin_only")
	return false
}

// hubAgent reads a session's request on the hub: the hub name it acts as,
// with the string fields named in as (session, handle, fetch_key), and the
// request itself into v.
func hubAgent(w http.ResponseWriter, r *http.Request, v any, reserved []string, as ...string) (string, map[string]string, error) {
	f, err := decodeCall(w, r, v, reserved, append([]string{"name"}, as...)...)
	if err != nil {
		return "", nil, err
	}
	name, err := msgstore.HubReg.ParseName(f["name"])
	if err != nil {
		return "", nil, err
	}
	return name, f, nil
}

// unknownHubConversation answers a conversation on a root without the
// store: the same answer as the store's for one that does not exist.
func (s *Server) unknownHubConversation(w http.ResponseWriter, addr string) {
	num, err := msgstore.HubReg.ParseConv(addr)
	if err != nil {
		s.nameError(w, err)
		return
	}
	s.nameError(w, &msgstore.Refusal{Kind: "not_found", Reason: "no conversation " + msgstore.HubReg.Conv(num)})
}

// hubSendMessage stores a message from a hub name. The log names the
// message and its sender, never its text.
func (s *Server) hubSendMessage(w http.ResponseWriter, r *http.Request, by msgstore.HubActor) {
	if !s.hubAgentOnly(w, by) {
		return
	}
	var req msgstore.SendRequest
	name, f, err := hubAgent(w, r, &req, ServiceSetFields, "session", "handle")
	if err != nil {
		s.nameError(w, err)
		return
	}
	db, ok := s.hubNameStore(w, false)
	if !ok {
		return
	}
	if db == nil {
		s.unknownHubName(w, name)
		return
	}
	m, err := db.HubSend(name, f["session"], f["handle"], by, req)
	if err != nil {
		s.nameError(w, err)
		return
	}
	s.waits.signal()
	if !m.Repeated {
		s.log.Info("hub message sent", "message", m.Address, "from", m.From, "recipients", len(m.Recipients), "undeliverable", len(m.Undeliverable()))
	}
	s.ok(w, m)
}

// hubDeliverMessages is a hub name's fetch at a point, under its fetch key.
func (s *Server) hubDeliverMessages(w http.ResponseWriter, r *http.Request, by msgstore.HubActor) {
	if !s.hubAgentOnly(w, by) {
		return
	}
	var req msgstore.DeliverRequest
	name, f, err := hubAgent(w, r, &req, nil, "session", "handle", "fetch_key")
	if err != nil {
		s.nameError(w, err)
		return
	}
	db, ok := s.hubNameStore(w, false)
	if !ok {
		return
	}
	if db == nil {
		s.unknownHubName(w, name)
		return
	}
	d, err := db.HubDeliver(name, f["session"], f["handle"], by, req, f["fetch_key"])
	if err != nil {
		s.nameError(w, err)
		return
	}
	s.ok(w, d)
}

func (s *Server) hubFindMessages(w http.ResponseWriter, r *http.Request, by msgstore.HubActor) {
	if !s.hubAgentOnly(w, by) {
		return
	}
	var req msgstore.FindRequest
	name, f, err := hubAgent(w, r, &req, nil, "session", "handle")
	if err != nil {
		s.nameError(w, err)
		return
	}
	db, ok := s.hubNameStore(w, false)
	if !ok {
		return
	}
	if db == nil {
		s.unknownHubName(w, name)
		return
	}
	th, err := db.HubFind(name, f["session"], f["handle"], by, req)
	if err != nil {
		s.nameError(w, err)
		return
	}
	if th.Messages == nil {
		th.Messages = []msgstore.Message{}
	}
	s.ok(w, th)
}

func (s *Server) hubListConversations(w http.ResponseWriter, r *http.Request, by msgstore.HubActor) {
	if !s.hubConversationsAdminOnly(w, by) {
		return
	}
	db, ok := s.hubNameStore(w, false)
	if !ok {
		return
	}
	cs := []msgstore.Conversation{}
	if db != nil {
		got, err := db.Conversations()
		if err != nil {
			s.nameError(w, err)
			return
		}
		if got != nil {
			cs = got
		}
	}
	s.ok(w, map[string]any{"conversations": cs})
}

func (s *Server) hubShowConversation(w http.ResponseWriter, r *http.Request, by msgstore.HubActor) {
	if !s.hubConversationsAdminOnly(w, by) {
		return
	}
	db, ok := s.hubNameStore(w, false)
	if !ok {
		return
	}
	if db == nil {
		s.unknownHubConversation(w, r.PathValue("conv"))
		return
	}
	c, err := db.ShowConversation(r.PathValue("conv"))
	if err != nil {
		s.nameError(w, err)
		return
	}
	s.ok(w, c)
}

func (s *Server) hubAddParticipant(w http.ResponseWriter, r *http.Request, by msgstore.HubActor) {
	if !s.hubConversationsAdminOnly(w, by) {
		return
	}
	var req struct {
		Name    string `json:"name"`
		History bool   `json:"history"`
	}
	if err := decodeHubName(w, r, &req); err != nil {
		s.nameError(w, err)
		return
	}
	db, ok := s.hubNameStore(w, false)
	if !ok {
		return
	}
	if db == nil {
		s.unknownHubConversation(w, r.PathValue("conv"))
		return
	}
	c, err := db.HubAdmit(r.PathValue("conv"), req.Name, req.History, by)
	if err != nil {
		s.nameError(w, err)
		return
	}
	s.waits.signal()
	s.log.Info("hub participant added", "conversation", c.Address, "history", req.History)
	s.ok(w, c)
}

func (s *Server) hubRemoveParticipant(w http.ResponseWriter, r *http.Request, by msgstore.HubActor) {
	if !s.hubConversationsAdminOnly(w, by) {
		return
	}
	db, ok := s.hubNameStore(w, false)
	if !ok {
		return
	}
	if db == nil {
		s.unknownHubConversation(w, r.PathValue("conv"))
		return
	}
	c, err := db.HubRemove(r.PathValue("conv"), r.PathValue("name"), by)
	if err != nil {
		s.nameError(w, err)
		return
	}
	s.waits.signal()
	s.log.Info("hub participant removed", "conversation", c.Address)
	s.ok(w, c)
}

func (s *Server) hubListHolds(w http.ResponseWriter, r *http.Request, by msgstore.HubActor) {
	if !s.hubConversationsAdminOnly(w, by) {
		return
	}
	db, ok := s.hubNameStore(w, false)
	if !ok {
		return
	}
	h := []msgstore.Hold{}
	if db != nil {
		var err error
		if h, err = db.Held(); err != nil {
			s.nameError(w, err)
			return
		}
	}
	s.ok(w, h)
}

// hubListBounds is the hub's rates in force. A hub without the store of hub
// names has the start values, and creates no store to say so.
func (s *Server) hubListBounds(w http.ResponseWriter, r *http.Request, by msgstore.HubActor) {
	if !s.hubConversationsAdminOnly(w, by) {
		return
	}
	db, ok := s.hubNameStore(w, false)
	if !ok {
		return
	}
	b := msgstore.StartRates()
	if db != nil {
		var err error
		if b, err = db.Rates(); err != nil {
			s.nameError(w, err)
			return
		}
	}
	s.ok(w, b)
}

// hubSetBound sets one of the hub's rates. It creates the store when there
// is none, so a rate can be set before the first hub name is registered.
func (s *Server) hubSetBound(w http.ResponseWriter, r *http.Request, by msgstore.HubActor) {
	if !s.hubConversationsAdminOnly(w, by) {
		return
	}
	limit, err := rateBody(w, r)
	if err == nil {
		_, err = msgstore.ParseBound(r.PathValue("kind"), r.PathValue("window"))
	}
	if err != nil {
		s.nameError(w, err)
		return
	}
	db, ok := s.hubNameStore(w, true)
	if !ok {
		return
	}
	c, err := db.HubSetRate(r.PathValue("kind"), r.PathValue("window"), limit, by)
	s.answerRate(w, c, err)
}

func (s *Server) hubBoundRecord(w http.ResponseWriter, r *http.Request, by msgstore.HubActor) {
	if !s.hubConversationsAdminOnly(w, by) {
		return
	}
	page, err := recordPage(r)
	if err != nil {
		s.nameError(w, err)
		return
	}
	db, ok := s.hubNameStore(w, false)
	if !ok {
		return
	}
	s.answerRecord(w, db, page)
}

// hubReleaseConversation ends one hold, named by its number in the body,
// so the same request again after a lost answer never ends a newer hold.
func (s *Server) hubReleaseConversation(w http.ResponseWriter, r *http.Request, by msgstore.HubActor) {
	if !s.hubConversationsAdminOnly(w, by) {
		return
	}
	var req struct {
		Hold int64 `json:"hold"`
	}
	if err := decodeHubName(w, r, &req); err != nil {
		s.nameError(w, err)
		return
	}
	db, ok := s.hubNameStore(w, false)
	if !ok {
		return
	}
	if db == nil {
		s.unknownHubConversation(w, r.PathValue("conv"))
		return
	}
	h, err := db.HubReleaseHold(r.PathValue("conv"), req.Hold, by)
	if err != nil {
		s.nameError(w, err)
		return
	}
	s.log.Info("hub conversation released", "conversation", h.Conversation, "bound", h.Bound, "refused", h.Refused)
	s.ok(w, h)
}
