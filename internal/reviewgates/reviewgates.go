// Package reviewgates is a project's review gates record: the hub property
// that says whether an external review is done for the project's pull
// requests, and from which forge account it is posted. A person sets it on
// the hub; anyone who can read the project reads it. A project without the
// record is "not set": unknown, never "no external review".
//
// The record describes review on a forge. A project with no forge (no
// repository record) records external_review none. It does not name whose
// other reviews count (members, the architect) and holds no review count:
// a consumer derives the count from external_review and the review rule,
// which counts a review only from an identity other than the pull
// request's author.
package reviewgates

import (
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
)

// The values of external_review.
const (
	Required = "required"
	None     = "none"
)

// ExternalReviews are the accepted values of external_review.
var ExternalReviews = []string{Required, None}

// The answer's status: set, or not set (the record is absent).
const (
	StatusSet    = "set"
	StatusNotSet = "not_set"
)

// NotSetNote is the one wording of the not-set answer, used by the hub's
// answer, the CLI and the MCP tool: a reader treats it as unknown.
const NotSetNote = `not set: unknown, ask the person; never read it as "no external review"`

// Gates is the stored record.
type Gates struct {
	ExternalReview   string `json:"external_review"`
	ExternalReviewer string `json:"external_reviewer,omitempty"`
	SetAt            string `json:"set_at,omitempty"`
	SetBy            string `json:"set_by,omitempty"`
}

// Change is one audited set or clear, kept in the project's bounded
// review gates history with the values before and after.
type Change struct {
	Action string `json:"action"`
	At     string `json:"at"`
	By     string `json:"by"`
	Old    *Gates `json:"old"`
	New    *Gates `json:"new"`
}

// The audited actions of a change.
const (
	ActionSet   = "project.review_gates.set"
	ActionClear = "project.review_gates.clear"
)

// login is a forge account name as GitHub, Gitea and GitLab allow them,
// with an app account's [bot] suffix.
var login = regexp.MustCompile(`^[A-Za-z0-9](?:[A-Za-z0-9._-]{0,98}[A-Za-z0-9_])?(?:\[bot\])?$`)

// ErrNeedsRepository refuses external_review required for a project with
// no repository record: the external reviewer is an account on that forge.
var ErrNeedsRepository = errors.New(`external_review required needs the project's repository: the external reviewer is an account on its forge (aimem project repo set); a project with no forge records external_review none`)

// Validate checks the record's own fields; hasRepository says whether the
// project has a repository record, which required needs.
func (g Gates) Validate(hasRepository bool) error {
	if !slices.Contains(ExternalReviews, g.ExternalReview) {
		return fmt.Errorf("external_review must be one of %s", strings.Join(ExternalReviews, ", "))
	}
	if g.ExternalReview == None {
		if g.ExternalReviewer != "" {
			return errors.New("external_review none takes no external_reviewer")
		}
		return nil
	}
	if g.ExternalReviewer == "" {
		return errors.New("external_review required needs external_reviewer: the forge account the external review is posted from")
	}
	if !login.MatchString(g.ExternalReviewer) {
		return errors.New("external_reviewer must be a forge account name (letters, digits, '.', '_' and '-', at most 100 characters, an optional [bot] suffix)")
	}
	if !hasRepository {
		return ErrNeedsRepository
	}
	return nil
}

// CheckStored checks a record read back from the hub or a store: its
// fields as Validate checks them, without the repository, since a stored
// required record outlives a cleared repository.
func (g Gates) CheckStored() error {
	return g.Validate(true)
}

// Line is the record in one line of text, the not-set wording when g is
// nil. A record CheckStored refuses is never shown as a policy.
func Line(g *Gates) string {
	if g == nil {
		return NotSetNote
	}
	if err := g.CheckStored(); err != nil {
		return "malformed (" + err.Error() + "): unknown, ask the person"
	}
	if g.ExternalReview == None {
		return "external review: none"
	}
	return "external review: required, posted from the forge account " + g.ExternalReviewer
}

// Answer is the hub's answer to a read: Status set or not_set, the record
// when set, and the note a not-set answer carries. Every reader gets
// it from Decode, the only way to accept an answer: one that parses but
// names a field twice, disagrees with itself, or holds a record no set
// could store is an error, never a policy.
type Answer struct {
	Project     string `json:"project"`
	Status      string `json:"status"`
	ReviewGates *Gates `json:"review_gates"`
	Note        string `json:"note,omitempty"`
	// ScopeOwners is the project's list of scope owners, whatever Status
	// says of the record. An accepted answer always has it.
	ScopeOwners *ScopeOwnersAnswer `json:"scope_owners"`
}

// check refuses an answer for another project than the one asked for, one
// whose status and record disagree, whose status is unknown, or whose
// record CheckStored refuses. The note is not checked: no reader shows the
// hub's note (see accept).
func (a *Answer) check(project string) error {
	if a.Project != project {
		return fmt.Errorf("the answer is for project %q, not %q", a.Project, project)
	}
	switch a.Status {
	case StatusNotSet:
		if a.ReviewGates != nil {
			return errors.New("status not_set with a record")
		}
		return nil
	case StatusSet:
		if a.ReviewGates == nil {
			return errors.New("status set without a record")
		}
		return a.ReviewGates.CheckStored()
	}
	return fmt.Errorf("unknown status %q", a.Status)
}

// accept checks the answer for project, the scope owners included, and
// replaces its notes with the reader's own: NotSetNote for not_set, none for
// set. The status decides what a reader says; a note that came from the hub
// is never shown or relayed, so a reworded or misleading one cannot reach
// the person.
func (a *Answer) accept(project string) error {
	if err := a.check(project); err != nil {
		return err
	}
	owners, err := a.ScopeOwners.accept()
	if err != nil {
		return err
	}
	a.ScopeOwners = owners
	a.Note = ""
	if a.Status == StatusNotSet {
		a.Note = NotSetNote
	}
	return nil
}

// Decode reads an answer for project from raw and accepts it. A value that
// is not JSON or has a wrong type is refused with the decoder's own error.
func Decode(raw []byte, project string) (*Answer, error) {
	var a Answer
	if err := json.Unmarshal(raw, &a); err != nil {
		return nil, fmt.Errorf("the answer is not a review gates answer: %w", err)
	}
	if err := NamedOnce(raw); err != nil {
		return nil, fmt.Errorf("the answer is malformed: %w", err)
	}
	if err := a.accept(project); err != nil {
		return nil, fmt.Errorf("the answer is malformed: %w", err)
	}
	return &a, nil
}
