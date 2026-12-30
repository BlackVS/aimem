package main

// The project's own records in `aimem project onboard`: its repository, its
// review gates and its scope owners, written by the routes that `project
// repo set` and `project gates set` use. An absent record is written, an
// equal one is left, and a different one refuses the run before its first
// change: onboard never replaces a record.

import (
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
	var repo struct {
		Repository *repositoryJSON `json:"repository"`
	}
	switch err := localJSON(http.MethodGet, "/v1/projects/"+url.PathEscape(p)+"/repository", nil, &repo); {
	case unknownProject(err):
	case err != nil:
		have.repoErr = plainError(err)
	default:
		have.repo = repo.Repository
	}
	switch ans, err := localReviewGates(p); {
	case unknownProject(err):
	case err != nil:
		have.gatesErr = plainError(err)
	default:
		have.gates, have.owners = ans.ReviewGates, ans.ScopeOwners
	}
	return have
}

// printLine prints one line. A recorded value can hold a control character
// (a repository URL in its scp form), and none reaches the terminal.
func printLine(out io.Writer, format string, args ...any) {
	fmt.Fprintln(out, oneLine(fmt.Sprintf(format, args...)))
}

// plainError is err with its text on one line, as printLine prints it: the
// text can come from the service's answer.
func plainError(err error) error { return errors.New(oneLine(err.Error())) }

// unknownProject is the hub's answer for a project it does not hold. A
// service without the route answers 404 with another text.
func unknownProject(err error) bool {
	return err != nil && strings.Contains(err.Error(), "HTTP 404: unknown project")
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
		_, now, previous, err := putRepository(p, map[string]any{"kind": r.repo.Kind, "url": r.repo.URL, "access": r.repo.Access})
		if err != nil {
			return fmt.Errorf("recording the repository: %w", plainError(err))
		}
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
	if r.gates != nil {
		body["external_review"] = r.gates.ExternalReview
		if r.gates.ExternalReviewer != "" {
			body["external_reviewer"] = r.gates.ExternalReviewer
		}
	}
	if r.owners != nil {
		body["scope_owners"] = r.owners
	}
	if len(body) > 0 {
		// One request, and so one step on the hub, for both.
		got, err := putReviewGates(p, body)
		if err != nil {
			return fmt.Errorf("recording the review gates and the scope owners: %w", plainError(err))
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
			if got.ScopeOwners == nil {
				return errors.New("recording the scope owners: the hub's answer does not name them; check them with aimem project gates show")
			}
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
		have := readProjectRecords(other)
		switch {
		case have.repoErr != nil:
			unread++
		case have.repo == nil || have.repo.Host != host:
		case have.gatesErr != nil:
			unread++
		case have.gates != nil && have.gates.ExternalReviewer != "":
			a := have.gates.ExternalReviewer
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
