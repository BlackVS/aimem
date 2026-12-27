package main

import (
	"fmt"
	"os"
	"time"

	"aimem/internal/curate"
	"aimem/internal/curation"
	"aimem/internal/store"
)

// allRun gathers how one `aimem curate --all` goes, for the record the
// health answer reads (internal/curation).
type allRun struct {
	res    curation.Result
	failed []string // the projects whose events the run left unread
}

// severity orders the classes: a run that met several is recorded under the
// one that holds back the most.
var severity = map[string]int{
	curation.ProjectBudget: 1, curation.Other: 2, curation.ProviderError: 3, curation.Unreachable: 4,
	curation.BudgetUnpriced: 5, curation.Budget: 6, curation.NoCredit: 7, curation.KeyRefused: 8,
	curation.NotConfigured: 9,
}

// read counts a project the run read at least one batch of.
func (a *allRun) read() { a.res.Projects++; a.res.Read++ }

// fail counts a project that ended with err; read says whether the project
// was counted by read before. rest are the projects a refusal keeps the run
// from.
func (a *allRun) fail(project string, read bool, err error, rest []string) {
	if !read {
		a.res.Projects++
	}
	a.res.Failed++
	a.failed = append(append(a.failed, project), rest...)
	class, call, status, window := curate.Classify(err)
	if severity[class] > severity[a.res.Class] {
		a.res.Class, a.res.Call, a.res.Status, a.res.Window = class, call, status, window
	}
}

// result settles the outcome. A refusal of the provider and the hub's own
// budget stop every later run too, so they fail the run even when it read
// some projects first. A project's own cap stops that project alone.
func (a *allRun) result() curation.Result {
	r := a.res
	switch r.Class {
	case "":
		r.Outcome = curation.Idle
		if r.Read > 0 {
			r.Outcome = curation.OK
		}
	case curation.ProjectBudget:
		r.Outcome = curation.Partly
	case curation.Other, curation.ProviderError, curation.Unreachable:
		r.Outcome = curation.Failed
		if r.Read > 0 {
			r.Outcome = curation.Partly
		}
	default:
		r.Outcome = curation.Failed
	}
	return r
}

// record writes the end of the run. runErr is an error that stopped it
// outside of any project. A record that cannot be written is said on
// standard error and changes nothing about the run.
func (a *allRun) record(root string, reg *store.Registry, runErr error) {
	r := a.result()
	if runErr != nil && a.res.Class == "" {
		class, call, status, window := curate.Classify(runErr)
		r.Outcome, r.Class, r.Call, r.Status, r.Window = curation.Failed, class, call, status, window
		if unset, ok := backendErrorKind(runErr); ok {
			r.Class = curation.NotConfigured
			if unset {
				r.Outcome = curation.Off
			}
		}
	}
	if reg != nil {
		for _, p := range a.failed {
			if n, err := curate.Unread(reg, root, p); err == nil {
				r.Waiting += n
			}
		}
	}
	interval, err := curation.ParseInterval(os.Getenv(curation.IntervalEnv))
	if err != nil {
		fmt.Fprintln(os.Stderr, "aimem:", err)
	}
	sayUnrecorded(curation.WriteCurate(root, r, os.Getenv("AIMEM_EMBED_MODEL") == "", interval, time.Now()))
}

// recordEmbed writes the end of `aimem embed --all`, which stops at its
// first error.
func recordEmbed(root string, embedded int, err error) {
	r := curation.Result{Outcome: curation.Idle}
	switch {
	case err != nil:
		r.Outcome = curation.Failed
		r.Class, r.Call, r.Status, r.Window = curate.Classify(err)
		if unset, ok := backendErrorKind(err); ok {
			r.Class = curation.NotConfigured
			if unset {
				r.Outcome = curation.Off
			}
		}
	case embedded > 0:
		r.Outcome = curation.OK
	}
	sayUnrecorded(curation.WriteEmbed(root, r, os.Getenv("AIMEM_EMBED_MODEL") == "", time.Now()))
}

func sayUnrecorded(err error) {
	if err != nil {
		fmt.Fprintln(os.Stderr, "aimem: how this run ended is not recorded for the health view:", err)
	}
}
