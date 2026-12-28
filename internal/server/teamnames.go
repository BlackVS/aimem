package server

// team.names: aicrewd ensures the hub name of one member of its own team,
// disables it and gives or withdraws the rights to write to it (section
// 10.2 of docs/DESIGN-agent-messaging.md). The name is <label>.<team name>,
// owned by the hub user that a redemption of this service proved, and keyed
// by the membership: the service, the agent and the team.

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"

	"aimem/internal/access"
	"aimem/internal/msgstore"
)

const (
	teamNameEnsurePattern   = "PUT /v1/identity/peers/{service_id}/team-names/{team_id}/members/{agent_id}"
	teamNameDisablePattern  = "POST /v1/identity/peers/{service_id}/team-names/{team_id}/members/{agent_id}/disable"
	teamNameAllowPattern    = "PUT /v1/identity/peers/{service_id}/team-names/{team_id}/members/{agent_id}/rights/{sender}"
	teamNameDisallowPattern = "DELETE /v1/identity/peers/{service_id}/team-names/{team_id}/members/{agent_id}/rights/{sender}"
)

// teamNameView is a member's name as team.names answers it: never a key,
// a digest, a claim or a holder.
type teamNameView struct {
	Name        string `json:"name"`
	Address     string `json:"address"`
	State       string `json:"state"`
	OriginTeam  string `json:"origin_team"`
	OriginAgent string `json:"origin_agent"`
	Created     bool   `json:"created"`
}

// teamNameOrigin reads the membership a team.names path names, refusing a
// team or agent ID that is not a lowercase canonical UUID.
func (s *Server) teamNameOrigin(w http.ResponseWriter, r *http.Request, peer access.PeerIdentity) (msgstore.TeamOrigin, bool) {
	o := msgstore.TeamOrigin{Service: peer.ServiceID, Team: r.PathValue("team_id"), Agent: r.PathValue("agent_id")}
	if !teamUUID.MatchString(o.Team) || !teamUUID.MatchString(o.Agent) {
		s.teamOpRefuse(w, r, peer, "invalid_request")
		return o, false
	}
	return o, true
}

// teamNameProfile refuses a team this service has not registered, or whose
// profile the operator disabled. A profile the administrator created has
// no team name until the service registers the team: it is not registered.
func (s *Server) teamNameProfile(w http.ResponseWriter, r *http.Request, peer access.PeerIdentity, db *access.Store, team string) (access.TeamProfile, bool) {
	p, err := db.TeamProfileByKey(peer.ServiceID, team)
	switch {
	case errors.Is(err, sql.ErrNoRows), err == nil && p.TeamName == "":
		s.teamOpRefuse(w, r, peer, "not_found")
		return p, false
	case err != nil:
		s.identityRefuse(w, "identity_unavailable")
		return p, false
	case p.Disabled:
		s.teamOpRefuse(w, r, peer, "profile_disabled")
		return p, false
	}
	return p, true
}

// teamNameRefuse answers a refusal of the store of hub names. Only a clash
// and an invalid name carry the store's text: both name only what the hub
// formed from this request.
func (s *Server) teamNameRefuse(w http.ResponseWriter, r *http.Request, peer access.PeerIdentity, err error, disabledCode string) {
	var ref *msgstore.Refusal
	if !errors.As(err, &ref) {
		s.log.Error("team names", "service", peer.ServiceID, "err", err)
		s.identityRefuse(w, "identity_unavailable")
		return
	}
	switch ref.Kind {
	case "not_found":
		s.teamOpRefuse(w, r, peer, "name_not_found")
	case "owner_mismatch":
		s.teamOpRefuse(w, r, peer, "owner_mismatch")
	case "disabled":
		s.teamOpRefuse(w, r, peer, disabledCode)
	case "exists":
		s.teamOpRefuseMessage(w, r, peer, "name_taken", ref.Reason)
	case "invalid":
		s.teamOpRefuseMessage(w, r, peer, "name_invalid", ref.Reason)
	default:
		s.log.Error("team names", "service", peer.ServiceID, "kind", ref.Kind)
		s.identityRefuse(w, "identity_unavailable")
	}
}

// ensureTeamName is PUT .../team-names/{team_id}/members/{agent_id}.
func (s *Server) ensureTeamName(w http.ResponseWriter, r *http.Request) {
	peer, ok := s.teamNamePeer(w, r)
	if !ok {
		return
	}
	var req struct {
		RedemptionID string `json:"redemption_id"`
		Label        string `json:"label"`
		Client       string `json:"client"`
		Role         string `json:"role"`
	}
	if !decodeIdentity(r, w, &req) || req.RedemptionID == "" {
		s.teamOpRefuse(w, r, peer, "invalid_request")
		return
	}
	o, ok := s.teamNameOrigin(w, r, peer)
	if !ok {
		return
	}
	db, err := s.openAccess(false)
	if err != nil {
		s.identityRefuse(w, "identity_unavailable")
		return
	}
	p, ok := s.teamNameProfile(w, r, peer, db, o.Team)
	if !ok {
		return
	}
	user, err := db.TeamNameProof(peer.ServiceID, req.RedemptionID)
	switch {
	case errors.Is(err, access.ErrRedemptionUnknown):
		s.teamOpRefuse(w, r, peer, "redemption_unknown")
		return
	case errors.Is(err, access.ErrUserDisabled):
		s.teamOpRefuse(w, r, peer, "user_disabled")
		return
	case err != nil:
		s.identityRefuse(w, "identity_unavailable")
		return
	}
	if !s.teamNameStillValid(w, r, peer, db) {
		return
	}
	names, ok := s.hubNameStore(w, true)
	if !ok {
		return
	}
	n, created, err := names.HubEnsureTeam(o, req.Label, p.TeamName, req.Client, req.Role, user)
	if err != nil {
		s.teamNameRefuse(w, r, peer, err, "name_disabled")
		return
	}
	s.teamNameDone(w, peer, "team.names.ensure", o, n, created)
}

// disableTeamName is POST .../members/{agent_id}/disable. A disabled
// profile does not stop it: a removal still works.
func (s *Server) disableTeamName(w http.ResponseWriter, r *http.Request) {
	peer, ok := s.teamNamePeer(w, r)
	if !ok {
		return
	}
	if !decodeNoFields(r, w) {
		s.teamOpRefuse(w, r, peer, "invalid_request")
		return
	}
	o, ok := s.teamNameOrigin(w, r, peer)
	if !ok {
		return
	}
	db, err := s.openAccess(false)
	if err != nil {
		s.identityRefuse(w, "identity_unavailable")
		return
	}
	if !s.teamNameStillValid(w, r, peer, db) {
		return
	}
	names, ok := s.hubNameStore(w, false)
	if !ok {
		return
	}
	if names == nil {
		s.teamOpRefuse(w, r, peer, "name_not_found")
		return
	}
	n, err := names.HubDisableTeam(o)
	if err != nil {
		s.teamNameRefuse(w, r, peer, err, "name_disabled")
		return
	}
	s.waits.signal()
	s.teamNameDone(w, peer, "team.names.disable", o, n, false)
}

// allowTeamName is PUT .../members/{agent_id}/rights/{sender}: only to an
// active name of a team whose profile is enabled.
func (s *Server) allowTeamName(w http.ResponseWriter, r *http.Request) {
	s.teamNameRight(w, r, true)
}

// disallowTeamName is DELETE .../members/{agent_id}/rights/{sender}, in any
// state of the name and of the profile.
func (s *Server) disallowTeamName(w http.ResponseWriter, r *http.Request) {
	s.teamNameRight(w, r, false)
}

func (s *Server) teamNameRight(w http.ResponseWriter, r *http.Request, give bool) {
	peer, ok := s.teamNamePeer(w, r)
	if !ok {
		return
	}
	if !decodeNoFields(r, w) {
		s.teamOpRefuse(w, r, peer, "invalid_request")
		return
	}
	o, ok := s.teamNameOrigin(w, r, peer)
	if !ok {
		return
	}
	db, err := s.openAccess(false)
	if err != nil {
		s.identityRefuse(w, "identity_unavailable")
		return
	}
	if give {
		if _, ok := s.teamNameProfile(w, r, peer, db, o.Team); !ok {
			return
		}
	}
	if !s.teamNameStillValid(w, r, peer, db) {
		return
	}
	names, ok := s.hubNameStore(w, false)
	if !ok {
		return
	}
	if names == nil {
		s.teamOpRefuse(w, r, peer, "name_not_found")
		return
	}
	sender, action := r.PathValue("sender"), "team.names.disallow"
	var right msgstore.Right
	if give {
		action = "team.names.allow"
		right, err = names.HubAllowTeam(o, sender)
	} else {
		err = names.HubDisallowTeam(o, sender)
	}
	if err != nil {
		s.teamNameRefuse(w, r, peer, err, "name_inactive")
		return
	}
	s.teamNameAudit(peer, action, o, "sender="+msgstore.Quote(sender))
	w.Header().Set("Cache-Control", "no-store")
	if give {
		s.ok(w, right)
		return
	}
	s.ok(w, map[string]any{"withdrawn": true})
}

// teamNamesHeldHook, when set by a test, runs in each team.names handler
// after the gate authenticated the request and before its body is read.
var teamNamesHeldHook func(*http.Request)

// teamNamePeer is teamPeer for the team.names routes.
func (s *Server) teamNamePeer(w http.ResponseWriter, r *http.Request) (access.PeerIdentity, bool) {
	peer, ok := s.teamPeer(w, r)
	if ok && teamNamesHeldHook != nil {
		teamNamesHeldHook(r)
	}
	return peer, ok
}

// teamNameStillValid is each handler's last read of the access store
// before its write to the store of hub names: the credential the gate
// authenticated still holds for team.names. A request held on its body
// across the peer's retirement is refused here, also when a replacement
// registered the same service, team and agent ids since.
func (s *Server) teamNameStillValid(w http.ResponseWriter, r *http.Request, peer access.PeerIdentity, db *access.Store) bool {
	switch err := db.PeerStillValid(peer, access.PeerOperationTeamNames); {
	case errors.Is(err, access.ErrPeerUnauthenticated):
		s.teamOpRefuseWhy(w, r, peer, "peer_unauthenticated", "credential_no_longer_valid")
		return false
	case err != nil:
		s.identityRefuse(w, "identity_unavailable")
		return false
	}
	return true
}

// decodeNoFields reads the body of a route that takes no fields: zero
// bytes, or one empty JSON object. Whitespace alone, null, an object with
// a member and anything after the object are refused.
func decodeNoFields(r *http.Request, w http.ResponseWriter) bool {
	b, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 16*1024))
	if err != nil {
		return false
	}
	if len(b) == 0 {
		return true
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	var obj map[string]json.RawMessage
	if err := dec.Decode(&obj); err != nil || obj == nil || len(obj) != 0 {
		return false
	}
	return dec.Decode(&struct{}{}) == io.EOF
}

func (s *Server) teamNameDone(w http.ResponseWriter, peer access.PeerIdentity, action string, o msgstore.TeamOrigin, n msgstore.Name, created bool) {
	s.teamNameAudit(peer, action, o, fmt.Sprintf("name=%s state=%s created=%t", n.Name, n.State, created))
	s.log.Info("team name", "act", action, "service", peer.ServiceID, "name", n.Name, "state", n.State)
	w.Header().Set("Cache-Control", "no-store")
	s.ok(w, teamNameView{Name: n.Name, Address: n.Address, State: n.State, OriginTeam: n.OriginTeam, OriginAgent: n.OriginAgent, Created: created})
}

// teamNameAudit records a team.names act under peer:<service>. The record
// carries no redemption ID and no token.
func (s *Server) teamNameAudit(peer access.PeerIdentity, action string, o msgstore.TeamOrigin, detail string) {
	subject := fmt.Sprintf("service=%s credential=%s team=%s agent=%s %s", peer.ServiceID, peer.CredentialID, o.Team, o.Agent, detail)
	if db, err := s.openAccess(false); err != nil {
		s.log.Error("team names audit", "action", action, "err", err)
	} else if err := db.RecordTeamRequest("peer:"+peer.ServiceID, action, subject); err != nil {
		s.log.Error("team names audit", "action", action, "err", err)
	}
}
