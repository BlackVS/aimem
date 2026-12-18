package server

import (
	"errors"
	"net/http"

	"aimem/internal/msgstore"
)

// The rights between owners (the hub channel's part H4): the name's owner
// gives and withdraws a right on it, the administrator lists and
// withdraws, and a session reads its directory. Each route is in the
// ordinary-token gate and decides its credential itself (hubActor), as
// the other hub name routes do.

func (s *Server) hubRightRoutes() []Route {
	return []Route{
		{"GET", hubRightsPath, s.hubNames(s.listHubRights), false},
		{"GET", hubNamesPrefix + "/{name}/rights", s.hubNames(s.listHubRights), false},
		{"PUT", hubNamesPrefix + "/{name}/rights/{sender}", s.hubNames(s.allowHubRight), false},
		{"DELETE", hubNamesPrefix + "/{name}/rights/{sender}", s.hubNames(s.disallowHubRight), false},
		{"POST", hubMessagesPrefix + "/directory", s.hubNames(s.hubDirectory), false},
	}
}

// hubRightsPath lists every right the caller may read: its own names'
// for a hub user, every name's for the administrator.
const hubRightsPath = "/v1/hub/rights"

var hubRightOrdinaryRoutes = map[string]bool{
	"GET " + hubRightsPath:                                 true,
	"GET " + hubNamesPrefix + "/{name}/rights":             true,
	"PUT " + hubNamesPrefix + "/{name}/rights/{sender}":    true,
	"DELETE " + hubNamesPrefix + "/{name}/rights/{sender}": true,
	"POST " + hubMessagesPrefix + "/directory":             true,
}

func (s *Server) allowHubRight(w http.ResponseWriter, r *http.Request, by msgstore.HubActor) {
	if by.Admin {
		s.failCode(w, http.StatusForbidden, errors.New("the hub's administrator does not give a right: the name's owner does"), "owner_only")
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
	right, err := db.HubAllow(r.PathValue("name"), r.PathValue("sender"), by)
	if err != nil {
		s.nameError(w, err)
		return
	}
	s.log.Info("hub right given", "name", right.Name, "sender", right.Sender)
	s.ok(w, right)
}

func (s *Server) disallowHubRight(w http.ResponseWriter, r *http.Request, by msgstore.HubActor) {
	db, ok := s.hubNameStore(w, false)
	if !ok {
		return
	}
	if db == nil {
		s.unknownHubName(w, r.PathValue("name"))
		return
	}
	name, sender := r.PathValue("name"), r.PathValue("sender")
	if err := db.HubDisallow(name, sender, by); err != nil {
		s.nameError(w, err)
		return
	}
	name, sender = msgstore.HubReg.Address(name), msgstore.HubReg.Address(sender)
	s.log.Info("hub right withdrawn", "name", name, "sender", sender)
	s.ok(w, map[string]any{"name": name, "sender": sender, "withdrawn": true})
}

func (s *Server) listHubRights(w http.ResponseWriter, r *http.Request, by msgstore.HubActor) {
	db, ok := s.hubNameStore(w, false)
	if !ok {
		return
	}
	name := r.PathValue("name")
	rights := []msgstore.Right{}
	if db == nil {
		if name != "" {
			s.unknownHubName(w, name)
			return
		}
	} else {
		var err error
		if rights, err = db.HubRights(name, by); err != nil {
			s.nameError(w, err)
			return
		}
	}
	s.ok(w, map[string]any{"rights": rights})
}

// hubDirectory answers the session that holds the name with its handle the
// names it may write to.
func (s *Server) hubDirectory(w http.ResponseWriter, r *http.Request, by msgstore.HubActor) {
	if !s.hubAgentOnly(w, by) {
		return
	}
	var req struct{}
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
	d, err := db.HubDirectory(name, f["session"], f["handle"], by)
	if err != nil {
		s.nameError(w, err)
		return
	}
	s.ok(w, map[string]any{"names": d})
}
