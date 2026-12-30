package reviewgates

import (
	"errors"
	"fmt"
	"strings"
)

// The scope owners are the forge accounts whose word on a pull request's
// scope binds a repeat review. They are answered with the review gates and
// stored beside them, under a key of their own: a project can name them
// before it has a review gates record, and a hub older than the list
// rewrites that record without knowing of them. How a review tool uses the
// list is the tool's.

// MaxScopeOwners is the most accounts a project names.
const MaxScopeOwners = 16

// The wordings of a list that is not set: ScopeOwnersNotSetNote from a hub
// that keeps the list, ScopeOwnersNotReportedNote from an older one, whose
// answer has no scope_owners.
const (
	ScopeOwnersNotSetNote      = `not set: unknown, ask the person; never read it as "none named"`
	ScopeOwnersNotReportedNote = `not set: this hub is older than the list and does not report it; ask the person, and never read it as "none named"`
)

// The audited actions of a change of the list.
const (
	ActionScopeOwnersSet   = "project.scope_owners.set"
	ActionScopeOwnersClear = "project.scope_owners.clear"
)

// ErrScopeOwnersNeedRepository refuses named accounts for a project with no
// repository record: they are accounts on its forge.
var ErrScopeOwnersNeedRepository = errors.New(`naming scope owners needs the project's repository: they are accounts on its forge (aimem project repo set)`)

// ScopeOwners is the stored list. An empty list says that the person named
// none; a project without the record is "not set".
type ScopeOwners struct {
	Accounts []string `json:"accounts"`
	SetAt    string   `json:"set_at,omitempty"`
	SetBy    string   `json:"set_by,omitempty"`
}

// ScopeOwnersChange is one audited set or clear of the list, with the
// values before and after.
type ScopeOwnersChange struct {
	Action string       `json:"action"`
	At     string       `json:"at"`
	By     string       `json:"by"`
	Old    *ScopeOwners `json:"old"`
	New    *ScopeOwners `json:"new"`
}

// Validate checks the list; hasRepository says whether the project has a
// repository record, which named accounts need. A malformed name is given
// by its place in the list and never repeated.
func (o ScopeOwners) Validate(hasRepository bool) error {
	if o.Accounts == nil {
		return errors.New("scope_owners must be a list of forge accounts")
	}
	if len(o.Accounts) > MaxScopeOwners {
		return fmt.Errorf("at most %d scope owners can be named", MaxScopeOwners)
	}
	seen := map[string]bool{}
	for i, a := range o.Accounts {
		switch {
		case a == "":
			return fmt.Errorf("scope owner %d is empty", i+1)
		case strings.HasPrefix(a, "@"):
			return fmt.Errorf("scope owner %d must be given without the leading @", i+1)
		case strings.ContainsAny(a, ", "):
			return fmt.Errorf("scope owner %d has a comma or a space: give each account on its own (--scope-owner once for each)", i+1)
		case !login.MatchString(a):
			return fmt.Errorf("scope owner %d must be a forge account name: letters, digits, '.', '_' and '-', first a letter or a digit, last not '.' or '-', at most 100 characters, an optional [bot] suffix", i+1)
		case seen[foldAccount(a)]:
			return fmt.Errorf("scope owner %d names %s a second time (letter case does not count)", i+1, a)
		}
		seen[foldAccount(a)] = true
	}
	if len(o.Accounts) > 0 && !hasRepository {
		return ErrScopeOwnersNeedRepository
	}
	return nil
}

// foldAccount is the form in which two spellings of one forge account are
// equal: forges compare logins without letter case, and a checked name is
// ASCII.
func foldAccount(a string) string { return strings.ToLower(a) }

// SameAccount reports whether two checked names are one forge account.
func SameAccount(a, b string) bool { return foldAccount(a) == foldAccount(b) }

// SameAccounts reports whether two checked lists name the same accounts,
// in any order. Neither names one twice (Validate).
func SameAccounts(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	in := map[string]bool{}
	for _, x := range a {
		in[foldAccount(x)] = true
	}
	for _, x := range b {
		if !in[foldAccount(x)] {
			return false
		}
	}
	return true
}

// CheckStored checks a list read back, without the repository, since named
// accounts outlive a cleared repository.
func (o ScopeOwners) CheckStored() error {
	return o.Validate(true)
}

// ScopeOwnersLine is the list in one line of text, the not-set wording when
// o is nil.
func ScopeOwnersLine(o *ScopeOwners) string {
	if o == nil {
		return "scope owners: " + ScopeOwnersNotSetNote
	}
	if err := o.CheckStored(); err != nil {
		return "scope owners: malformed (" + err.Error() + "): unknown, ask the person"
	}
	if len(o.Accounts) == 0 {
		return "scope owners: none named"
	}
	return "scope owners: " + strings.Join(o.Accounts, ", ")
}

// ScopeOwnersAnswer is the list in the answer to a read: Status set with
// the accounts (none named is an empty list), or not_set with null.
type ScopeOwnersAnswer struct {
	Status   string   `json:"status"`
	Accounts []string `json:"accounts"`
	SetAt    string   `json:"set_at,omitempty"`
	SetBy    string   `json:"set_by,omitempty"`
	Note     string   `json:"note,omitempty"`
}

// AnswerScopeOwners is the answer for a stored list, nil when not set.
func AnswerScopeOwners(o *ScopeOwners) *ScopeOwnersAnswer {
	if o == nil {
		return &ScopeOwnersAnswer{Status: StatusNotSet, Note: ScopeOwnersNotSetNote}
	}
	return &ScopeOwnersAnswer{Status: StatusSet, Accounts: o.Accounts, SetAt: o.SetAt, SetBy: o.SetBy}
}

// accept checks the answered list and replaces its note with the reader's
// own. A nil answer comes from a hub older than the list.
func (a *ScopeOwnersAnswer) accept() (*ScopeOwnersAnswer, error) {
	switch {
	case a == nil:
		return &ScopeOwnersAnswer{Status: StatusNotSet, Note: ScopeOwnersNotReportedNote}, nil
	case a.Status == StatusNotSet:
		if a.Accounts != nil {
			return nil, errors.New("scope owners with status not_set and a list")
		}
		return AnswerScopeOwners(nil), nil
	case a.Status == StatusSet:
		o := ScopeOwners{Accounts: a.Accounts, SetAt: a.SetAt, SetBy: a.SetBy}
		if err := o.CheckStored(); err != nil {
			return nil, err
		}
		return AnswerScopeOwners(&o), nil
	}
	return nil, fmt.Errorf("scope owners with the unknown status %q", a.Status)
}

// Line is an accepted answer's list in one line of text.
func (a *ScopeOwnersAnswer) Line() string {
	if a.Status == StatusNotSet {
		return "scope owners: " + a.Note
	}
	return ScopeOwnersLine(&ScopeOwners{Accounts: a.Accounts})
}
