package main

// The session-start line that names the user's team roles (architect,
// reviewer) on the hub: one bounded read of GET /v1/access/roles with the
// checkout's task credential. A hub that is down, an older hub, a refusal or
// no credential gives no line, never a guessed role.

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"aimem/internal/adapter"
	"aimem/internal/mcp"
	"aimem/internal/taskcred"
)

// rolesLookupTimeout bounds the read inside the hook's own deadline.
const rolesLookupTimeout = 3 * time.Second

// rolesNotice is the session-start line for the checkout's task credential,
// or "" when the roles cannot be read. member: the session has a role in the
// project on this machine, which its start text names.
func rolesNotice(member bool) string {
	body, err := ownRoles(rolesLookupTimeout)
	if err != nil {
		return ""
	}
	return startRolesLine(body, member)
}

// startRolesLine is the session start's line: rolesLine, but nothing for a
// user that holds no role and may not take one, so a hub with roles adds no
// line to every session of every user that has none. The sessions of a
// project's members can share one hub user, so for a member its roles are
// named as that user's, and none is offered.
func startRolesLine(body []byte, member bool) string {
	var ans struct {
		Roles   []json.RawMessage `json:"roles"`
		MayTake bool              `json:"may_take_roles"`
	}
	if json.Unmarshal(body, &ans) != nil || (len(ans.Roles) == 0 && !ans.MayTake) {
		return ""
	}
	line := rolesLine(body)
	if !member || line == "" {
		return line
	}
	if len(ans.Roles) == 0 {
		return ""
	}
	line = strings.TrimSuffix(line, mayTake)
	return strings.Replace(line, rolesHeld, "\n\naimem: the hub user of this checkout's credential holds team roles, which are not your role here: ", 1)
}

const (
	rolesHeld = "\n\naimem: your team roles on the hub: "
	mayTake   = " You may take a role for a time with the MCP tool take_team_role."
)

// ownRoles reads GET /v1/access/roles with the checkout's task credential,
// within d and the hook's deadline when one is set.
func ownRoles(d time.Duration) ([]byte, error) {
	sel, err := taskcred.Resolve(".", adapter.StateRoot())
	if err != nil {
		return nil, err
	}
	client, err := sel.Client()
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), d)
	defer cancel()
	if !hookDeadline.IsZero() {
		var cancel2 context.CancelFunc
		ctx, cancel2 = context.WithDeadline(ctx, hookDeadline)
		defer cancel2()
	}
	req, err := http.NewRequestWithContext(ctx, "GET", strings.TrimRight(sel.Hub.URL, "/")+"/v1/access/roles", nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+sel.Token)
	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("cannot reach the hub: %w", err)
	}
	defer resp.Body.Close()
	return rolesAnswer(resp.StatusCode, resp.Body)
}

// rolesAnswer reads the hub's answer to the own-roles read: the body of a
// 200, else an error that says why there is none.
func rolesAnswer(status int, r io.Reader) ([]byte, error) {
	body, err := io.ReadAll(io.LimitReader(r, maxRolesAnswer+1))
	if err != nil {
		return nil, err
	}
	switch {
	case len(body) > maxRolesAnswer:
		return nil, fmt.Errorf("the hub's roles answer is larger than %d bytes", maxRolesAnswer)
	case mcp.OlderHubRoles(status, body):
		return nil, fmt.Errorf("the hub does not serve team roles: upgrade the hub to a release with team roles")
	case status != http.StatusOK:
		return nil, fmt.Errorf("the hub refused the roles read (HTTP %d): %s", status, strings.TrimSpace(string(body)))
	}
	return body, nil
}

// maxRolesAnswer bounds the own-roles answer read from the hub; a longer
// one is an error, never a cut answer.
const maxRolesAnswer = 1 << 20

const rolesUsage = `usage: aimem roles [--json]

Prints your own team roles on the hub (architect or reviewer, assigned by
the hub's administrator or taken for a time), read with this checkout's
task credential, and whether you may take one. --json prints the hub's
answer as it is.`

func rolesCmd(args []string) error {
	asJSON := len(args) == 1 && args[0] == "--json"
	if len(args) > 0 && !asJSON {
		return fmt.Errorf("%s", rolesUsage)
	}
	body, err := ownRoles(15 * time.Second)
	if err != nil {
		return err
	}
	if asJSON {
		fmt.Println(strings.TrimSpace(string(body)))
		return nil
	}
	line := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(rolesLine(body)), "aimem: "))
	if line == "" {
		return fmt.Errorf("the hub's answer is not a roles answer")
	}
	fmt.Println(line)
	return nil
}

// rolesLine renders the hub's own-roles answer, or "" when it is not one.
func rolesLine(body []byte) string {
	var ans struct {
		Roles *[]struct {
			ServiceID string     `json:"service_id"`
			TeamID    string     `json:"team_id"`
			TeamName  string     `json:"team_name"`
			Role      string     `json:"role"`
			Source    string     `json:"source"`
			Until     *time.Time `json:"until"`
		} `json:"roles"`
		MayTake bool `json:"may_take_roles"`
	}
	if json.Unmarshal(body, &ans) != nil || ans.Roles == nil {
		return ""
	}
	take := ""
	if ans.MayTake {
		take = mayTake
	}
	if len(*ans.Roles) == 0 {
		return "\n\naimem: your hub user holds no team role (architect or reviewer)." + take
	}
	var held []string
	for _, r := range *ans.Roles {
		name := r.TeamName
		if name == "" {
			name = r.TeamID
		}
		s := fmt.Sprintf("%s in team %q (service %s, team %s)", r.Role, name, r.ServiceID, r.TeamID)
		if r.Source == "taken" && r.Until != nil {
			s += ", taken until " + r.Until.UTC().Format(time.RFC3339)
		}
		held = append(held, s)
	}
	return rolesHeld + strings.Join(held, "; ") + "." + take
}
