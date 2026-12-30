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

	// The scope owners (reviewgates.ScopeOwners), kept and recorded the
	// same way under their own keys and served by the same routes.
	scopeOwnersMetaKey    = "review_scope_owners"
	scopeOwnersHistoryKey = "review_scope_owners_history"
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

func decodeScopeOwners(v string) (*reviewgates.ScopeOwners, error) {
	if v == "" {
		return nil, nil
	}
	var o reviewgates.ScopeOwners
	if err := json.Unmarshal([]byte(v), &o); err != nil {
		return nil, fmt.Errorf("stored scope owners are unreadable: %w", err)
	}
	return &o, nil
}

// storedReviewGates and storedScopeOwners read a stored value to answer it,
// nil when not set. One that names a field twice, or that no set could
// store, is an error, never answered as a policy. A set or a clear decodes
// the old value without these checks, so that it can replace a damaged one,
// and keeps it in the history as it was read.
func storedReviewGates(get func(string) (string, error)) (*reviewgates.Gates, error) {
	v, err := get(reviewGatesMetaKey)
	if err != nil {
		return nil, err
	}
	g, err := decodeReviewGates(v)
	if err != nil || g == nil {
		return nil, err
	}
	if err := soundStored(v, g.CheckStored); err != nil {
		return nil, fmt.Errorf("stored review gates are malformed: %w", err)
	}
	return g, nil
}

func storedScopeOwners(get func(string) (string, error)) (*reviewgates.ScopeOwners, error) {
	v, err := get(scopeOwnersMetaKey)
	if err != nil {
		return nil, err
	}
	o, err := decodeScopeOwners(v)
	if err != nil || o == nil {
		return nil, err
	}
	if err := soundStored(v, o.CheckStored); err != nil {
		return nil, fmt.Errorf("stored scope owners are malformed: %w", err)
	}
	return o, nil
}

func soundStored(v string, check func() error) error {
	if err := reviewgates.NamedOnce([]byte(v)); err != nil {
		return err
	}
	return check()
}

// reviewGatesAnswer is the read's body: the status says set or not_set,
// and a not-set answer carries the note a reader must follow. The scope
// owners have a status of their own.
func reviewGatesAnswer(project string, g *reviewgates.Gates, o *reviewgates.ScopeOwners) map[string]any {
	out := map[string]any{"project": project, "status": reviewgates.StatusSet, "review_gates": g,
		"scope_owners": reviewgates.AnswerScopeOwners(o)}
	if g == nil {
		out["status"] = reviewgates.StatusNotSet
		out["note"] = reviewgates.NotSetNote
	}
	return out
}

// getReviewGates answers the project's review gates; ?history=1 adds the
// recorded changes of the record and of the scope owners, newest first
// (admin only).
func (s *Server) getReviewGates(w http.ResponseWriter, r *http.Request) {
	history := r.URL.Query().Get("history") != ""
	if s.projectReadDenied(w, r, "review gates", history) {
		return
	}
	db := s.processProject(w, r)
	if db == nil {
		return
	}
	cur, err := storedReviewGates(db.GetMeta)
	if err != nil {
		s.fail(w, http.StatusInternalServerError, err)
		return
	}
	owners, err := storedScopeOwners(db.GetMeta)
	if err != nil {
		s.fail(w, http.StatusInternalServerError, err)
		return
	}
	out := reviewGatesAnswer(r.PathValue("p"), cur, owners)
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
		if hist, err = db.GetMeta(scopeOwnersHistoryKey); err != nil {
			s.fail(w, http.StatusInternalServerError, err)
			return
		}
		changes := []reviewgates.ScopeOwnersChange{}
		if hist != "" {
			if err := json.Unmarshal([]byte(hist), &changes); err != nil {
				s.fail(w, http.StatusInternalServerError, fmt.Errorf("stored scope owners history is unreadable: %w", err))
				return
			}
		}
		out["scope_owners_history"] = changes
	}
	s.ok(w, out)
}

var (
	errNoReviewGates = errors.New("no review gates are set for this project")
	errNoScopeOwners = errors.New("no scope owners are set for this project")
)

// addChange puts change first in the bounded history under key.
func addChange[T any](get func(string) (string, error), set func(string, string) error, key, what string, change T) error {
	var hist []T
	h, err := get(key)
	if err != nil {
		return err
	}
	if h != "" {
		if err := json.Unmarshal([]byte(h), &hist); err != nil {
			return fmt.Errorf("stored %s history is unreadable: %w", what, err)
		}
	}
	hist = append([]T{change}, hist...)
	if len(hist) > reviewGatesHistoryMax {
		hist = hist[:reviewGatesHistoryMax]
	}
	raw, err := json.Marshal(hist)
	if err != nil {
		return err
	}
	return set(key, string(raw))
}

// putReviewGates sets or clears the review gates, the scope owners, or
// sets both. Everything one request writes, its history entries included,
// is one storage step, and the repository that external_review required and
// named scope owners need is read in the same step.
func (s *Server) putReviewGates(w http.ResponseWriter, r *http.Request) {
	db := s.processProject(w, r)
	if db == nil {
		return
	}
	// Fields are read by presence, so clear with any other field (null or
	// empty included) is refused, and each present field must hold its
	// own type.
	fields, err := oneObject(w, r, 8<<10)
	if err != nil {
		s.fail(w, http.StatusBadRequest, err)
		return
	}
	var external, reviewer string
	var accounts []string
	var clearing, clearingOwners bool
	for k, v := range fields {
		var err error
		switch k {
		case "external_review":
			err = json.Unmarshal(v, &external)
		case "external_reviewer":
			err = json.Unmarshal(v, &reviewer)
		case "scope_owners":
			err = json.Unmarshal(v, &accounts)
		case "clear":
			err = json.Unmarshal(v, &clearing)
			if err == nil && !clearing {
				err = errors.New("must be true; to set, send external_review instead")
			}
		case "clear_scope_owners":
			err = json.Unmarshal(v, &clearingOwners)
			if err == nil && !clearingOwners {
				err = errors.New("must be true; to set, send scope_owners instead")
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
	_, hasOwners := fields["scope_owners"]
	switch {
	case clearing && len(fields) > 1:
		s.fail(w, http.StatusBadRequest, errors.New("clear takes no other field"))
		return
	case clearingOwners && len(fields) > 1:
		s.fail(w, http.StatusBadRequest, errors.New("clear_scope_owners takes no other field"))
		return
	case hasReviewer && !hasExternal:
		s.fail(w, http.StatusBadRequest, errors.New("external_reviewer needs external_review"))
		return
	case len(fields) == 0:
		s.fail(w, http.StatusBadRequest, errors.New("external_review (required or none), scope_owners, clear or clear_scope_owners is required"))
		return
	}
	now := time.Now().UTC().Format(time.RFC3339)
	by := taskActor(r).Name
	writesGates, writesOwners := clearing || hasExternal, clearingOwners || hasOwners
	var next *reviewgates.Gates
	change := reviewgates.Change{Action: reviewgates.ActionClear, At: now, By: by}
	var owners *reviewgates.ScopeOwners
	ownersChange := reviewgates.ScopeOwnersChange{Action: reviewgates.ActionScopeOwnersClear, At: now, By: by}
	// The fields alone, before the store is read: the repository check
	// follows inside the step.
	if hasExternal {
		next = &reviewgates.Gates{ExternalReview: external, ExternalReviewer: reviewer, SetAt: now, SetBy: by}
		change.Action, change.New = reviewgates.ActionSet, next
		if err := next.Validate(true); err != nil {
			s.fail(w, http.StatusBadRequest, err)
			return
		}
	}
	if hasOwners {
		owners = &reviewgates.ScopeOwners{Accounts: accounts, SetAt: now, SetBy: by}
		ownersChange.Action, ownersChange.New = reviewgates.ActionScopeOwnersSet, owners
		if err := owners.Validate(true); err != nil {
			s.fail(w, http.StatusBadRequest, err)
			return
		}
	}
	err = db.MetaTx(func(get func(string) (string, error), set func(string, string) error) error {
		repo, err := get(repositoryMetaKey)
		if err != nil {
			return err
		}
		if writesGates {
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
			if err := addChange(get, set, reviewGatesHistoryKey, "review gates", change); err != nil {
				return err
			}
		}
		if writesOwners {
			v, err := get(scopeOwnersMetaKey)
			if err != nil {
				return err
			}
			if ownersChange.Old, err = decodeScopeOwners(v); err != nil {
				return err
			}
			if clearingOwners && ownersChange.Old == nil {
				return errNoScopeOwners
			}
			value := ""
			if owners != nil {
				if err := owners.Validate(repo != ""); err != nil {
					return err
				}
				raw, err := json.Marshal(owners)
				if err != nil {
					return err
				}
				value = string(raw)
			}
			if err := set(scopeOwnersMetaKey, value); err != nil {
				return err
			}
			return addChange(get, set, scopeOwnersHistoryKey, "scope owners", ownersChange)
		}
		return nil
	})
	switch {
	case errors.Is(err, errNoReviewGates), errors.Is(err, errNoScopeOwners):
		s.fail(w, http.StatusNotFound, err)
		return
	case errors.Is(err, reviewgates.ErrNeedsRepository), errors.Is(err, reviewgates.ErrScopeOwnersNeedRepository):
		s.fail(w, http.StatusConflict, err)
		return
	case err != nil:
		s.fail(w, http.StatusInternalServerError, err)
		return
	}
	out := map[string]any{"project": r.PathValue("p")}
	if writesGates {
		s.log.Info("project review gates changed", "project", r.PathValue("p"), "action", change.Action, "by", by)
		out["action"], out["review_gates"], out["previous"] = change.Action, next, change.Old
	}
	if writesOwners {
		s.log.Info("project scope owners changed", "project", r.PathValue("p"), "action", ownersChange.Action, "by", by)
		out["scope_owners"] = map[string]any{"action": ownersChange.Action, "now": owners, "previous": ownersChange.Old}
	}
	s.ok(w, out)
}
