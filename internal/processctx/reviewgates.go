package processctx

// The project's review gates (internal/reviewgates), read from the hub with
// the checkout's own credential under its project grant, or, in a team
// conversation (AIMEM_TEAM_SESSION), under the team's grant, as the pin is
// read. A read that fails is an error, never a default: the caller says
// "unknown", not "no external review".

import (
	"errors"
	"net/http"
	"net/url"
	"os"

	"aimem/internal/adapter"
	"aimem/internal/reviewgates"
	"aimem/internal/teamsession"
)

// ReviewGates is the hub's answer: Status set or not_set, and the record
// when set.
type ReviewGates struct {
	Project     string             `json:"project"`
	Status      string             `json:"status"`
	ReviewGates *reviewgates.Gates `json:"review_gates"`
	Note        string             `json:"note,omitempty"`
}

// ReadReviewGates reads the project's review gates from the hub. The
// credential is selected as ReadPin selects it, and a team conversation
// never falls back to the checkout's credential.
func ReadReviewGates(dir, root, projectID string) (*ReviewGates, error) {
	if path := os.Getenv(teamsession.EnvVar); path != "" {
		tc, err := teamConnect(path, dir, root, projectID)
		if err != nil {
			return nil, err
		}
		return readReviewGates(tc.hub, tc.client, tc.project, teamPinFix)
	}
	r := &Result{Project: projectID}
	hub, client, ok := r.connect(dir, root)
	if !ok {
		return nil, pinError(r.Detail, r.Fix)
	}
	return readReviewGates(hub, client, r.Project, credentialFix)
}

func readReviewGates(hub *adapter.HubConfig, client *http.Client, id, fix string) (*ReviewGates, error) {
	var out ReviewGates
	if err := hubGetJSONClient(hub, client, "/v1/projects/"+url.PathEscape(id)+"/review-gates", &out); err != nil {
		var refusal *hubRefusal
		if errors.As(err, &refusal) && refusal.denied() {
			return nil, pinError("the hub refused to read project "+id+"'s review gates: "+err.Error(), fix)
		}
		return nil, pinError("project "+id+"'s review gates could not be read: "+err.Error(), "")
	}
	switch {
	case out.Status == reviewgates.StatusNotSet && out.ReviewGates == nil:
	case out.Status == reviewgates.StatusSet && out.ReviewGates != nil:
	default:
		return nil, errors.New("project " + id + "'s review gates: the hub's answer is malformed (status " + out.Status + ")")
	}
	return &out, nil
}
