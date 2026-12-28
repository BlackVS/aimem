package server

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"aimem/internal/access"
	"aimem/internal/store"
)

// Access management is admin-only. No request field can create an admin token.
// The local operator uses the same routes through the existing trusted socket.
func (s *Server) accessStore(w http.ResponseWriter) (*access.Store, bool) {
	db, err := s.openAccess(true)
	if err != nil {
		s.fail(w, 500, fmt.Errorf("access store unavailable"))
		s.log.Error("open access store", "err", err)
		return nil, false
	}
	return db, true
}

func (s *Server) openAccess(create bool) (*access.Store, error) {
	s.accessMu.Lock()
	defer s.accessMu.Unlock()
	if s.accessClosed {
		return nil, fmt.Errorf("server is closed")
	}
	if s.accessDB != nil {
		return s.accessDB, nil
	}
	open := access.OpenExisting
	if create {
		open = access.Open
	}
	db, err := open(s.reg.Root())
	if err != nil {
		return nil, err
	}
	s.accessDB = db
	return db, nil
}

// Close releases server-owned storage after its HTTP listeners have stopped.
func (s *Server) Close() error {
	s.waits.stop()
	s.budget.close()
	merr := s.closeMessages()
	herr := s.closeHubNames()
	if err := s.closeAccess(); err != nil {
		return err
	}
	if merr != nil {
		return merr
	}
	return herr
}

func (s *Server) closeAccess() error {
	s.accessMu.Lock()
	defer s.accessMu.Unlock()
	if s.accessClosed {
		return nil
	}
	s.accessClosed = true
	if s.accessDB != nil {
		return s.accessDB.Close()
	}
	return nil
}

func (s *Server) removeAccessGrant(w http.ResponseWriter, r *http.Request) {
	db, ok := s.accessStore(w)
	if !ok {
		return
	}
	if err := db.SetGrant(accessActor(r), r.PathValue("instance"), r.PathValue("kind"), r.PathValue("id"), false); err != nil {
		s.accessError(w, err)
		return
	}
	s.ok(w, map[string]bool{"ok": true})
}
func accessActor(r *http.Request) string {
	if id, ok := IdentityFrom(r.Context()); ok {
		return id.Name
	}
	return "local-operator"
}
func (s *Server) accessError(w http.ResponseWriter, err error) {
	status := http.StatusBadRequest
	if errors.Is(err, access.ErrDenied) {
		status = http.StatusForbidden
	}
	s.fail(w, status, err)
}
func (s *Server) decodeAccess(w http.ResponseWriter, r *http.Request, v any) bool {
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16*1024))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		s.fail(w, 400, fmt.Errorf("invalid access request: %w", err))
		return false
	}
	if err := dec.Decode(&struct{}{}); err != io.EOF {
		s.fail(w, 400, fmt.Errorf("request must contain one JSON object"))
		return false
	}
	return true
}
func (s *Server) getAccess(w http.ResponseWriter, r *http.Request) {
	db, ok := s.accessStore(w)
	if !ok {
		return
	}
	result, err := db.Snapshot()
	if err != nil {
		s.fail(w, 500, fmt.Errorf("cannot read access state"))
		return
	}
	projects, err := s.reg.Projects()
	if err != nil {
		s.fail(w, 500, fmt.Errorf("cannot list access projects"))
		return
	}
	instances := make(map[string]string)
	for _, project := range projects {
		if project == store.UserScopeProject || strings.HasPrefix(project, "group-") {
			continue
		}
		instance, err := s.reg.ExistingProjectAccessID(project)
		if err != nil {
			s.log.Warn("cannot read project access identity", "err", err)
			continue
		}
		if instance == "" {
			continue
		}
		instances[instance] = project
	}
	s.ok(w, struct {
		access.Snapshot
		Projects map[string]string `json:"projects"`
	}{result, instances})
}

// getAccessAudit answers the administration audit, newest first, filtered
// by ?since= (RFC 3339), ?actor= and ?action=, at most ?limit= events
// (100 by default, access.AuditLimit at most).
func (s *Server) getAccessAudit(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	var since time.Time
	if v := q.Get("since"); v != "" {
		t, err := time.Parse(time.RFC3339, v)
		if err != nil {
			s.fail(w, http.StatusBadRequest, errors.New("since must be an RFC 3339 time"))
			return
		}
		since = t
	}
	limit := 100
	if v := q.Get("limit"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 || n > access.AuditLimit {
			s.fail(w, http.StatusBadRequest, fmt.Errorf("limit must be 1-%d", access.AuditLimit))
			return
		}
		limit = n
	}
	db, ok := s.accessStore(w)
	if !ok {
		return
	}
	events, err := db.AuditEvents(since, q.Get("actor"), q.Get("action"), limit)
	if err != nil {
		s.fail(w, 500, fmt.Errorf("cannot read the access audit"))
		return
	}
	s.ok(w, map[string]any{"events": events})
}

func (s *Server) createAccessUser(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Name string `json:"name"`
	}
	if !s.decodeAccess(w, r, &req) {
		return
	}
	db, ok := s.accessStore(w)
	if !ok {
		return
	}
	u, err := db.CreateUser(accessActor(r), req.Name)
	if err != nil {
		s.accessError(w, err)
		return
	}
	s.ok(w, u)
}
func (s *Server) updateAccessUser(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Name     string `json:"name"`
		Disabled *bool  `json:"disabled"`
	}
	if !s.decodeAccess(w, r, &req) {
		return
	}
	if req.Disabled == nil {
		s.fail(w, 400, fmt.Errorf("disabled is required"))
		return
	}
	db, ok := s.accessStore(w)
	if !ok {
		return
	}
	if err := db.SetUser(accessActor(r), r.PathValue("id"), req.Name, *req.Disabled); err != nil {
		s.accessError(w, err)
		return
	}
	s.ok(w, map[string]bool{"ok": true})
}
func (s *Server) createAccessGroup(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Name string `json:"name"`
	}
	if !s.decodeAccess(w, r, &req) {
		return
	}
	db, ok := s.accessStore(w)
	if !ok {
		return
	}
	g, err := db.CreateGroup(accessActor(r), req.Name)
	if err != nil {
		s.accessError(w, err)
		return
	}
	s.ok(w, g)
}
func (s *Server) setAccessMember(w http.ResponseWriter, r *http.Request) {
	db, ok := s.accessStore(w)
	if !ok {
		return
	}
	if err := db.SetMember(accessActor(r), r.PathValue("g"), r.PathValue("u"), r.Method == "PUT"); err != nil {
		s.accessError(w, err)
		return
	}
	s.ok(w, map[string]bool{"ok": true})
}
func (s *Server) setAccessGrant(w http.ResponseWriter, r *http.Request) {
	project, err := s.reg.ProjectAccessID(r.PathValue("p"))
	if err != nil {
		s.log.Error("resolve access project", "err", err)
		s.fail(w, 400, fmt.Errorf("project is unavailable for access assignments"))
		return
	}
	// PUT takes the grant's access from ?access=read|write; without it the
	// grant is a write grant, as every grant was before the kind existed.
	var grant access.GrantAccess
	if r.Method == "PUT" {
		if grant, err = access.ParseGrantAccess(r.URL.Query().Get("access")); err != nil {
			s.fail(w, 400, err)
			return
		}
	}
	db, ok := s.accessStore(w)
	if !ok {
		return
	}
	var previous access.GrantAccess
	if r.Method == "PUT" {
		previous, err = db.SetGrantAccess(accessActor(r), project, r.PathValue("kind"), r.PathValue("id"), grant)
	} else {
		err = db.SetGrant(accessActor(r), project, r.PathValue("kind"), r.PathValue("id"), false)
	}
	if err != nil {
		s.accessError(w, err)
		return
	}
	out := map[string]any{"ok": true, "project_instance": project}
	if r.Method == "PUT" {
		// previous_access is the subject's grant before this request, ""
		// for none: a client says so when a read grant became a write grant.
		out["access"], out["previous_access"] = grant, previous
	}
	s.ok(w, out)
}
func (s *Server) issueAccessToken(w http.ResponseWriter, r *http.Request) {
	var req struct {
		UserID    string            `json:"user_id"`
		Label     string            `json:"label"`
		Scope     access.TokenScope `json:"scope"`
		Project   string            `json:"project"`
		ExpiresAt time.Time         `json:"expires_at"`
	}
	if !s.decodeAccess(w, r, &req) {
		return
	}
	scope, err := access.ResolveScope(req.Scope, req.Project)
	if err != nil {
		s.fail(w, http.StatusBadRequest, err)
		return
	}
	project := ""
	if req.Project != "" {
		var err error
		project, err = s.reg.ProjectAccessID(req.Project)
		if err != nil {
			s.log.Error("resolve access project", "err", err)
			s.fail(w, 400, fmt.Errorf("project is unavailable for access assignments"))
			return
		}
	}
	db, ok := s.accessStore(w)
	if !ok {
		return
	}
	token, secret, err := db.IssueScoped(accessActor(r), req.UserID, req.Label, scope, project, req.ExpiresAt)
	if err != nil {
		s.accessError(w, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	s.ok(w, map[string]any{"token": token, "secret": secret})
}
func (s *Server) revokeAccessToken(w http.ResponseWriter, r *http.Request) {
	db, ok := s.accessStore(w)
	if !ok {
		return
	}
	if err := db.Revoke(accessActor(r), r.PathValue("id")); err != nil {
		s.accessError(w, err)
		return
	}
	s.ok(w, map[string]bool{"ok": true})
}

// accessIdentity reports token scope and current grant eligibility separately
// from project task enablement; it exposes no broad legacy API authority.
func (s *Server) accessIdentity(w http.ResponseWriter, r *http.Request) {
	id, ok := IdentityFrom(r.Context())
	if !ok {
		s.fail(w, 401, fmt.Errorf("bearer authentication required"))
		return
	}
	if tc, ok := teamContextFrom(r.Context()); ok {
		s.teamContextReport(w, r, id, tc)
		return
	}
	project := r.URL.Query().Get("project")
	// tasks_enabled is the per-project admin setting, answered to every
	// credential that names a project: the task page labels the project
	// by it and the stdio facade decides its tool listing by it.
	tasksOn := false
	if project != "" {
		pdb, err := s.reg.OpenExisting(project)
		if errors.Is(err, store.ErrNoSuchProject) {
			s.fail(w, 404, fmt.Errorf("unknown project"))
			return
		}
		if err != nil {
			s.log.Error("read project for identity", "err", err)
			s.fail(w, 500, fmt.Errorf("project unavailable"))
			return
		}
		if tasksOn, err = pdb.TasksEnabled(); err != nil {
			s.log.Error("read task enablement", "err", err)
			s.fail(w, 500, fmt.Errorf("project unavailable"))
			return
		}
	}
	if id.Role != "user" {
		out := map[string]any{"name": id.Name, "role": id.Role}
		if project != "" {
			out["project"], out["tasks_enabled"] = project, tasksOn
		}
		s.ok(w, out)
		return
	}
	allowed := false
	if project != "" {
		instance, err := s.reg.ExistingProjectAccessID(project)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) || errors.Is(err, store.ErrInvalidAccessProject) {
				s.fail(w, 404, fmt.Errorf("unknown project"))
			} else {
				s.log.Error("read project access identity", "err", err)
				s.fail(w, 500, fmt.Errorf("project access identity unavailable"))
			}
			return
		}
		// A project this token may not read answers exactly as an unknown
		// one; a project without an access identity is readable by no
		// ordinary token.
		decision := access.WriteHidden
		if instance != "" {
			db, ok := s.accessStore(w)
			if !ok {
				return
			}
			if decision, err = db.DecideWrite(id.UserID, id.TokenID, instance); err != nil {
				s.fail(w, 500, fmt.Errorf("cannot check project access"))
				return
			}
		}
		if decision == access.WriteHidden {
			s.fail(w, 404, fmt.Errorf("unknown project"))
			return
		}
		allowed = decision == access.WriteAllowed
	}
	out := map[string]any{"user_id": id.UserID, "token_id": id.TokenID, "name": id.Name, "role": "user", "scope": id.Scope, "task_read": "granted-projects", "project": project, "task_write": allowed, "tasks_enabled": tasksOn}
	// The client records the label and expiry beside the binding, to name
	// the token when the hub refuses it. They are optional in the answer.
	if db, err := s.openAccess(false); err == nil {
		if label, expires, err := db.TokenMeta(id.TokenID); err == nil {
			out["label"], out["expires_at"] = label, expires.Format(time.RFC3339)
		} else {
			s.log.Warn("read token label for identity", "err", err)
		}
		// Whether the client lists the tools that take a team role; the
		// hub decides again on every taking. Only a user-scoped token
		// takes one, so another scope answers false.
		may, err := db.MayTakeRoles(id.UserID)
		if err != nil {
			s.log.Warn("read may_take_roles for identity", "err", err)
		}
		out["may_take_roles"] = may && id.Scope == access.ScopeUser
		// Whether a personal session lists the review record tools: the
		// user holds a role (assigned, or taken and unexpired) in an
		// enabled team. The hub decides every write again (01a263fc).
		roles, err := db.RolesOf(id.UserID)
		if err != nil {
			s.log.Warn("read holds_roles for identity", "err", err)
		}
		out["holds_roles"] = id.UserID != "" && len(roles) > 0
	}
	s.ok(w, out)
}
