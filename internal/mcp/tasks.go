package mcp

// Task tools and the trust boundary they cross. The model supplies IDs,
// content and retry keys; it never supplies credentials or an actor. On
// the hub, a task tool call is dispatched in-process with the identity
// the bearer middleware authenticated for THIS request. Locally (stdio),
// it is an HTTP call to the project's configured hub with that hub's
// dedicated task credential — never the local socket, which would lend
// the operator's authority to whatever agent is talking.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"aimem/internal/ident"
	"aimem/internal/reviewgates"
	"aimem/internal/store"
	"aimem/internal/taskcred"
	"aimem/internal/teamsession"
	"aimem/internal/teamstate"
)

// TaskCallFunc performs one task-API request with the caller's own
// authority and returns the HTTP status and body.
type TaskCallFunc func(ctx context.Context, method, path string, headers map[string]string, body []byte) (status int, response []byte, err error)

// PrincipalFunc resolves, per /mcp request, the task caller and whether
// the caller is an ordinary token that may use task tools only.
type PrincipalFunc func(r *http.Request) (tasks TaskCallFunc, tasksOnly bool)

// taskReadScope is appended to every task and epic read tool: the
// project argument selects a project, and the token reads the projects its
// user holds a grant on (docs/DESIGN-access-control.md, "Permissions").
const taskReadScope = " Reads need a grant: an ordinary token reads the projects its user holds a grant on, not only the current one, " +
	"and a project or task without a grant answers as not found; a team conversation reads only the team's granted projects."

var taskToolDefs = append([]map[string]any{
	{
		"name": "list_tasks",
		"description": "List task summaries of a project (archived excluded unless asked). " +
			"Pages of up to 100; pass the returned next_cursor as `after` with the same order. " +
			"What changed since a time, newest first, in one call: `updated_since` with `order: updated_desc`. " +
			"`mine: true` lists the tasks assigned to your own user identity. " +
			"A first page (no `after`) carries `counts`: the active tasks per state, the archived and the total, under the assignee, epic and mine filters." + taskReadScope,
		"inputSchema": objSchema(map[string]any{
			"project":          prop("string", "project id (defaults to the current project; it selects what to read, it is not a limit)"),
			"state":            propEnum("only this state", "BACKLOG", "READY", "IN_PROGRESS", "REVIEW", "BLOCKED", "DONE", "CANCELLED"),
			"assignee":         assigneeProp("only this assignee"),
			"epic":             prop("string", "only tasks under this epic id"),
			"kind":             propEnum("which records: task (the default: work only), feature, or any", "task", "feature", "any"),
			"feature":          prop("string", "only the tasks of this project that this feature confirms: the feature's id or a unique prefix"),
			"include_archived": prop("boolean", "include archived tasks"),
			"updated_since":    prop("string", "only tasks updated at or after this RFC 3339 time, such as 2026-10-21T08:00:00Z"),
			"order":            propEnum("sort order (default id: creation order)", "id", "updated_desc", "updated_asc", "title", "state"),
			"mine":             prop("boolean", "only tasks assigned to your own user identity (not your groups); not with assignee"),
			"after":            prop("string", "next_cursor from the previous page"),
			"limit":            prop("integer", "page size (default 20, max 100)"),
		}),
	},
	{
		"name": "search_tasks",
		"description": "Find tasks of a project by words: every term must appear in the task's title, objective, " +
			"acceptance criteria or non-goals, or in one of its comments (terms are literal, case-insensitive). " +
			"Best match first; each row says where the best hit was (matched: task or comment) and shows it (snippet, " +
			"the hit in [brackets]). Archived excluded unless asked. Pages of up to 50; pass the returned next_cursor as `after`." + taskReadScope,
		"inputSchema": objSchema(map[string]any{
			"project":          prop("string", "project id (defaults to the current project; it selects what to read, it is not a limit)"),
			"query":            prop("string", "the words to find (at most 256 bytes)"),
			"state":            propEnum("only this state", "BACKLOG", "READY", "IN_PROGRESS", "REVIEW", "BLOCKED", "DONE", "CANCELLED"),
			"assignee":         assigneeProp("only this assignee"),
			"epic":             prop("string", "only tasks under this epic id"),
			"kind":             propEnum("which records: any (the default for a search), task or feature", "task", "feature", "any"),
			"feature":          prop("string", "only the tasks of this project that this feature confirms: the feature's id or a unique prefix"),
			"include_archived": prop("boolean", "include archived tasks"),
			"after":            prop("string", "next_cursor from the previous page of this search"),
			"limit":            prop("integer", "page size (default 10, max 50)"),
		}, "query"),
	},
	{
		"name":        "get_task",
		"description": "Read one task by id: current content, revision, owning project and links." + taskReadScope,
		"inputSchema": objSchema(map[string]any{"id": prop("string", taskIDArg)}, "id"),
	},
	{
		"name": "create_task",
		"description": "Create a task in a project. Requires an idempotency_key you choose (any unique string); " +
			"retrying with the same key and content returns the task created the first time. " +
			"With `feature` (the link to its goal, as set_feature takes it) the record is created as a feature in one write; " +
			"its epic must be the goal.",
		"inputSchema": objSchema(taskContentProps(map[string]any{
			"project":         prop("string", "project id (defaults to the current project)"),
			"idempotency_key": prop("string", "your unique key for this create (retry-safe)"),
			"feature":         featureLinkProp(),
		}), "title", "idempotency_key"),
	},
	{
		"name": "update_task",
		"description": "Replace a task's editable fields. Send EVERY field you want kept (omitted optional fields clear) " +
			"and the expected_revision you read; a stale revision returns the current task instead. A move to DONE also names " +
			"the features of the task's project that confirm it and are now ready to close, and a goal ready for the owner.",
		"inputSchema": objSchema(taskContentProps(map[string]any{
			"id":                prop("string", taskIDArg),
			"expected_revision": prop("integer", "the revision you read"),
			"idempotency_key":   prop("string", "your unique key for this update (retry-safe)"),
		}), "id", "title", "state", "expected_revision", "idempotency_key"),
	},
	{
		"name": "project_repository",
		"description": "The project's one repository: its forge kind, clone URL, host (the credential a member needs is named by it, " +
			"with the port when the URL has one) and the access members need. Null when none is set. In a team conversation it reads a " +
			"project the team is granted.",
		"inputSchema": objSchema(map[string]any{
			"project": prop("string", "project id (defaults to the current project)"),
		}),
	},
	{
		"name": "project_review_gates",
		"description": "The project's review gates: whether an external review is done for its pull requests (external_review: " +
			"required or none) and, when required, the forge account the external review is posted from (external_reviewer). " +
			"scope_owners (own status): the accounts whose word on a pull request's scope binds; []: none named. " +
			"Read-only; a person sets it on the hub. status not_set means unknown: ask the person, and never read it as no external " +
			"review or none named. A project with no forge records none. The record does not name whose other reviews count and holds no count. " +
			"In a team conversation it reads a project the team is granted.",
		"inputSchema": objSchema(map[string]any{
			"project": prop("string", "project id (defaults to the current project)"),
		}),
	},
	{
		"name": "triage_task",
		"description": "Triage a task: move it between BACKLOG and READY, set its next_action, set its typed size, or several, " +
			"changing nothing else (a partial update, unlike update_task). Triage is the only write that sets a size; a size in a " +
			"title is free text and never read. Send the expected_revision you read; a stale revision returns the current task. " +
			"In a team conversation only the coordinator may triage, on a project the team is granted, and a task under a reservation " +
			"or managed by a team is refused with task_held, so a size is set before a team takes the task.",
		"inputSchema": objSchema(map[string]any{
			"id":                prop("string", taskIDArg),
			"expected_revision": prop("integer", "the revision you read"),
			"state":             propEnum("BACKLOG or READY (the task must itself be BACKLOG or READY)", "BACKLOG", "READY"),
			"next_action":       prop("string", "the next concrete step"),
			"size":              propEnum("the task's typed size, exactly one of XS, S, M, L, XL; an empty string clears it; omit it to keep the size", "XS", "S", "M", "L", "XL", ""),
			"idempotency_key":   prop("string", "your unique key for this triage (retry-safe)"),
		}, "id", "expected_revision", "idempotency_key"),
	},
	{
		"name":        "get_task_history",
		"description": "Accepted revisions of a task in order, each with its full snapshot and actor." + taskReadScope,
		"inputSchema": objSchema(map[string]any{
			"id":    prop("string", taskIDArg),
			"after": prop("integer", "next_cursor from the previous page"),
			"limit": prop("integer", "page size (default 20, max 100)"),
		}, "id"),
	},
	{
		"name": "list_task_comments",
		"description": "Discussion of a task (immutable Markdown comments), oldest first; " +
			"`last: N` reads the N newest instead, newest first, and its next_cursor (passed as `after` with `last` again) continues toward older ones." + taskReadScope,
		"inputSchema": objSchema(map[string]any{
			"id":    prop("string", taskIDArg),
			"after": prop("integer", "next_cursor from the previous page"),
			"limit": prop("integer", "page size (default 20, max 100)"),
			"last":  prop("integer", "read the N newest comments, newest first (1 to 100; instead of limit)"),
		}, "id"),
	},
	{
		"name":        "get_task_comment",
		"description": "One comment by task id and comment id." + taskReadScope,
		"inputSchema": objSchema(map[string]any{
			"task_id":    prop("string", taskIDArg),
			"comment_id": prop("string", commentIDArg),
		}, "task_id", "comment_id"),
	},
	{
		"name": "list_epics",
		"description": "Epics of a project: the grouping above tasks that a release or milestone maps to. OPEN ones unless include_retired, " +
			"which adds the closed epics: RETIRED (given up or retired) and REACHED (a goal whose check passed)." + taskReadScope,
		"inputSchema": objSchema(map[string]any{
			"project":         prop("string", "project id (defaults to the current project; it selects what to read, it is not a limit)"),
			"include_retired": prop("boolean", "include the closed epics: RETIRED and REACHED"),
		}),
	},
	{
		"name":        "get_epic",
		"description": "Read one epic of a project by id." + taskReadScope,
		"inputSchema": objSchema(map[string]any{
			"project": prop("string", "project id (defaults to the current project; it selects what to read, it is not a limit)"),
			"id":      prop("string", "epic id"),
		}, "id"),
	},
	{
		"name": "create_epic",
		"description": "Create an epic in a project. Requires an idempotency_key you choose; " +
			"retrying with the same key and content returns the epic created the first time.",
		"inputSchema": objSchema(map[string]any{
			"project":         prop("string", "project id (defaults to the current project)"),
			"title":           prop("string", epicTitleDescription),
			"objective":       prop("string", "what the epic delivers"),
			"target":          prop("string", "the release or milestone it maps to"),
			"check":           prop("string", epicCheckDescription),
			"idempotency_key": prop("string", "your unique key for this create (retry-safe)"),
		}, "title", "idempotency_key"),
	},
	{
		"name": "update_epic",
		"description": "Replace an epic's fields under the expected_revision you read; state RETIRED retires it " +
			"(existing task assignments survive; new ones are refused). State REACHED closes a goal whose check passed, the same way, " +
			"and is refused while the epic holds a feature that is neither DONE nor CANCELLED (named): move it with set_feature, " +
			"or finish or cancel it. Without state the epic keeps its state, and without check it keeps its check. " +
			"A stale revision returns the current epic.",
		"inputSchema": objSchema(map[string]any{
			"project":           prop("string", "project id (defaults to the current project)"),
			"id":                prop("string", "epic id"),
			"title":             prop("string", epicTitleDescription),
			"objective":         prop("string", "what the epic delivers"),
			"state":             propEnum("OPEN, RETIRED or REACHED; omitted keeps the epic's state", "OPEN", "RETIRED", "REACHED"),
			"target":            prop("string", "the release or milestone it maps to"),
			"check":             prop("string", epicCheckDescription+"; omitted keeps the epic's check, empty clears it"),
			"expected_revision": prop("integer", "the revision you read"),
			"idempotency_key":   prop("string", "your unique key for this update (retry-safe)"),
		}, "id", "title", "expected_revision", "idempotency_key"),
	},
	{
		"name": "set_feature",
		"description": "Turn a task into a feature of its goal, change a feature's link or move it to another goal, or with `remove` turn a feature back into a task. " +
			"The goal is the record's epic; position is its place in the goal's order; a mandatory feature needs a ground " +
			"(check or owner_condition), an optional one has none and may name its cheaper alternative. " +
			"A feature moves when goal is another OPEN epic of its project: give the mark and position for that goal; " +
			"its epic changes with the link, its confirmed tasks stay, and a DONE or CANCELLED feature does not move. Refused while the task is " +
			"reserved, team-managed or depended on by a task of its project (named); remove is refused while the feature has confirmed tasks. " +
			"Send the expected_revision you read; a stale revision returns the current record." + featureGuidePointer,
		"inputSchema": objSchema(featureLinkProps(map[string]any{
			"id":                prop("string", taskIDArg),
			"remove":            prop("boolean", "turn the feature back into a task (no link fields with it)"),
			"expected_revision": prop("integer", "the revision you read"),
			"idempotency_key":   prop("string", "your unique key for this write (retry-safe)"),
		}), "id", "expected_revision", "idempotency_key"),
	},
	{
		"name": "confirm_feature_task",
		"description": "Confirm a task on a feature (add it to the feature's confirmed tasks, its dependencies), or with `remove` take it out; " +
			"nothing else changes. The task may be in another project you can read; it may not be a feature. " +
			"Send the feature's expected_revision; a stale revision returns the current record." + featureGuidePointer,
		"inputSchema": objSchema(map[string]any{
			"id":                prop("string", "the feature: "+taskIDArg),
			"task":              prop("string", "the task to confirm: "+taskIDArg),
			"remove":            prop("boolean", "take the task out instead"),
			"expected_revision": prop("integer", "the feature's revision you read"),
			"idempotency_key":   prop("string", "your unique key for this write (retry-safe)"),
		}, "id", "task", "expected_revision", "idempotency_key"),
	},
	{
		"name": "list_features",
		"description": "The features of a goal (an epic) in position order: id, title, state, assignee, revision, the link and the number of " +
			"confirmed tasks; tie marks a position two features share; ready_to_close marks an open feature whose confirmed tasks " +
			"are all DONE or CANCELLED (at least one, each one you can read and still a task, not since made a feature). tasks_on_no_feature counts the goal's tasks, " +
			"not archived, that no feature of the project confirms; the goal's log is one. At most 100, no paging. Read a feature's tasks with list_tasks and `feature`." + taskReadScope + featureGuidePointer,
		"inputSchema": objSchema(map[string]any{
			"project":          prop("string", "project id (defaults to the current project; it selects what to read, it is not a limit)"),
			"epic":             prop("string", "the goal's epic id"),
			"include_archived": prop("boolean", "include archived features"),
		}, "epic"),
	},
	{
		"name": "add_task_comment",
		"description": "Append a Markdown comment to a task (never edits the task). Requires an idempotency_key; " +
			"the author and time are recorded by the service. In a team conversation only the coordinator may comment, " +
			"and a task under a reservation accepts it only from a coordinator of the team that holds it (otherwise task_held).",
		"inputSchema": objSchema(map[string]any{
			"id":              prop("string", taskIDArg),
			"body":            prop("string", "Markdown body (at most 32 KiB)"),
			"idempotency_key": prop("string", "your unique key for this comment (retry-safe)"),
		}, "id", "body", "idempotency_key"),
	},
}, append(append(append(reviewToolDefs, teamToolDefs...), teamWorkToolDefs...), reservationToolDefs...)...)

// taskIDArg and commentIDArg describe an id argument: the full id or the
// short form people write (docs/KANBAN-QUICKSTART.md).
const (
	taskIDArg    = "task id: the full id, or a unique prefix of at least 13 characters such as 01a17718-4ca9"
	commentIDArg = "comment id: the full id, or a unique prefix of at least 13 characters"
)

// taskRefProp is the typed reference: kind says what ref holds — task: a
// task id; doc: a document name; record: <collection>/<record id>;
// commit, pr, ci, url: an http(s) URL naming the service and the target;
// text: free text. Strings are refused since schema 13.

func taskRefProp() map[string]any {
	return map[string]any{"type": "object", "description": "typed reference {kind, ref, note?, scope?}",
		"properties": map[string]any{
			"kind":  propEnum("what ref holds", store.TaskRefKinds...),
			"ref":   prop("string", "task id | document name | <collection>/<record id> | http(s) URL | text"),
			"note":  prop("string", "optional note (at most 512 bytes)"),
			"scope": prop("string", "doc/record only: the project or group the target lives in (default: this project)"),
		},
		"required": []string{"kind", "ref"}}
}

func assigneeProp(desc string) map[string]any {
	return map[string]any{"type": "object", "description": desc + ": {kind: user|group, id: <access identity uuid>}",
		"properties": map[string]any{"kind": propEnum("user or group", "user", "group"), "id": prop("string", "identity uuid")},
		"required":   []string{"kind", "id"}}
}

func taskContentProps(extra map[string]any) map[string]any {
	props := map[string]any{
		"title":               prop("string", "short title (at most 256 bytes)"),
		"objective":           prop("string", "what done looks like"),
		"acceptance_criteria": prop("string", "how it is verified"),
		"non_goals":           prop("string", "explicitly out of scope"),
		"state":               propEnum("BACKLOG (default on create), READY, IN_PROGRESS, REVIEW, BLOCKED, DONE, CANCELLED", "BACKLOG", "READY", "IN_PROGRESS", "REVIEW", "BLOCKED", "DONE", "CANCELLED"),
		"assignee":            assigneeProp("optional assignee"),
		"blocker":             prop("string", "what blocks it, if BLOCKED"),
		"dependencies":        map[string]any{"type": "array", "items": prop("string", "full task id"), "description": "advisory task ids this depends on"},
		"candidate_refs":      map[string]any{"type": "array", "items": taskRefProp(), "description": "candidate references (the PR, branch, doc or task under consideration), typed"},
		"evidence_refs":       map[string]any{"type": "array", "items": taskRefProp(), "description": "evidence references (CI runs, reviews, merged commits), typed"},
		"next_action":         prop("string", "the next concrete step"),
		"archived":            prop("boolean", "archive (DONE/CANCELLED only)"),
		"epic":                prop("string", "optional epic id: an OPEN epic of the same project (an assignment a task already has survives the epic's retirement)"),
		"required_capability": prop("string", "optional capability the task requires, \"<kind>: <name>\" such as \"ops: network-x\"; empty means the project's own"),
	}
	for k, v := range extra {
		props[k] = v
	}
	return props
}

// featureLinkProps are the link's fields, as set_feature takes them flat.
func featureLinkProps(extra map[string]any) map[string]any {
	props := map[string]any{
		"goal":        prop("string", "the goal: the record's epic id (on set_feature, another OPEN epic of the project moves the feature there)"),
		"position":    prop("integer", "its place in the goal's order of delivery, from 1"),
		"mark":        propEnum("for this goal", "mandatory", "optional"),
		"ground":      propEnum("why mandatory (required for a mandatory feature, none for an optional one)", "check", "owner_condition"),
		"ground_note": prop("string", "the condition's words and date, or why the goal's check needs it"),
		"alternative": prop("string", "the cheaper way, if one exists"),
	}
	for k, v := range extra {
		props[k] = v
	}
	return props
}

func featureLinkProp() map[string]any {
	return map[string]any{"type": "object", "description": "optional: create the record as a feature with this link to its goal",
		"properties": featureLinkProps(nil), "required": []string{"goal", "position", "mark"}}
}

// epicCheckDescription says what an epic's check holds.
const epicCheckDescription = "the goal's check: what has to pass for the goal to count as reached"

// epicTitleDescription recommends a short name for a goal; nothing
// enforces it beyond the store's 256-byte bound.
const epicTitleDescription = "short title (at most 256 bytes); best a short name, like a heading, of at most about 60 characters, " +
	"the length the board page's goal selector shows whole, with what the epic is about in its objective"

// featureGuidePointer ends the three feature tools' descriptions. A team
// member's conversation lists list_features but not team_context, so the
// pointer says the read is there only where it is listed.
const featureGuidePointer = " Guide to features: team_context section=features, where listed."

// featureTools are the tools of the feature routes, which a hub one
// release older does not serve.
var featureTools = map[string]bool{"set_feature": true, "confirm_feature_task": true, "list_features": true}

var taskToolNames = func() map[string]bool {
	m := map[string]bool{}
	for _, d := range taskToolDefs {
		m[d["name"].(string)] = true
	}
	return m
}()

func isTaskTool(name string) bool { return taskToolNames[name] }

// reviewGatesTool reads a project's review gates. It is a task tool for its
// credential and its listing in a team, but it is listed and served also
// for a project whose tasks are off: the record is the project's, not its
// tasks'.
const reviewGatesTool = "project_review_gates"

// reviewGatesPath says whether path is a project's review gates read,
// /v1/projects/{p}/review-gates with no query.
func reviewGatesPath(path string) bool {
	rest, ok := strings.CutPrefix(path, "/v1/projects/")
	p, ok2 := strings.CutSuffix(rest, "/review-gates")
	return ok && ok2 && p != "" && !strings.ContainsAny(p, "/?#")
}

// taskToolDef is the definition of the named task tool.
func taskToolDef(name string) map[string]any {
	for _, d := range taskToolDefs {
		if d["name"] == name {
			return d
		}
	}
	panic("no task tool " + name)
}

// taskArgs are the task-tool arguments: the editable content is the
// storage type itself (one spelling, so a new field cannot be dropped on
// the way through), plus addressing, paging and the retry key. Decoded
// strictly, like the HTTP bodies they become: under replace-all updates a
// misspelled field must be an error, never a silent clear.
type taskArgs struct {
	store.TaskContent
	Project          string `json:"project"`
	ID               string `json:"id"`
	TaskID           string `json:"task_id"`
	CommentID        string `json:"comment_id"`
	IdempotencyKey   string `json:"idempotency_key"`
	ExpectedRevision int64  `json:"expected_revision"`
	IncludeArchived  bool   `json:"include_archived"`
	IncludeRetired   bool   `json:"include_retired"`
	Target           string `json:"target"`
	// Check is the epic's check: a pointer, so that update_epic sends it
	// only when given and an absent one keeps the epic's check.
	Check        *string         `json:"check"`
	After        json.RawMessage `json:"after"` // list: task id; history/comments: integer
	Limit        int             `json:"limit"`
	Body         string          `json:"body"`
	Query        string          `json:"query"`
	Last         *int            `json:"last"` // a pointer: an explicit 0 is refused, not taken as absent
	UpdatedSince string          `json:"updated_since"`
	Order        string          `json:"order"`
	Mine         bool            `json:"mine"`
	Kind         string          `json:"kind"`
	// Feature is the feature's id on a list or a search, and the link
	// object on create_task.
	Feature     json.RawMessage `json:"feature"`
	Goal        string          `json:"goal"`
	Position    int             `json:"position"`
	Mark        string          `json:"mark"`
	Ground      string          `json:"ground"`
	GroundNote  string          `json:"ground_note"`
	Alternative string          `json:"alternative"`
	Remove      bool            `json:"remove"`
	Task        string          `json:"task"`
	// Size is triage_task's typed size; no other tool takes it.
	Size string `json:"size"`
}

// epicBody is the epic tools' HTTP body: check only when given.
func epicBody(a taskArgs, extra map[string]any) map[string]any {
	m := map[string]any{"title": a.Title, "objective": a.Objective, "state": a.State, "target": a.Target}
	if a.Check != nil {
		m["check"] = *a.Check
	}
	for k, v := range extra {
		m[k] = v
	}
	return m
}

func decodeTaskArgs(raw json.RawMessage) (taskArgs, error) {
	var a taskArgs
	if len(raw) == 0 || string(raw) == "null" {
		return a, nil
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&a); err != nil {
		return a, fmt.Errorf("arguments: %w", err)
	}
	return a, nil
}

// content is the HTTP body for create/update: the content exactly as
// given (nil lists included; the service normalises them).
func (a *taskArgs) content() (map[string]any, error) {
	raw, err := json.Marshal(a.TaskContent)
	if err != nil {
		return nil, err
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil, err
	}
	return m, nil
}

// afterString is the list cursor (a task id); afterInt the history and
// comment cursor (a sequence or revision, accepted as a number or a
// numeric string so a model can echo next_cursor either way).
func (a *taskArgs) afterString() (string, error) {
	if len(a.After) == 0 || string(a.After) == "null" {
		return "", nil
	}
	var v string
	if err := json.Unmarshal(a.After, &v); err != nil {
		return "", errors.New("after must be the next_cursor string from the previous page")
	}
	return v, nil
}

func (a *taskArgs) afterInt() (int64, error) {
	if len(a.After) == 0 || string(a.After) == "null" {
		return 0, nil
	}
	var n int64
	if err := json.Unmarshal(a.After, &n); err == nil {
		return n, nil
	}
	var v string
	if err := json.Unmarshal(a.After, &v); err == nil {
		if n, err := strconv.ParseInt(v, 10, 64); err == nil {
			return n, nil
		}
	}
	return 0, errors.New("after must be the next_cursor number from the previous page")
}

// taskTool translates one task tool call into a task-API request made
// with the caller's authority and returns the JSON result as text.
func (s *srv) taskTool(ctx context.Context, name string, raw json.RawMessage) (string, error) {
	// The caller is resolved per call, never cached: on the stdio facade
	// that re-reads hub.json, so a rotated task credential takes effect
	// without a restart; on the hub it is already per request.
	tasks := s.tasks
	if tasks == nil && s.taskSetup != nil {
		var err error
		if tasks, err = s.taskSetup(); err != nil {
			return "", err
		}
	}
	if tasks == nil {
		return "", errors.New("task tools are not available on this server")
	}
	if strings.HasPrefix(name, "team_") {
		if name == "team_accept" && s.local != nil {
			// The checkout-bound facade records the process version the
			// attempt is accepted under before it sends the accept.
			return acceptWithRecord(ctx, tasks, s.project, s.local.dir, s.local.root, raw)
		}
		out, err := callTeamTool(ctx, tasks, s.project, name, raw)
		if err == nil && name == "team_leave" && s.taskSetup != nil {
			// The stdio facade runs in the checkout: an explicit leave ends the
			// saved membership, so a later setup or continue does not mistake
			// the closed handle for a stale one.
			var h struct {
				SessionID string `json:"session_id"`
			}
			if json.Unmarshal(raw, &h) == nil && h.SessionID != "" {
				dir, root := ".", mcpStateRoot()
				if s.local != nil {
					dir, root = s.local.dir, s.local.root
				}
				teamstate.NoteLeave(dir, root, h.SessionID)
			}
		}
		return out, err
	}
	if reservationTools[name] {
		return callReservationTool(ctx, tasks, s.project, name, raw)
	}
	var a taskArgs
	if !reviewTools[name] {
		var err error
		if a, err = decodeTaskArgs(raw); err != nil {
			return "", err
		}
	}
	if name != "triage_task" && (a.Size != "" || argPresent(raw, "size")) {
		return "", errors.New("size is set only by triage_task: an update or a create never carries it, and keeps the task's size")
	}
	if name != "create_epic" && name != "update_epic" && (a.Check != nil || argPresent(raw, "check")) {
		return "", errors.New("check belongs to an epic (create_epic, update_epic): a feature's check is its acceptance_criteria")
	}
	call := func(method, path string, body any, key string) (string, error) {
		var payload []byte
		if body != nil {
			payload, _ = PlainJSON(body)
		}
		headers := map[string]string{}
		if key != "" {
			headers["Idempotency-Key"] = key
		}
		status, resp, err := tasks(ctx, method, path, headers, payload)
		if err != nil {
			return "", err
		}
		if status/100 != 2 {
			if old := olderHubAnswer(name, status, resp); old != "" {
				return "", errors.New(old)
			}
			// A team-mode refusal carries the contract's envelope: pass its
			// code, message and next step through instead of "HTTP 403".
			if r := teamsession.ParseRefusal(status, resp); r != nil {
				return "", r
			}
			var e struct {
				Error   string          `json:"error"`
				Current json.RawMessage `json:"current"`
			}
			json.Unmarshal(resp, &e)
			if e.Error == "" {
				e.Error = fmt.Sprintf("HTTP %d", status)
			}
			if (status == http.StatusNotFound || status/100 == 3) && !bytes.Contains(resp, []byte(`"error"`)) {
				e.Error = "the hub does not serve task routes (upgrade the hub)"
			}
			if len(e.Current) > 0 {
				return "", fmt.Errorf("%s\ncurrent: %s", e.Error, e.Current)
			}
			return "", errors.New(e.Error)
		}
		var pretty bytes.Buffer
		if json.Indent(&pretty, resp, "", "  ") != nil {
			return "", errors.New("the hub returned a malformed task response")
		}
		return pretty.String(), nil
	}
	project := func() (string, error) {
		p := a.Project
		if p == "" {
			p = s.project
		}
		if p == "" {
			return "", errors.New("project argument is required on this server")
		}
		return url.PathEscape(p), nil
	}
	key := func() (string, error) {
		if a.IdempotencyKey == "" {
			return "", errors.New("idempotency_key is required (choose any unique string; reuse it only to retry this exact call)")
		}
		return a.IdempotencyKey, nil
	}
	taskID := func(id string) (string, error) {
		if id == "" {
			return "", errors.New("task id is required")
		}
		return url.PathEscape(id), nil
	}
	if reviewTools[name] {
		return callReviewTool(name, raw, call, taskID)
	}
	switch name {
	case "project_repository":
		p, err := project()
		if err != nil {
			return "", err
		}
		return call("GET", "/v1/projects/"+url.PathEscape(p)+"/repository", nil, "")
	case "project_review_gates":
		p, err := project()
		if err != nil {
			return "", err
		}
		text, err := call("GET", "/v1/projects/"+url.PathEscape(p)+"/review-gates", nil, "")
		if err != nil {
			return "", err
		}
		// Relayed only once it is a review gates answer for p that agrees
		// with itself, and re-encoded: the hub's own text (its note
		// included) is never relayed. Anything else is unknown, never a
		// policy.
		ans, err := reviewgates.Decode([]byte(text), p)
		if err != nil {
			return "", fmt.Errorf("project %s's review gates: %w; unknown, not \"no external review\"", p, err)
		}
		out, err := json.MarshalIndent(ans, "", "  ")
		if err != nil {
			return "", err
		}
		return string(out), nil
	case "list_tasks", "search_tasks":
		p, err := project()
		if err != nil {
			return "", err
		}
		q := url.Values{}
		switch {
		case name == "list_tasks" && a.Query != "":
			return "", errors.New("list_tasks takes no query: use search_tasks to find tasks by words")
		case name == "search_tasks" && (a.Order != "" || a.UpdatedSince != "" || a.Mine):
			return "", errors.New("order, updated_since and mine belong to list_tasks: a search is ranked by relevance")
		case a.Mine && a.Assignee != nil:
			return "", errors.New("mine and assignee are exclusive: mine is your own user identity")
		case name == "search_tasks" && strings.TrimSpace(a.Query) == "":
			return "", errors.New("query is required: the words to find")
		case name == "search_tasks" && a.Limit > 50:
			return "", errors.New("limit is at most 50 for a search: page with after for more")
		case name == "search_tasks":
			q.Set("q", a.Query)
			if a.Limit == 0 {
				a.Limit = 10
			}
		}
		if a.State != "" {
			q.Set("state", a.State)
		}
		if a.Mine {
			me, err := callerUserID(call)
			if err != nil {
				return "", err
			}
			q.Set("assignee", "user/"+me)
		}
		if a.Assignee != nil {
			q.Set("assignee", a.Assignee.Kind+"/"+a.Assignee.ID)
		}
		if a.UpdatedSince != "" {
			q.Set("updated_since", a.UpdatedSince)
		}
		if a.Order != "" {
			q.Set("order", a.Order)
		}
		if a.IncludeArchived {
			q.Set("include_archived", "true")
		}
		if a.Epic != "" {
			q.Set("epic", a.Epic)
		}
		if a.Kind != "" {
			q.Set("kind", a.Kind)
		}
		if len(a.Feature) > 0 && string(a.Feature) != "null" {
			var id string
			if json.Unmarshal(a.Feature, &id) != nil {
				return "", errors.New("feature is the feature's id on a list or a search")
			}
			q.Set("feature", id)
		}
		after, err := a.afterString()
		if err != nil {
			return "", err
		}
		if after != "" {
			q.Set("after", after)
		}
		if a.Limit > 0 {
			q.Set("limit", strconv.Itoa(a.Limit))
		}
		path := "/v1/projects/" + p + "/tasks"
		if len(q) > 0 {
			path += "?" + q.Encode()
		}
		page, err := call("GET", path, nil, "")
		if err != nil || name != "list_tasks" || after != "" {
			return page, err
		}
		return withCounts(call, p, q, page), nil
	case "get_task":
		id, err := taskID(a.ID)
		if err != nil {
			return "", err
		}
		return call("GET", "/v1/tasks/"+id, nil, "")
	case "list_epics":
		p, err := project()
		if err != nil {
			return "", err
		}
		path := "/v1/projects/" + p + "/epics"
		if a.IncludeRetired {
			path += "?include_retired=true"
		}
		return call("GET", path, nil, "")
	case "get_epic":
		p, err := project()
		if err != nil {
			return "", err
		}
		id, err := taskID(a.ID)
		if err != nil {
			return "", err
		}
		return call("GET", "/v1/projects/"+p+"/epics/"+id, nil, "")
	case "create_epic":
		p, err := project()
		if err != nil {
			return "", err
		}
		k, err := key()
		if err != nil {
			return "", err
		}
		return call("POST", "/v1/projects/"+p+"/epics", epicBody(a, nil), k)
	case "update_epic":
		p, err := project()
		if err != nil {
			return "", err
		}
		id, err := taskID(a.ID)
		if err != nil {
			return "", err
		}
		k, err := key()
		if err != nil {
			return "", err
		}
		if a.ExpectedRevision < 1 {
			return "", errors.New("expected_revision is required")
		}
		return call("PUT", "/v1/projects/"+p+"/epics/"+id, epicBody(a, map[string]any{"expected_revision": a.ExpectedRevision}), k)
	case "create_task":
		p, err := project()
		if err != nil {
			return "", err
		}
		k, err := key()
		if err != nil {
			return "", err
		}
		body, err := a.content()
		if err != nil {
			return "", err
		}
		if len(a.Feature) > 0 && string(a.Feature) != "null" {
			var link map[string]any
			if json.Unmarshal(a.Feature, &link) != nil {
				return "", errors.New("feature is the link object {goal, position, mark, ground?, ground_note?, alternative?}")
			}
			body["feature"] = link
		}
		return call("POST", "/v1/projects/"+p+"/tasks", body, k)
	case "update_task":
		id, err := taskID(a.ID)
		if err != nil {
			return "", err
		}
		k, err := key()
		if err != nil {
			return "", err
		}
		body, err := a.content()
		if err != nil {
			return "", err
		}
		body["expected_revision"] = a.ExpectedRevision
		out, err := call("PUT", "/v1/tasks/"+id, body, k)
		if err != nil || a.State != "DONE" {
			return out, err
		}
		return withFeatureCheck(call, out), nil
	case "triage_task":
		id, err := taskID(a.ID)
		if err != nil {
			return "", err
		}
		k, err := key()
		if err != nil {
			return "", err
		}
		// Only the fields named in the call are sent: an omitted
		// next_action must stay as it is, not become empty.
		var named map[string]json.RawMessage
		if err := json.Unmarshal(raw, &named); err != nil {
			return "", fmt.Errorf("arguments: %w", err)
		}
		body := map[string]any{"expected_revision": a.ExpectedRevision}
		if _, ok := named["state"]; ok {
			body["state"] = a.State
		}
		if argGivenAnyCase(raw, "next_action") { // null is the same as absent, as for the size
			body["next_action"] = a.NextAction
		}
		if argGivenAnyCase(raw, "size") { // null is the same as absent; "" clears
			body["size"] = a.Size
		}
		return call("POST", "/v1/tasks/"+id+"/triage", body, k)
	case "get_task_history":
		id, err := taskID(a.ID)
		if err != nil {
			return "", err
		}
		after, err := a.afterInt()
		if err != nil {
			return "", err
		}
		return call("GET", "/v1/tasks/"+id+"/history?"+pageQuery(after, a.Limit), nil, "")
	case "list_task_comments":
		id, err := taskID(a.ID)
		if err != nil {
			return "", err
		}
		after, err := a.afterInt()
		if err != nil {
			return "", err
		}
		if a.Last == nil {
			return call("GET", "/v1/tasks/"+id+"/comments?"+pageQuery(after, a.Limit), nil, "")
		}
		if *a.Last < 1 || *a.Last > 100 || argGiven(raw, "limit") {
			return "", errors.New("last is 1 to 100 and replaces limit: the N newest comments, newest first")
		}
		return call("GET", "/v1/tasks/"+id+"/comments?order=desc&"+pageQuery(after, *a.Last), nil, "")
	case "get_task_comment":
		id, err := taskID(a.TaskID)
		if err != nil {
			return "", err
		}
		if a.CommentID == "" {
			return "", errors.New("comment_id is required")
		}
		return call("GET", "/v1/tasks/"+id+"/comments/"+url.PathEscape(a.CommentID), nil, "")
	case "set_feature":
		id, err := taskID(a.ID)
		if err != nil {
			return "", err
		}
		k, err := key()
		if err != nil {
			return "", err
		}
		// Every field is sent, so the hub refuses remove with a link.
		return call("PUT", "/v1/tasks/"+id+"/feature", map[string]any{"goal": a.Goal, "position": a.Position, "mark": a.Mark, "ground": a.Ground,
			"ground_note": a.GroundNote, "alternative": a.Alternative, "remove": a.Remove, "expected_revision": a.ExpectedRevision}, k)
	case "confirm_feature_task":
		id, err := taskID(a.ID)
		if err != nil {
			return "", err
		}
		k, err := key()
		if err != nil {
			return "", err
		}
		if a.Task == "" {
			return "", errors.New("task is required: the task to confirm on the feature")
		}
		return call("POST", "/v1/tasks/"+id+"/feature/tasks", map[string]any{"task": a.Task, "remove": a.Remove, "expected_revision": a.ExpectedRevision}, k)
	case "list_features":
		p, err := project()
		if err != nil {
			return "", err
		}
		if a.Epic == "" {
			return "", errors.New("epic is required: the goal whose features to list")
		}
		path := "/v1/projects/" + p + "/epics/" + url.PathEscape(a.Epic) + "/features"
		if a.IncludeArchived {
			path += "?include_archived=true"
		}
		return call("GET", path, nil, "")
	case "add_task_comment":
		id, err := taskID(a.ID)
		if err != nil {
			return "", err
		}
		k, err := key()
		if err != nil {
			return "", err
		}
		return call("POST", "/v1/tasks/"+id+"/comments", map[string]string{"body": a.Body}, k)
	}
	return "", fmt.Errorf("unknown tool %q", name)
}

// errOlderHub is what a feature tool answers when the hub does not know
// features: it is one release older.
const errOlderHub = "this hub does not serve features: upgrade the hub to a release that has them"

// olderHubAnswer recognises a hub one release older from its refusal of a
// feature call. Such a hub does not route the feature paths (a plain 404,
// or the ordinary-token gate's 403 for a path it does not list), and its
// strict task decoder refuses a create that carries a link, so nothing is
// ever stored as work by mistake.
func olderHubAnswer(name string, status int, resp []byte) string {
	switch {
	case reviewTools[name] && olderReviewHub(status, resp):
		return errOlderReviewHub
	case featureTools[name] && status == http.StatusNotFound && !bytes.Contains(resp, []byte(`"error"`)):
		return errOlderHub
	case featureTools[name] && status == http.StatusForbidden && bytes.Contains(resp, []byte("ordinary token is not authorized for this endpoint")):
		return errOlderHub
	case name == "create_task" && status == http.StatusBadRequest && bytes.Contains(resp, []byte(`unknown field \"feature\"`)):
		return errOlderHub + "; nothing was created"
	}
	return ""
}

// withCounts adds the board's shape to a first list page: the counts
// under the page's assignee and epic filters (not its state or time,
// since the counts are per state). A hub that cannot count (one older
// than the counts route) leaves the page as it was.
func withCounts(call func(method, path string, body any, key string) (string, error), project string, q url.Values, page string) string {
	cq := url.Values{}
	for _, k := range []string{"assignee", "epic", "kind", "feature"} {
		if v := q.Get(k); v != "" {
			cq.Set(k, v)
		}
	}
	path := "/v1/projects/" + project + "/tasks/counts"
	if len(cq) > 0 {
		path += "?" + cq.Encode()
	}
	text, err := call("GET", path, nil, "")
	if err != nil {
		return page
	}
	var counts struct {
		Counts   map[string]int `json:"counts"`
		Archived int            `json:"archived"`
		Total    int            `json:"total"`
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal([]byte(text), &counts) != nil || counts.Counts == nil || json.Unmarshal([]byte(page), &fields) != nil {
		return page
	}
	fields["counts"], _ = json.Marshal(counts)
	out, err := json.MarshalIndent(fields, "", "  ")
	if err != nil {
		return page
	}
	return string(out)
}

// callerUserID asks the hub who the task credential is, for mine: the
// user identity an assignee filter names. A token without one (admin,
// legacy writer) cannot have tasks of its own.
func callerUserID(call func(method, path string, body any, key string) (string, error)) (string, error) {
	text, err := call("GET", "/v1/access/identity", nil, "")
	if err != nil {
		return "", fmt.Errorf("mine: could not read your identity: %w", err)
	}
	var id struct {
		UserID string `json:"user_id"`
	}
	if json.Unmarshal([]byte(text), &id) != nil || id.UserID == "" {
		return "", errors.New("mine needs a user credential: this token has no user identity to assign tasks to")
	}
	return id.UserID, nil
}

// argGiven reports whether the call's arguments name key with a non-null
// value, which a zero-valued field cannot tell from an omitted one.
func argGiven(raw json.RawMessage, key string) bool {
	var args map[string]json.RawMessage
	if json.Unmarshal(raw, &args) != nil {
		return false
	}
	v, ok := args[key]
	return ok && string(v) != "null"
}

// argPresent reports whether the arguments carry key at all, null included
// and in any letter case the decoder would bind to it (encoding/json folds
// names as strings.EqualFold does): a refusal of an argument must not be
// passed by sending null or another spelling.
func argPresent(raw json.RawMessage, key string) bool {
	var args map[string]json.RawMessage
	if json.Unmarshal(raw, &args) != nil {
		return false
	}
	for k := range args {
		if strings.EqualFold(k, key) {
			return true
		}
	}
	return false
}

// argGivenAnyCase is argPresent for a value that is not null: a client that
// fills an unused optional argument with null has not named it.
func argGivenAnyCase(raw json.RawMessage, key string) bool {
	var args map[string]json.RawMessage
	if json.Unmarshal(raw, &args) != nil {
		return false
	}
	for k, v := range args {
		if strings.EqualFold(k, key) && strings.TrimSpace(string(v)) != "null" {
			return true
		}
	}
	return false
}

func pageQuery(after int64, limit int) string {
	q := url.Values{}
	if after > 0 {
		q.Set("after", strconv.FormatInt(after, 10))
	}
	if limit > 0 {
		q.Set("limit", strconv.Itoa(limit))
	}
	return q.Encode()
}

// localTaskCaller is the stdio facade's route to task tools: the project's
// bound hub, with that hub's dedicated task credential. No credential
// configured is an actionable error, never a fallback to the local socket
// or to the hub's shared checkpoint token.
func localTaskCaller() (TaskCallFunc, error) { return taskCallerIn(".", mcpStateRoot()) }

const (
	taskStateEnabled  = "enabled"
	taskStateDisabled = "disabled"
	taskStateUnknown  = "unknown"
)

// taskCheckTimeout bounds the identity reads that precede a task call: the
// task-state probe and a project-local credential's validation. A var so
// that TestMain can raise it for the loopback fakes.
var taskCheckTimeout = 5 * time.Second

// probeTaskState asks the project's hub, with the task credential, whether
// tasks are enabled for the project — once, at session start. Anything
// short of a definite answer is unknown: no credential configured, the
// hub unreachable, a non-200, or a hub too old to say. Bounded so a slow
// hub cannot hold the session start.
func probeTaskState(dir, root, project string) string {
	state, _ := probeStart(dir, root, project)
	return state
}

// probeStart is probeTaskState and, from the same identity answer, whether
// the credential's user may take a team role (roles.go): anything short of
// a definite true is false.
func probeStart(dir, root, project string) (state string, facts roleFacts) {
	if project == "" {
		return taskStateUnknown, facts
	}
	call, err := taskCallerIn(dir, root)
	if err != nil {
		return taskStateUnknown, facts
	}
	ctx, cancel := context.WithTimeout(context.Background(), taskCheckTimeout)
	defer cancel()
	status, body, err := call(ctx, "GET", "/v1/access/identity?project="+url.QueryEscape(project), nil, nil)
	if err != nil || status != http.StatusOK {
		// The mark is the user's, not the project's: a project the hub
		// does not know or does not show the user still has one identity
		// read without the project decide it.
		return taskStateUnknown, identityRoleFacts(ctx, call)
	}
	var id struct {
		TasksEnabled *bool `json:"tasks_enabled"`
		MayTakeRoles bool  `json:"may_take_roles"`
		HoldsRoles   bool  `json:"holds_roles"`
	}
	if json.Unmarshal(body, &id) != nil {
		return taskStateUnknown, facts
	}
	facts = roleFacts{may: id.MayTakeRoles, holds: id.HoldsRoles}
	switch {
	case id.TasksEnabled == nil:
		return taskStateUnknown, facts
	case *id.TasksEnabled:
		return taskStateEnabled, facts
	}
	return taskStateDisabled, facts
}

// identityRoleFacts is may_take_roles and holds_roles of one identity read
// that names no project; anything short of a definite true is false.
func identityRoleFacts(ctx context.Context, call TaskCallFunc) roleFacts {
	status, body, err := call(ctx, "GET", "/v1/access/identity", nil, nil)
	if err != nil || status != http.StatusOK {
		return roleFacts{}
	}
	var id struct {
		MayTakeRoles bool `json:"may_take_roles"`
		HoldsRoles   bool `json:"holds_roles"`
	}
	if json.Unmarshal(body, &id) != nil {
		return roleFacts{}
	}
	return roleFacts{may: id.MayTakeRoles, holds: id.HoldsRoles}
}

// startIdentityPath reports whether METHOD and PATH are the session
// start's identity read, GET /v1/access/identity with or without its
// project query.
func startIdentityPath(method, path string) bool {
	rest, ok := strings.CutPrefix(path, "/v1/access/identity")
	return ok && method == http.MethodGet && (rest == "" || strings.HasPrefix(rest, "?project=") && !strings.ContainsAny(rest, "&#"))
}

// taskCallerIn resolves dir's hub binding strictly: a .aimem.json that
// exists but cannot be parsed is a refusal, never a silent trip to the
// default hub with that hub's credential (the fail-open read the capture
// paths use would answer "default hub" for a broken file).
func taskCallerIn(dir, root string) (TaskCallFunc, error) {
	if _, err := ident.ProjectHubNameStrict(dir); err != nil {
		return nil, fmt.Errorf("task tools refused: %w — fix the file; nothing was sent to any hub", err)
	}
	selected, err := taskcred.Resolve(dir, root)
	if err != nil {
		return nil, err
	}
	client, err := selected.Client()
	if err != nil {
		return nil, fmt.Errorf("task tools refused: %w; nothing was sent to any hub", err)
	}
	call := hubCaller(selected.Hub.URL, selected.Token, client)
	return func(ctx context.Context, method, path string, headers map[string]string, body []byte) (int, []byte, error) {
		// The review gates read is authorized by the hub as a read: a
		// project-local credential whose grant was reduced to read still
		// reads it, so the write check before task calls is not made. Nor
		// is it made for the role calls, which the hub decides for the
		// caller's user whatever the project grant, nor for the review
		// record calls, which a read grant authorizes (01a263fc, D6), nor for
		// the session start's identity read, which only reads the caller's
		// own facts (a reviewer with a read grant must see holds_roles).
		if !(method == http.MethodGet && reviewGatesPath(path)) && !rolePath(method, path) && !reviewPath(method, path) && !startIdentityPath(method, path) {
			checkCtx, cancel := context.WithTimeout(ctx, taskCheckTimeout)
			defer cancel()
			if err := selected.Validate(checkCtx); err != nil {
				return 0, nil, err
			}
		}
		status, raw, err := call(ctx, method, path, headers, body)
		if err == nil && status == http.StatusUnauthorized {
			// The hub does not accept the credential at all: name it and
			// the step that replaces it, not just the status.
			return status, raw, selected.Rejected(status)
		}
		return status, raw, err
	}, nil
}

// PlainJSON encodes V without HTML escaping: a review body (Markdown, at
// most 64 KiB) with <, > and & escaped to six bytes each would outgrow the
// hub's 256 KiB request bound; plain, it at most doubles (writeReviewJSON
// in the hub states the classes).
func PlainJSON(v any) ([]byte, error) {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return bytes.TrimSuffix(b.Bytes(), []byte{'\n'}), nil
}

// maxTaskResponseBytes bounds one hub response. The largest legal page is
// 100 comments or history snapshots of 32 KiB each; JSON escaping can
// inflate a byte to six, so 32 MiB holds any permitted page, and a longer
// body is an error rather than a silently truncated success.
const maxTaskResponseBytes = 32 << 20

// hubCaller performs task-API requests against a hub with one bearer.
func hubCaller(base, bearer string, client *http.Client) TaskCallFunc {
	return func(ctx context.Context, method, path string, headers map[string]string, body []byte) (int, []byte, error) {
		req, err := http.NewRequestWithContext(ctx, method, base+path, bytes.NewReader(body))
		if err != nil {
			return 0, nil, err
		}
		req.Header.Set("Authorization", "Bearer "+bearer)
		req.Header.Set("Content-Type", "application/json")
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		resp, err := client.Do(req)
		if err != nil {
			return 0, nil, fmt.Errorf("hub unreachable: %w", err)
		}
		defer resp.Body.Close()
		raw, err := io.ReadAll(io.LimitReader(resp.Body, maxTaskResponseBytes+1))
		if err != nil {
			return 0, nil, err
		}
		if len(raw) > maxTaskResponseBytes {
			return 0, nil, fmt.Errorf("the hub's response exceeds %d bytes; ask for a smaller page", maxTaskResponseBytes)
		}
		return resp.StatusCode, raw, nil
	}
}
