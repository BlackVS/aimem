package server

// aicrewd's two bounded peer operations of the first pilot
// (docs/DESIGN-AIFORGE-PILOT-1.md §3; identity.v1 "Team registration and
// read"). team.register names the calling peer's own team on the hub;
// team.read returns the calling peer's own teams with their grants and each
// granted project's repository and process pin. Neither can attach a
// project, re-enable a profile or reach another peer's teams; grants stay
// the hub admin's. Both run over TLS this hub terminated, with identity
// version 1, for a credential issued for exactly that operation, and share
// the read scope's per-credential bound.

import (
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strings"

	"aimem/internal/access"
	"aimem/internal/process"
	"aimem/internal/reviewgates"
	"aimem/internal/uuidv7"
)

// teamPeer applies the checks both operations share and returns the
// credential's peer. It has answered the refusal when it returns false;
// every refusal of an authenticated peer is audited.
func (s *Server) teamPeer(w http.ResponseWriter, r *http.Request) (access.PeerIdentity, bool) {
	id, ok := IdentityFrom(r.Context())
	if !ok || id.Role != "peer" {
		// No peer to attribute the refusal to; the transport checks still
		// come first, as on the other identity.v1 routes.
		if s.identityWireGate(w, r) {
			s.identityRefuse(w, "peer_unauthenticated")
		}
		return access.PeerIdentity{}, false
	}
	code := ""
	switch {
	case !identityTLS(r):
		code = "tls_required"
	case r.Header.Get(identityVersionHeader) != "1":
		code = "unsupported_version"
	case !peerRouteAllowed(r, id.Peer), r.PathValue("service_id") != id.Peer.ServiceID:
		code = "peer_forbidden"
	case !s.readLimiter().allow(peerReadKey(r, id.Peer)):
		code = "rate_limited"
	}
	if code != "" {
		s.teamOpRefuse(w, r, id.Peer, code)
		return access.PeerIdentity{}, false
	}
	return id.Peer, true
}

// teamOperation names the team operation a request targets, for its audit.
func teamOperation(r *http.Request) string {
	switch identityWireRoute(r) {
	case "team_register":
		return "team.register"
	case "board_read":
		return "board.read"
	case "task_read":
		return "task.read"
	case "review_read":
		return "review.read"
	case "team_names":
		return "team.names"
	}
	return "team.read"
}

// teamOpRefuse audits an authenticated peer's refused team operation under
// peer:<service>, naming the refusal and the request path, and answers it.
// An audit that cannot be written does not change the answer, which is a
// refusal either way; it is logged.
func (s *Server) teamOpRefuse(w http.ResponseWriter, r *http.Request, peer access.PeerIdentity, code string) {
	s.teamOpRefuseWhy(w, r, peer, code, "")
}

// teamOpRefuseWhy is teamOpRefuse with the exact reason added to the audit
// subject, for a refusal whose answer does not say it.
func (s *Server) teamOpRefuseWhy(w http.ResponseWriter, r *http.Request, peer access.PeerIdentity, code, reason string) {
	s.teamOpRefuseFull(w, r, peer, code, reason, "")
}

// teamOpRefuseMessage is teamOpRefuse with the answer's message replaced.
func (s *Server) teamOpRefuseMessage(w http.ResponseWriter, r *http.Request, peer access.PeerIdentity, code, message string) {
	s.teamOpRefuseFull(w, r, peer, code, "", message)
}

func (s *Server) teamOpRefuseFull(w http.ResponseWriter, r *http.Request, peer access.PeerIdentity, code, reason, message string) {
	action := teamOperation(r) + ".refused." + code
	cid := uuidv7.New()
	subject := fmt.Sprintf("service=%s credential=%s", peer.ServiceID, peer.CredentialID)
	if team := pathTeamID(r); team != "" {
		subject += " team=" + team
	}
	if reason != "" {
		subject += " reason=" + reason
	}
	subject += fmt.Sprintf(" path=%q correlation=%s", r.URL.EscapedPath(), cid)
	if db, err := s.openAccess(false); err != nil {
		s.log.Error("team operation audit", "action", action, "err", err)
	} else if err := db.RecordTeamRequest("peer:"+peer.ServiceID, action, subject); err != nil {
		s.log.Error("team operation audit", "action", action, "err", err)
	}
	s.identityRefuseIn(w, code, "", cid, refusalContext{Message: message})
}

// pathTeamID is the team UUID a team route names, when its last segment
// parses as one. The bearer gate refuses before the mux sets path values,
// so it reads the path itself. Other routes name no team (a task read's
// last segment is a task ID).
func pathTeamID(r *http.Request) string {
	route := identityWireRoute(r)
	var seg string
	switch route {
	case "team_register", "team_read":
		seg = r.URL.Path[strings.LastIndexByte(r.URL.Path, '/')+1:]
	case "review_read", "team_names":
		// /v1/identity/peers/{service_id}/review-reads/{team_id}[/tasks/...]
		// /v1/identity/peers/{service_id}/team-names/{team_id}/members/...
		if parts := strings.Split(r.URL.Path, "/"); len(parts) > 6 {
			seg = parts[6]
		}
	default:
		return ""
	}
	if teamUUID.MatchString(seg) {
		return seg
	}
	return ""
}

var teamUUID = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

// teamRegistrationView is team.register's answer.
type teamRegistrationView struct {
	ProfileID string `json:"profile_id"`
	TeamID    string `json:"team_id"`
	TeamName  string `json:"team_name"`
	Created   bool   `json:"created"`
	OldName   string `json:"previous_name"`
}

// registerTeam is PUT /v1/identity/peers/{service_id}/team-registrations/{team_id}.
func (s *Server) registerTeam(w http.ResponseWriter, r *http.Request) {
	peer, ok := s.teamPeer(w, r)
	if !ok {
		return
	}
	var req struct {
		TeamName string `json:"team_name"`
	}
	if !decodeIdentity(r, w, &req) {
		s.teamOpRefuse(w, r, peer, "invalid_request")
		return
	}
	db, err := s.openAccess(false)
	if err != nil {
		s.identityRefuse(w, "identity_unavailable")
		return
	}
	reg, err := db.RegisterTeam("peer:"+peer.ServiceID, peer, r.PathValue("team_id"), req.TeamName)
	if err != nil {
		s.identityRefuse(w, identityStoreError(err))
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	s.ok(w, teamRegistrationView{reg.Profile.ID, reg.Profile.TeamID, reg.Profile.TeamName, reg.Created, reg.OldName})
}

// teamReadProject is one granted project as team.read reports it.
type teamReadProject struct {
	Project    string          `json:"project"`
	Repository *repositoryView `json:"repository"`
	Process    *process.Ref    `json:"process"`
	// ReviewGates is the project's review gates record, always present.
	ReviewGates teamReadGates `json:"review_gates"`
	// ScopeOwners is the project's list of scope owners, always present.
	ScopeOwners teamReadScopeOwners `json:"scope_owners"`
}

// teamReadScopeOwners is the list as team.read carries it: status set with
// the accounts (an empty list when the person named none), or not_set with
// null.
type teamReadScopeOwners struct {
	Status   string   `json:"status"`
	Accounts []string `json:"accounts"`
}

// teamReadGates is the review gates record as team.read carries it: status
// set or not_set, and the record's two fields, null when not set. A record
// that is not set is never answered as none.
type teamReadGates struct {
	Status           string  `json:"status"`
	ExternalReview   *string `json:"external_review"`
	ExternalReviewer *string `json:"external_reviewer"`
}

type teamReadView struct {
	TeamID   string            `json:"team_id"`
	TeamName string            `json:"team_name"`
	Enabled  bool              `json:"enabled"`
	Projects []teamReadProject `json:"projects"`
}

// readTeams is GET /v1/identity/peers/{service_id}/team-reads and
// .../team-reads/{team_id}: the calling peer's own teams only. A disabled
// profile is reported with enabled false and no grants; a grant whose
// project is gone is left out.
func (s *Server) readTeams(w http.ResponseWriter, r *http.Request) {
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
	profiles, err := db.ListTeamProfiles(peer.ServiceID)
	if err != nil {
		s.teamReadFailed(w, err)
		return
	}
	if teamID != "" {
		i := slices.IndexFunc(profiles, func(p access.TeamProfile) bool { return p.TeamID == teamID })
		if i < 0 {
			db.RecordTeamRequest(actor, "team.read.refused.not_found", "service="+peer.ServiceID+" team="+teamID)
			s.identityRefuse(w, "not_found")
			return
		}
		profiles = profiles[i : i+1]
	}
	names, err := s.projectNamesByInstance()
	if err != nil {
		s.teamReadFailed(w, err)
		return
	}
	teams := []teamReadView{}
	for _, p := range profiles {
		v := teamReadView{TeamID: p.TeamID, TeamName: p.TeamName, Enabled: !p.Disabled, Projects: []teamReadProject{}}
		if !p.Disabled {
			instances, err := db.TeamGrantInstances(p.ID)
			if err != nil {
				s.teamReadFailed(w, err)
				return
			}
			for _, inst := range instances {
				project := names[inst]
				if project == "" {
					continue
				}
				tp, err := s.teamReadProject(project)
				if err != nil {
					s.teamReadFailed(w, err)
					return
				}
				v.Projects = append(v.Projects, tp)
			}
		}
		teams = append(teams, v)
	}
	subject := "service=" + peer.ServiceID
	if teamID != "" {
		subject += " team=" + teamID
	}
	if err := db.RecordTeamRequest(actor, "team.read", subject); err != nil {
		s.teamReadFailed(w, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	if teamID != "" {
		s.ok(w, teams[0])
		return
	}
	s.ok(w, map[string]any{"teams": teams})
}

// teamReadProject reads one granted project's repository, process pin,
// review gates and scope owners. A stored gates record or list no set could
// store fails the read, as an unreadable repository record does: never a
// partial answer.
func (s *Server) teamReadProject(project string) (teamReadProject, error) {
	tp := teamReadProject{Project: project}
	db, err := s.reg.OpenExisting(project)
	if err != nil {
		return tp, err
	}
	v, err := db.GetMeta(repositoryMetaKey)
	if err != nil {
		return tp, err
	}
	repo, err := decodeRepository(v)
	if err != nil {
		return tp, err
	}
	tp.Repository = viewRepository(repo)
	if tp.Process, err = currentProcessRef(db); err != nil {
		return tp, err
	}
	v, err = db.GetMeta(reviewGatesMetaKey)
	if err != nil {
		return tp, err
	}
	g, err := decodeReviewGates(v)
	if err != nil {
		return tp, err
	}
	tp.ReviewGates = teamReadGates{Status: reviewgates.StatusNotSet}
	if g != nil {
		if err := g.CheckStored(); err != nil {
			return tp, fmt.Errorf("stored review gates are malformed: %w", err)
		}
		tp.ReviewGates.Status, tp.ReviewGates.ExternalReview = reviewgates.StatusSet, &g.ExternalReview
		if g.ExternalReviewer != "" {
			tp.ReviewGates.ExternalReviewer = &g.ExternalReviewer
		}
	}
	owners, err := storedScopeOwners(db.GetMeta)
	if err != nil {
		return tp, err
	}
	a := reviewgates.AnswerScopeOwners(owners)
	tp.ScopeOwners = teamReadScopeOwners{Status: a.Status, Accounts: a.Accounts}
	return tp, nil
}

// teamReadFailed answers a store that could not give a reliable answer; an
// incomplete list of grants is never answered.
func (s *Server) teamReadFailed(w http.ResponseWriter, err error) {
	s.log.Error("team read", "err", err)
	s.identityRefuse(w, identityStoreError(err))
}
