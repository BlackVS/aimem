package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	"aimem/internal/adapter"
	"aimem/internal/ident"
	"aimem/internal/processctx"
	"aimem/internal/reviewgates"
	"aimem/internal/teamsession"
)

// projectGatesCmd runs `aimem project gates set|clear|show`: the project's
// review gates record and its scope owners (internal/reviewgates). set and
// clear run on the hub host (admin); show runs on any machine.
func projectGatesCmd(verb string, args []string) error {
	if verb == "show" {
		return projectGatesShow(args, os.Stdout)
	}
	fs := flag.NewFlagSet("project gates "+verb, flag.ContinueOnError)
	fs.Usage = func() { fmt.Fprintln(fs.Output(), projectUsage) }
	p := projectFlag(fs, "project id (required)")
	external := fs.String("external", "", "whether an external review is done: required or none")
	reviewer := fs.String("reviewer", "", "the forge account the external review is posted from (with --external required)")
	var owners []string
	var noOwners, clearOwners bool
	if verb == "set" {
		fs.Func("scope-owner", "a forge account that is a scope owner (repeat it for each; the accounts given replace the list)", func(v string) error {
			owners = append(owners, v)
			return nil
		})
		fs.BoolVar(&noOwners, "no-scope-owners", false, "record that no scope owner is named")
	} else {
		fs.BoolVar(&clearOwners, "scope-owners", false, "clear the scope owners, not the external review")
	}
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *p == "" || fs.NArg() != 0 {
		return errors.New(projectUsage)
	}
	// An option given with an empty value (an unset shell variable) is not
	// an option left out.
	given := map[string]bool{}
	fs.Visit(func(f *flag.Flag) { given[f.Name] = true })
	body := map[string]any{}
	switch {
	case verb == "clear" && (given["external"] || given["reviewer"]):
		return errors.New("gates clear takes only --project and --scope-owners")
	case verb == "clear" && clearOwners:
		body["clear_scope_owners"] = true
	case verb == "clear":
		body["clear"] = true
	case len(owners) > 0 && noOwners:
		return errors.New("--scope-owner and --no-scope-owners exclude each other")
	case given["external"] && *external == "":
		return errors.New("--external is empty: give required or none")
	case !given["external"] && (given["reviewer"] || len(owners) == 0 && !noOwners):
		return errors.New(projectUsage)
	default:
		if given["external"] {
			body["external_review"] = *external
		}
		if *reviewer != "" {
			body["external_reviewer"] = *reviewer
		}
		if noOwners {
			owners = []string{}
		}
		if owners != nil {
			body["scope_owners"] = owners
		}
	}
	warnNotTheHub()
	out, err := putReviewGates(*p, body)
	if err != nil {
		return err
	}
	if out.Action != "" {
		fmt.Printf("%s for project %q\n", out.Action, *p)
		fmt.Printf("  previous: %s\n", reviewgates.Line(out.Previous))
		fmt.Printf("  now:      %s\n", reviewgates.Line(out.ReviewGates))
	}
	if o := out.ScopeOwners; o != nil {
		fmt.Printf("%s for project %q\n", o.Action, *p)
		fmt.Printf("  previous: %s\n", reviewgates.ScopeOwnersLine(o.Previous))
		fmt.Printf("  now:      %s\n", reviewgates.ScopeOwnersLine(o.Now))
	}
	if body["clear"] == true {
		// The list is its own record: a clear of the external review leaves
		// it, and says so.
		if ans, err := localReviewGates(*p); err != nil {
			fmt.Printf("  the scope owners could not be read (%v): check them with aimem project gates show --project %s\n", err, *p)
		} else if ans.ScopeOwners.Status == reviewgates.StatusSet {
			fmt.Printf("  not cleared: %s (aimem project gates clear --project %s --scope-owners clears them)\n", ans.ScopeOwners.Line(), *p)
		}
	}
	return nil
}

// reviewGatesWritten is the answer to a write: the parts that the request
// named, each with the values after and before it.
type reviewGatesWritten struct {
	Action      string             `json:"action"`
	ReviewGates *reviewgates.Gates `json:"review_gates"`
	Previous    *reviewgates.Gates `json:"previous"`
	ScopeOwners *struct {
		Action   string                   `json:"action"`
		Now      *reviewgates.ScopeOwners `json:"now"`
		Previous *reviewgates.ScopeOwners `json:"previous"`
	} `json:"scope_owners"`
}

// putReviewGates writes the review gates, the scope owners, or both over
// the local socket.
func putReviewGates(project string, body map[string]any) (*reviewGatesWritten, error) {
	raw, _ := json.Marshal(body)
	var out reviewGatesWritten
	if err := localJSON(http.MethodPut, "/v1/projects/"+url.PathEscape(project)+"/review-gates", raw, &out); err != nil {
		return nil, olderThanScopeOwners(err)
	}
	return &out, nil
}

// errOldForScopeOwners is the refusal of a service that does not know the
// scope owners, in words about its age.
var errOldForScopeOwners = errors.New("the aimem service on this host is older than this command and does not keep scope owners; upgrade it, or restart it when the installed aimem is already newer")

// olderThanScopeOwners turns the refusal of a service that does not know
// the scope owners' fields into words about its age. Such a service refuses
// the whole request before it writes.
func olderThanScopeOwners(err error) error {
	for _, field := range []string{"scope_owners", "clear_scope_owners"} {
		if strings.Contains(err.Error(), fmt.Sprintf("field %q: unknown field", field)) {
			return fmt.Errorf("nothing was written: %w (%w)", errOldForScopeOwners, err)
		}
	}
	return err
}

// projectGatesShow prints the project's review gates. In a checkout bound to
// a hub, or in a team conversation, it reads through the hub as a session
// there does; in a directory with no hub binding on a machine with no hub
// (the hub host's admin shell) it reads this host's store. A failed read is
// an error: the answer is then unknown, never "no external review".
func projectGatesShow(args []string, w io.Writer) error {
	fs := flag.NewFlagSet("project gates show", flag.ContinueOnError)
	fs.Usage = func() { fmt.Fprintln(fs.Output(), projectUsage) }
	p := projectFlag(fs, "project id (default: current directory's project)")
	asJSON := fs.Bool("json", false, "print the hub's answer as JSON")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return errors.New(projectUsage)
	}
	var ans *processctx.ReviewGates
	// A team conversation reads through the team's hub, never this host's
	// store.
	local := false
	var err error
	if os.Getenv(teamsession.EnvVar) == "" {
		if local, err = readsLocalStore(".", stateRoot()); err != nil {
			return fmt.Errorf("%w; unknown, not \"no external review\"", err)
		}
	}
	if local {
		proj, err := projectOrCurrent(*p)
		if err != nil {
			return err
		}
		if ans, err = localReviewGates(proj); err != nil {
			return err
		}
	} else {
		if ans, err = processctx.ReadReviewGates(".", stateRoot(), *p); err != nil {
			return fmt.Errorf("%w; unknown, not \"no external review\"", err)
		}
	}
	if *asJSON {
		enc := json.NewEncoder(w)
		enc.SetIndent("", "  ")
		return enc.Encode(ans)
	}
	fmt.Fprintf(w, "review gates for project %s: %s\n", ans.Project, reviewgates.Line(ans.ReviewGates))
	fmt.Fprintln(w, ans.ScopeOwners.Line())
	return nil
}

// localReviewGates reads a project's review gates from this host's store
// over the local socket, checked as every reader checks the hub's answer.
func localReviewGates(project string) (*reviewgates.Answer, error) {
	var raw json.RawMessage
	if err := localJSON(http.MethodGet, "/v1/projects/"+url.PathEscape(project)+"/review-gates", nil, &raw); err != nil {
		return nil, fmt.Errorf("project %s's review gates could not be read from this host's store: %w; unknown, not \"no external review\"", project, err)
	}
	ans, err := reviewgates.Decode(raw, project)
	if err != nil {
		return nil, fmt.Errorf("project %s's review gates on this host's store: %w; unknown, not \"no external review\"", project, err)
	}
	return ans, nil
}

// readsLocalStore says whether a read in dir (gates show, process show)
// goes to this host's store, from the checkout's binding and one load of
// the hub list, and no inference: only in a directory with no hub binding,
// when the hub list does not exist. A default hub is read through (false).
// Every other outcome is an error that names it: a list that cannot be
// read or decoded, a null or malformed entry, a default naming no listed
// hub, an empty list, or several hubs with none selected. A team
// conversation is the caller's decision, not this one's.
func readsLocalStore(dir, root string) (bool, error) {
	h := readHubHere(dir, root)
	switch {
	case h.bindErr != nil || h.bound:
		return false, nil
	case errors.Is(h.listErr, fs.ErrNotExist):
		return true, nil
	case h.listErr != nil:
		return false, fmt.Errorf("this machine's hub list cannot be used (%v): fix it, or name the hub in the checkout's .aimem.json", h.listErr)
	case h.listed == 0:
		return false, fmt.Errorf("this machine's hub list (%s) lists no hub: remove the file if this machine has no hub, or add one", filepath.Join(root, "hub.json"))
	case h.name == "":
		return false, fmt.Errorf("this machine has %d hubs configured and none is the default, and this directory binds none: name the hub in the checkout's .aimem.json, or set a default (aimem hub default NAME)", h.listed)
	}
	return false, nil
}

// hubHere is the hub a directory works with: the one it binds, else the
// machine's default. bindErr and listErr say why it cannot be told.
type hubHere struct {
	name             string // "" when none, or when it cannot be told
	bound            bool   // name is the directory's own binding
	listed           int    // the hubs of the machine's list, read when bound is false
	bindErr, listErr error
}

func readHubHere(dir, root string) hubHere {
	name, err := ident.ProjectHubNameStrict(dir)
	if err != nil || name != "" {
		return hubHere{name: name, bound: err == nil, bindErr: err}
	}
	hubs, def, err := adapter.LoadHubsStrict(root)
	return hubHere{name: def, listed: len(hubs), listErr: err}
}

// warnNotTheHub warns before a command writes a project's record to this
// machine's own store, where the directory works with a hub or that cannot
// be told. It is no refusal: a hub host can list hubs of its own, for its
// peers.
func warnNotTheHub() {
	h := readHubHere(".", stateRoot())
	err := h.bindErr
	if err == nil && !errors.Is(h.listErr, fs.ErrNotExist) {
		err = h.listErr
	}
	switch {
	case err != nil:
		fmt.Fprintf(noticeOut, "warning: it cannot be told whether this directory works with a hub (%v), and this command writes this machine's own store; if it does, run it on the hub host\n", err)
	case h.name != "":
		fmt.Fprintf(noticeOut, "warning: this directory works with the hub %s, and this command writes this machine's own store; run it on the hub host\n", h.name)
	}
}
