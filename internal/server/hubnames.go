package server

// The hub's registry of hub names (docs/DESIGN-agent-messaging.md, sections
// 4 and 6): part H1 of the hub channel. A hub name is owned by a hub user.
// The hub's administrator registers, disables and enables it; the owner's
// ordinary token sets its key (only the key's digest reaches the hub) and
// claims and releases it for a session with the key. Any credential's
// token or the administrator revokes the key.
//
// These routes answer only over TLS terminated by the hub: every handler
// checks it before the body is read and before the store is opened, so the
// unix socket and a plain listener never serve them. The store is
// messages/hub.db, opened at the first request that needs it.

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"

	"aimem/internal/access"
	"aimem/internal/msgstore"
)

// hubNamesPrefix is the path of every hub names route.
const hubNamesPrefix = "/v1/hub/names"

// hubNameRoutes are the hub names routes. Every one is in ordinaryRoutes:
// the handler decides each credential itself (hubActor).
func (s *Server) hubNameRoutes() []Route {
	return []Route{
		{"GET", hubNamesPrefix, s.hubNames(s.listHubNames), false},
		{"POST", hubNamesPrefix, s.hubNames(s.registerHubName), false},
		{"GET", hubNamesPrefix + "/{name}", s.hubNames(s.getHubName), false},
		{"GET", hubNamesPrefix + "/{name}/events", s.hubNames(s.hubNameEvents), false},
		{"PUT", hubNamesPrefix + "/{name}/state", s.hubNames(s.setHubNameState), false},
		{"PUT", hubNamesPrefix + "/{name}/key", s.hubNames(s.setHubNameKey), false},
		{"DELETE", hubNamesPrefix + "/{name}/key", s.hubNames(s.revokeHubNameKey), false},
		{"POST", hubNamesPrefix + "/{name}/claim", s.hubNames(s.claimHubName), false},
		{"POST", hubNamesPrefix + "/{name}/release", s.hubNames(s.releaseHubName), false},
	}
}

// hubNameOrdinaryRoutes is the patterns of hubNameRoutes, for the
// ordinary-token gate.
var hubNameOrdinaryRoutes = map[string]bool{
	"GET " + hubNamesPrefix:                      true,
	"POST " + hubNamesPrefix:                     true,
	"GET " + hubNamesPrefix + "/{name}":          true,
	"GET " + hubNamesPrefix + "/{name}/events":   true,
	"PUT " + hubNamesPrefix + "/{name}/state":    true,
	"PUT " + hubNamesPrefix + "/{name}/key":      true,
	"DELETE " + hubNamesPrefix + "/{name}/key":   true,
	"POST " + hubNamesPrefix + "/{name}/claim":   true,
	"POST " + hubNamesPrefix + "/{name}/release": true,
}

type hubNameHandler func(w http.ResponseWriter, r *http.Request, by msgstore.HubActor)

// hubNames is the gate every hub names route passes: TLS first, then the
// credential. The administrator's credential and an individual user's
// token (scope user, no project) are accepted; every other credential is
// refused with one answer, before the body is read and before the store
// is opened.
func (s *Server) hubNames(next hubNameHandler) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !identityTLS(r) {
			s.identityRefuse(w, "tls_required")
			return
		}
		by, ok := hubActor(r)
		if !ok {
			s.failCode(w, http.StatusForbidden, errors.New("this credential is not accepted for hub names: use the hub administrator's credential, or a hub user's own token with the user scope"), "credential_refused")
			return
		}
		// The request's context ends when the caller closes the connection or
		// drops the request.
		by.Gone = func() bool { return r.Context().Err() != nil }
		next(w, r, by)
	}
}

// hubActor is the request's credential as a hub names actor, or false for
// one the routes refuse: no identity (the unix socket), a legacy writer
// token, a read-only or project-scoped user token, a peer credential.
func hubActor(r *http.Request) (msgstore.HubActor, bool) {
	id, ok := IdentityFrom(r.Context())
	switch {
	case !ok:
		return msgstore.HubActor{}, false
	case id.Role == "admin":
		return msgstore.HubActor{Admin: true, Label: id.Name}, true
	case id.Role == "user" && id.Scope == access.ScopeUser && id.Project == "" && id.UserID != "" && id.TokenID != "":
		return msgstore.HubActor{UserID: id.UserID, TokenID: id.TokenID}, true
	}
	return msgstore.HubActor{}, false
}

// hubNameStore opens the store of hub names once. With create false, a
// root without the file answers nil and creates nothing: there is no hub
// name to read or to change.
func (s *Server) hubNameStore(w http.ResponseWriter, create bool) (*msgstore.Store, bool) {
	s.hubMu.Lock()
	defer s.hubMu.Unlock()
	if s.hubClosed {
		s.fail(w, http.StatusServiceUnavailable, errors.New("the service is stopping"))
		return nil, false
	}
	if s.hubDB == nil {
		if !create {
			if _, err := os.Lstat(msgstore.HubPath(s.reg.Root())); errors.Is(err, os.ErrNotExist) {
				return nil, true
			}
		}
		db, err := msgstore.OpenHub(s.reg.Root())
		if err != nil {
			s.log.Error("open hub names store", "err", err)
			s.fail(w, http.StatusInternalServerError, errors.New("the hub names store is unavailable"))
			return nil, false
		}
		s.hubDB = db
	}
	return s.hubDB, true
}

func (s *Server) closeHubNames() error {
	s.hubMu.Lock()
	defer s.hubMu.Unlock()
	s.hubClosed = true
	if s.hubDB == nil {
		return nil
	}
	return s.hubDB.Close()
}

// errHubBody is the one answer for a body that does not decode: the
// decoder's own text can repeat a byte of a value, a key's included.
var errHubBody = &msgstore.Refusal{Kind: "invalid", Reason: "the request body is not a JSON object of this route's fields"}

func decodeHubName(w http.ResponseWriter, r *http.Request, v any) error {
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return errHubBody
	}
	// After the object only white space and the end of the body pass: More
	// is false on a closing bracket, so a second value is read instead.
	if err := dec.Decode(new(json.RawMessage)); err != io.EOF {
		return errHubBody
	}
	return nil
}

// unknownHubName answers a name the caller may not see, or that a root
// without the store cannot hold: the same answer as the store's.
func (s *Server) unknownHubName(w http.ResponseWriter, name string) {
	if err := msgstore.HubReg.ValidName(name); err != nil {
		s.nameError(w, err)
		return
	}
	s.nameError(w, &msgstore.Refusal{Kind: "not_found", Reason: "no hub name " + name + " is registered for you"})
}

func (s *Server) adminOnlyHubName(w http.ResponseWriter, by msgstore.HubActor) bool {
	if by.Admin {
		return true
	}
	s.failCode(w, http.StatusForbidden, errors.New("only the hub's administrator registers, disables and enables a hub name"), "admin_only")
	return false
}

func (s *Server) sessionOnlyHubName(w http.ResponseWriter, by msgstore.HubActor) bool {
	if !by.Admin {
		return true
	}
	s.failCode(w, http.StatusForbidden, errors.New("the hub's administrator is not a session: a name is claimed and released with its owner's token"), "owner_only")
	return false
}

// hubPage reads the page a request asks for, limit and the cursor named
// cursor. Every value has one spelling, and a parameter that is not the
// route's is refused: a misspelled cursor would give the first page again.
func hubPage(r *http.Request, cursor string) (msgstore.HubPage, error) {
	invalid := func(reason string) (msgstore.HubPage, error) {
		return msgstore.HubPage{}, &msgstore.Refusal{Kind: "invalid", Reason: reason}
	}
	var page msgstore.HubPage
	q, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		return invalid("the query cannot be read")
	}
	for k, v := range q {
		if k != "limit" && k != cursor {
			return invalid("the parameters of this route are limit and " + cursor)
		}
		if len(v) != 1 {
			return invalid(k + " is given once")
		}
	}
	if v, ok := q["limit"]; ok {
		n, ok := msgstore.PositiveNumber(v[0])
		if !ok || n > msgstore.HubPageRows {
			return invalid(fmt.Sprintf("limit is a number from 1 to %d", msgstore.HubPageRows))
		}
		page.Rows = int(n)
	}
	v, ok := q[cursor]
	switch {
	case !ok:
		return page, nil
	case page.Rows == 0:
		return invalid(cursor + " needs limit")
	case cursor == "after":
		page.After = v[0]
		return page, msgstore.ValidHubAfter(v[0])
	}
	if page.Before, ok = msgstore.PositiveNumber(v[0]); !ok {
		return invalid(cursor + " is the next_cursor of an earlier page")
	}
	return page, nil
}

// hubAnswer sends a page, or a whole answer when it is within the bound:
// the store counts the rows, and what the server adds to them counts too.
func (s *Server) hubAnswer(w http.ResponseWriter, page msgstore.HubPage, v map[string]any, next any) {
	if page.Rows > 0 {
		v["next_cursor"] = next
	} else if raw, err := json.Marshal(v); err != nil || len(raw)+1 > msgstore.HubAnswerBytes {
		s.nameError(w, msgstore.ErrHubTooLarge)
		return
	}
	s.ok(w, v)
}

func (s *Server) listHubNames(w http.ResponseWriter, r *http.Request, by msgstore.HubActor) {
	page, err := hubPage(r, "after")
	if err != nil {
		s.nameError(w, err)
		return
	}
	db, ok := s.hubNameStore(w, false)
	if !ok {
		return
	}
	names, next := []msgstore.Name{}, ""
	if db != nil {
		if names, next, err = db.HubList(by, page); err != nil {
			s.nameError(w, err)
			return
		}
	}
	s.teamNamesShown(names)
	s.hubAnswer(w, page, map[string]any{"names": names}, next)
}

func (s *Server) getHubName(w http.ResponseWriter, r *http.Request, by msgstore.HubActor) {
	db, ok := s.hubNameStore(w, false)
	if !ok {
		return
	}
	if db == nil {
		s.unknownHubName(w, r.PathValue("name"))
		return
	}
	n, err := db.HubGet(r.PathValue("name"), by)
	if err != nil {
		s.nameError(w, err)
		return
	}
	one := []msgstore.Name{n}
	s.teamNamesShown(one)
	s.ok(w, one[0])
}

// teamNamesShown sets the team of each name of team origin to its team's
// name as the profile holds it now, so a renamed team shows its new name
// beside the name formed from the old one. A profile that cannot be read
// leaves the team empty; a retired origin has none.
func (s *Server) teamNamesShown(names []msgstore.Name) {
	var db *access.Store
	for i, n := range names {
		if n.Origin != msgstore.OriginTeam {
			continue
		}
		if db == nil {
			var err error
			if db, err = s.openAccess(false); err != nil {
				s.log.Error("team names in the directory", "err", err)
				return
			}
		}
		if p, err := db.TeamProfileByKey(n.OriginService, n.OriginTeam); err == nil {
			names[i].Team = p.TeamName
		}
	}
}

func (s *Server) hubNameEvents(w http.ResponseWriter, r *http.Request, by msgstore.HubActor) {
	page, err := hubPage(r, "before")
	if err != nil {
		s.nameError(w, err)
		return
	}
	db, ok := s.hubNameStore(w, false)
	if !ok {
		return
	}
	if db == nil {
		s.unknownHubName(w, r.PathValue("name"))
		return
	}
	events, next, err := db.HubEvents(r.PathValue("name"), by, page)
	if err != nil {
		s.nameError(w, err)
		return
	}
	s.hubAnswer(w, page, map[string]any{"name": r.PathValue("name"), "events": events}, next)
}

// hubOwner resolves the owner a register names to an active hub user's
// ID. An exact ID comes first. A name is taken only when exactly one user
// has it: user names are not unique on a hub, and the owner is what every
// right of the name rests on, so a name several users have is refused
// with the advice to give the ID.
func (s *Server) hubOwner(owner string) (string, error) {
	if owner == "" {
		return "", &msgstore.Refusal{Kind: "invalid", Reason: "the owner is required: a hub user's ID or name"}
	}
	adb, err := s.openAccess(false)
	if err != nil {
		return "", err
	}
	snap, err := adb.Snapshot()
	if err != nil {
		return "", err
	}
	var byName []access.User
	for _, u := range snap.Users {
		if u.ID == owner {
			byName = []access.User{u}
			break
		}
		if u.Name == owner {
			byName = append(byName, u)
		}
	}
	switch {
	case len(byName) == 0:
		return "", &msgstore.Refusal{Kind: "invalid", Reason: "no hub user " + msgstore.Quote(owner) + " exists"}
	case len(byName) > 1:
		return "", &msgstore.Refusal{Kind: "invalid", Reason: fmt.Sprintf("%d hub users are named %s: give the owner's user ID (aimem access list --json shows each user's ID)", len(byName), msgstore.Quote(owner))}
	case byName[0].Disabled:
		return "", &msgstore.Refusal{Kind: "invalid", Reason: "the hub user " + msgstore.Quote(owner) + " is disabled"}
	}
	return byName[0].ID, nil
}

func (s *Server) registerHubName(w http.ResponseWriter, r *http.Request, by msgstore.HubActor) {
	if !s.adminOnlyHubName(w, by) {
		return
	}
	var req struct {
		Name   string `json:"name"`
		Owner  string `json:"owner"`
		Client string `json:"client"`
		Role   string `json:"role"`
	}
	if err := decodeHubName(w, r, &req); err != nil {
		s.nameError(w, err)
		return
	}
	if err := msgstore.CheckHubRegister(req.Name, req.Client, req.Role); err != nil {
		s.nameError(w, err)
		return
	}
	owner, err := s.hubOwner(req.Owner)
	if err != nil {
		s.nameError(w, err)
		return
	}
	db, ok := s.hubNameStore(w, true)
	if !ok {
		return
	}
	n, err := db.HubRegister(req.Name, req.Client, req.Role, owner, by)
	if err != nil {
		s.nameError(w, err)
		return
	}
	s.log.Info("hub name registered", "name", n.Name, "owner", n.Owner)
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusCreated)
	json.NewEncoder(w).Encode(n)
}

func (s *Server) setHubNameState(w http.ResponseWriter, r *http.Request, by msgstore.HubActor) {
	if !s.adminOnlyHubName(w, by) {
		return
	}
	var req struct {
		State string `json:"state"`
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
		s.unknownHubName(w, r.PathValue("name"))
		return
	}
	n, err := db.HubSetState(r.PathValue("name"), req.State, by)
	if err != nil {
		s.nameError(w, err)
		return
	}
	s.waits.signal()
	s.log.Info("hub name state", "name", n.Name, "state", n.State)
	s.ok(w, n)
}

func (s *Server) setHubNameKey(w http.ResponseWriter, r *http.Request, by msgstore.HubActor) {
	if by.Admin {
		s.failCode(w, http.StatusForbidden, errors.New("the hub's administrator does not set a name's key: its owner does, from the agent's machine"), "owner_only")
		return
	}
	var req struct {
		KeyDigest string `json:"key_digest"`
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
		s.unknownHubName(w, r.PathValue("name"))
		return
	}
	n, err := db.HubSetKey(r.PathValue("name"), req.KeyDigest, by)
	if err != nil {
		s.nameError(w, err)
		return
	}
	s.waits.signal()
	s.log.Info("hub name key set", "name", n.Name, "key_generation", n.KeyGeneration)
	s.ok(w, n)
}

func (s *Server) revokeHubNameKey(w http.ResponseWriter, r *http.Request, by msgstore.HubActor) {
	db, ok := s.hubNameStore(w, false)
	if !ok {
		return
	}
	if db == nil {
		s.unknownHubName(w, r.PathValue("name"))
		return
	}
	n, err := db.HubRevokeKey(r.PathValue("name"), by)
	if err != nil {
		s.nameError(w, err)
		return
	}
	s.waits.signal()
	s.log.Info("hub name key revoked", "name", n.Name)
	s.ok(w, n)
}

func (s *Server) claimHubName(w http.ResponseWriter, r *http.Request, by msgstore.HubActor) {
	if !s.sessionOnlyHubName(w, by) {
		return
	}
	var req struct {
		Key      string `json:"key"`
		Session  string `json:"session"`
		TakeOver bool   `json:"take_over"`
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
		s.unknownHubName(w, r.PathValue("name"))
		return
	}
	n, err := db.HubClaim(r.PathValue("name"), req.Key, req.Session, req.TakeOver, by)
	if err != nil {
		s.nameError(w, err)
		return
	}
	s.waits.signal()
	s.log.Info("hub name claimed", "name", n.Name, "claim_generation", n.Claim)
	s.ok(w, n)
}

func (s *Server) releaseHubName(w http.ResponseWriter, r *http.Request, by msgstore.HubActor) {
	if !s.sessionOnlyHubName(w, by) {
		return
	}
	var req struct {
		Key     string `json:"key"`
		Session string `json:"session"`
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
		s.unknownHubName(w, r.PathValue("name"))
		return
	}
	n, err := db.HubRelease(r.PathValue("name"), req.Key, req.Session, by)
	if err != nil {
		s.nameError(w, err)
		return
	}
	s.waits.signal()
	s.log.Info("hub name released", "name", n.Name, "claim_generation", n.Claim)
	s.ok(w, n)
}
