package server

// Team roles (architect, reviewer) in an aicrew team profile. The hub
// administrator assigns them; a user the administrator marked may take one
// for a time; the user reads its own; the team service reads who holds a
// role in its own team (team.read). aimem stores and reports roles and
// counts no review.

import (
	"errors"
	"fmt"
	"net/http"
	"time"

	"aimem/internal/access"
)

// teamRoleRolesPattern is the team service's read of who holds a role in
// one of its own teams, under the team.read operation.
const teamRoleHoldersPattern = "GET /v1/identity/peers/{service_id}/team-reads/{team_id}/roles"

// roleRoutes are a user's own team role routes: on the ordinary surface,
// and dispatched by the hub's /mcp for the role tools (MCPPrincipal). Each
// handler answers only for the caller's own user.
var roleRoutes = map[string]bool{
	"GET /v1/access/roles":                 true,
	"POST /v1/access/roles/takings":        true,
	"DELETE /v1/access/roles/takings/{id}": true,
}

// teamRoleError maps a role store error to its status.
func (s *Server) teamRoleError(w http.ResponseWriter, err error) {
	status := http.StatusInternalServerError
	switch {
	case errors.Is(err, access.ErrRoleUnknown), errors.Is(err, access.ErrInvalidRequest):
		status = http.StatusBadRequest
	case errors.Is(err, access.ErrRoleTakingNotAllowed):
		status = http.StatusForbidden
	case errors.Is(err, access.ErrTeamNotFound), errors.Is(err, access.ErrUserUnknown), errors.Is(err, access.ErrRoleTakingUnknown):
		status = http.StatusNotFound
	case errors.Is(err, access.ErrUserDisabled), errors.Is(err, access.ErrTeamProfileDisabled):
		status = http.StatusConflict
	}
	if status == http.StatusInternalServerError {
		s.log.Error("team roles", "err", err)
		s.fail(w, status, fmt.Errorf("team roles unavailable"))
		return
	}
	s.fail(w, status, err)
}

// roleHolder is one entry of a team's role holders.
type roleHolder struct {
	UserID   string     `json:"user_id"`
	UserName string     `json:"user_name"`
	Role     string     `json:"role"`
	Source   string     `json:"source"`
	Since    time.Time  `json:"since"`
	Until    *time.Time `json:"until,omitempty"`
	TakingID string     `json:"taking_id,omitempty"`
}

func holders(roles []access.TeamRole) []roleHolder {
	out := []roleHolder{}
	for _, r := range roles {
		out = append(out, roleHolder{UserID: r.UserID, UserName: r.UserName, Role: r.Role, Source: r.Source, Since: r.Since,
			Until: r.Until, TakingID: r.TakenID})
	}
	return out
}

// listTeamRoles is the administrator's GET
// /v1/identity/peers/{service_id}/teams/{team_id}/roles.
func (s *Server) listTeamRoles(w http.ResponseWriter, r *http.Request) {
	db, ok := s.teamPeerStore(w, r)
	if !ok {
		return
	}
	service, team := r.PathValue("service_id"), r.PathValue("team_id")
	if _, err := db.TeamProfileByKey(service, team); err != nil {
		s.fail(w, http.StatusNotFound, access.ErrTeamNotFound)
		return
	}
	roles, err := db.TeamRoleHolders(service, team)
	if err != nil {
		s.teamRoleError(w, err)
		return
	}
	s.ok(w, map[string]any{"service_id": service, "team_id": team, "holders": holders(roles)})
}

// setTeamRoles is the administrator's PUT
// /v1/identity/peers/{service_id}/teams/{team_id}/roles/{user_id} (body
// {"roles": [...]}, the user's whole assigned set) and DELETE on the same
// path (no roles).
func (s *Server) setTeamRoles(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Roles *[]string `json:"roles"`
	}
	roles := []string{}
	if r.Method == http.MethodPut {
		if !s.decodeAccess(w, r, &req) {
			return
		}
		if req.Roles == nil {
			s.fail(w, http.StatusBadRequest, fmt.Errorf("roles is required (an empty list revokes every assigned role)"))
			return
		}
		roles = *req.Roles
	}
	db, ok := s.teamPeerStore(w, r)
	if !ok {
		return
	}
	previous, err := db.SetTeamRoles(accessActor(r), r.PathValue("service_id"), r.PathValue("team_id"), r.PathValue("user_id"), roles)
	if err != nil {
		s.teamRoleError(w, err)
		return
	}
	now, err := db.TeamRoleHolders(r.PathValue("service_id"), r.PathValue("team_id"))
	if err != nil {
		s.teamRoleError(w, err)
		return
	}
	assigned := []string{}
	for _, h := range now {
		if h.UserID == r.PathValue("user_id") && h.Source == "assigned" {
			assigned = append(assigned, h.Role)
		}
	}
	s.ok(w, map[string]any{"user_id": r.PathValue("user_id"), "previous": previous, "roles": assigned})
}

// setRoleTaking is the administrator's PUT /v1/access/users/{id}/role-taking
// (body {"allowed": bool}): the mark that lets a user take a role for a
// time.
func (s *Server) setRoleTaking(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Allowed *bool `json:"allowed"`
	}
	if !s.decodeAccess(w, r, &req) {
		return
	}
	if req.Allowed == nil {
		s.fail(w, http.StatusBadRequest, fmt.Errorf("allowed is required"))
		return
	}
	db, ok := s.accessStore(w)
	if !ok {
		return
	}
	if err := db.SetMayTakeRoles(accessActor(r), r.PathValue("id"), *req.Allowed); err != nil {
		s.teamRoleError(w, err)
		return
	}
	s.ok(w, map[string]any{"user_id": r.PathValue("id"), "may_take_roles": *req.Allowed})
}

// roleCaller is the user a role route answers for: an ordinary user token.
// Another credential (an admin, a peer, a legacy writer) has no roles of its
// own.
func roleCaller(w http.ResponseWriter, r *http.Request, s *Server) (Identity, bool) {
	id, ok := IdentityFrom(r.Context())
	if !ok || id.Role != "user" || id.UserID == "" {
		s.fail(w, http.StatusForbidden, fmt.Errorf("roles belong to a user: this credential has none"))
		return Identity{}, false
	}
	return id, true
}

// ownRoles is GET /v1/access/roles: every role the caller's user holds, in
// every enabled team, and whether the user may take one.
func (s *Server) ownRoles(w http.ResponseWriter, r *http.Request) {
	id, ok := roleCaller(w, r, s)
	if !ok {
		return
	}
	db, ok := s.accessStore(w)
	if !ok {
		return
	}
	roles, err := db.RolesOf(id.UserID)
	if err != nil {
		s.teamRoleError(w, err)
		return
	}
	may, err := db.MayTakeRoles(id.UserID)
	if err != nil {
		s.teamRoleError(w, err)
		return
	}
	for i := range roles {
		roles[i].UserName = ""
	}
	// A taking needs a user-scoped token (TakeTeamRole), so another scope
	// may not take one, nor may a team conversation (the takings are not
	// team routes).
	_, team := teamContextFrom(r.Context())
	s.ok(w, map[string]any{"user_id": id.UserID, "roles": roles, "may_take_roles": may && id.Scope == access.ScopeUser && !team})
}

// takeRole is POST /v1/access/roles/takings (body {service_id, team_id,
// role, minutes}): the caller's user takes a role for a time. Only a user
// the administrator marked may; the team must grant a project the user
// holds a grant on.
func (s *Server) takeRole(w http.ResponseWriter, r *http.Request) {
	id, ok := roleCaller(w, r, s)
	if !ok {
		return
	}
	var req struct {
		ServiceID string `json:"service_id"`
		TeamID    string `json:"team_id"`
		Role      string `json:"role"`
		Minutes   int    `json:"minutes"`
	}
	if !s.decodeAccess(w, r, &req) {
		return
	}
	db, ok := s.accessStore(w)
	if !ok {
		return
	}
	names, err := s.projectNamesByInstance()
	if err != nil {
		s.teamRoleError(w, err)
		return
	}
	live := func(instance string) bool { _, ok := names[instance]; return ok }
	// The range is checked before the conversion, which a large count
	// overflows; out of range, the zero duration has the store refuse it.
	var d time.Duration
	if req.Minutes >= 1 && req.Minutes <= int(access.MaxRoleTaking/time.Minute) {
		d = time.Duration(req.Minutes) * time.Minute
	}
	role, created, err := db.TakeTeamRole(live, id.UserID, id.TokenID, req.ServiceID, req.TeamID, req.Role, d)
	if err != nil {
		s.teamRoleError(w, err)
		return
	}
	role.UserName = ""
	s.ok(w, map[string]any{"role": role, "created": created})
}

// endRoleTaking is DELETE /v1/access/roles/takings/{id}: the caller's user
// ends its own taking; the administrator ends any.
func (s *Server) endRoleTaking(w http.ResponseWriter, r *http.Request) {
	id, known := IdentityFrom(r.Context())
	admin := !known || id.Role == "admin"
	actor := accessActor(r)
	if !admin {
		var ok bool
		if id, ok = roleCaller(w, r, s); !ok {
			return
		}
		// A user's end is audited under its user, as its taking is.
		actor = "user:" + id.UserID
		// Ending is a change, made with the token kind that takes a role: a
		// read-only or project-scoped token has no taking it may end, so
		// the store refuses it (and audits the refusal) as it refuses
		// another user's taking.
		if id.Scope != access.ScopeUser {
			id.UserID = ""
		}
	}
	db, ok := s.accessStore(w)
	if !ok {
		return
	}
	if err := db.EndRoleTaking(actor, id.UserID, r.PathValue("id"), admin); err != nil {
		s.teamRoleError(w, err)
		return
	}
	s.ok(w, map[string]any{"taking_id": r.PathValue("id"), "ended": true})
}

// readTeamRoleHolders is the team service's GET
// /v1/identity/peers/{service_id}/team-reads/{team_id}/roles: who holds a
// role in one of its own teams. Another service's team, or no such team,
// is not_found; a disabled profile answers with no holders.
func (s *Server) readTeamRoleHolders(w http.ResponseWriter, r *http.Request) {
	peer, ok := s.teamPeer(w, r)
	if !ok {
		return
	}
	db, err := s.openAccess(false)
	if err != nil {
		s.identityRefuse(w, "identity_unavailable")
		return
	}
	actor, teamID := "peer:"+peer.ServiceID, r.PathValue("team_id")
	subject := "service=" + peer.ServiceID + " team=" + teamID
	p, err := db.TeamProfileByKey(peer.ServiceID, teamID)
	if err != nil {
		db.RecordTeamRequest(actor, "team.read.roles.refused.not_found", subject)
		s.identityRefuse(w, "not_found")
		return
	}
	roles, err := db.TeamRoleHolders(peer.ServiceID, teamID)
	if err != nil {
		s.teamReadFailed(w, err)
		return
	}
	if err := db.RecordTeamRequest(actor, "team.read.roles", subject); err != nil {
		s.teamReadFailed(w, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	s.ok(w, map[string]any{"team_id": p.TeamID, "enabled": !p.Disabled, "holders": holders(roles)})
}
