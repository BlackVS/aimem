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
	"strconv"

	"aimem/internal/adapter"
	"aimem/internal/reviewgates"
	"aimem/internal/taskcred"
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

// ReadReviewGates reads the project's review gates from the hub. A team
// conversation reads under the team's grant and never falls back to the
// checkout's credential. A checkout reads with its task credential, the
// individual one the task tools use (project-local, or the hub entry's
// task credential), never the entry's checkpoint token; the read is
// authorized by the hub as a read, so a grant reduced to read still reads.
func ReadReviewGates(dir, root, projectID string) (*ReviewGates, error) {
	if path := os.Getenv(teamsession.EnvVar); path != "" {
		tc, err := teamConnect(path, dir, root, projectID)
		if err != nil {
			return nil, err
		}
		return readReviewGates(tc.hub, tc.client, tc.project, teamPinFix)
	}
	selected, err := taskcred.Resolve(dir, root)
	if err != nil {
		return nil, pinError("no credential to read the review gates with: "+err.Error(), credentialFix)
	}
	client, err := selected.Client()
	if err != nil {
		return nil, pinError(err.Error(), "re-add the hub entry with an https URL and its pin or CA (aimem hub add NAME URL TOKEN --pin sha256-BASE64 or --ca-file PATH)")
	}
	if projectID == "" {
		projectID = selected.Project
	}
	hub := *selected.Hub
	hub.Token = selected.Token
	return readReviewGates(&hub, client, projectID, credentialFix)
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
	if err := out.Check(); err != nil {
		return nil, errors.New("project " + id + "'s review gates: the hub's answer is malformed: " + err.Error())
	}
	return &out, nil
}

// Check refuses an answer whose status and record disagree, or whose
// record is not one the hub could have stored.
func (g *ReviewGates) Check() error {
	switch g.Status {
	case reviewgates.StatusNotSet:
		if g.ReviewGates != nil {
			return errors.New("status not_set with a record")
		}
		return nil
	case reviewgates.StatusSet:
		if g.ReviewGates == nil {
			return errors.New("status set without a record")
		}
		return g.ReviewGates.CheckStored()
	}
	return errors.New("unknown status " + strconv.Quote(g.Status))
}
