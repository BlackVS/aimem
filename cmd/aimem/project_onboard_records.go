package main

// The project's own records in `aimem project onboard`: its repository, its
// review gates and its scope owners, written by the routes that `project
// repo set` and `project gates set` use. An absent record is written, an
// equal one is left, and a different one refuses the run before its first
// change: onboard never replaces a record.

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"unicode/utf8"

	"aimem/internal/projectrepo"
	"aimem/internal/reviewgates"
	"aimem/internal/store"
)

// onboardRecords is what one run names. An option that was not given
// leaves its part nil: the record is then only printed.
type onboardRecords struct {
	repo   *projectrepo.Repository
	gates  *reviewgates.Gates
	owners []string
}

// recordFlags adds the options of the records to fs; the function it
// returns reads them after fs.Parse and checks their values as the hub
// will.
func recordFlags(fs *flag.FlagSet) func() (onboardRecords, error) {
	kind := fs.String("repo-kind", "", "")
	cloneURL := fs.String("repo-url", "", "")
	external := fs.String("external", "", "")
	reviewer := fs.String("reviewer", "", "")
	var owners []string
	fs.Func("scope-owner", "", func(v string) error {
		owners = append(owners, v)
		return nil
	})
	return func() (onboardRecords, error) {
		// An option given with an empty value (an unset shell variable) is
		// not an option left out.
		given := map[string]bool{}
		fs.Visit(func(f *flag.Flag) { given[f.Name] = true })
		r := onboardRecords{owners: owners}
		for _, o := range [][2]string{{"repo-kind", *kind}, {"repo-url", *cloneURL}, {"external", *external}, {"reviewer", *reviewer}} {
			if given[o[0]] && o[1] == "" {
				return r, fmt.Errorf("--%s is empty: give a value, or leave the option out", o[0])
			}
		}
		if given["repo-kind"] != given["repo-url"] {
			return r, errors.New("--repo-kind and --repo-url go together")
		}
		if given["reviewer"] && !given["external"] {
			return r, errors.New("--reviewer goes with --external required")
		}
		if given["repo-url"] {
			r.repo = &projectrepo.Repository{Kind: *kind, URL: *cloneURL, Access: "write"}
			if err := r.repo.Validate(); err != nil {
				return r, fmt.Errorf("the repository: %w", err)
			}
			if !utf8.ValidString(*cloneURL) {
				return r, errors.New("the repository: url must be valid UTF-8")
			}
		}
		if given["external"] {
			r.gates = &reviewgates.Gates{ExternalReview: *external, ExternalReviewer: *reviewer}
			if err := r.gates.Validate(true); err != nil {
				return r, fmt.Errorf("the review gates: %w", err)
			}
		}
		if owners != nil {
			if err := (reviewgates.ScopeOwners{Accounts: owners}).Validate(true); err != nil {
				return r, fmt.Errorf("the scope owners: %w", err)
			}
		}
		return r, nil
	}
}

// projectRecords is what the hub holds, or why it could not be read. The
// gates and the owners come in one answer.
type projectRecords struct {
	repo     *repositoryJSON
	repoErr  error
	gates    *reviewgates.Gates
	owners   *reviewgates.ScopeOwnersAnswer
	gatesErr error
}

// readProjectRecords reads the records of p. A project that the hub does
// not know yet has none; another failure is kept with its record.
func readProjectRecords(p string) projectRecords {
	have := projectRecords{owners: reviewgates.AnswerScopeOwners(nil)}
	have.repo, have.repoErr = readRepository(p)
	switch ans, err := localReviewGates(p); {
	case unknownProject(err):
	case err != nil:
		have.gatesErr = plainError(err)
	default:
		have.gates, have.owners = ans.ReviewGates, ans.ScopeOwners
	}
	return have
}

// readRepository reads the repository of p: nil when none is recorded, or
// when the hub does not know p.
func readRepository(p string) (*repositoryJSON, error) {
	var raw json.RawMessage
	err := localJSON(http.MethodGet, "/v1/projects/"+url.PathEscape(p)+"/repository", nil, &raw)
	if unknownProject(err) {
		return nil, nil
	}
	if err == nil {
		err = completeAnswer(raw, p, "repository")
	}
	var ans struct {
		Repository *repositoryJSON `json:"repository"`
	}
	if err == nil {
		err = json.Unmarshal(raw, &ans)
	}
	if err == nil && !ans.Repository.whole() {
		err = errors.New("the answer names a repository without its kind, url or access")
	}
	if err != nil {
		return nil, plainError(err)
	}
	return ans.Repository, nil
}

// whole reports whether r is none, or names all that a record holds.
func (r *repositoryJSON) whole() bool {
	return r == nil || r.Kind != "" && r.URL != "" && r.Access != ""
}

// completeAnswer checks that a 200 of the routes of the three records is
// about project and carries each field, null included. A field that is
// missing says nothing, and is never "not set".
func completeAnswer(raw []byte, project string, fields ...string) error {
	if err := reviewgates.NamedOnce(raw); err != nil {
		return fmt.Errorf("the answer is malformed: %w", err)
	}
	var ans map[string]json.RawMessage
	if err := json.Unmarshal(raw, &ans); err != nil {
		return fmt.Errorf("the answer is malformed: %w", err)
	}
	var name string
	if json.Unmarshal(ans["project"], &name) != nil || name != project {
		return fmt.Errorf("the answer is not for project %q", project)
	}
	for _, f := range fields {
		if _, ok := ans[f]; !ok {
			return fmt.Errorf("the answer has no field %q", f)
		}
	}
	return nil
}

// writeRecord sends a write of what and decodes the hub's answer into out.
// check says whether the answer names what the hub holds now and held
// before. A refusal (4xx) wrote nothing; after every other end without
// that answer the outcome is not known, and the error says so.
func writeRecord(p, route, what string, body map[string]any, out any, check func(raw []byte) error) error {
	raw, _ := json.Marshal(body)
	var ans json.RawMessage
	err := localJSON(http.MethodPut, "/v1/projects/"+url.PathEscape(p)+route, raw, &ans)
	var refused *httpError
	if errors.As(err, &refused) && refused.status/100 == 4 {
		return fmt.Errorf("recording %s: %w", what, plainError(olderThanScopeOwners(err)))
	}
	if err == nil {
		err = json.Unmarshal(ans, out)
	}
	if err == nil {
		err = check(ans)
	}
	if err != nil {
		return fmt.Errorf("recording %s: %w\nit is not known whether the value was recorded, nor whether it replaced one that another command recorded meanwhile\nto see what is recorded now, with who set it and when: aimem project show --project %s", what, plainError(err), oneLine(shellArg(p, false)))
	}
	return nil
}

var (
	errOtherValue = errors.New("the answer does not name the value that was sent")
	errNoPrevious = errors.New("the answer does not name the value before")
)

// printLine prints one line. A recorded value can hold a control character
// (a repository URL in its scp form), and none reaches the terminal.
func printLine(out io.Writer, format string, args ...any) {
	fmt.Fprintln(out, oneLine(fmt.Sprintf(format, args...)))
}

// plainError is err with its text on one line, as printLine prints it: the
// text can come from the service's answer.
func plainError(err error) error { return errors.New(oneLine(err.Error())) }

// unknownProject is the hub's answer for a project it does not hold: its
// status and its whole reason, never an error that only quotes them. A
// service without the route answers 404 with another text.
func unknownProject(err error) bool {
	var answer *httpError
	return errors.As(err, &answer) && answer.status == http.StatusNotFound && answer.text == "unknown project"
}

// check compares what the run names with what the hub holds, before the
// first change. An equal record leaves the run's part nil, so what is left
// is what to write.
func (r onboardRecords) check(p string, have projectRecords) (onboardRecords, error) {
	needsRepo := r.gates != nil && r.gates.ExternalReview == reviewgates.Required || r.owners != nil
	if have.repoErr != nil && (r.repo != nil || needsRepo) {
		return r, fmt.Errorf("the project's repository could not be read: %w", have.repoErr)
	}
	if have.gatesErr != nil && (r.gates != nil || r.owners != nil) {
		return r, have.gatesErr
	}
	if needsRepo && r.repo == nil && have.repo == nil {
		return r, errors.New("--external required and --scope-owner need the project's repository, since they name accounts on its forge: give --repo-kind and --repo-url too")
	}
	if r.owners != nil && have.owners.Note == reviewgates.ScopeOwnersNotReportedNote {
		return r, errOldForScopeOwners
	}
	var differ []string
	if r.repo != nil && have.repo != nil {
		if have.repo.Kind != r.repo.Kind || have.repo.URL != r.repo.URL {
			differ = append(differ, fmt.Sprintf("its repository is %s, and this run names %s %s; to change it: aimem project repo set --project %s --kind %s --url %s",
				have.repo.line(), r.repo.Kind, r.repo.URL, shellArg(p, false), r.repo.Kind, shellArg(r.repo.URL, false)))
		}
		r.repo = nil
	}
	if r.gates != nil && have.gates != nil {
		if have.gates.ExternalReview != r.gates.ExternalReview || !reviewgates.SameAccount(have.gates.ExternalReviewer, r.gates.ExternalReviewer) {
			change := "aimem project gates set --project " + shellArg(p, false) + " --external " + r.gates.ExternalReview
			if r.gates.ExternalReviewer != "" {
				change += " --reviewer " + shellArg(r.gates.ExternalReviewer, false)
			}
			differ = append(differ, fmt.Sprintf("its review gates are %q, and this run names %q; to change them: %s",
				reviewgates.Line(have.gates), reviewgates.Line(r.gates), change))
		}
		r.gates = nil
	}
	if r.owners != nil && have.owners.Status == reviewgates.StatusSet {
		if !reviewgates.SameAccounts(have.owners.Accounts, r.owners) {
			change := "aimem project gates set --project " + shellArg(p, false)
			for _, o := range r.owners {
				change += " --scope-owner " + shellArg(o, false)
			}
			differ = append(differ, fmt.Sprintf("its scope owners are %q, and this run names %q; to replace the list: %s",
				ownersText(have.owners), strings.Join(r.owners, ", "), change))
		}
		r.owners = nil
	}
	for i, d := range differ {
		differ[i] = oneLine(d)
	}
	if differ != nil {
		return r, fmt.Errorf("project %s records other values, and onboard never replaces a record:\n  %s", p, strings.Join(differ, "\n  "))
	}
	return r, nil
}

// ownersText is the list without its heading.
func ownersText(o *reviewgates.ScopeOwnersAnswer) string {
	return strings.TrimPrefix(o.Line(), "scope owners: ")
}

// record writes what check left to write and prints a line for each
// record. named is what the run named, before check.
func (r onboardRecords) record(out io.Writer, p string, named onboardRecords, have projectRecords) error {
	switch {
	case r.repo != nil:
		var got repositoryWritten
		err := writeRecord(p, "/repository", "the repository", map[string]any{"kind": r.repo.Kind, "url": r.repo.URL, "access": r.repo.Access}, &got, func(raw []byte) error {
			if n := got.Repository; n == nil || n.Kind != r.repo.Kind || n.URL != r.repo.URL || n.Access != r.repo.Access {
				return errOtherValue
			}
			if !got.Previous.whole() {
				return errNoPrevious
			}
			return completeAnswer(raw, p, "previous")
		})
		if err != nil {
			return err
		}
		now, previous := got.Repository, got.Previous
		have.repo = now
		if previous != nil && (previous.Kind != now.Kind || previous.URL != now.URL || previous.Access != now.Access) {
			return replaced(out, "repository", previous.line(), now.line())
		}
		printLine(out, "  repository: recorded, %s", now.line())
		var gates *reviewgates.Gates
		var owners []string
		if named.gates == nil {
			gates = have.gates
		}
		if named.owners == nil {
			owners = have.owners.Accounts
		}
		remindAccounts(out, p, gates, owners)
	case have.repoErr != nil:
		printLine(out, "  repository: unknown (%v)", have.repoErr)
	case have.repo != nil:
		printLine(out, "  repository: already recorded, %s", have.repo.line())
	default:
		printLine(out, "  repository: not set (--repo-kind and --repo-url record it)")
	}

	body := map[string]any{}
	var names, fields []string
	if r.gates != nil {
		body["external_review"] = r.gates.ExternalReview
		if r.gates.ExternalReviewer != "" {
			body["external_reviewer"] = r.gates.ExternalReviewer
		}
		names, fields = append(names, "the review gates"), append(fields, "previous")
	}
	if r.owners != nil {
		body["scope_owners"] = r.owners
		names, fields = append(names, "the scope owners"), append(fields, "scope_owners")
	}
	if len(body) > 0 {
		// One request, and so one step on the hub, for both.
		var got reviewGatesWritten
		err := writeRecord(p, "/review-gates", strings.Join(names, " and "), body, &got, func(raw []byte) error {
			if n := got.ReviewGates; r.gates != nil && (n == nil || n.ExternalReview != r.gates.ExternalReview || n.ExternalReviewer != r.gates.ExternalReviewer) {
				return errOtherValue
			}
			if o := got.ScopeOwners; r.owners != nil && (o == nil || o.Now == nil || !slices.Equal(o.Now.Accounts, r.owners)) {
				return errOtherValue
			}
			if r.owners != nil {
				var part struct {
					ScopeOwners map[string]json.RawMessage `json:"scope_owners"`
				}
				if err := json.Unmarshal(raw, &part); err != nil {
					return err
				}
				if _, ok := part.ScopeOwners["previous"]; !ok || got.ScopeOwners.Previous != nil && got.ScopeOwners.Previous.Accounts == nil {
					return errNoPrevious
				}
			}
			return completeAnswer(raw, p, fields...)
		})
		if err != nil {
			return err
		}
		var other error
		if r.gates != nil {
			if old := got.Previous; old != nil && (old.ExternalReview != r.gates.ExternalReview || !reviewgates.SameAccount(old.ExternalReviewer, r.gates.ExternalReviewer)) {
				other = replaced(out, "review gates", reviewgates.Line(old), reviewgates.Line(got.ReviewGates))
			} else {
				printLine(out, "  review gates: recorded, %s", reviewgates.Line(got.ReviewGates))
			}
		}
		if r.owners != nil {
			now, old := reviewgates.AnswerScopeOwners(got.ScopeOwners.Now), got.ScopeOwners.Previous
			if old != nil && !reviewgates.SameAccounts(old.Accounts, r.owners) {
				other = replaced(out, "scope owners", ownersText(reviewgates.AnswerScopeOwners(old)), ownersText(now))
			} else {
				printLine(out, "  scope owners: recorded, %s", ownersText(now))
			}
		}
		if other != nil {
			return other
		}
	}
	if have.gatesErr != nil {
		printLine(out, "  review gates and scope owners: unknown (%v)", have.gatesErr)
		return nil
	}
	if r.gates == nil {
		if have.gates != nil {
			printLine(out, "  review gates: already recorded, %s", reviewgates.Line(have.gates))
		} else {
			printLine(out, "  review gates: %s", reviewgates.Line(nil))
			if have.repo != nil {
				printReviewerHint(out, p, have.repo.Host)
			}
		}
	}
	if r.owners == nil {
		if have.owners.Status == reviewgates.StatusSet {
			printLine(out, "  scope owners: already recorded, %s", ownersText(have.owners))
		} else {
			printLine(out, "  scope owners: %s", ownersText(have.owners))
		}
	}
	return nil
}

// replaced says that a value another command wrote between this run's
// check and its write is gone, and is the run's error.
func replaced(out io.Writer, record, previous, now string) error {
	printLine(out, "  %s: REPLACED", record)
	printLine(out, "    previous: %s", previous)
	printLine(out, "    now:      %s", now)
	return fmt.Errorf("another command recorded the %s while this one ran, and this run replaced its value: decide which of the two is right", record)
}

// maxHintAccounts bounds the accounts the hint names.
const maxHintAccounts = 8

// printReviewerHint names the external reviewers that the hub's other
// projects on the same forge host record. It is a hint: onboard never picks
// one.
func printReviewerHint(out io.Writer, p, host string) {
	how := "--external required --reviewer ACCOUNT, or --external none, records them"
	var all struct {
		Projects []string `json:"projects"`
	}
	if err := localJSON(http.MethodGet, "/v1/projects", nil, &all); err != nil {
		printLine(out, "    %s; the hub's other projects could not be read (%v)", how, err)
		return
	}
	var accounts []string
	unread := 0
	for _, other := range all.Projects {
		if other == p || store.IsReservedProject(other) {
			continue
		}
		repo, err := readRepository(other)
		if err != nil {
			unread++
			continue
		}
		if repo == nil || repo.Host != host {
			continue
		}
		switch ans, err := localReviewGates(other); {
		case unknownProject(err):
		case err != nil:
			unread++
		case ans.ReviewGates != nil && ans.ReviewGates.ExternalReviewer != "":
			a := ans.ReviewGates.ExternalReviewer
			if !slices.ContainsFunc(accounts, func(b string) bool { return reviewgates.SameAccount(a, b) }) {
				accounts = append(accounts, a)
			}
		}
	}
	printLine(out, "    %s", how)
	if len(accounts) > 0 {
		slices.SortFunc(accounts, func(a, b string) int { return strings.Compare(strings.ToLower(a), strings.ToLower(b)) })
		more := ""
		if n := len(accounts) - maxHintAccounts; n > 0 {
			accounts, more = accounts[:maxHintAccounts], fmt.Sprintf(" and %d more", n)
		}
		printLine(out, "    this hub's other projects on %s name as their external reviewer: %s%s", host, strings.Join(accounts, ", "), more)
	}
	if unread > 0 {
		printLine(out, "    projects whose records could not be read, and are left out here: %d", unread)
	}
}
