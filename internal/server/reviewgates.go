package server

import (
	"encoding/json"
	"errors"
	"fmt"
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
	var req struct {
		ExternalReview   string `json:"external_review"`
		ExternalReviewer string `json:"external_reviewer"`
		Clear            bool   `json:"clear"`
	}
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 8<<10))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		s.fail(w, http.StatusBadRequest, fmt.Errorf("invalid JSON body: %w", err))
		return
	}
	if req.Clear && (req.ExternalReview != "" || req.ExternalReviewer != "") {
		s.fail(w, http.StatusBadRequest, errors.New("clear takes no external_review or external_reviewer"))
		return
	}
	now := time.Now().UTC().Format(time.RFC3339)
	by := taskActor(r).Name
	var next *reviewgates.Gates
	change := reviewgates.Change{Action: reviewgates.ActionClear, At: now, By: by}
	if !req.Clear {
		next = &reviewgates.Gates{ExternalReview: req.ExternalReview, ExternalReviewer: req.ExternalReviewer, SetAt: now, SetBy: by}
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
		if req.Clear && change.Old == nil {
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
