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

	"aimem/internal/adapter"
	"aimem/internal/ident"
	"aimem/internal/processctx"
	"aimem/internal/reviewgates"
	"aimem/internal/teamsession"
)

// projectGatesCmd runs `aimem project gates set|clear|show`: the project's
// review gates record (internal/reviewgates). set and clear run on the hub
// host (admin); show runs on any machine.
func projectGatesCmd(verb string, args []string) error {
	if verb == "show" {
		return projectGatesShow(args, os.Stdout)
	}
	fs := flag.NewFlagSet("project gates "+verb, flag.ContinueOnError)
	fs.Usage = func() { fmt.Fprintln(fs.Output(), projectUsage) }
	p := projectFlag(fs, "project id (required)")
	external := fs.String("external", "", "whether an external review is done: required or none")
	reviewer := fs.String("reviewer", "", "the forge account the external review is posted from (with --external required)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *p == "" || fs.NArg() != 0 {
		return errors.New(projectUsage)
	}
	body := map[string]any{"clear": true}
	if verb == "set" {
		if *external == "" {
			return errors.New(projectUsage)
		}
		body = map[string]any{"external_review": *external}
		if *reviewer != "" {
			body["external_reviewer"] = *reviewer
		}
	} else if *external != "" || *reviewer != "" {
		return errors.New("gates clear takes only --project")
	}
	raw, _ := json.Marshal(body)
	var out struct {
		Action      string             `json:"action"`
		ReviewGates *reviewgates.Gates `json:"review_gates"`
		Previous    *reviewgates.Gates `json:"previous"`
	}
	if err := localJSON(http.MethodPut, "/v1/projects/"+url.PathEscape(*p)+"/review-gates", raw, &out); err != nil {
		return err
	}
	fmt.Printf("%s for project %q\n", out.Action, *p)
	fmt.Printf("  previous: %s\n", reviewgates.Line(out.Previous))
	fmt.Printf("  now:      %s\n", reviewgates.Line(out.ReviewGates))
	return nil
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
	name, err := ident.ProjectHubNameStrict(dir)
	if err != nil || name != "" {
		return false, nil
	}
	hubs, def, err := adapter.LoadHubsStrict(root)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return true, nil
	case err != nil:
		return false, fmt.Errorf("this machine's hub list cannot be used (%v): fix it, or name the hub in the checkout's .aimem.json", err)
	case len(hubs) == 0:
		return false, fmt.Errorf("this machine's hub list (%s) lists no hub: remove the file if this machine has no hub, or add one", filepath.Join(root, "hub.json"))
	case def == "":
		return false, fmt.Errorf("this machine has %d hubs configured and none is the default, and this directory binds none: name the hub in the checkout's .aimem.json, or set a default (aimem hub default NAME)", len(hubs))
	}
	return false, nil
}
