// Package mcp is the Model Context Protocol facade over the aimem API:
// the interactive-recall door for agents, deliberately separate from the
// automatic checkpoint transport (hooks/plugins), which never depends on a
// model choosing to call a tool. Speaks JSON-RPC 2.0 over stdio
// (newline-delimited), the MCP stdio transport.
package mcp

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"aimem/internal/adapter"
	"aimem/internal/confine"
	"aimem/internal/ident"
	"aimem/internal/procid"
	"aimem/internal/redact"
	"aimem/internal/store"
	"aimem/internal/teamsession"
)

const protocolVersion = "2024-11-05"

// Serve runs the MCP server on stdin/stdout. api dials the local aimem
// HTTP API; projectID scopes project memories and journal search; groups
// are the shared knowledge scopes the project has opted into.
func Serve(api *http.Client, projectID string, groups []string) error {
	var s *srv
	if path := os.Getenv(teamsession.EnvVar); path != "" {
		// A team conversation: nothing personal is probed or served.
		s = newTeamSrv(path, mcpStateRoot(), projectID)
		s.setTeamHub(os.Getenv)
	} else {
		state, facts := probeStart(".", mcpStateRoot(), projectID)
		s = &srv{api: api, project: projectID, groups: groups, taskSetup: localTaskCaller,
			taskState: state, mayTake: &facts.may, holdsRoles: &facts.holds, local: &localCheckout{dir: ".", root: mcpStateRoot()}}
	}
	s.client, _ = procid.Client()
	return s.serve(os.Stdin, os.Stdout)
}

// serve answers one JSON-RPC message per line of r on w until r ends.
func (s *srv) serve(r io.Reader, w io.Writer) error {
	in := bufio.NewScanner(r)
	in.Buffer(make([]byte, 1024*1024), 16*1024*1024)
	out := bufio.NewWriter(w)
	for in.Scan() {
		line := strings.TrimSpace(in.Text())
		if line == "" {
			continue
		}
		if resp := s.handle(context.Background(), []byte(line)); resp != nil {
			out.Write(append(resp, '\n'))
			out.Flush()
		}
		if s.listChanged {
			// A join turned the teams setting on: the list grew. Sent after
			// the reply, so the client reads the tool's answer first.
			s.listChanged = false
			out.WriteString(`{"jsonrpc":"2.0","method":"notifications/tools/list_changed"}` + "\n")
			out.Flush()
		}
	}
	return in.Err()
}

type srv struct {
	api     *http.Client
	project string // "" on the hub: tools must pass an explicit project
	groups  []string
	// Task tools cross the trust boundary: tasks performs a task-API call
	// with the caller's own authority (resolved lazily by taskSetup on the
	// stdio facade, per request on the hub); tasksOnly hides every legacy
	// tool from an ordinary token.
	tasks     TaskCallFunc
	taskSetup func() (TaskCallFunc, error)
	tasksOnly bool
	// taskState is the stdio facade's view of per-project enablement,
	// taken once at session start from the hub: "enabled", "disabled" or
	// "unknown" (hub unreachable, no credential, an older hub). Disabled
	// hides the task tools and refuses them by name; enabled and unknown
	// list them — the hub refuses writes to a disabled project regardless,
	// and hiding the tools would make an offline start look like a
	// disabled project. "" on the hub facade, which enforces per call.
	taskState   string
	noticeShown bool // the one restart notice after an availability change
	// local is the checkout the stdio facade is bound to; the onboarding
	// tools (team_setup, team_continue) exist only when it is set. nil on
	// the hub facade, which has no checkout.
	local *localCheckout
	// team is set only in a team conversation (teammode.go); it replaces
	// every other tool source but the hub name's send and find.
	team *teamMode
	// teamHub is a team conversation's hub channel: this server's working
	// directory under the home's state root, through the home's local
	// service (api). nil, with teamHubErr, when there is none.
	teamHub    *localCheckout
	teamHubErr error
	// teamsByURL is the hub facade's teams setting, from its URL
	// (toolsets.go); the stdio facade reads the checkout's team record.
	teamsByURL bool
	// listChanged asks Serve to announce the changed list after the reply.
	listChanged bool
	// getenv reads this process's environment for the session's name and
	// session id (messages.go); nil is os.Getenv.
	getenv func(string) string
	// client is the client process this server was started under, read once
	// at its start, while its parent certainly runs; zero: not known.
	client procid.Process
	// mayTake caches the hub's may_take_roles for this facade (roles.go).
	mayTake *bool
	// holdsRoles caches the hub's holds_roles: a personal session lists
	// the review record tools only for a role holder (reviews.go).
	holdsRoles *bool
}

// newTeamSrv is the facade of a team conversation: no local API client, no
// checkout, the team-mode caller as its only task caller.
func newTeamSrv(path, root, projectID string) *srv {
	tm := newTeamMode(path, root)
	return &srv{project: projectID, tasks: tm.call, team: tm}
}

type rpcRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params"`
}

func reply(id json.RawMessage, result any, rpcErr *rpcError) []byte {
	if id == nil {
		return nil // notification
	}
	msg := map[string]any{"jsonrpc": "2.0", "id": id}
	if rpcErr != nil {
		msg["error"] = rpcErr
	} else {
		msg["result"] = result
	}
	b, _ := json.Marshal(msg)
	return b
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

func (s *srv) handle(ctx context.Context, raw []byte) []byte {
	var req rpcRequest
	if err := json.Unmarshal(raw, &req); err != nil {
		return nil
	}
	switch req.Method {
	case "initialize":
		tools := map[string]any{}
		if s.local != nil {
			// Only the stdio facade announces: a join turns the checkout's
			// teams setting on during the session.
			tools["listChanged"] = true
		}
		res := map[string]any{
			"protocolVersion": protocolVersion,
			"capabilities":    map[string]any{"tools": tools},
			"serverInfo":      map[string]any{"name": "aimem", "version": "0.1.0"},
		}
		// A team member and the tasks-only set are not told about a tool
		// they do not have.
		if s.offersMessages() || s.team != nil && s.messageTools() != nil {
			res["instructions"] = serverInstructions
		}
		return reply(req.ID, res, nil)
	case "notifications/initialized", "notifications/cancelled":
		return nil // notifications get no response
	case "ping":
		return reply(req.ID, map[string]any{}, nil)
	case "tools/list":
		// The sets per mode (toolsets.go, docs/DESIGN-tool-sets.md §4).
		if s.team != nil {
			return reply(req.ID, map[string]any{"tools": append(memberToolList(), s.messageTools()...)}, nil)
		}
		roles := s.roleDefs(ctx)
		// The public team guidance is listed for every caller a facade
		// admits: it reads nothing but this binary.
		if s.tasksOnly {
			tools := append(taskSetDefs(s.teamsOn(), reservationHolderTools), scopedKnowledgeToolDefs...)
			tools = append(tools, roles...)
			return reply(req.ID, map[string]any{"tools": append(tools, guidanceToolDefs...)}, nil)
		}
		if s.taskState == taskStateDisabled {
			// A project's review gates are read whether or not it keeps
			// tasks on the hub.
			tools := append(append([]map[string]any{}, toolDefs...), s.messageTools()...)
			tools = append(tools, taskToolDef(reviewGatesTool))
			// The review record tools address their task by id, any
			// project's, and are listed to a role holder as elsewhere.
			if s.local == nil || s.roleFactsOf(ctx).holds {
				tools = append(tools, reviewToolDefs...)
			}
			tools = append(tools, roles...)
			return reply(req.ID, map[string]any{"tools": append(tools, guidanceToolDefs...)}, nil)
		}
		tools := append(append([]map[string]any{}, toolDefs...), s.personalTaskDefs(ctx)...)
		tools = append(tools, roles...)
		if s.local != nil {
			tools = append(tools, onboardToolDefs...)
			tools = append(tools, processToolDefs...)
			tools = append(tools, numbersToolDefs...)
			tools = append(tools, s.messageTools()...)
		}
		tools = append(tools, guidanceToolDefs...)
		return reply(req.ID, map[string]any{"tools": tools}, nil)
	case "tools/call":
		return s.toolCall(ctx, req)
	default:
		return reply(req.ID, nil, &rpcError{Code: -32601, Message: "method not found: " + req.Method})
	}
}

var toolDefs = []map[string]any{
	{
		"name": "recall_memory",
		"description": "Search curated long-term memories (project conventions, user preferences, decisions). " +
			"Returns provenance and corroboration with each hit. Use before asking the user something that may already be recorded.",
		"inputSchema": objSchema(map[string]any{
			"query": prop("string", "search terms"),
			"scope": prop("string", "memory scope: 'project' (default), 'user' (cross-project), "+
				"'both' (project + declared groups + user), or 'group:<name>' for one shared group"),
			"project":      prop("string", "project id override (required on the hub server; defaults to the local project otherwise)"),
			"tag":          prop("string", "only memories carrying this tag"),
			"kind":         prop("string", "only this kind: fact|decision|convention|preference|solution|reference"),
			"token_budget": prop("number", "max tokens of results to return (default 1000)"),
		}, "query"),
	},
	{
		"name": "remember",
		"description": "Store one durable curated fact (a preference, convention, decision, or recurring solution). " +
			"Keep it one self-contained sentence. Use scope 'user' for cross-project facts about the user or machine, " +
			"or 'group:<name>' for knowledge shared with the projects in that group (see .aimem.json). " +
			"Record state, not just technique: if a fix is applied, say so with machine/date. " +
			"When an existing fact's state changes, pass its id as 'supersedes' instead of adding a near-duplicate.",
		"inputSchema": objSchema(map[string]any{
			"text": prop("string", "the fact, one self-contained sentence"),
			"scope": prop("string", "memory scope: 'project' (default), 'user', or 'group:<name>' "+
				"(the project must declare the group in .aimem.json)"),
			"supersedes": prop("string", "id of an existing fact this replaces (updated state of the "+
				"same fact); preserves lineage instead of creating a duplicate"),
			"project": prop("string", "project id override (required on the hub server)"),
			"kind":    prop("string", "fact|decision|convention|preference|solution|reference"),
			"tags":    map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "entity tags (paths, components, topics)"},
		}, "text"),
	},
	{
		"name": "forget_memory",
		"description": "Retire a curated memory by id (bi-temporal expiry; history is preserved). " +
			"Use when a recalled fact is wrong or obsolete.",
		"inputSchema": objSchema(map[string]any{
			"id":      prop("string", "memory id from recall_memory"),
			"scope":   propEnum("memory scope", "project", "user"),
			"project": prop("string", "project id override (required on the hub server)"),
		}, "id"),
	},
	{
		"name": "review_memories",
		"description": "List stale knowledge needing review: active, unpinned facts that are old, " +
			"thinly corroborated, and untouched since. For each, decide deliberately: still true -> " +
			"confirm_memory; state changed -> remember with supersedes; wrong or obsolete -> " +
			"forget_memory. Never confirm mechanically - check the fact against the repo or the user first.",
		"inputSchema": objSchema(map[string]any{
			"days":    prop("number", "age window in days (default 30): only facts untouched this long"),
			"limit":   prop("number", "max entries (default 20)"),
			"scope":   prop("string", "'project' (default), 'user', or 'group:<name>'"),
			"project": prop("string", "project id override (required on the hub server)"),
		}),
	},
	{
		"name": "confirm_memory",
		"description": "Record a review verdict that a fact is STILL TRUE: an audited touch that " +
			"removes it from the review queue for another age window, plus a modest confidence " +
			"reinforcement. Only after actually verifying it - a wrong confirmation launders stale knowledge.",
		"inputSchema": objSchema(map[string]any{
			"id":      prop("string", "memory id from review_memories or recall_memory"),
			"scope":   propEnum("memory scope", "project", "user"),
			"project": prop("string", "project id override (required on the hub server)"),
		}, "id"),
	},
	{
		"name": "search_journal",
		"description": "Full-text search this project's session journal (completed turns from OpenCode and Claude Code) " +
			"AND its shared documents (runbooks, notes - hits name the doc to fetch whole with read_doc). " +
			"Use to recover what was done in earlier or crashed sessions, or to find which runbook covers a topic.",
		"inputSchema": objSchema(map[string]any{
			"query":   prop("string", "search terms"),
			"limit":   prop("number", "max events (default 5)"),
			"project": prop("string", "project id override (required on the hub server)"),
		}, "query"),
	},
	{
		"name": "get_design_doc",
		"description": "Fetch the synthesized design document of a shared knowledge base this project " +
			"belongs to (chapters become sections, facts are cited). Use it to load the big picture " +
			"of a system before diving into its code. Defaults to the project's first declared group.",
		"inputSchema": objSchema(map[string]any{
			"group": prop("string", "group name (default: the project's first declared group)"),
		}),
	},
	{
		"name":        "list_docs",
		"description": "List the shared documents (whole authored files: runbooks, notes) this project and its knowledge groups keep on the hub, with revision and last writer. Distinct from memories: fetched whole by name, never ranked.",
		"inputSchema": objSchema(map[string]any{
			"scope": prop("string", "'project' (default) or 'group:<name>'"),
		}),
	},
	{
		"name":        "read_doc",
		"description": "Read one shared document from the hub, whole, with its revision. Note the revision: update_doc needs it as base_rev.",
		"inputSchema": objSchema(map[string]any{
			"name":  prop("string", "document name from list_docs, e.g. RUNBOOK"),
			"scope": prop("string", "'project' (default) or 'group:<name>'"),
		}, "name"),
	},
	{
		"name": "update_doc",
		"description": "Update a shared document with compare-and-swap: pass the complete new body and the base_rev you read. " +
			"ON CONFLICT the current revision, writer and body come back: re-read, merge both versions deliberately, and retry " +
			"with the new base_rev - never resubmit your own version unchanged. SESSION-STATE is file-only: edit " +
			"docs/SESSION-STATE.md instead; it publishes automatically on the next checkpoint.",
		"inputSchema": objSchema(map[string]any{
			"name":     prop("string", "document name (base_rev 0 creates a new one)"),
			"body":     prop("string", "the COMPLETE new document body, not a fragment"),
			"base_rev": prop("number", "the revision this edit is based on"),
			"scope":    prop("string", "'project' (default) or 'group:<name>'"),
		}, "name", "body", "base_rev"),
	},
	{
		"name": "list_records",
		"description": "List a structured collection's records (small JSON entries with slash-path ids forming a tree, " +
			"e.g. an API surface: api/messages/create). Shows id, revision, writer. Read one with get_record; " +
			"the local markdown rendered from a collection is GENERATED - edit the record, never the file.",
		"inputSchema": objSchema(map[string]any{
			"collection": prop("string", "collection name (this project's .aimem.json \"collections\" names the bound ones)"),
			"scope":      prop("string", "'group:<name>' for a shared group collection (default: the binding's scope, else this project)"),
		}, "collection"),
	},
	{
		"name":        "get_record",
		"description": "Read one record of a structured collection: its JSON body and revision. Note the revision: put_record needs it as base_rev.",
		"inputSchema": objSchema(map[string]any{
			"collection": prop("string", "collection name"),
			"id":         prop("string", "record id (slash path, e.g. api/messages/create)"),
			"scope":      prop("string", "'group:<name>' for a shared group collection"),
		}, "collection", "id"),
	},
	{
		"name": "put_record",
		"description": "Write ONE record of a structured collection with compare-and-swap: pass the complete JSON object body " +
			"and the base_rev you read (0 creates). The CAS unit is the record - writers on different records never conflict. " +
			"ON CONFLICT the current record comes back: re-read it, re-apply your change to it, retry with its rev.",
		"inputSchema": objSchema(map[string]any{
			"collection": prop("string", "collection name"),
			"id":         prop("string", "record id (slash path; creates the tree position it names)"),
			"body":       prop("string", "the COMPLETE record as one JSON object, e.g. {\"method\":\"POST\",\"summary\":\"...\"}"),
			"base_rev":   prop("number", "the revision this edit is based on (0 to create)"),
			"scope":      prop("string", "'group:<name>' for a shared group collection"),
		}, "collection", "id", "body", "base_rev"),
	},
}

func prop(t, desc string) map[string]any {
	return map[string]any{"type": t, "description": desc}
}

func propEnum(desc string, vals ...string) map[string]any {
	return map[string]any{"type": "string", "description": desc, "enum": vals}
}

func objSchema(props map[string]any, required ...string) map[string]any {
	s := map[string]any{"type": "object", "properties": props}
	// Only emit "required" when non-empty: a nil slice marshals to
	// "required": null, which is invalid JSON Schema — OpenCode rejects
	// the whole tools list over it ("Failed to get tools").
	if len(required) > 0 {
		s["required"] = required
	}
	return s
}

type toolParams struct {
	Name      string `json:"name"`
	Arguments struct {
		Query       string   `json:"query"`
		Scope       string   `json:"scope"`
		Text        string   `json:"text"`
		ID          string   `json:"id"`
		Project     string   `json:"project"`
		Group       string   `json:"group"`
		Kind        string   `json:"kind"`
		Tag         string   `json:"tag"`
		Tags        []string `json:"tags"`
		Limit       int      `json:"limit"`
		TokenBudget int      `json:"token_budget"`
		Supersedes  string   `json:"supersedes"`
		Name        string   `json:"name"`
		Body        string   `json:"body"`
		BaseRev     int64    `json:"base_rev"`
		Days        int      `json:"days"`
		Collection  string   `json:"collection"`
	} `json:"arguments"`
}

func (s *srv) toolCall(ctx context.Context, req rpcRequest) []byte {
	var head struct {
		Name      string          `json:"name"`
		Arguments json.RawMessage `json:"arguments"`
		Meta      map[string]any  `json:"_meta"`
	}
	if err := json.Unmarshal(req.Params, &head); err != nil {
		return reply(req.ID, nil, &rpcError{Code: -32602, Message: err.Error()})
	}
	var text string
	var extra []string // further text blocks after text (delivered content)
	var err error
	switch {
	case s.team != nil && isMessageTool(head.Name):
		text, err = s.messageTool(head.Name, head.Arguments, head.Meta)
	case s.team != nil:
		text, err = s.teamToolCall(ctx, head.Name, head.Arguments)
	case isGuidanceTool(head.Name):
		text, err = guidanceTool(head.Name, head.Arguments)
	case isRoleTool(head.Name):
		// No project is read: served whether or not its tasks are on.
		text, err = s.roleTool(ctx, head.Name, head.Arguments)
	case (isTaskTool(head.Name) && head.Name != reviewGatesTool && !reviewTools[head.Name] || isOnboardTool(head.Name) || isProcessTool(head.Name)) && s.taskState == taskStateDisabled:
		// Hidden tools stay hidden when called by name. The review record
		// tools name their task, which may be another project's: the hub
		// decides them per task.
		err = errors.New("tasks are not enabled for this project (as of this session's start); an admin enables them on the hub, then restart the session")
		if reservationTools[head.Name] {
			err = newReservationRefusal("task_unavailable", err.Error(), "", false, "")
		}
	case isMessageTool(head.Name) && !s.tasksOnly:
		text, err = s.messageTool(head.Name, head.Arguments, head.Meta)
	case isOnboardTool(head.Name):
		text, extra, err = s.onboardTool(head.Name, head.Arguments)
	case head.Name == "process_numbers":
		text, err = s.numbersTool(ctx, head.Arguments)
	case isProcessTool(head.Name):
		text, err = s.processTool(head.Arguments)
	case isTaskTool(head.Name):
		text, err = s.taskTool(ctx, head.Name, head.Arguments)
		if err != nil && s.taskState == taskStateEnabled && !s.noticeShown && strings.Contains(err.Error(), "not enabled for this project") {
			// The hub says disabled now; this session started enabled.
			s.noticeShown = true
			err = fmt.Errorf("%w\nKanban availability changed for this project. Restart the session to refresh its tools and process context.", err)
		}
	case s.tasksOnly && scopedKnowledgeTools[head.Name]:
		// The pilot's knowledge reads, under the caller's own identity.
		text, err = s.scopedKnowledgeTool(ctx, head.Name, head.Arguments)
	case s.tasksOnly:
		// An ordinary token's hidden legacy tools stay hidden when called
		// by name: they would run with the hub's own trusted local client.
		err = fmt.Errorf("tool %q is not available to this credential (task tools and the project knowledge reads only)", head.Name)
	default:
		var p toolParams
		if err := json.Unmarshal(req.Params, &p); err != nil {
			return reply(req.ID, nil, &rpcError{Code: -32602, Message: err.Error()})
		}
		text, err = s.run(&p)
	}
	err = s.reservedHint(head.Name, err)
	notice := s.noticeFor(head.Name)
	if err != nil {
		// Tool-level errors go back as content with isError, per MCP. A
		// reservation refusal is the hub's envelope itself, unprefixed, so a
		// client parses its code and retryable flag (reservation wire); a
		// notice follows it as a block of its own.
		text := "error: " + err.Error()
		if reservationTools[head.Name] {
			text = reservationToolError(err).envelope
		}
		content := []map[string]any{{"type": "text", "text": text}}
		if notice != "" {
			content = append(content, map[string]any{"type": "text", "text": notice})
		}
		return reply(req.ID, map[string]any{"content": content, "isError": true}, nil)
	}
	if notice != "" {
		extra = append(extra, notice)
	}
	content := []map[string]any{{"type": "text", "text": text}}
	for _, block := range extra {
		content = append(content, map[string]any{"type": "text", "text": block})
	}
	return reply(req.ID, map[string]any{"content": content}, nil)
}

// scopeProjects resolves a tool's scope to backing project ids. explicit
// is the tool's project argument; it is required in hub mode (s.project
// empty — a remote server has no cwd to derive from).
func (s *srv) scopeProjects(scope, explicit string) ([]string, error) {
	project := s.project
	if explicit != "" {
		project = explicit
	}
	hubMode := s.project == ""
	if project == "" && scope != "user" && !strings.HasPrefix(scope, "group:") {
		return nil, fmt.Errorf("project argument is required on this server")
	}
	switch {
	case scope == "user":
		return []string{store.UserScopeProject}, nil
	case scope == "both":
		out := append([]string{project}, s.groups...)
		return append(out, store.UserScopeProject), nil
	case strings.HasPrefix(scope, "group:"):
		id, err := ident.GroupProject(strings.TrimPrefix(scope, "group:"))
		if err != nil {
			return nil, err
		}
		if hubMode {
			return []string{id}, nil // token holder is trusted hub-wide
		}
		for _, g := range s.groups {
			if g == id {
				return []string{id}, nil
			}
		}
		return nil, fmt.Errorf("this project has not declared group %q in .aimem.json", strings.TrimPrefix(scope, "group:"))
	default:
		return []string{project}, nil
	}
}

func (s *srv) run(p *toolParams) (string, error) {
	a := p.Arguments
	switch p.Name {
	case "recall_memory":
		if a.Query == "" {
			return "", fmt.Errorf("query is required")
		}
		projs, err := s.scopeProjects(a.Scope, a.Project)
		if err != nil {
			return "", err
		}
		// ONE budget for the whole answer, not per scope: the per-scope
		// server trim alone meant scope "both" with N groups returned up
		// to (N+2) x budget tokens into the agent's context (architecture
		// review S7). Each scope still fetches under the budget (a
		// bounding cap), then the combined output trims against the same
		// budget with the usual ~4 chars/token estimate — the pooled rule
		// session-facts always applied. Scope order (project, groups,
		// user) is the priority order, so the trim keeps the nearest
		// scopes' best hits.
		budget := a.TokenBudget
		if budget <= 0 {
			budget = 1000 // mirror the server-side default
		}
		trim := recallTrim{budget: budget}
		storeless := false
		for _, proj := range projs {
			var res struct {
				Memories []store.Memory `json:"memories"`
			}
			if err := s.get(fmt.Sprintf("/v1/projects/%s/memories/recall?q=%s&budget=%d&tag=%s&kind=%s",
				url.PathEscape(proj), url.QueryEscape(a.Query), budget,
				url.QueryEscape(a.Tag), url.QueryEscape(a.Kind)), &res); err != nil {
				if s.noGroupStore(proj, err) {
					storeless = true
					continue
				}
				return "", err
			}
			for _, m := range res.Memories {
				if !trim.add(recallLine(m, scopeName(proj, s.project))) {
					return trim.String(), nil
				}
			}
		}
		if trim.hits == 0 && storeless && len(projs) == 1 {
			// Only for the explicit group scope: under "both" a group not yet
			// pulled is skipped quietly, beside the scopes that answered.
			return fmt.Sprintf("no memories match (this machine holds no store of group %q yet: "+
				"`aimem sync --hub <name>` or `aimem sync --all-hubs` pulls it; a group the hub does not hold stays empty)",
				strings.TrimPrefix(projs[0], "group-")), nil
		}
		if trim.hits == 0 {
			return "no memories match", nil
		}
		return trim.String(), nil

	case "remember":
		if a.Text == "" {
			return "", fmt.Errorf("text is required")
		}
		projs, err := s.scopeProjects(a.Scope, a.Project)
		if err != nil {
			return "", err
		}
		proj := projs[0]
		var res struct {
			ID         string `json:"id"`
			Reasserted bool   `json:"reasserted"`
			Superseded string `json:"superseded"`
		}
		if a.Supersedes != "" {
			if err := s.post(fmt.Sprintf("/v1/projects/%s/memories/%s/supersede",
				url.PathEscape(proj), url.PathEscape(a.Supersedes)),
				map[string]any{"text": a.Text, "actor": "mcp", "kind": a.Kind, "tags": a.Tags}, &res); err != nil {
				return "", err
			}
			return fmt.Sprintf("superseded %s -> %s (scope %s)", res.Superseded, res.ID, scopeName(proj, s.project)), nil
		}
		if err := s.post(fmt.Sprintf("/v1/projects/%s/memories", url.PathEscape(proj)),
			map[string]any{"text": a.Text, "actor": "mcp", "kind": a.Kind, "tags": a.Tags}, &res); err != nil {
			return "", err
		}
		if res.Reasserted {
			return fmt.Sprintf("already known; corroboration added (id %s)", res.ID), nil
		}
		return fmt.Sprintf("remembered (id %s, scope %s)", res.ID, scopeName(proj, s.project)), nil

	case "forget_memory":
		if a.ID == "" {
			return "", fmt.Errorf("id is required")
		}
		projs, err := s.scopeProjects(a.Scope, a.Project)
		if err != nil {
			return "", err
		}
		proj := projs[0]
		if err := s.post(fmt.Sprintf("/v1/projects/%s/memories/%s/forget",
			url.PathEscape(proj), url.PathEscape(a.ID)), map[string]any{"actor": "mcp"}, &struct{}{}); err != nil {
			return "", err
		}
		return "forgotten " + a.ID, nil

	case "review_memories":
		projs, err := s.scopeProjects(a.Scope, a.Project)
		if err != nil {
			return "", err
		}
		days := a.Days
		if days <= 0 {
			days = store.DefaultReviewAgeDays
		}
		limit := a.Limit
		if limit <= 0 {
			limit = 20
		}
		var res struct {
			Items  []store.ReviewItem `json:"items"`
			Cutoff string             `json:"cutoff"`
		}
		if err := s.get(fmt.Sprintf("/v1/projects/%s/memories/review?days=%d&limit=%d",
			url.PathEscape(projs[0]), days, limit), &res); err != nil {
			if s.noGroupStore(projs[0], err) {
				return "review queue is clear (this machine holds no facts of the group yet)", nil
			}
			return "", err
		}
		if len(res.Items) == 0 {
			return fmt.Sprintf("review queue is clear (nothing unreviewed since %s)", res.Cutoff), nil
		}
		var b strings.Builder
		fmt.Fprintf(&b, "%d fact(s) unreviewed since %s. Verify each against reality, then confirm_memory (still true), remember+supersedes (state changed), or forget_memory (obsolete):\n",
			len(res.Items), res.Cutoff)
		for _, it := range res.Items {
			fmt.Fprintf(&b, "- [%s] %s (kind %s, confidence %.2f, corroboration %d, last seen %s)\n",
				it.ID, clip(it.Text, 300), it.Kind, it.Confidence, it.Corroboration, it.LastSeen)
		}
		return b.String(), nil

	case "confirm_memory":
		if a.ID == "" {
			return "", fmt.Errorf("id is required")
		}
		projs, err := s.scopeProjects(a.Scope, a.Project)
		if err != nil {
			return "", err
		}
		if err := s.post(fmt.Sprintf("/v1/projects/%s/memories/%s/confirm",
			url.PathEscape(projs[0]), url.PathEscape(a.ID)), map[string]any{"actor": "mcp"}, &struct{}{}); err != nil {
			return "", err
		}
		return "confirmed " + a.ID + " (audited; re-queued after the age window)", nil

	case "search_journal":
		if a.Query == "" {
			return "", fmt.Errorf("query is required")
		}
		project := s.project
		if a.Project != "" {
			project = a.Project
		}
		if project == "" {
			return "", fmt.Errorf("project argument is required on this server")
		}
		limit := a.Limit
		if limit <= 0 {
			limit = 5
		}
		var res struct {
			Events  []store.StoredEvent `json:"events"`
			Docs    []store.DocMatch    `json:"docs"`
			Records []store.ColMatch    `json:"records"`
		}
		if err := s.get(fmt.Sprintf("/v1/projects/%s/search?q=%s&limit=%d",
			url.PathEscape(project), url.QueryEscape(a.Query), limit), &res); err != nil {
			return "", err
		}
		if len(res.Events) == 0 && len(res.Docs) == 0 && len(res.Records) == 0 {
			return "no journal events, shared documents, or wiki records match", nil
		}
		var b strings.Builder
		if len(res.Docs) > 0 {
			b.WriteString("Shared documents matching (fetch whole with read_doc):\n")
			for _, d := range res.Docs {
				fmt.Fprintf(&b, "- %s (rev %d, %s): %s\n", d.Name, d.Rev, d.UpdatedAt, d.Snippet)
			}
			b.WriteString("\n")
		}
		if len(res.Records) > 0 {
			b.WriteString("Wiki records matching (fetch with get_record):\n")
			for _, r := range res.Records {
				fmt.Fprintf(&b, "- %s/%s (rev %d, %s): %s\n", r.Collection, r.ID, r.Rev, r.UpdatedAt, r.Snippet)
			}
			b.WriteString("\n")
		}
		for _, e := range res.Events {
			fmt.Fprintf(&b, "--- %s %s session=%s turn=%s (%s)\nuser: %s\nassistant: %s\n",
				e.TS, e.Client, e.SessionID, e.TurnID, e.Outcome,
				clip(e.UserRequest, 400), clip(e.AssistantReply, 800))
		}
		return b.String(), nil

	case "get_design_doc":
		gid := ""
		if a.Group != "" {
			id, err := ident.GroupProject(a.Group)
			if err != nil {
				return "", err
			}
			if !slices.Contains(s.groups, id) {
				return "", fmt.Errorf("this project has not declared group %q in .aimem.json", a.Group)
			}
			gid = id
		} else if len(s.groups) > 0 {
			gid = s.groups[0]
		} else {
			return "", fmt.Errorf("this project declares no groups (add {\"groups\":[...]} to .aimem.json)")
		}
		var res struct {
			Value string `json:"value"`
		}
		if err := s.get(fmt.Sprintf("/v1/projects/%s/meta/design_doc", url.PathEscape(gid)), &res); err != nil && !s.noGroupStore(gid, err) {
			return "", err
		}
		if res.Value == "" {
			return fmt.Sprintf("no design document stored for %s yet (enable feature \"doc\" on the group, or run `aimem doc %s`)",
				gid, strings.TrimPrefix(gid, "group-")), nil
		}
		return res.Value, nil
	case "list_docs", "read_doc", "update_doc":
		return s.docTool(p)
	case "list_records", "get_record", "put_record":
		return s.colTool(p)
	}
	return "", fmt.Errorf("unknown tool %q", p.Name)
}

// recallTrim holds rendered recall lines within one token budget, at the
// usual ~4 bytes a token. The hub trims to its own estimate of the memory
// text; the rendered line also carries the ID and provenance, so the answer
// is trimmed again here. The first hit is always kept.
type recallTrim struct {
	strings.Builder
	budget, used, hits int
}

// add appends line unless the budget is spent, and reports whether it did.
func (r *recallTrim) add(line string) bool {
	t := len(line)/4 + 1
	if r.used+t > r.budget && r.hits > 0 {
		return false
	}
	r.WriteString(line)
	r.used += t
	r.hits++
	return true
}

// recallLine is one recalled memory as the tools show it.
func recallLine(m store.Memory, scope string) string {
	tags := ""
	if len(m.Tags) > 0 {
		tags = " #" + strings.Join(m.Tags, " #")
	}
	return fmt.Sprintf("[%s] (%s %s conf=%.1f corroborated %dx since %s%s) %s\n",
		m.ID, scope, m.Kind, m.Confidence, m.Corroboration, m.CreatedAt[:10], tags, m.Text)
}

func scopeName(proj, current string) string {
	if proj == store.UserScopeProject {
		return "user"
	}
	if proj == current {
		return "project"
	}
	if strings.HasPrefix(proj, "group-") {
		return "group:" + strings.TrimPrefix(proj, "group-")
	}
	return proj
}

func clip(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "..."
}

func (s *srv) get(path string, into any) error {
	resp, err := s.api.Get("http://aimem" + path)
	if err != nil {
		return fmt.Errorf("aimem service unreachable: %w", err)
	}
	defer resp.Body.Close()
	return decodeAPI(resp, into)
}

func (s *srv) post(path string, body, into any) error {
	b, _ := json.Marshal(body)
	resp, err := s.api.Post("http://aimem"+path, "application/json", strings.NewReader(string(b)))
	if err != nil {
		return fmt.Errorf("aimem service unreachable: %w", err)
	}
	defer resp.Body.Close()
	return decodeAPI(resp, into)
}

func decodeAPI(resp *http.Response, into any) error {
	raw, _ := io.ReadAll(resp.Body)
	if resp.StatusCode >= 400 {
		var e struct {
			Error string `json:"error"`
			Code  string `json:"code"`
		}
		json.Unmarshal(raw, &e)
		if e.Error == "" {
			e.Error = fmt.Sprintf("HTTP %d", resp.StatusCode)
		}
		return &apiError{msg: e.Error, code: e.Code}
	}
	return json.Unmarshal(raw, into)
}

// apiError is a service refusal: its message, and the code the service
// set on purpose, if any.
type apiError struct{ msg, code string }

func (e *apiError) Error() string { return e.msg }

// noGroupStore reports a read of a group this checkout declares that has
// no local store yet, which a group this machine only reads has until its
// first sync pulls a record. Only the service's code counts; every other
// failure, a storage fault on an existing store included, stays an error,
// and so does any group the checkout does not declare (hub mode included).
func (s *srv) noGroupStore(proj string, err error) bool {
	var e *apiError
	return slices.Contains(s.groups, proj) && errors.As(err, &e) && e.code == store.CodeNoSuchProject
}

// DefaultProject resolves the MCP server's project scope and declared
// knowledge groups from its working directory (clients spawn MCP servers in
// the project directory).
func DefaultProject() (string, []string, error) {
	cwd, err := os.Getwd()
	if err != nil {
		return "", nil, err
	}
	id, err := ident.ProjectID(cwd)
	if err != nil {
		return "", nil, err
	}
	groups, err := ident.ProjectGroups(cwd)
	if err != nil {
		return "", nil, err
	}
	return id, groups, nil
}

// NewHTTPHandler returns the streamable-HTTP MCP endpoint used on the hub:
// each POST carries one JSON-RPC message and receives a JSON response (this
// server never needs the SSE upgrade — all tools are quick request/reply).
// Auth happens outside (bearer middleware on the TCP listener). Runs in hub
// mode: tools must pass an explicit project argument. Legacy tools use the
// trusted local client; task tools go through principal, which binds them
// to the request's own authenticated identity and, for an ordinary token,
// hides everything else. Nothing is cached across requests.
func NewHTTPHandler(api *http.Client, principal PrincipalFunc) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 1<<20))
		if err != nil {
			w.WriteHeader(http.StatusRequestEntityTooLarge)
			return
		}
		teams, err := teamsFromURL(r.URL.Query()[teamsParam])
		if err != nil {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadRequest)
			w.Write(reply(json.RawMessage("null"), nil, &rpcError{Code: -32602, Message: err.Error()}))
			return
		}
		s := &srv{api: api, teamsByURL: teams}
		if principal != nil {
			s.tasks, s.tasksOnly = principal(r)
		}
		resp := s.handle(r.Context(), raw)
		if resp == nil {
			w.WriteHeader(http.StatusAccepted) // notification
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.Write(resp)
	})
}

func (s *srv) docTool(p *toolParams) (string, error) {
	d, err := s.docProject(p.Arguments.Scope, p.Name == "update_doc")
	if err != nil {
		return "", err
	}
	return d.finish(s.docCall(p, d))
}

func (s *srv) docCall(p *toolParams, d *docScope) (string, error) {
	a := p.Arguments
	project, hub := d.project, d.hub
	c := adapter.NewClient(mcpStateRoot())
	switch p.Name {
	case "list_docs":
		// Design §4b: the DEFAULT listing covers this project AND its
		// member groups — a group runbook has no bound file in most member
		// checkouts, so for most agents this tool is its only access. An
		// explicit scope narrows to that scope alone.
		scopes := []string{project}
		if a.Scope == "" && s.project != "" {
			scopes = append(scopes, s.groups...)
		}
		var b strings.Builder
		total := 0
		for _, sc := range scopes {
			docs, err := c.ListHubDocs(d.readHub(sc), sc)
			if err != nil {
				if sc == project {
					return "", err
				}
				continue // a group with no hub-side presence yet is not an error
			}
			for _, d := range docs {
				mark := ""
				if d.Deleted {
					mark = " [deleted]"
				}
				scopeNote := ""
				if sc != project {
					scopeNote = "  [group:" + strings.TrimPrefix(sc, "group-") + "]"
				}
				fmt.Fprintf(&b, "%s  rev %d  %s by %s%s%s", d.Name, d.Rev, d.UpdatedAt, d.UpdatedBy, scopeNote, mark)
				b.WriteByte(10)
			}
			total += len(docs)
		}
		if total == 0 {
			return "no shared documents yet", nil
		}
		return b.String(), nil
	case "read_doc":
		doc, err := c.GetHubDoc(d.readHub(project), project, a.Name, 0)
		if err != nil {
			return "", err
		}
		if doc.Deleted {
			return fmt.Sprintf("%s was deleted at rev %d by %s", a.Name, doc.Rev, doc.UpdatedBy), nil
		}
		head := fmt.Sprintf("%s (rev %d, %s by %s):", a.Name, doc.Rev, doc.UpdatedAt, doc.UpdatedBy)
		return head + string(rune(10)) + doc.Body, nil
	case "update_doc":
		// The handoff is file-only by decision: it already has a dedicated
		// flow (edit docs/SESSION-STATE.md; the checkpoint publishes it),
		// and a second write path would race that flow.
		if a.Name == ident.HandoffName {
			return "", fmt.Errorf("SESSION-STATE is file-only: edit the checkout's handoff file (docs/SESSION-STATE.md, unless .aimem.json binds another file of that name) - it publishes automatically on the next checkpoint")
		}
		// The document policy the hub applies too, before any hub call: a
		// refusal here costs no request and says what to do.
		warn, refuse := redact.ScanDocument(a.Body)
		if len(refuse) > 0 {
			return "", fmt.Errorf("project %s: document %s is not published: it contains secret-shaped content (%s) — %s",
				project, a.Name, strings.Join(refuse, ", "), redact.DocumentFix)
		}
		// The bound file and its record as they are before the hub request:
		// the file is rewritten afterwards only if it still holds this text
		// and that text had nothing unpublished.
		var rel, root string
		var before []byte
		var beforeErr error
		var was adapter.DocSync
		if !strings.HasPrefix(a.Scope, "group:") {
			if rel = boundDocPath(".", a.Name); rel != "" {
				root = ident.ProjectDir(".")
				before, beforeErr = confine.ReadFile(root, filepath.Join(root, filepath.FromSlash(rel)))
				was = c.DocSyncAt(project, root, a.Name, hub)
			}
		}
		host, _ := os.Hostname()
		doc, err := c.PutHubDoc(hub, project, a.Name, a.Body, host+"/mcp", a.BaseRev)
		var conflict *adapter.DocConflictError
		if errors.As(err, &conflict) {
			return "", fmt.Errorf("CONFLICT: %s is now rev %d (by %s). Re-read, merge both versions deliberately, retry with base_rev %d — or, for a doc bound to a local file, run `aimem docs merge %s` for a three-way merge against the last-synced revision. Current body:%s%s",
				a.Name, conflict.Doc.Rev, conflict.Doc.UpdatedBy, conflict.Doc.Rev, a.Name, string(rune(10)), clip(conflict.Doc.Body, 8000))
		}
		if err != nil {
			return "", err
		}
		msg := fmt.Sprintf("%s updated to rev %d", a.Name, doc.Rev)
		if len(warn) > 0 {
			msg += fmt.Sprintf(" — WARNING: project %s: it may hold a secret (%s) and publishes as written to every machine on the project",
				project, strings.Join(warn, ", "))
		}
		// DESIGN-shared-docs §4b: a successful update of a BOUND doc also
		// rewrites the local file and the sidecar bookkeeping (equivalent
		// to push followed by pull) — otherwise the next checkpoint's
		// hash-publish would fight this very write with a spurious
		// conflict, and the local file would silently go stale.
		// A bound file with text the hub does not have (edited since its
		// last sync, an own copy, or unresolved conflict markers) is never
		// overwritten: it is left, unrecorded, for `aimem docs merge`.
		if rel != "" {
			path := filepath.Join(root, filepath.FromSlash(rel))
			var werr error
			if berr := c.StillBinds(root, hub); berr != nil {
				msg += fmt.Sprintf(" — but bound file %s was NOT rewritten: %v", rel, berr)
				return msg, nil
			}
			switch {
			case errors.Is(beforeErr, fs.ErrNotExist):
				werr = confine.CreateFile(root, path, []byte(a.Body), 0o644)
			case beforeErr != nil:
				werr = beforeErr
			case string(before) != a.Body && (!was.Synced() || adapter.DocBodyHash(before) != was.Hash || (was.Markers && adapter.FirstMarkerLine(before) != "")):
				werr = errLocalChanges
			default:
				werr = adapter.ReplaceIfUnchanged(root, path, before, []byte(a.Body))
			}
			if werr == nil {
				msg += ", bound file " + rel + " rewritten"
				if rerr := c.DocSyncRecordIf(project, root, a.Name, was, doc.Rev, adapter.DocBodyHash([]byte(a.Body))); rerr != nil && !errors.Is(rerr, adapter.ErrRecordChanged) {
					msg += fmt.Sprintf(" — but not recorded as synced: %v", rerr)
				}
			} else if errors.Is(werr, errLocalChanges) || errors.Is(werr, adapter.ErrChangedMeanwhile) || errors.Is(werr, fs.ErrExist) {
				msg += fmt.Sprintf(" — but bound file %s was NOT rewritten: it holds local text the hub does not have; run `aimem docs merge %s` in the checkout to merge the two", rel, a.Name)
			} else if errors.Is(werr, confine.ErrLink) {
				// docs pull refuses the same link, so it is no advice here.
				msg += fmt.Sprintf(" — but bound file %s was NOT rewritten (%v); aimem never writes through a link: replace the link with a real file", rel, werr)
			} else {
				msg += fmt.Sprintf(" — but bound file %s was NOT rewritten (%v); run `aimem docs pull %s`", rel, werr, a.Name)
			}
		}
		return msg, nil
	}
	return "", fmt.Errorf("unknown doc tool %q", p.Name)
}

// errLocalChanges is a bound file left as it is because it holds text the
// hub does not have.
var errLocalChanges = errors.New("the bound file has local changes")

// colTool handles the structured-collection tools (DESIGN-structured-docs).
// Collections are hub-authoritative like documents; the scope defaults to
// the .aimem.json binding for the named collection, so an agent in a
// project that declared {"collections":[{"name":"api","scope":"group:fw"}]}
// addresses the shared group collection without saying so.
func (s *srv) colTool(p *toolParams) (string, error) {
	a := p.Arguments
	scope := a.Scope
	if scope == "" {
		for _, b := range ident.ProjectCollections(".") {
			if b.Name == a.Collection {
				scope = b.Scope
				break
			}
		}
	}
	d, err := s.docProject(scope, p.Name == "put_record")
	if err != nil {
		return "", err
	}
	return d.finish(s.colCall(p, d))
}

// colCall runs one collection tool. Records have no route a task credential
// may use, so every call goes out with the checkpoint credential, after
// docProject confirmed the scope.
func (s *srv) colCall(p *toolParams, d *docScope) (string, error) {
	a := p.Arguments
	project, hub := d.project, d.hub
	c := adapter.NewClient(mcpStateRoot())
	switch p.Name {
	case "list_records":
		recs, err := c.ListHubRecords(hub, project, a.Collection, false)
		if err != nil {
			return "", err
		}
		if len(recs) == 0 {
			return fmt.Sprintf("collection %q has no records yet (put_record with base_rev 0 creates one)", a.Collection), nil
		}
		var b strings.Builder
		for _, r := range recs {
			if r.Deleted {
				continue
			}
			fmt.Fprintf(&b, "%s  rev %d  %dB  %s by %s\n", r.ID, r.Rev, r.Size, r.UpdatedAt, r.UpdatedBy)
		}
		return b.String(), nil
	case "get_record":
		rec, err := c.GetHubRecord(hub, project, a.Collection, a.ID, 0)
		if err != nil {
			return "", err
		}
		if rec.Deleted {
			return fmt.Sprintf("%s/%s was deleted at rev %d by %s", a.Collection, rec.ID, rec.Rev, rec.UpdatedBy), nil
		}
		return fmt.Sprintf("%s/%s (rev %d, %s by %s):\n%s",
			a.Collection, rec.ID, rec.Rev, rec.UpdatedAt, rec.UpdatedBy, string(rec.Body)), nil
	case "put_record":
		host, _ := os.Hostname()
		rec, err := c.PutHubRecord(hub, project, a.Collection, a.ID, []byte(a.Body), host+"/mcp", a.BaseRev)
		var conflict *adapter.RecordConflictError
		if errors.As(err, &conflict) {
			return "", fmt.Errorf("CONFLICT: %s/%s is now rev %d (by %s). Re-apply your change onto the current record and retry with base_rev %d. Current body:\n%s",
				a.Collection, a.ID, conflict.Record.Rev, conflict.Record.UpdatedBy, conflict.Record.Rev, string(conflict.Record.Body))
		}
		if err != nil {
			return "", err
		}
		msg := fmt.Sprintf("%s/%s written at rev %d (a rendered markdown file, if any, is regenerated with `aimem col render %s`)",
			a.Collection, rec.ID, rec.Rev, a.Collection)
		// Softer-tier secret warning, same as documents get: the hub
		// refuses the unambiguous shapes; a softer match stores as written.
		if warn, _ := redact.ScanAuthored(a.Body); len(warn) > 0 {
			msg += fmt.Sprintf(" — WARNING: secret-shaped content (%s) stored as written", strings.Join(warn, ", "))
		}
		return msg, nil
	}
	return "", fmt.Errorf("unknown collection tool %q", p.Name)
}

// boundDocPath returns the project-relative path bound to a doc name in
// dir, or "" when the doc has no bound file in this checkout (the normal
// case for group docs).
func boundDocPath(dir, name string) string {
	for _, rel := range ident.ProjectDocs(dir) {
		if ident.DocName(rel) == name {
			return rel
		}
	}
	return ""
}

// mcpStateRoot mirrors the CLI's state-root resolution: docs tools reach
// the hub with the machine's hub config, which lives there.
func mcpStateRoot() string { return adapter.StateRoot() }
