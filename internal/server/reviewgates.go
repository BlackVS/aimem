package server

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"time"

	"aimem/internal/reviewgates"
)

// A project's review gates record (internal/reviewgates): a project
// property beside the repository, kept the same way. Setting and clearing
// are admin actions; every change is kept in a bounded history with the
// actor and the values before and after, in the same storage step as the
// change. Reading follows the repository's rule: an ordinary token or a
// team session needs a live grant on the project. An absent record answers
// status not_set, never a default.
const (
	reviewGatesMetaKey    = "review_gates"
	reviewGatesHistoryKey = "review_gates_history"
	reviewGatesHistoryMax = 50
)

func decodeReviewGates(v string) (*reviewgates.Gates, error) {
	if v == "" {
		return nil, nil
	}
	var g reviewgates.Gates
	if err := json.Unmarshal([]byte(v), &g); err != nil {
		return nil, fmt.Errorf("stored review gates are unreadable: %w", err)
	}
	return &g, nil
}

// reviewGatesAnswer is the read's body: the status says set or not_set,
// and a not-set answer carries the note a reader must follow.
func reviewGatesAnswer(project string, g *reviewgates.Gates) map[string]any {
	out := map[string]any{"project": project, "status": reviewgates.StatusSet, "review_gates": g}
	if g == nil {
		out["status"] = reviewgates.StatusNotSet
		out["note"] = reviewgates.NotSetNote
	}
	return out
}

// getReviewGates answers the project's review gates; ?history=1 adds the
// recorded changes, newest first (admin only).
func (s *Server) getReviewGates(w http.ResponseWriter, r *http.Request) {
	history := r.URL.Query().Get("history") != ""
	if s.projectReadDenied(w, r, "review gates", history) {
		return
	}
	// The read rule admits every non-user role before its history check;
	// the history (previous policies and their actors) is an admin's.
	if id, ok := IdentityFrom(r.Context()); history && ok && id.Role != "admin" {
		s.fail(w, http.StatusForbidden, fmt.Errorf("token %q has role %q; the review gates history needs an admin token", id.Name, id.Role))
		return
	}
	db := s.processProject(w, r)
	if db == nil {
		return
	}
	v, err := db.GetMeta(reviewGatesMetaKey)
	if err != nil {
		s.fail(w, http.StatusInternalServerError, err)
		return
	}
	cur, err := decodeReviewGates(v)
	if err == nil && cur != nil {
		// A record no set could store is never answered as a policy. A
		// set or clear still replaces it, keeping it in the history.
		if cerr := cur.CheckStored(); cerr != nil {
			err = fmt.Errorf("stored review gates are malformed: %w", cerr)
		}
	}
	if err != nil {
		s.fail(w, http.StatusInternalServerError, err)
		return
	}
	out := reviewGatesAnswer(r.PathValue("p"), cur)
	if history {
		hist, err := db.GetMeta(reviewGatesHistoryKey)
		if err != nil {
			s.fail(w, http.StatusInternalServerError, err)
			return
		}
		entries := []reviewgates.Change{}
		if hist != "" {
			if err := json.Unmarshal([]byte(hist), &entries); err != nil {
				s.fail(w, http.StatusInternalServerError, fmt.Errorf("stored review gates history is unreadable: %w", err))
				return
			}
		}
		out["history"] = entries
	}
	s.ok(w, out)
}

var errNoReviewGates = errors.New("no review gates are set for this project")

// putReviewGates sets or clears the review gates. The change and its
// history entry are one storage step, and the repository the record needs
// for external_review required is read in the same step.
func (s *Server) putReviewGates(w http.ResponseWriter, r *http.Request) {
	db := s.processProject(w, r)
	if db == nil {
		return
	}
	// The body is one JSON object and nothing after it. Its fields are read
	// by presence, so clear with any other field (null or empty included)
	// is refused, and each present field must hold its own type.
	var fields map[string]json.RawMessage
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 8<<10))
	if err := dec.Decode(&fields); err != nil || fields == nil {
		s.fail(w, http.StatusBadRequest, fmt.Errorf("invalid JSON body: one object: %v", err))
		return
	}
	if err := dec.Decode(&struct{}{}); err != io.EOF {
		s.fail(w, http.StatusBadRequest, errors.New("invalid JSON body: one object, and nothing after it"))
		return
	}
	var external, reviewer string
	var clearing bool
	for k, v := range fields {
		var err error
		switch k {
		case "external_review":
			err = json.Unmarshal(v, &external)
		case "external_reviewer":
			err = json.Unmarshal(v, &reviewer)
		case "clear":
			err = json.Unmarshal(v, &clearing)
			if err == nil && !clearing {
				err = errors.New("must be true; to set, send external_review instead")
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
	_, hasExternal := fields["external_review"]
	_, hasReviewer := fields["external_reviewer"]
	switch {
	case clearing && (hasExternal || hasReviewer):
		s.fail(w, http.StatusBadRequest, errors.New("clear takes no external_review or external_reviewer"))
		return
	case !clearing && !hasExternal:
		s.fail(w, http.StatusBadRequest, errors.New("external_review is required (required or none), or clear"))
		return
	}
	now := time.Now().UTC().Format(time.RFC3339)
	by := taskActor(r).Name
	var next *reviewgates.Gates
	change := reviewgates.Change{Action: reviewgates.ActionClear, At: now, By: by}
	if !clearing {
		next = &reviewgates.Gates{ExternalReview: external, ExternalReviewer: reviewer, SetAt: now, SetBy: by}
		change.Action, change.New = reviewgates.ActionSet, next
		// The fields alone, before the store is read: the repository check
		// follows inside the step.
		if err := next.Validate(true); err != nil {
			s.fail(w, http.StatusBadRequest, err)
			return
		}
	}
	err := db.MetaTx(func(get func(string) (string, error), set func(string, string) error) error {
		v, err := get(reviewGatesMetaKey)
		if err != nil {
			return err
		}
		if change.Old, err = decodeReviewGates(v); err != nil {
			return err
		}
		if clearing && change.Old == nil {
			return errNoReviewGates
		}
		value := ""
		if next != nil {
			repo, err := get(repositoryMetaKey)
			if err != nil {
				return err
			}
			if err := next.Validate(repo != ""); err != nil {
				return err
			}
			raw, err := json.Marshal(next)
			if err != nil {
				return err
			}
			value = string(raw)
		}
		if err := set(reviewGatesMetaKey, value); err != nil {
			return err
		}
		var hist []reviewgates.Change
		if h, err := get(reviewGatesHistoryKey); err != nil {
			return err
		} else if h != "" {
			if err := json.Unmarshal([]byte(h), &hist); err != nil {
				return fmt.Errorf("stored review gates history is unreadable: %w", err)
			}
		}
		hist = append([]reviewgates.Change{change}, hist...)
		if len(hist) > reviewGatesHistoryMax {
			hist = hist[:reviewGatesHistoryMax]
		}
		raw, err := json.Marshal(hist)
		if err != nil {
			return err
		}
		return set(reviewGatesHistoryKey, string(raw))
	})
	switch {
	case errors.Is(err, errNoReviewGates):
		s.fail(w, http.StatusNotFound, err)
		return
	case errors.Is(err, reviewgates.ErrNeedsRepository):
		s.fail(w, http.StatusConflict, err)
		return
	case err != nil:
		s.fail(w, http.StatusInternalServerError, err)
		return
	}
	s.log.Info("project review gates changed", "project", r.PathValue("p"), "action", change.Action, "by", by)
	s.ok(w, map[string]any{"project": r.PathValue("p"), "action": change.Action, "review_gates": next, "previous": change.Old})
}
