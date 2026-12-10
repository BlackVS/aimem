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
	local, err := readsLocalStore(stateRoot())
	if err != nil {
		return fmt.Errorf("%w; unknown, not \"no external review\"", err)
	}
	if local {
		proj, err := projectOrCurrent(*p)
		if err != nil {
			return err
		}
		var out processctx.ReviewGates
		if err := localJSON(http.MethodGet, "/v1/projects/"+url.PathEscape(proj)+"/review-gates", nil, &out); err != nil {
			return fmt.Errorf("project %s's review gates could not be read from this host's store: %w; unknown, not \"no external review\"", proj, err)
		}
		if err := out.Check(); err != nil {
			return fmt.Errorf("project %s's review gates on this host's store are malformed: %w; unknown, not \"no external review\"", proj, err)
		}
		ans = &out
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

// readsLocalStore says whether gates show reads this host's store: only
// outside a team conversation, in a directory with no hub binding, on a
// machine with no hub configured at all. Hubs configured with none
// selected as the default, or a hub list that cannot be read, is not "no
// hub": the source is ambiguous, and the answer is an error.
func readsLocalStore(root string) (bool, error) {
	if os.Getenv(teamsession.EnvVar) != "" {
		return false, nil
	}
	name, err := ident.ProjectHubNameStrict(".")
	if err != nil || name != "" {
		return false, nil
	}
	if _, hub := adapter.ResolveHub(root, ""); hub != nil {
		return false, nil
	}
	hubs, _ := adapter.LoadHubs(root)
	if len(hubs) > 0 {
		return false, fmt.Errorf("this machine has %d hubs configured and none is the default, and this directory binds none: name the hub in the checkout's .aimem.json, or set a default (aimem hub default NAME)", len(hubs))
	}
	// LoadHubs answers no hub also for a list it cannot read: only a missing
	// list, or one that parses (every hub removed), is no hub.
	path := filepath.Join(root, "hub.json")
	raw, err := os.ReadFile(path)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return true, nil
	case err != nil:
		return false, fmt.Errorf("this machine's hub list (%s) cannot be read: %w", path, err)
	case !json.Valid(raw):
		return false, fmt.Errorf("this machine's hub list (%s) cannot be read as one: fix it, or name the hub in the checkout's .aimem.json", path)
	}
	return true, nil
}
