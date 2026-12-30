package processctx

// The project's review gates (internal/reviewgates), read from the hub with
// the checkout's own credential under its project grant, or, in a team
// conversation (AIMEM_TEAM_SESSION), under the team's grant, as the pin is
// read. A read that fails is an error, never a default: the caller says
// "unknown", not "no external review".

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"os"

	"aimem/internal/adapter"
	"aimem/internal/reviewgates"
	"aimem/internal/taskcred"
	"aimem/internal/teamsession"
)

// ReviewGates is the hub's answer (reviewgates.Answer), accepted for the
// project asked for before it is returned, with the reader's own note.
type ReviewGates = reviewgates.Answer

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
	hub, client, id, err := taskReadHub(dir, root, projectID, "the review gates")
	if err != nil {
		return nil, err
	}
	return readReviewGates(hub, client, id, credentialFix)
}

// taskReadHub selects the hub and the credential a checkout reads a project
// property with: the task credential the task tools use (project-local, or
// the hub entry's task credential), never the entry's checkpoint token,
// and no write check, so the hub's answer alone authorizes the read and a
// grant reduced to read still reads. what names the read in an error.
func taskReadHub(dir, root, projectID, what string) (*adapter.HubConfig, *http.Client, string, error) {
	selected, err := taskcred.Resolve(dir, root)
	if err != nil {
		return nil, nil, "", pinError("no credential to read "+what+" with: "+err.Error(), credentialFix)
	}
	client, err := selected.Client()
	if err != nil {
		return nil, nil, "", pinError(err.Error(), "re-add the hub entry with an https URL and its pin or CA (aimem hub add NAME URL TOKEN --pin sha256-BASE64 or --ca-file PATH)")
	}
	if projectID == "" {
		projectID = selected.Project
	}
	hub := *selected.Hub
	hub.Token = selected.Token
	return &hub, client, projectID, nil
}

func readReviewGates(hub *adapter.HubConfig, client *http.Client, id, fix string) (*ReviewGates, error) {
	var raw json.RawMessage
	if err := hubGetJSONClient(hub, client, "/v1/projects/"+url.PathEscape(id)+"/review-gates", &raw); err != nil {
		var refusal *hubRefusal
		if errors.As(err, &refusal) && refusal.denied() {
			return nil, pinError("the hub refused to read project "+id+"'s review gates: "+err.Error(), fix)
		}
		return nil, pinError("project "+id+"'s review gates could not be read: "+err.Error(), "")
	}
	out, err := reviewgates.Decode(raw, id)
	var wrongType *json.UnmarshalTypeError
	if errors.As(err, &wrongType) {
		return nil, pinError("project "+id+"'s review gates could not be read: "+wrongType.Error(), "")
	}
	if err != nil {
		return nil, errors.New("project " + id + "'s review gates: the hub's answer is malformed: " + errors.Unwrap(err).Error())
	}
	return out, nil
}
