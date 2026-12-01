package server

import (
	"errors"
	"net/http"
	"time"

	"aimem/internal/store"
)

// The hub administrator's comment routes (docs/DESIGN-access-control.md,
// "Redacting a comment"). Both are admin routes: requireAdmin refuses any
// other role, an ordinary token is refused before it as on every route it
// may not reach, a peer and a team conversation reach only their own route
// sets, and no MCP tool calls them. Neither answer carries a comment's body.

// adminComment is what the administrator sees of a comment: where it is,
// who wrote it and when, how long its body is, and its change if any.
type adminComment struct {
	ID        string               `json:"id"`
	Project   string               `json:"project"`
	TaskID    string               `json:"task_id"`
	Sequence  int64                `json:"sequence"`
	Actor     store.TaskActor      `json:"actor"`
	CreatedAt string               `json:"created_at"`
	BodyBytes int                  `json:"body_bytes"`
	Changed   *store.CommentChange `json:"changed,omitempty"`
}

func adminCommentView(project string, c store.TaskComment) adminComment {
	return adminComment{ID: c.ID, Project: project, TaskID: c.TaskID, Sequence: c.Sequence, Actor: c.Actor,
		CreatedAt: c.CreatedAt, BodyBytes: len(c.Body), Changed: c.Changed}
}

// adminFindComment answers GET /v1/admin/comments/{id}.
func (s *Server) adminFindComment(w http.ResponseWriter, r *http.Request) {
	project, _, c, err := s.reg.LocateComment(r.PathValue("id"))
	if err != nil {
		s.taskError(w, err)
		return
	}
	s.ok(w, adminCommentView(project, c))
}

// commentChangeRequest is the body of POST /v1/admin/comments/{id}/change.
type commentChangeRequest struct {
	Form   string `json:"form"`
	Text   string `json:"text"`
	Reason string `json:"reason"`
}

// commentChangeResponse is the comment after the change; Written is false
// when the same change was already in place. Residue says that the WAL
// still waits for a checkpoint: the same change again finishes it.
type commentChangeResponse struct {
	adminComment
	Written bool   `json:"written"`
	Residue string `json:"residue,omitempty"`
}

// adminChangeComment answers POST /v1/admin/comments/{id}/change: it
// redacts the comment (form redacted) or replaces its text (form edited).
func (s *Server) adminChangeComment(w http.ResponseWriter, r *http.Request) {
	var req commentChangeRequest
	if !s.decodeTaskBody(w, r, &req) {
		return
	}
	// The rewrite of the project's store can outlast the local socket's
	// 30-second write deadline: the answer waits for its bound.
	_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(store.ScrubBound + time.Minute))
	project, db, _, err := s.reg.LocateComment(r.PathValue("id"))
	if err != nil {
		s.taskError(w, err)
		return
	}
	// The local socket's caller is the hub administrator too, with no
	// token to name it: the line names the hub host.
	admin := "the hub host"
	if id, ok := IdentityFrom(r.Context()); ok && id.Name != "" {
		admin = id.Name
	}
	c, written, err := db.ChangeTaskComment(r.Context(), r.PathValue("id"), req.Form, req.Text, admin, req.Reason)
	out := commentChangeResponse{adminComment: adminCommentView(project, c), Written: written}
	switch {
	case errors.Is(err, store.ErrCommentResidue):
		out.Residue = err.Error()
		s.log.Warn("task comment changed, residue steps did not finish", "project", project, "comment", c.ID, "err", err)
	case err != nil:
		s.taskError(w, err)
		return
	}
	if written {
		s.log.Info("task comment changed by the hub administrator", "project", project, "task", c.TaskID, "comment", c.ID, "form", req.Form, "admin", admin)
	}
	s.ok(w, out)
}
