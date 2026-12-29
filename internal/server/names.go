package server

// The local registry of names for messages between agents
// (docs/DESIGN-agent-messaging.md, section 4.1). These routes are served on
// the local socket only: they are not in Routes(), so the hub's TCP
// listener, its OpenAPI document and its ordinary-token gate never see
// them. The socket's caller is the machine's OS user, the operator of the
// local registry; an operator's command that rule W4 guards is refused when
// that caller is an agent's session (caller.go).

import (
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"os/user"
	"strconv"

	"aimem/internal/msgstore"
	"aimem/internal/procid"
)

// localRoutes are the routes of the socket listener alone.
func (s *Server) localRoutes() []Route {
	routes := []Route{
		{"GET", "/v1/names", s.listNames, false},
		{"POST", "/v1/names", s.registerName, false},
		{"GET", "/v1/names/{name}", s.getName, false},
		{"PUT", "/v1/names/{name}/state", s.setNameState, false},
		{"PUT", "/v1/names/{name}/key", s.reissueNameKey, false},
		{"DELETE", "/v1/names/{name}/key", s.revokeNameKey, false},
		{"POST", "/v1/names/{name}/claim", s.claimName, false},
		{"POST", "/v1/names/{name}/release", s.releaseName, false},
		{"GET", "/v1/names/{name}/holder", s.nameHolder, false},
		{"GET", "/v1/names/{name}/events", s.nameEvents, false},
	}
	routes = append(routes, s.memberRoutes()...)
	routes = append(routes, s.wakeRoutes()...)
	routes = append(routes, s.hubChannelRoutes()...)
	return append(routes, s.conversationRoutes()...)
}

// LocalHandler is the socket listener's surface: the route table and the
// local-only routes.
func (s *Server) LocalHandler() http.Handler {
	mux := http.NewServeMux()
	mux.Handle("/", s.Handler())
	for _, rt := range s.localRoutes() {
		mux.HandleFunc(rt.Method+" "+rt.Pattern, rt.handler)
	}
	return mux
}

// messages opens the messages store once, on first use.
func (s *Server) messages(w http.ResponseWriter) (*msgstore.Store, bool) {
	s.msgMu.Lock()
	defer s.msgMu.Unlock()
	if s.msgClosed {
		s.fail(w, http.StatusServiceUnavailable, errors.New("the service is stopping"))
		return nil, false
	}
	if s.msgDB == nil {
		db, err := msgstore.Open(s.reg.Root())
		if err != nil {
			s.log.Error("open messages store", "err", err)
			s.fail(w, http.StatusInternalServerError, errors.New("the messages store is unavailable"))
			return nil, false
		}
		s.msgDB = db
	}
	return s.msgDB, true
}

func (s *Server) closeMessages() error {
	s.msgMu.Lock()
	defer s.msgMu.Unlock()
	s.msgClosed = true
	if s.msgDB == nil {
		return nil
	}
	return s.msgDB.Close()
}

// nameError answers a refusal with its status and reason, and anything else
// as an internal error whose detail stays in the log.
func (s *Server) nameError(w http.ResponseWriter, err error) {
	if errors.Is(err, msgstore.ErrCallerGone) {
		s.log.Info("a hub call's caller gave up before it was carried out")
		s.fail(w, http.StatusServiceUnavailable, err) // nobody reads it
		return
	}
	var r *msgstore.Refusal
	if !errors.As(err, &r) {
		s.log.Error("names", "err", err)
		s.fail(w, http.StatusInternalServerError, errors.New("the messages store failed"))
		return
	}
	// on_hold comes only from a hub up to 0.29.0, passed on to the session.
	code := map[string]int{
		"on_hold": http.StatusConflict,
		"invalid": http.StatusBadRequest, "not_found": http.StatusNotFound, "exists": http.StatusConflict,
		"key": http.StatusForbidden, "disabled": http.StatusForbidden, "held": http.StatusConflict,
		"not_holder": http.StatusForbidden, "not_admitted": http.StatusForbidden, "undeliverable": http.StatusUnprocessableEntity,
		"bound":     http.StatusTooManyRequests,
		"other_key": http.StatusConflict,
		"unbound":   http.StatusConflict, "busy": http.StatusConflict, "hub_unavailable": http.StatusServiceUnavailable,
		"no_channel": http.StatusBadGateway, "no_directory": http.StatusBadGateway, "credential_refused": http.StatusForbidden, "tls_required": http.StatusForbidden,
		"hub_trust": http.StatusForbidden, "page_required": http.StatusBadRequest,
	}[r.Kind]
	if code == 0 {
		code = http.StatusBadRequest
	}
	s.failCode(w, code, r, r.Kind)
}

func decodeName(w http.ResponseWriter, r *http.Request, v any) error {
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return &msgstore.Refusal{Kind: "invalid", Reason: "the request body is not valid: " + err.Error()}
	}
	return nil
}

func (s *Server) listNames(w http.ResponseWriter, r *http.Request) {
	db, ok := s.messages(w)
	if !ok {
		return
	}
	names, err := db.List()
	if err != nil {
		s.nameError(w, err)
		return
	}
	s.ok(w, map[string]any{"names": names})
}

func (s *Server) getName(w http.ResponseWriter, r *http.Request) {
	db, ok := s.messages(w)
	if !ok {
		return
	}
	n, err := db.Get(r.PathValue("name"))
	if err != nil {
		s.nameError(w, err)
		return
	}
	s.ok(w, n)
}

// localOwner is the OS user the service runs as: the owner of every name in
// the local registry.
func localOwner() string {
	if u, err := user.Current(); err == nil && u.Username != "" {
		return u.Username
	}
	return "unknown"
}

func (s *Server) registerName(w http.ResponseWriter, r *http.Request) {
	db, ok := s.messages(w)
	if !ok {
		return
	}
	var req msgstore.NewName
	if err := decodeName(w, r, &req); err != nil {
		s.nameError(w, err)
		return
	}
	host, _ := os.Hostname()
	n, err := db.Register(req, localOwner(), host)
	if err != nil {
		s.nameError(w, err)
		return
	}
	s.log.Info("name registered", "name", n.Name, "client", n.Client)
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusCreated)
	json.NewEncoder(w).Encode(n)
}

func (s *Server) setNameState(w http.ResponseWriter, r *http.Request) {
	db, ok := s.messages(w)
	if !ok {
		return
	}
	var req struct {
		State string `json:"state"`
	}
	if err := decodeName(w, r, &req); err != nil {
		s.nameError(w, err)
		return
	}
	n, err := db.SetState(r.PathValue("name"), req.State)
	if err != nil {
		s.nameError(w, err)
		return
	}
	if n.State == "disabled" {
		s.holderGone(n.Name) // a disable ends the claim; an enable leaves the holder as it is
	}
	s.log.Info("name state", "name", n.Name, "state", n.State)
	s.waits.signal()
	s.ok(w, n)
}

func (s *Server) reissueNameKey(w http.ResponseWriter, r *http.Request) {
	db, ok := s.messages(w)
	if !ok {
		return
	}
	// replaces is the digest of the key the destination file holds now,
	// "" for no file; an older client omits it. A service older than the
	// field refuses a request that carries it (unknown fields are refused),
	// so a client that sends it never has its check skipped.
	var req struct {
		KeyDigest string  `json:"key_digest"`
		Replaces  *string `json:"replaces"`
	}
	if err := decodeName(w, r, &req); err != nil {
		s.nameError(w, err)
		return
	}
	if req.KeyDigest == "" {
		s.nameError(w, &msgstore.Refusal{Kind: "invalid", Reason: "a reissue needs the new key's digest; DELETE revokes the key"})
		return
	}
	n, err := db.ReissueKey(r.PathValue("name"), req.KeyDigest, req.Replaces)
	if err != nil {
		s.nameError(w, err)
		return
	}
	s.holderGone(n.Name) // a reissue ends the claim
	s.log.Info("name key reissued", "name", n.Name, "key_generation", n.KeyGeneration)
	s.waits.signal()
	s.ok(w, n)
}

func (s *Server) revokeNameKey(w http.ResponseWriter, r *http.Request) {
	db, ok := s.messages(w)
	if !ok {
		return
	}
	n, err := db.SetKey(r.PathValue("name"), "")
	if err != nil {
		s.nameError(w, err)
		return
	}
	s.holderGone(n.Name) // a revoke ends the claim
	s.log.Info("name key revoked", "name", n.Name)
	s.waits.signal()
	s.ok(w, n)
}

// holderGone forgets what the service keeps in memory of a name that nobody
// holds now: its holder's turn, and the refused call it was not told yet.
func (s *Server) holderGone(name string) {
	s.turns.drop(name)
	s.refused.Drop(name)
}

func (s *Server) claimName(w http.ResponseWriter, r *http.Request) {
	db, ok := s.messages(w)
	if !ok {
		return
	}
	var req struct {
		Key      string `json:"key"`
		Session  string `json:"session"`
		TakeOver bool   `json:"take_over"`
		// PID is the claiming session's client process, as its start hook
		// found it; 0 from a person's command.
		PID int64 `json:"pid"`
		// InClient is a prompt's claim: only in the place of a session of
		// the same client process (msgstore.ClaimInClient).
		InClient bool `json:"in_client"`
	}
	if err := decodeName(w, r, &req); err != nil {
		s.nameError(w, err)
		return
	}
	if req.InClient && req.TakeOver {
		s.nameError(w, &msgstore.Refusal{Kind: "invalid", Reason: "in_client goes without take_over"})
		return
	}
	// The service reads the process itself, its start time included; one
	// it cannot read is not recorded, and such a claim is never replaced
	// automatically.
	var proc procid.Process
	if req.PID > 0 {
		if p, st := procid.Lookup(req.PID); st == procid.Alive {
			proc = p
		}
	}
	var n msgstore.Name
	var err error
	if req.InClient {
		n, err = db.ClaimInClient(r.PathValue("name"), req.Key, req.Session, proc)
	} else {
		n, err = db.ClaimAs(r.PathValue("name"), req.Key, req.Session, req.TakeOver, proc)
	}
	if err != nil {
		s.nameError(w, err)
		return
	}
	s.log.Info("name claimed", "name", n.Name, "claim_generation", n.Claim)
	if n.HolderChanged {
		s.turns.drop(n.Name) // a new holder starts with no turn; a repeat claim keeps its own
		s.refused.EndOthers(n.Name, req.Session)
	}
	s.waits.signal()
	s.ok(w, n)
}

// releaseName ends a claim at the end of the session that holds it.
func (s *Server) releaseName(w http.ResponseWriter, r *http.Request) {
	db, ok := s.messages(w)
	if !ok {
		return
	}
	var req struct {
		Key     string `json:"key"`
		Session string `json:"session"`
	}
	if err := decodeName(w, r, &req); err != nil {
		s.nameError(w, err)
		return
	}
	n, err := db.EndClaim(r.PathValue("name"), req.Key, req.Session)
	if err != nil {
		s.nameError(w, err)
		return
	}
	s.turns.drop(n.Name) // the session's end ends its claim and its turn
	s.log.Info("name released", "name", n.Name, "claim_generation", n.Claim)
	s.refused.EndOf(n.Name, req.Session)
	s.waits.signal()
	s.ok(w, n)
}

// nameHolder answers whether the session in the query holds the name. With
// pid and start, the client process an MCP server runs under, it also gives
// the session that holds the name in exactly that process, if one does
// (msgstore.HolderIn): Claude Code changes its session without telling its
// MCP servers. A pid or start it cannot use is as none given.
func (s *Server) nameHolder(w http.ResponseWriter, r *http.Request) {
	db, ok := s.messages(w)
	if !ok {
		return
	}
	name := r.PathValue("name")
	holds, reason, err := db.Holds(name, r.URL.Query().Get("session"))
	if err != nil {
		s.nameError(w, err)
		return
	}
	out := map[string]any{"name": name, "address": msgstore.Address(name), "holds": holds, "reason": reason}
	if pid, err := strconv.ParseInt(r.URL.Query().Get("pid"), 10, 64); err == nil {
		held, err := db.HolderIn(name, procid.Process{PID: pid, Start: r.URL.Query().Get("start")})
		if err != nil {
			s.nameError(w, err)
			return
		}
		out["session"] = held
	}
	s.ok(w, out)
}

func (s *Server) nameEvents(w http.ResponseWriter, r *http.Request) {
	db, ok := s.messages(w)
	if !ok {
		return
	}
	events, err := db.Events(r.PathValue("name"))
	if err != nil {
		s.nameError(w, err)
		return
	}
	s.ok(w, map[string]any{"name": r.PathValue("name"), "events": events})
}
