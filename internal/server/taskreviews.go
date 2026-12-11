package server

// Review records on a task (board task 01a263fc): any member of a team in
// its team conversation, or a user holding an assigned or unexpired taken
// role in the team, appends a typed record to a task of a project granted
// to that team; the team service reads them with review.read, each with
// the writer's roles in the path's team as of the read. aimem counts
// nothing and gates nothing.

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"os"
	"slices"
	"strconv"
	"time"

	"aimem/internal/access"
	"aimem/internal/store"
)

const (
	reviewFeedPattern = "GET /v1/identity/peers/{service_id}/review-reads/{team_id}"
	reviewTaskPattern = "GET /v1/identity/peers/{service_id}/review-reads/{team_id}/tasks/{project}/{task_id}"
	reviewCursorPfx   = "r1."
)

// reviewRequest is the body of POST /v1/tasks/{id}/reviews. Every other
// field, a writer, user, token or roles field among them, is refused as
// unknown: the writer is never read from the body.
type reviewRequest struct {
	ServiceID   selector               `json:"service_id"`
	TeamID      selector               `json:"team_id"`
	PullRequest string                 `json:"pull_request"`
	AttemptID   string                 `json:"attempt_id"`
	Subject     store.ReviewSubject    `json:"subject"`
	Verdict     string                 `json:"verdict"`
	Level       string                 `json:"level"`
	OwnerRisk   *store.ReviewOwnerRisk `json:"owner_risk"`
	Body        string                 `json:"body"`
}

// reviewView is a record as a reader with a read grant sees it.
type reviewView struct {
	store.TaskReview
	Project string `json:"project"`
}

// peerReviewView is an entry of the team service's reads.
type peerReviewView struct {
	reviewView
	WriterRoles []string `json:"writer_roles"`
}

// selector is a team selector of the body that remembers whether the body
// carried it: a team conversation refuses one that is present, even as ""
// or null (D5). In personal mode "" and null mean no selector.
type selector struct {
	set bool
	v   string
}

func (s *selector) UnmarshalJSON(b []byte) error {
	s.set = true
	if string(b) == "null" {
		return nil
	}
	return json.Unmarshal(b, &s.v)
}

var errNotATeamMember = errors.New("not_a_team_member: the caller holds no role in this team and is not in its team conversation")

// addTaskReview is POST /v1/tasks/{id}/reviews.
func (s *Server) addTaskReview(w http.ResponseWriter, r *http.Request) {
	project, db, ok := s.locateTask(w, r)
	if !ok || !s.tasksEnabledFor(w, project) {
		return
	}
	key, ok := s.idempotencyKey(w, r)
	if !ok {
		return
	}
	var body reviewRequest
	if !s.decodeTaskBody(w, r, &body) {
		return
	}
	if ref := s.checkText(r.Context(), "body", body.Body); ref != nil {
		s.refuseText(w, ref)
		return
	}
	team, rc, ok := s.reviewWriter(w, r, project, body)
	if !ok {
		return
	}
	rec := store.ReviewRecord{PullRequest: body.PullRequest, AttemptID: body.AttemptID, Subject: body.Subject,
		Verdict: body.Verdict, Level: body.Level, OwnerRisk: body.OwnerRisk, Body: body.Body}
	v, err := db.AddTaskReview(r.PathValue("id"), rec, team, rc, taskActor(r), key)
	if errors.Is(err, store.ErrTaskReviewLimit) {
		s.fail(w, http.StatusConflict, err)
		return
	}
	if err != nil {
		s.taskError(w, err)
		return
	}
	s.log.Info("task review added", "project", project, "task", v.TaskID, "review", v.ID, "actor", taskActor(r).Name, "verdict", v.Record.Verdict)
	writeReviewJSON(w, http.StatusCreated, reviewView{v, project})
}

// reviewWriter decides who writes and for which team. In team mode the
// team and the role are the verified context's (locateTask checked the
// team's grant); the body may not name a team. In personal mode the user
// names the team, or holds roles in exactly one; the user must hold a role
// in it now, and the project must be granted to it. Both refusals are
// audited.
func (s *Server) reviewWriter(w http.ResponseWriter, r *http.Request, project string, body reviewRequest) (store.ReviewTeam, store.ReviewContext, bool) {
	if tc, team := teamContextFrom(r.Context()); team {
		if body.ServiceID.set || body.TeamID.set {
			s.fail(w, http.StatusBadRequest, errors.New("service_id and team_id: a team conversation writes for its own verified team; leave them out"))
			return store.ReviewTeam{}, store.ReviewContext{}, false
		}
		return store.ReviewTeam{ServiceID: tc.ServiceID, TeamID: tc.TeamID}, store.ReviewContext{Mode: store.ReviewModeTeam, Role: tc.Role}, true
	}
	id, _ := IdentityFrom(r.Context())
	// A token whose own scope is read-only writes nothing, a review record
	// included; a user whose grant on the project is read writes one with
	// an ordinary token (D6). A usage error, not audited.
	if id.Scope == access.ScopeReadOnly {
		s.fail(w, http.StatusForbidden, errors.New("a read-only token does not write review records"))
		return store.ReviewTeam{}, store.ReviewContext{}, false
	}
	actor := "user:" + id.UserID
	if id.Role != "user" || id.UserID == "" {
		actor = "credential:" + id.Name
	}
	db, err := s.openAccess(false)
	if err != nil {
		s.fail(w, http.StatusServiceUnavailable, errors.New("access store unavailable"))
		return store.ReviewTeam{}, store.ReviewContext{}, false
	}
	wantService, wantTeam := body.ServiceID.v, body.TeamID.v
	refuse := func(status int, code, subject string, err error) (store.ReviewTeam, store.ReviewContext, bool) {
		if aerr := db.RecordTeamRequest(actor, "task_review.write.refused."+code, subject); aerr != nil {
			s.log.Error("task review audit", "code", code, "err", aerr)
		}
		s.fail(w, status, err)
		return store.ReviewTeam{}, store.ReviewContext{}, false
	}
	var roles []access.TeamRole
	if id.Role == "user" && id.UserID != "" {
		if roles, err = db.RolesOf(id.UserID); err != nil {
			s.fail(w, http.StatusServiceUnavailable, errors.New("access store unavailable"))
			return store.ReviewTeam{}, store.ReviewContext{}, false
		}
	}
	teams := map[store.ReviewTeam]bool{}
	for _, role := range roles {
		if (wantService == "" || role.ServiceID == wantService) && (wantTeam == "" || role.TeamID == wantTeam) {
			teams[store.ReviewTeam{ServiceID: role.ServiceID, TeamID: role.TeamID}] = true
		}
	}
	switch len(teams) {
	case 0:
		// The registry is read for the audit row only here, on the refusal.
		return refuse(http.StatusForbidden, "not_a_team_member",
			fmt.Sprintf("%s project=%s task=%s", reviewSelectorSubject(db, wantService, wantTeam), project, r.PathValue("id")), errNotATeamMember)
	case 1:
	default:
		s.fail(w, http.StatusBadRequest, errors.New("service_id and team_id: the caller holds roles in more than one team; name the team the record is for"))
		return store.ReviewTeam{}, store.ReviewContext{}, false
	}
	team := slices.Collect(maps.Keys(teams))[0]
	subject := fmt.Sprintf("service=%s team=%s project=%s task=%s", team.ServiceID, team.TeamID, project, r.PathValue("id"))
	granted, err := s.teamGrantsProject(db, team, project)
	if err != nil {
		s.fail(w, http.StatusServiceUnavailable, errors.New("access store unavailable"))
		return store.ReviewTeam{}, store.ReviewContext{}, false
	}
	if !granted {
		return refuse(http.StatusNotFound, "not_found", subject, store.ErrTaskNotFound)
	}
	return team, store.ReviewContext{Mode: store.ReviewModePersonal}, true
}

// reviewSelectorSubject names the body's selectors for a refusal's audit
// row only as far as they name what is registered on this hub: a peer, and
// a team profile of that peer. Any other text is stored as "unregistered",
// so a credential pasted into a selector by mistake never reaches the
// audit; the identifier grammar alone would admit a token.
func reviewSelectorSubject(db *access.Store, serviceID, teamID string) string {
	service, team := selectorMark(serviceID), selectorMark(teamID)
	peers, err := db.ListIdentityPeers()
	if err != nil {
		return "service=" + service + " team=" + team
	}
	for _, p := range peers {
		if serviceID != "" && p.ServiceID != serviceID {
			continue
		}
		if serviceID != "" {
			service = serviceID
		}
		if teamID == "" {
			continue
		}
		if _, err := db.TeamProfileByKey(p.ServiceID, teamID); err == nil {
			team = teamID
		}
	}
	return "service=" + service + " team=" + team
}

func selectorMark(v string) string {
	if v == "" {
		return ""
	}
	return "unregistered"
}

// writeReviewJSON answers V without HTML escaping. A review body is
// Markdown, where <, > and & are common, and the default encoder writes
// each as six bytes. Without it a body grows at most twofold on the wire:
// the store refuses invalid UTF-8 and every control character but \n, \r
// and \t, which with " and \ take two bytes, and U+2028 and U+2029 take
// six for their three. So 200 records of 64 KiB stay inside the 32 MiB a
// client reads (MaxTaskReviews).
func writeReviewJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	enc.Encode(v)
}

// teamGrantsProject reports whether the team's enabled profile is granted
// the project's access instance.
func (s *Server) teamGrantsProject(db *access.Store, team store.ReviewTeam, project string) (bool, error) {
	p, err := db.TeamProfileByKey(team.ServiceID, team.TeamID)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil || p.Disabled {
		return false, err
	}
	instance, err := s.reg.ExistingProjectAccessID(project)
	if err != nil || instance == "" {
		return false, err
	}
	instances, err := db.TeamGrantProjects(p.ID)
	return slices.Contains(instances, instance), err
}

// listTaskReviews is GET /v1/tasks/{id}/reviews: every record of the task
// in its per-task order, without roles.
func (s *Server) listTaskReviews(w http.ResponseWriter, r *http.Request) {
	project, db, ok := s.locateTask(w, r)
	if !ok {
		return
	}
	list, err := db.TaskReviews(r.PathValue("id"))
	if err != nil {
		s.taskError(w, err)
		return
	}
	out := make([]reviewView, 0, len(list))
	for _, v := range list {
		out = append(out, reviewView{v, project})
	}
	writeReviewJSON(w, http.StatusOK, map[string]any{"project": project, "task_id": r.PathValue("id"), "reviews": out})
}

// getTaskReview is GET /v1/tasks/{id}/reviews/{rid}.
func (s *Server) getTaskReview(w http.ResponseWriter, r *http.Request) {
	project, db, ok := s.locateTask(w, r)
	if !ok {
		return
	}
	v, err := db.GetTaskReview(r.PathValue("id"), r.PathValue("rid"))
	if err != nil {
		s.taskError(w, err)
		return
	}
	writeReviewJSON(w, http.StatusOK, reviewView{v, project})
}

// adminReview is what the administrator sees of a review record: the
// comment find's fields, the team, the verdict and the head, and the
// change if any; never the body.
type adminReview struct {
	ID           string               `json:"id"`
	Project      string               `json:"project"`
	TaskID       string               `json:"task_id"`
	TaskSequence int64                `json:"task_sequence"`
	Sequence     int64                `json:"sequence"`
	Writer       store.TaskActor      `json:"writer"`
	Team         store.ReviewTeam     `json:"team"`
	At           string               `json:"at"`
	Verdict      string               `json:"verdict"`
	Subject      store.ReviewSubject  `json:"subject"`
	BodyBytes    int                  `json:"body_bytes"`
	Changed      *store.CommentChange `json:"changed,omitempty"`
}

func adminReviewView(project string, v store.TaskReview) adminReview {
	return adminReview{ID: v.ID, Project: project, TaskID: v.TaskID, TaskSequence: v.TaskSequence, Sequence: v.Sequence,
		Writer: v.Writer, Team: v.Team, At: v.At, Verdict: v.Record.Verdict, Subject: v.Record.Subject,
		BodyBytes: len(v.Record.Body), Changed: v.Changed}
}

// adminFindReview answers GET /v1/admin/reviews/{rid}: where the record
// is, never its body. An admin route, not audited, like the comment find.
func (s *Server) adminFindReview(w http.ResponseWriter, r *http.Request) {
	project, _, v, err := s.reg.LocateReview(r.PathValue("rid"))
	if err != nil {
		s.taskError(w, err)
		return
	}
	s.ok(w, adminReviewView(project, v))
}

// adminChangeReview answers POST /v1/admin/reviews/{rid}/change: the hub
// administrator redacts a record's body or replaces it. Nothing else of the
// record changes. Audited as task_review.change. Like the comment change,
// its answer carries no body.
func (s *Server) adminChangeReview(w http.ResponseWriter, r *http.Request) {
	var req commentChangeRequest
	if !s.decodeTaskBody(w, r, &req) {
		return
	}
	_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(store.ScrubBound + time.Minute))
	project, db, _, err := s.reg.LocateReview(r.PathValue("rid"))
	if err != nil {
		s.taskError(w, err)
		return
	}
	admin := "the hub host"
	if id, ok := IdentityFrom(r.Context()); ok && id.Name != "" {
		admin = id.Name
	}
	v, written, err := db.ChangeTaskReview(r.Context(), r.PathValue("rid"), req.Form, req.Text, admin, req.Reason)
	residue := ""
	switch {
	case errors.Is(err, store.ErrCommentResidue):
		residue = err.Error()
		s.log.Warn("task review changed, residue steps did not finish", "project", project, "review", v.ID, "err", err)
	case err != nil:
		s.taskError(w, err)
		return
	}
	// Every call that reached the store is audited, with whether it wrote:
	// a change whose audit was lost (the call cut off after the store's
	// commit, or the audit insert failing) is recorded by the retry, which
	// answers written=false and changes nothing again. A failed audit
	// insert answers 500, so the caller retries. A hub that has no access
	// store yet creates it here, as its other audited admin writes do.
	adb, err := s.openAccess(true)
	if err == nil {
		err = adb.RecordTeamRequest("admin:"+admin, "task_review.change", fmt.Sprintf("project=%s task=%s review=%s form=%s written=%t", project, v.TaskID, v.ID, req.Form, written))
	}
	if err != nil {
		s.log.Error("task review change audit", "review", v.ID, "err", err)
		s.fail(w, http.StatusInternalServerError, errors.New("the change was not audited; repeat the same request, which changes nothing again and records it"))
		return
	}
	if written {
		s.log.Info("task review changed by the hub administrator", "project", project, "task", v.TaskID, "review", v.ID, "form", req.Form, "admin", admin)
	}
	s.ok(w, struct {
		adminReview
		Written bool   `json:"written"`
		Residue string `json:"residue,omitempty"`
	}{adminReviewView(project, v), written, residue})
}

// reviewPeerTeam is the shared start of both peer reads: the peer, the
// access store and the path's team, which must be the peer's own and
// enabled. It has answered the refusal when ok is false.
func (s *Server) reviewPeerTeam(w http.ResponseWriter, r *http.Request) (access.PeerIdentity, *access.Store, access.TeamProfile, bool) {
	peer, ok := s.teamPeer(w, r)
	if !ok {
		return peer, nil, access.TeamProfile{}, false
	}
	db, err := s.openAccess(false)
	if err != nil {
		s.identityRefuse(w, "identity_unavailable")
		return peer, nil, access.TeamProfile{}, false
	}
	p, err := db.TeamProfileByKey(peer.ServiceID, r.PathValue("team_id"))
	switch {
	case errors.Is(err, sql.ErrNoRows):
		s.teamOpRefuseWhy(w, r, peer, "not_found", "unknown_team")
		return peer, nil, p, false
	case err != nil:
		s.teamReadFailed(w, err)
		return peer, nil, p, false
	case p.Disabled:
		s.teamOpRefuseWhy(w, r, peer, "not_found", "disabled_profile")
		return peer, nil, p, false
	}
	return peer, db, p, true
}

// writerRoles answers each writer's architect and reviewer roles in the
// team as of this read: assigned, plus taken and unexpired.
func writerRoles(db *access.Store, p access.TeamProfile) (map[string][]string, error) {
	holders, err := db.TeamRoleHolders(p.ServiceID, p.TeamID)
	if err != nil {
		return nil, err
	}
	out := map[string][]string{}
	for _, h := range holders {
		if !slices.Contains(out[h.UserID], h.Role) {
			out[h.UserID] = append(out[h.UserID], h.Role)
		}
	}
	return out, nil
}

func peerReviews(project string, list []store.TaskReview, roles map[string][]string) []peerReviewView {
	out := make([]peerReviewView, 0, len(list))
	for _, v := range list {
		wr := []string{} // never null: a writer without a role has none
		if v.Writer.UserID != "" {
			wr = append(wr, roles[v.Writer.UserID]...)
		}
		slices.Sort(wr)
		out = append(out, peerReviewView{reviewView{v, project}, wr})
	}
	return out
}

// readReviewFeed is GET /v1/identity/peers/{service_id}/review-reads/{team_id}:
// the records on the tasks of the projects granted to the team, in each
// project's insert order, whatever team each was written for. The cursor,
// like board.read's, keeps a position per project instance and is bound to
// the peer and the team.
func (s *Server) readReviewFeed(w http.ResponseWriter, r *http.Request) {
	peer, db, p, ok := s.reviewPeerTeam(w, r)
	if !ok {
		return
	}
	limit := boardReadDefaultLimit
	if v := r.URL.Query().Get("limit"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 || n > boardReadMaxLimit {
			s.teamOpRefuse(w, r, peer, "invalid_request")
			return
		}
		limit = n
	}
	bound := peer.ServiceID + "/" + p.TeamID
	cursor, err := decodeCursor(reviewCursorPfx, r.URL.Query().Get("cursor"), bound)
	if err != nil {
		s.teamOpRefuse(w, r, peer, "invalid_cursor")
		return
	}
	instances, err := db.TeamGrantProjects(p.ID)
	if err != nil {
		s.teamReadFailed(w, err)
		return
	}
	names, err := s.projectNamesByInstance()
	if err != nil {
		s.teamReadFailed(w, err)
		return
	}
	roles, err := writerRoles(db, p)
	if err != nil {
		s.teamReadFailed(w, err)
		return
	}
	out := struct {
		ServiceID string           `json:"service_id"`
		TeamID    string           `json:"team_id"`
		Reviews   []peerReviewView `json:"reviews"`
		Cursor    string           `json:"cursor"`
		More      bool             `json:"more"`
	}{ServiceID: peer.ServiceID, TeamID: p.TeamID, Reviews: []peerReviewView{}}
	next := boardCursor{Service: bound, Positions: maps.Clone(cursor.Positions)}
	for _, inst := range slices.Sorted(slices.Values(instances)) {
		project := names[inst]
		if project == "" {
			continue // a grant whose project is gone
		}
		pdb, err := s.reg.OpenExisting(project)
		if err != nil {
			s.teamReadFailed(w, err)
			return
		}
		pos := cursor.Positions[inst]
		room := limit - len(out.Reviews)
		list, last, err := pdb.ReviewsAfter(pos, max(room, 1))
		if err != nil {
			s.teamReadFailed(w, err)
			return
		}
		if pos > last {
			s.teamOpRefuse(w, r, peer, "cursor_ahead")
			return
		}
		if room > 0 {
			out.Reviews = append(out.Reviews, peerReviews(project, list, roles)...)
			if len(list) > 0 {
				pos = list[len(list)-1].Sequence
				next.Positions[inst] = pos
			}
		}
		out.More = out.More || last > pos
	}
	out.Cursor = next.encodeWith(reviewCursorPfx)
	if err := db.RecordTeamRequest("peer:"+peer.ServiceID, "review.read", fmt.Sprintf("service=%s team=%s reviews=%d", peer.ServiceID, p.TeamID, len(out.Reviews))); err != nil {
		s.teamReadFailed(w, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeReviewJSON(w, http.StatusOK, out)
}

// readReviewTask is GET /v1/identity/peers/{service_id}/review-reads/{team_id}/tasks/{project}/{task_id}:
// every record of one task, in its per-task order, with the writers' roles
// as of this read: the read the team service's gate check uses. A project
// not granted to the team, an unknown project and an unknown task get one
// answer, task_not_found; the audit keeps the reason.
func (s *Server) readReviewTask(w http.ResponseWriter, r *http.Request) {
	peer, db, p, ok := s.reviewPeerTeam(w, r)
	if !ok {
		return
	}
	project, taskID := r.PathValue("project"), r.PathValue("task_id")
	notFound := func(reason string) { s.teamOpRefuseWhy(w, r, peer, "task_not_found", reason) }
	if store.IsReservedProject(project) {
		notFound("reserved_project")
		return
	}
	granted, err := s.teamGrantsProject(db, store.ReviewTeam{ServiceID: p.ServiceID, TeamID: p.TeamID}, project)
	switch {
	case errors.Is(err, store.ErrInvalidAccessProject), errors.Is(err, os.ErrNotExist):
		notFound("unknown_project")
		return
	case err != nil:
		s.teamReadFailed(w, err)
		return
	case !granted:
		notFound("not_granted")
		return
	}
	pdb, err := s.reg.OpenExisting(project)
	if errors.Is(err, store.ErrNoSuchProject) {
		notFound("unknown_project")
		return
	}
	if err != nil {
		s.teamReadFailed(w, err)
		return
	}
	list, err := pdb.TaskReviews(taskID)
	if errors.Is(err, store.ErrTaskNotFound) {
		notFound("unknown_task")
		return
	}
	if err != nil {
		s.teamReadFailed(w, err)
		return
	}
	roles, err := writerRoles(db, p)
	if err != nil {
		s.teamReadFailed(w, err)
		return
	}
	if err := db.RecordTeamRequest("peer:"+peer.ServiceID, "review.read.task", fmt.Sprintf("service=%s team=%s project=%s task=%s reviews=%d", peer.ServiceID, p.TeamID, project, taskID, len(list))); err != nil {
		s.teamReadFailed(w, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeReviewJSON(w, http.StatusOK, map[string]any{"service_id": peer.ServiceID, "team_id": p.TeamID, "project": project, "task_id": taskID, "reviews": peerReviews(project, list, roles)})
}
