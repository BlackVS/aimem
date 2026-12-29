package processctx

import (
	"errors"
	"fmt"
	"net/url"

	"aimem/internal/process"
)

// SetOnHub is the project's selected process as the configured hub named
// hubName gives it now, for a command that must not decide by a copy. It
// asks that hub alone, with the credential of dir, which may not be bound to
// the hub yet, and takes the whole set, verified against the selection's
// digest. Nothing under root is read for the process or written: no kept
// selection, no cached set, no Git. A set over the session's delivery limit
// is a set like any other here.
func SetOnHub(dir, root, project, hubName string) (*process.Set, error) {
	r := &Result{Project: project, onHub: hubName}
	hub, client, ok := r.connect(dir, root)
	if !ok {
		return nil, pinError(r.Detail, r.Fix)
	}
	var identity identityAnswer
	err := hubGetJSONClient(hub, client, "/v1/access/identity?project="+url.QueryEscape(project), &identity)
	var refused *hubRefusal
	switch {
	case errors.As(err, &refused) && refused.denied():
		return nil, pinError("the hub refused the credential: "+err.Error(), credentialFix)
	case errors.As(err, &refused) && refused.hidden():
		return nil, pinError(hiddenDetail(project), hiddenFix)
	case err != nil:
		return nil, pinError("the hub did not say whether tasks are on for the project: "+err.Error(), "retry when the hub is reachable")
	case identity.TasksEnabled == nil || !*identity.TasksEnabled:
		return nil, pinError("tasks are not enabled for project "+project+" (or the hub predates the signal)", "an admin enables tasks for the project on the hub")
	}
	ref, bundle, err := readSelectedSet(hub, client, project, credentialFix)
	if err != nil {
		return nil, err
	}
	set, err := bundle.Set(*ref)
	if err != nil {
		return nil, fmt.Errorf("project %s's process set does not parse: %w", project, err)
	}
	return set, nil
}
