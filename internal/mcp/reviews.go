package mcp

// The review record tools: add_task_review appends a typed review record
// to a task, list_task_reviews reads a task's records. A team conversation
// and the hub's /mcp always list them; a checkout-bound personal session
// lists them only when its user held a team role at the session's start
// (holds_roles). By name they are served everywhere: the hub decides who may
// write (a member in its team conversation, or a user holding a role in the
// team) and stamps the writer.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
)

const (
	addReviewTool   = "add_task_review"
	listReviewsTool = "list_task_reviews"
)

// reviewTools are the two record tools.
var reviewTools = map[string]bool{addReviewTool: true, listReviewsTool: true}

// errOlderReviewHub is what a review tool answers when the hub does not
// serve review records.
const errOlderReviewHub = "the hub does not support review records: upgrade the hub to a release with review records"

var reviewToolDefs = []map[string]any{
	{
		"name": addReviewTool,
		"description": "Append a review record to a task; the hub stamps you as its writer, the team and your role. Outside a team " +
			"conversation you need an architect or reviewer role in the team (my_roles) and a grant on the project. Never changed or deleted.",
		"inputSchema": objSchema(map[string]any{
			"id":              prop("string", taskIDArg),
			"pull_request":    prop("string", "the pull request's URL"),
			"head":            prop("string", "the full commit SHA reviewed"),
			"verdict":         prop("string", "READY_FOR_HUMAN_MERGE, RETURN_TO_IMPLEMENTATION or REVIEW_COULD_NOT_RUN"),
			"level":           prop("string", "low, medium, high, max or ultra"),
			"owner_risk":      prop("string", "optional line beginning OWNER-RISK:"),
			"attempt_id":      prop("string", "optional"),
			"body":            prop("string", "Markdown, at most 64 KiB"),
			"service_id":      prop("string", "with team_id: the team, when you hold roles in several"),
			"team_id":         prop("string", "see service_id"),
			"idempotency_key": prop("string", "your unique key (retry-safe)"),
		}, "id", "pull_request", "head", "verdict", "level", "body", "idempotency_key"),
	},
	{
		"name":        listReviewsTool,
		"description": "A task's review records in order, with writer, team, context and changed mark.",
		"inputSchema": objSchema(map[string]any{"id": prop("string", taskIDArg)}, "id"),
	},
}

// reviewToolArgs are the tools' arguments; any other is refused.
type reviewToolArgs struct {
	ID             string `json:"id"`
	PullRequest    string `json:"pull_request"`
	Head           string `json:"head"`
	Verdict        string `json:"verdict"`
	Level          string `json:"level"`
	OwnerRisk      string `json:"owner_risk"`
	AttemptID      string `json:"attempt_id"`
	Body           string `json:"body"`
	ServiceID      string `json:"service_id"`
	TeamID         string `json:"team_id"`
	IdempotencyKey string `json:"idempotency_key"`
}

// callReviewTool translates a review tool call into its hub request.
func callReviewTool(name string, raw json.RawMessage, call func(method, path string, body any, key string) (string, error), taskID func(string) (string, error)) (string, error) {
	var a reviewToolArgs
	if len(raw) > 0 && string(raw) != "null" {
		dec := json.NewDecoder(bytes.NewReader(raw))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&a); err != nil {
			return "", fmt.Errorf("arguments: %w", err)
		}
	}
	id, err := taskID(a.ID)
	if err != nil {
		return "", err
	}
	if name == listReviewsTool {
		return call("GET", "/v1/tasks/"+id+"/reviews", nil, "")
	}
	if strings.TrimSpace(a.IdempotencyKey) == "" {
		return "", errors.New("idempotency_key is required")
	}
	body := map[string]any{"pull_request": a.PullRequest, "subject": map[string]any{"kind": "head", "value": a.Head},
		"verdict": a.Verdict, "level": a.Level, "body": a.Body}
	// An empty owner risk line carries nothing: "" and null mean none.
	if a.OwnerRisk != "" {
		body["owner_risk"] = map[string]any{"line": a.OwnerRisk}
	}
	// Any other optional argument the caller gave goes to the hub as given,
	// "" and null included, so the hub decides it: a team conversation
	// refuses a selector that is present at all (D5).
	for k, v := range map[string]string{"attempt_id": a.AttemptID, "service_id": a.ServiceID, "team_id": a.TeamID} {
		switch present, null := reviewArgGiven(raw, k); {
		case !present:
		case null:
			body[k] = nil
		default:
			body[k] = v
		}
	}
	return call("POST", "/v1/tasks/"+id+"/reviews", body, a.IdempotencyKey)
}

// reviewArgGiven reports whether the arguments carry KEY, matched as the JSON
// decoder matches a field (in any case), and whether its value is null.
func reviewArgGiven(raw json.RawMessage, key string) (present, null bool) {
	var args map[string]json.RawMessage
	if json.Unmarshal(raw, &args) != nil {
		return false, false
	}
	for k, v := range args {
		if strings.EqualFold(k, key) {
			return true, string(bytes.TrimSpace(v)) == "null"
		}
	}
	return false, false
}

// reviewPath reports whether METHOD and PATH are a review record call. The
// hub authorizes them under a read grant on the project (a reviewer need
// not write the task), so the stdio facade's write check is not made.
func reviewPath(method, path string) bool {
	rest, ok := strings.CutPrefix(path, "/v1/tasks/")
	if !ok {
		return false
	}
	id, tail, _ := strings.Cut(rest, "/")
	if id == "" || strings.ContainsAny(id, "?#") || strings.ContainsAny(tail, "?#") {
		return false
	}
	switch method {
	case http.MethodGet, http.MethodPost:
		return tail == "reviews"
	}
	return false
}

// olderReviewHub recognises a hub without review records from its answer
// to a review route: a plain 404 or 405 from its route mux, the
// ordinary-token gate's 403 for a path it does not list, or, to a team
// conversation, the team gate's 403 team_operation_unsupported, which
// v0.20.0 answers both review routes (observed on a disposable hub). A
// hub with review records serves both routes in team mode, so that code
// on them means an older hub.
func olderReviewHub(status int, resp []byte) bool {
	switch status {
	case http.StatusNotFound, http.StatusMethodNotAllowed:
		return !bytes.Contains(resp, []byte(`"error"`))
	case http.StatusForbidden:
		if bytes.Contains(resp, []byte("ordinary token is not authorized for this endpoint")) {
			return true
		}
		var r struct {
			Code string `json:"code"`
		}
		return json.Unmarshal(resp, &r) == nil && r.Code == "team_operation_unsupported"
	}
	return false
}

// personalTaskDefs is a session's task tools outside team mode. The
// checkout-bound stdio facade lists the review record tools only when the
// hub answered holds_roles at the session's start (a role given or taken
// later shows them from the next start); the hub's /mcp lists them always.
// Called by name they are served whatever the list, and the hub decides.
func (s *srv) personalTaskDefs(ctx context.Context) []map[string]any {
	holds := s.local == nil || s.roleFactsOf(ctx).holds
	var out []map[string]any
	for _, d := range taskSetDefs(s.teamsOn(), nil) {
		if !reviewTools[d["name"].(string)] || holds {
			out = append(out, d)
		}
	}
	return out
}

// OlderReviewHub is the answer of the review commands when the hub does
// not serve review records (D9).
const OlderReviewHub = errOlderReviewHub

// ReviewCommand runs one review record tool for the CLI (aimem task review),
// on the facade the reservation commands use: with AIMEM_TEAM_SESSION as
// that verified team conversation, else with the checkout's personal
// credential. It answers the tool's JSON text.
func ReviewCommand(ctx context.Context, name string, args map[string]any) (string, error) {
	return reviewCommand(ctx, reservationCLIServer(), name, args)
}

func reviewCommand(ctx context.Context, s *srv, name string, args map[string]any) (string, error) {
	if !reviewTools[name] {
		return "", fmt.Errorf("unknown review tool %q", name)
	}
	raw, err := json.Marshal(args)
	if err != nil {
		return "", err
	}
	if s.team != nil {
		return s.teamToolCall(ctx, name, raw)
	}
	return s.taskTool(ctx, name, raw)
}

// TriageCommand runs triage_task for the CLI (aimem task size) through the
// same connection as the review commands: a team conversation's when this
// process runs in one, else the checkout's hub credential.
func TriageCommand(ctx context.Context, args map[string]any) (string, error) {
	raw, err := json.Marshal(args)
	if err != nil {
		return "", err
	}
	s := reservationCLIServer()
	if s.team != nil {
		return s.teamToolCall(ctx, "triage_task", raw)
	}
	return s.taskTool(ctx, "triage_task", raw)
}
