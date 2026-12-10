package server

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"time"

	"aimem/internal/projectrepo"
	"aimem/internal/store"
)

// A project's one repository (docs/DESIGN-AIFORGE-PILOT-1.md §1): a project
// property next to the process reference, stored as given and never
// fetched. Setting and clearing are admin actions; every change is kept in
// a bounded history with the actor and the values before and after, in the
// same storage step as the change. Reading is open to an ordinary token
// with a grant on the project; team mode does not serve it yet.
const (
	repositoryMetaKey    = "repository"
	repositoryHistoryKey = "repository_history"
	repositoryHistoryMax = 50
)

// repositoryView is the stored property plus the host its clone URL names:
// the host identifies the credential a member needs.
type repositoryView struct {
	projectrepo.Repository
	Host string `json:"host"`
}

func viewRepository(r *projectrepo.Repository) *repositoryView {
	if r == nil {
		return nil
	}
	host, _ := projectrepo.Host(r.URL)
	return &repositoryView{Repository: *r, Host: host}
}

func decodeRepository(v string) (*projectrepo.Repository, error) {
	if v == "" {
		return nil, nil
	}
	var r projectrepo.Repository
	if err := json.Unmarshal([]byte(v), &r); err != nil {
		return nil, fmt.Errorf("stored repository is unreadable: %w", err)
	}
	return &r, nil
}

// repositoryReadDenied applies the read rule: an ordinary token needs the
// knowledge-read predicate on the project (a live token whose scope reaches
// it and a live direct or group grant). An unknown project reads the same
// as one without a grant. Admin credentials and the local socket pass.
func (s *Server) repositoryReadDenied(w http.ResponseWriter, r *http.Request) bool {
	return s.projectReadDenied(w, r, "repository", r.URL.Query().Get("history") != "")
}

// projectReadDenied is the grant-limited read rule shared by the project
// repository and the process set (what is a property of the project and
// replaces an access a member would otherwise need elsewhere): an ordinary
// token or a team session needs a current grant on the project; history
// is an admin read; the reserved stores and unknown projects read as
// projects without a grant. Admin credentials and the local socket pass.
func (s *Server) projectReadDenied(w http.ResponseWriter, r *http.Request, what string, history bool) bool {
	id, ok := IdentityFrom(r.Context())
	p := r.PathValue("p")
	if tc, team := teamContextFrom(r.Context()); team {
		// A team session reads the repository of a project its profile is
		// granted, and nothing else: no history, no reserved store, and an
		// unknown project reads as one without a grant.
		detail := teamAuditDetail(tc.Context, r) + fmt.Sprintf(" project=%q", p)
		switch {
		case history:
			s.teamDeny(w, r, tc.Role, id, "invalid_request", detail+" reason=history", tc.CorrelationID)
			return true
		case store.IsReservedProject(p):
			s.teamDeny(w, r, tc.Role, id, "grant_denied", detail+" reason=reserved", tc.CorrelationID)
			return true
		}
		instance, err := s.knowledgeInstance(p)
		switch {
		case err != nil:
			s.teamDeny(w, r, tc.Role, id, "identity_unavailable", detail+" reason=grant_store", tc.CorrelationID)
			return true
		case instance == "":
			s.teamDeny(w, r, tc.Role, id, "grant_denied", detail, tc.CorrelationID)
			return true
		}
		return s.teamGrantDenied(w, r, p)
	}
	// History is an admin read for every role: the local socket carries
	// no identity and passes; any other role (a legacy writer, a peer)
	// is refused it, as a user is.
	if history && ok && id.Role != "admin" {
		s.fail(w, http.StatusForbidden, fmt.Errorf("token %q has role %q; the %s history needs an admin token", id.Name, id.Role, what))
		return true
	}
	if !ok || id.Role != "user" {
		return false
	}
	if store.IsReservedProject(p) {
		s.fail(w, http.StatusBadRequest, store.ErrTaskReservedScope)
		return true
	}
	instance, err := s.knowledgeInstance(p)
	if err != nil {
		s.fail(w, http.StatusInternalServerError, errors.New("project access identity unavailable"))
		return true
	}
	allowed := false
	if instance != "" {
		db, ok := s.accessStore(w)
		if !ok {
			return true
		}
		// The task read predicate, as for knowledge reads.
		if allowed, err = db.CanReadToken(id.UserID, id.TokenID, instance); err != nil {
			s.log.Error(what+" read authorization", "project", p, "err", err)
			s.fail(w, http.StatusInternalServerError, errors.New("cannot check project access"))
			return true
		}
	}
	if !allowed {
		s.fail(w, http.StatusForbidden, errors.New("token scope or current grant does not permit reading this project's "+what))
		return true
	}
	return false
}

// getRepository answers the project's repository, null when none is set;
// ?history=1 adds the recorded changes, newest first (admin only).
func (s *Server) getRepository(w http.ResponseWriter, r *http.Request) {
	if s.repositoryReadDenied(w, r) {
		return
	}
	db := s.processProject(w, r)
	if db == nil {
		return
	}
	v, err := db.GetMeta(repositoryMetaKey)
	if err != nil {
		s.fail(w, http.StatusInternalServerError, err)
		return
	}
	cur, err := decodeRepository(v)
	if err != nil {
		s.fail(w, http.StatusInternalServerError, err)
		return
	}
	out := map[string]any{"project": r.PathValue("p"), "repository": viewRepository(cur)}
	if r.URL.Query().Get("history") != "" {
		hist, err := db.GetMeta(repositoryHistoryKey)
		if err != nil {
			s.fail(w, http.StatusInternalServerError, err)
			return
		}
		entries := []projectrepo.Change{}
		if hist != "" {
			if err := json.Unmarshal([]byte(hist), &entries); err != nil {
				s.fail(w, http.StatusInternalServerError, fmt.Errorf("stored repository history is unreadable: %w", err))
				return
			}
		}
		out["history"] = entries
	}
	s.ok(w, out)
}

var errNoRepository = errors.New("no repository is set for this project")

// putRepository sets or clears the repository. The change and its history
// entry are one storage step, so no change goes unrecorded.
func (s *Server) putRepository(w http.ResponseWriter, r *http.Request) {
	db := s.processProject(w, r)
	if db == nil {
		return
	}
	// Fields are read by presence, as the review gates write reads them:
	// clear with any other field (null or empty included) is refused, and
	// each present field must hold its own type.
	fields, err := oneObject(w, r, 8<<10)
	if err != nil {
		s.fail(w, http.StatusBadRequest, err)
		return
	}
	var kind, cloneURL, access string
	var clearing bool
	for k, v := range fields {
		var err error
		switch k {
		case "kind":
			err = json.Unmarshal(v, &kind)
		case "url":
			err = json.Unmarshal(v, &cloneURL)
		case "access":
			err = json.Unmarshal(v, &access)
		case "clear":
			err = json.Unmarshal(v, &clearing)
			if err == nil && !clearing {
				err = errors.New("must be true; to set, send kind and url instead")
			}
		default:
			err = errors.New("unknown field")
		}
		if err == nil && string(v) == "null" {
			err = errors.New("must not be null")
		}
		if err != nil {
			s.fail(w, http.StatusBadRequest, fmt.Errorf("invalid JSON body: field %q: %v", k, err))
			return
		}
	}
	_, hasAccess := fields["access"]
	now := time.Now().UTC().Format(time.RFC3339)
	by := taskActor(r).Name
	var next *projectrepo.Repository
	if clearing {
		if len(fields) != 1 {
			s.fail(w, http.StatusBadRequest, errors.New("clear takes no kind, url or access"))
			return
		}
	} else {
		next = &projectrepo.Repository{Kind: kind, URL: cloneURL, Access: access, SetAt: now, SetBy: by}
		if !hasAccess {
			next.Access = "write"
		}
		if err := next.Validate(); err != nil {
			s.fail(w, http.StatusBadRequest, err)
			return
		}
	}
	change := projectrepo.Change{Action: projectrepo.ActionSet, At: now, By: by, New: next}
	if clearing {
		change.Action = projectrepo.ActionClear
	}
	err = db.MetaTx(func(get func(string) (string, error), set func(string, string) error) error {
		v, err := get(repositoryMetaKey)
		if err != nil {
			return err
		}
		if change.Old, err = decodeRepository(v); err != nil {
			return err
		}
		if clearing && change.Old == nil {
			return errNoRepository
		}
		value := ""
		if next != nil {
			raw, err := json.Marshal(next)
			if err != nil {
				return err
			}
			value = string(raw)
		}
		if err := set(repositoryMetaKey, value); err != nil {
			return err
		}
		var hist []projectrepo.Change
		if h, err := get(repositoryHistoryKey); err != nil {
			return err
		} else if h != "" {
			if err := json.Unmarshal([]byte(h), &hist); err != nil {
				return fmt.Errorf("stored repository history is unreadable: %w", err)
			}
		}
		hist = append([]projectrepo.Change{change}, hist...)
		if len(hist) > repositoryHistoryMax {
			hist = hist[:repositoryHistoryMax]
		}
		raw, err := json.Marshal(hist)
		if err != nil {
			return err
		}
		return set(repositoryHistoryKey, string(raw))
	})
	switch {
	case errors.Is(err, errNoRepository):
		s.fail(w, http.StatusNotFound, err)
		return
	case err != nil:
		s.fail(w, http.StatusInternalServerError, err)
		return
	}
	s.log.Info("project repository changed", "project", r.PathValue("p"), "action", change.Action, "by", by)
	s.ok(w, map[string]any{"project": r.PathValue("p"), "action": change.Action, "repository": viewRepository(next), "previous": viewRepository(change.Old)})
}

// getProjectGrants lists who is granted the project: users, groups and team
// profiles, with names beside IDs (admin only). A project that has never
// been granted has no access instance and lists nobody.
func (s *Server) getProjectGrants(w http.ResponseWriter, r *http.Request) {
	if s.processProject(w, r) == nil {
		return
	}
	p := r.PathValue("p")
	instance, err := s.reg.ExistingProjectAccessID(p)
	if err != nil {
		s.log.Error("project grants", "project", p, "err", err)
		s.fail(w, http.StatusInternalServerError, errors.New("project access identity unavailable"))
		return
	}
	db, ok := s.accessStore(w)
	if !ok {
		return
	}
	grants, err := db.ProjectGrantees(instance)
	if err != nil {
		s.log.Error("project grants", "project", p, "err", err)
		s.fail(w, http.StatusInternalServerError, errors.New("cannot list the project's grants"))
		return
	}
	s.ok(w, map[string]any{"project": p, "instance": instance, "grants": grants})
}

// oneObject reads a request body that is one JSON object and nothing after
// it, as its fields. Anything else (another value after the object, null,
// an array, a string) is an error a write refuses before it changes
// anything.
func oneObject(w http.ResponseWriter, r *http.Request, limit int64) (map[string]json.RawMessage, error) {
	var fields map[string]json.RawMessage
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, limit))
	if err := dec.Decode(&fields); err != nil || fields == nil {
		return nil, fmt.Errorf("invalid JSON body: one object: %v", err)
	}
	if err := nothingAfter(dec); err != nil {
		return nil, err
	}
	return fields, nil
}

// nothingAfter refuses a body with anything but white space after the
// value dec has read.
func nothingAfter(dec *json.Decoder) error {
	if err := dec.Decode(&struct{}{}); err != io.EOF {
		return errors.New("invalid JSON body: one object, and nothing after it")
	}
	return nil
}
