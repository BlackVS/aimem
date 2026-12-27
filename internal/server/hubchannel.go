package server

// The local routes of the hub channel (docs/MESSAGES.md, "A session on a
// hub name"). They are served on the local socket only, as the local
// names' routes are (names.go): the hooks and the MCP server of this
// machine name the checkout and the session, and the service reads the
// checkout's hub binding, the name's key, the hub's token and the claim's
// handle itself (HubChannel). None of the three is ever in an answer.

import (
	"context"
	"net/http"
	"time"

	"aimem/internal/msgstore"
	"aimem/internal/procid"
)

// HubChannel is the service's client of the hub channel, which cmd/aimem
// gives it (internal/hubchan): this package does not read the configured
// hubs.
type HubChannel interface {
	Point(asker context.Context, ask msgstore.HubPointAsk) msgstore.HubPointAnswer
	Send(checkout, session string, req msgstore.SendRequest) (msgstore.Message, error)
	Find(checkout, session string, req msgstore.FindRequest) (msgstore.Thread, error)
	Directory(checkout, session string) ([]msgstore.DirEntry, error)
	HolderIn(checkout string, proc procid.Process) (string, error)
	BoundName(checkout string) (base, name string, err error)
	Wait(ctx context.Context, ask msgstore.HubWaitAsk) msgstore.HubWaitAnswer
}

// WithHubChannel gives the service its hub channel; without one the
// routes answer that this service has none.
func (s *Server) WithHubChannel(h HubChannel) *Server { s.hub = h; return s }

const hubChannelPrefix = "/v1/hub-channel"

func (s *Server) hubChannelRoutes() []Route {
	return []Route{
		{"POST", hubChannelPrefix + "/points/{point}", s.hubChannelPoint, false},
		{"POST", hubChannelPrefix + "/messages", s.hubChannelSend, false},
		{"POST", hubChannelPrefix + "/messages/find", s.hubChannelFind, false},
		{"POST", hubChannelPrefix + "/directory", s.hubChannelDirectory, false},
		{"POST", hubChannelPrefix + "/holder", s.hubChannelHolder, false},
		{"POST", hubChannelPrefix + "/wait", s.hubChannelWait, false},
		{"POST", hubChannelPrefix + "/wake/on", s.hubWakeOnRoute, false},
		{"POST", hubChannelPrefix + "/wake/off", s.hubWakeOffRoute, false},
		{"PUT", hubChannelPrefix + "/wake/bound", s.hubWakeBoundRoute, false},
		{"GET", hubChannelPrefix + "/wakes", s.listHubWakes, false},
	}
}

// hubPoints are the points a hook asks the hub channel at.
var hubPoints = map[string]bool{msgstore.PointStart: true, msgstore.PointPrompt: true, msgstore.PointStop: true, hubPointEnd: true}

func (s *Server) noHubChannel(w http.ResponseWriter) bool {
	if s.hub == nil {
		s.nameError(w, &msgstore.Refusal{Kind: "not_found", Reason: "this service has no hub channel"})
		return true
	}
	return false
}

// hubChannelPoint is a hook's ask at a point: the delivery's text, whether
// it refuses the end of a turn, and the claim's line. before_runes and
// before_bytes are the size of the hook's text that comes before the
// hub's. Every released hook that asks this route reads all three (the
// route came with them); a hook that read only the line would lose the
// text the service settled for it.
func (s *Server) hubChannelPoint(w http.ResponseWriter, r *http.Request) {
	if s.noHubChannel(w) {
		return
	}
	point := r.PathValue("point")
	if !hubPoints[point] {
		s.nameError(w, &msgstore.Refusal{Kind: "invalid", Reason: "no such point"})
		return
	}
	var req struct {
		Checkout string `json:"checkout"`
		Session  string `json:"session"`
		PID      int64  `json:"pid"`
		Deadline string `json:"deadline"`
		Turn     string `json:"turn"`
		Runes    int    `json:"before_runes"`
		Bytes    int    `json:"before_bytes"`
		// ClaimOnly is given at a start only, by a hook whose session has a
		// waiter: the woken turn or the first prompt fetches the messages.
		ClaimOnly bool `json:"claim_only"`
	}
	if err := decodeName(w, r, &req); err != nil {
		s.nameError(w, err)
		return
	}
	var deadline time.Time
	if req.Deadline != "" {
		d, err := time.Parse(time.RFC3339Nano, req.Deadline)
		if err != nil {
			s.nameError(w, &msgstore.Refusal{Kind: "invalid", Reason: "deadline is not an RFC 3339 time"})
			return
		}
		deadline = d
	}
	switch {
	case req.Turn != "" && req.Turn != msgstore.TurnPrompt && req.Turn != msgstore.TurnContext:
		s.nameError(w, &msgstore.Refusal{Kind: "invalid", Reason: "turn is prompt or context"})
		return
	case req.ClaimOnly && point != msgstore.PointStart:
		s.nameError(w, &msgstore.Refusal{Kind: "invalid", Reason: "claim_only goes with a start"})
		return
	case req.Runes < 0 || req.Bytes < 0 || req.Runes > msgstore.DeliveryLimit*4 || req.Bytes > msgstore.DeliveryLimit*4:
		s.nameError(w, &msgstore.Refusal{Kind: "invalid", Reason: "before_runes and before_bytes are the size of a hook's text"})
		return
	}
	ask := msgstore.HubPointAsk{Checkout: req.Checkout, Session: req.Session, PID: req.PID, Point: point,
		Turn: req.Turn, BeforeRunes: req.Runes, BeforeBytes: req.Bytes, ClaimOnly: req.ClaimOnly, Deadline: deadline}
	ended := s.hubPointMarks(ask)
	a := s.hub.Point(r.Context(), ask)
	ended(a)
	s.ok(w, a)
}

// hubChannelCall reads a tool call's body into v: the checkout and the
// session, and the tool's own fields, none unknown and none of reserved,
// as the local routes read theirs (a send's fields the service sets; none
// for a find, whose filters include status).
func hubChannelCall(w http.ResponseWriter, r *http.Request, v any, reserved []string) (string, string, error) {
	f, err := decodeCall(w, r, v, reserved, "checkout", "session")
	if err != nil {
		return "", "", err
	}
	return f["checkout"], f["session"], nil
}

func (s *Server) hubChannelSend(w http.ResponseWriter, r *http.Request) {
	if s.noHubChannel(w) {
		return
	}
	var req msgstore.SendRequest
	checkout, session, err := hubChannelCall(w, r, &req, ServiceSetFields)
	if err != nil {
		s.nameError(w, err)
		return
	}
	if err := req.ThroughHub(); err != nil {
		s.nameError(w, err)
		return
	}
	m, err := s.hub.Send(checkout, session, req)
	if err != nil {
		s.nameError(w, err)
		return
	}
	s.ok(w, m)
}

func (s *Server) hubChannelFind(w http.ResponseWriter, r *http.Request) {
	if s.noHubChannel(w) {
		return
	}
	var req msgstore.FindRequest
	checkout, session, err := hubChannelCall(w, r, &req, nil)
	if err != nil {
		s.nameError(w, err)
		return
	}
	th, err := s.hub.Find(checkout, session, req)
	if err != nil {
		s.nameError(w, err)
		return
	}
	s.ok(w, th)
}

// hubChannelDirectory is a session's directory through the hub: the names
// its hub name may write to.
func (s *Server) hubChannelDirectory(w http.ResponseWriter, r *http.Request) {
	if s.noHubChannel(w) {
		return
	}
	var req struct{}
	checkout, session, err := hubChannelCall(w, r, &req, nil)
	if err != nil {
		s.nameError(w, err)
		return
	}
	d, err := s.hub.Directory(checkout, session)
	if err != nil {
		s.nameError(w, err)
		return
	}
	s.ok(w, map[string]any{"names": d})
}

// hubChannelHolder gives the session that holds the checkout's hub name in
// exactly the client process of the request, "" when none does: nameHolder's
// answer for a hub name.
func (s *Server) hubChannelHolder(w http.ResponseWriter, r *http.Request) {
	if s.noHubChannel(w) {
		return
	}
	var req struct {
		Checkout string `json:"checkout"`
		PID      int64  `json:"pid"`
		Start    string `json:"start"`
	}
	if err := decodeName(w, r, &req); err != nil {
		s.nameError(w, err)
		return
	}
	held, err := s.hub.HolderIn(req.Checkout, procid.Process{PID: req.PID, Start: req.Start})
	if err != nil {
		s.nameError(w, err)
		return
	}
	s.ok(w, map[string]any{"session": held})
}
