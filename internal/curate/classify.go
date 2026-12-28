package curate

import (
	"context"
	"errors"
	"net/url"
	"os"
	"strings"

	"aimem/internal/curation"
	"aimem/internal/llmrate"
	"aimem/internal/store"
)

// Classify says in the record's fixed words why a run failed: the class, the
// kind of call a provider refused, its HTTP status, and the budget window
// that stopped the run. Nothing of the error's text is in the answer.
func Classify(err error) (class, call string, status int, window string) {
	if r, ok := llmrate.AsRefusal(err); ok {
		if r.KeyRefused() {
			return curation.KeyRefused, r.Call, r.Status, ""
		}
		return curation.NoCredit, r.Call, r.Status, ""
	}
	var be *BudgetError
	if errors.As(err, &be) {
		switch {
		case !be.Global:
			return curation.ProjectBudget, "", 0, be.Window
		case be.Unpriced:
			return curation.BudgetUnpriced, "", 0, be.Window
		}
		return curation.Budget, "", 0, be.Window
	}
	var ae *llmrate.AnswerError
	if errors.As(err, &ae) {
		return curation.ProviderError, "", ae.Status, ""
	}
	// http.Client.Do wraps every failure to get an answer in a *url.Error;
	// an address that does not parse is one too, before any request.
	var ue *url.Error
	if errors.As(err, &ue) && ue.Op != "parse" || errors.Is(err, context.DeadlineExceeded) {
		return curation.Unreachable, "", 0, ""
	}
	return curation.Other, "", 0, ""
}

// Unread counts the events a run of the project has yet to read.
func Unread(reg *store.Registry, root, projectID string) (int64, error) {
	db, err := reg.Open(projectID)
	if err != nil {
		return 0, err
	}
	cursor := ""
	if b, err := os.ReadFile(cursorPath(root, projectID)); err == nil {
		cursor = strings.TrimSpace(string(b))
	}
	return db.CountEventsSince(cursor)
}
