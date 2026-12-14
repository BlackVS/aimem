package mcp

// The team role tools: my_roles reads the caller's own roles (architect,
// reviewer) in its teams; take_team_role and end_team_role take one for a
// time and end it early. The hub decides every call; the two taking tools
// are listed only for a user the administrator marked, as
// /v1/access/identity answers may_take_roles, and called by name otherwise
// the hub refuses them.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"aimem/internal/teamsession"
)

const (
	myRolesTool  = "my_roles"
	takeRoleTool = "take_team_role"
	endRoleTool  = "end_team_role"
)

// roleTakingTools are listed only when the hub answers may_take_roles.
var roleTakingTools = map[string]bool{takeRoleTool: true, endRoleTool: true}

// isRoleTool is one of the three: none of them reads a project, so they
// are served whether or not the project keeps tasks on the hub.
func isRoleTool(name string) bool { return name == myRolesTool || roleTakingTools[name] }

var roleToolDefs = []map[string]any{
	{
		"name": myRolesTool,
		"description": "Your own team roles on the hub (architect, reviewer): every team where your user holds one, assigned by the hub's " +
			"administrator or taken for a time and not yet ended, with the team's service, ID and name, and whether you may take a role " +
			"(may_take_roles). Read-only. In a team conversation session_context reports them too, marking this conversation's team.",
		"inputSchema": objSchema(map[string]any{}),
	},
	{
		"name": takeRoleTool,
		"description": "Take a team role (architect or reviewer) for a time, at most 1440 minutes. Only a user the hub's administrator " +
			"marked may take one, with its own user token, and only in a team that is granted a project you hold a grant on; any other " +
			"team answers team_not_found. A role you already hold there is returned as it is (created false). Recorded with who, when " +
			"and until when.",
		"inputSchema": objSchema(map[string]any{
			"service_id": prop("string", "the team service's ID, as my_roles names it"),
			"team_id":    prop("string", "the team's ID, as my_roles names it"),
			"role":       prop("string", "architect or reviewer"),
			"minutes":    prop("integer", "how long, 1 to 1440"),
		}, "service_id", "team_id", "role", "minutes"),
	},
	{
		"name":        endRoleTool,
		"description": "End a role you took before its time, by the taking_id that my_roles or take_team_role answered.",
		"inputSchema": objSchema(map[string]any{"taking_id": prop("string", "the taking's ID")}, "taking_id"),
	},
}

// roleDefs is what a session lists of the three: my_roles always, the
// taking tools only for a user the hub marked.
func (s *srv) roleDefs(ctx context.Context) []map[string]any {
	may := s.mayTakeRoles(ctx)
	var out []map[string]any
	for _, d := range roleToolDefs {
		if !roleTakingTools[d["name"].(string)] || may {
			out = append(out, d)
		}
	}
	return out
}

// roleProbeTimeout bounds the list's identity read, so a slow hub cannot
// hold a tools/list.
const roleProbeTimeout = 5 * time.Second

// mayTakeRoles is whether the credential's user may take a role: the
// stdio facade read it at session start (probeStart); the hub facade,
// built per request with its caller, asks once here. A list never resolves
// a credential of its own. Anything short of a definite true is false: the
// tools are then not listed, and the hub still decides a call by name.
func (s *srv) mayTakeRoles(ctx context.Context) bool {
	return s.roleFactsOf(ctx).may
}

// roleFacts are the identity answer's two role facts: whether the user may
// take a role, and whether it holds one (the review tools' listing).
type roleFacts struct{ may, holds bool }

// roleFactsOf reads both once per facade, as mayTakeRoles describes.
func (s *srv) roleFactsOf(ctx context.Context) roleFacts {
	if s.mayTake != nil {
		return roleFacts{may: *s.mayTake, holds: s.holdsRoles != nil && *s.holdsRoles}
	}
	var facts roleFacts
	defer func() { s.mayTake, s.holdsRoles = &facts.may, &facts.holds }()
	if s.tasks == nil {
		return facts
	}
	ctx, cancel := context.WithTimeout(ctx, roleProbeTimeout)
	defer cancel()
	facts = identityRoleFacts(ctx, s.tasks)
	return facts
}

// rolePath reports whether METHOD and PATH are one of the role tools'
// calls: the caller's own roles, a taking, and the end of a taking.
func rolePath(method, path string) bool {
	switch method {
	case http.MethodGet:
		return path == "/v1/access/roles"
	case http.MethodPost:
		return path == "/v1/access/roles/takings"
	case http.MethodDelete:
		id, ok := strings.CutPrefix(path, "/v1/access/roles/takings/")
		return ok && id != "" && !strings.ContainsAny(id, "/?#")
	}
	return false
}

// OlderHubRoles reports whether STATUS and BODY are a hub's answer to a
// role route it does not serve. A hub before team roles answers an
// ordinary token on an unknown route 403 "ordinary token is not authorized
// for this endpoint" and any other caller 404 or 405 from its route mux. A
// hub with team roles answers neither on these routes for a user token.
func OlderHubRoles(status int, body []byte) bool {
	var e struct {
		Error string `json:"error"`
	}
	json.Unmarshal(body, &e)
	switch status {
	case http.StatusForbidden:
		return e.Error == "ordinary token is not authorized for this endpoint"
	case http.StatusNotFound, http.StatusMethodNotAllowed:
		return e.Error == "" || strings.Contains(string(body), "404 page not found")
	}
	return false
}

// roleTool calls the hub for one of the three with the session's task
// credential (in a team conversation, the team caller).
func (s *srv) roleTool(ctx context.Context, name string, raw json.RawMessage) (string, error) {
	tasks := s.tasks
	if tasks == nil && s.taskSetup != nil {
		var err error
		if tasks, err = s.taskSetup(); err != nil {
			return "", err
		}
	}
	if tasks == nil {
		return "", errors.New("the role tools are not available on this server")
	}
	var a struct {
		ServiceID string `json:"service_id"`
		TeamID    string `json:"team_id"`
		Role      string `json:"role"`
		Minutes   int    `json:"minutes"`
		TakingID  string `json:"taking_id"`
	}
	if len(raw) > 0 && string(raw) != "null" {
		dec := json.NewDecoder(bytes.NewReader(raw))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&a); err != nil {
			return "", fmt.Errorf("arguments: %w", err)
		}
	}
	method, path := "GET", "/v1/access/roles"
	var body []byte
	switch name {
	case takeRoleTool:
		method, path = "POST", "/v1/access/roles/takings"
		body, _ = json.Marshal(map[string]any{"service_id": a.ServiceID, "team_id": a.TeamID, "role": a.Role, "minutes": a.Minutes})
	case endRoleTool:
		if a.TakingID == "" {
			return "", errors.New("taking_id is required")
		}
		method, path = "DELETE", "/v1/access/roles/takings/"+url.PathEscape(a.TakingID)
	}
	var headers map[string]string
	if body != nil {
		headers = map[string]string{"Content-Type": "application/json"}
	}
	status, resp, err := tasks(ctx, method, path, headers, body)
	if err != nil {
		return "", err
	}
	if status/100 != 2 {
		if r := teamsession.ParseRefusal(status, resp); r != nil {
			return "", r
		}
		var e struct {
			Error string `json:"error"`
		}
		json.Unmarshal(resp, &e)
		switch {
		case OlderHubRoles(status, resp):
			return "", errors.New("the hub does not serve team roles (upgrade the hub to a release with team roles)")
		case e.Error != "":
			return "", errors.New(e.Error)
		}
		return "", fmt.Errorf("HTTP %d", status)
	}
	var pretty bytes.Buffer
	if json.Indent(&pretty, resp, "", "  ") != nil {
		return "", errors.New("the hub returned a malformed roles answer")
	}
	return pretty.String(), nil
}

// withRoles adds to a verified team context the user's team roles, each
// marked this_team when it is in this conversation's team. When the roles
// cannot be read (an older hub, a refusal) the context is returned as the
// hub gave it: no roles line, never a guessed role.
func (s *srv) withRoles(ctx context.Context, verified []byte) string {
	text, err := s.roleTool(ctx, myRolesTool, nil)
	var ctxDoc map[string]json.RawMessage
	var roles struct {
		Roles []map[string]any `json:"roles"`
	}
	if err != nil || json.Unmarshal(verified, &ctxDoc) != nil || json.Unmarshal([]byte(text), &roles) != nil || roles.Roles == nil {
		return string(verified)
	}
	for _, r := range roles.Roles {
		r["this_team"] = r["service_id"] == s.team.pinned.ServiceID && r["team_id"] == s.team.pinned.TeamID
	}
	ctxDoc["roles"], _ = json.Marshal(roles.Roles)
	out, err := json.Marshal(ctxDoc)
	if err != nil {
		return string(verified)
	}
	return string(out)
}
