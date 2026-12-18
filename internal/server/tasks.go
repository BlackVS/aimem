package server

// Task service (docs/DESIGN-task-backend-implementation.md, stage 2): the
// one boundary where a request's credential becomes a trusted storage
// actor. Every handler re-derives project and permission from the
// request; nothing here trusts a body field for identity, time or
// revision, and a retry receipt never grants what the caller lost.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"path"
	"strconv"
	"strings"

	"aimem/internal/access"
	"aimem/internal/store"
)

// maxTaskRequestBytes bounds a raw task body: fields decode to at most
// 32 KiB, escaping and whitespace need headroom, nothing needs more.
const maxTaskRequestBytes = 256 << 10

// taskRoutes are the task routes: what the in-process MCP dispatcher may
// call, and (with POST /mcp) the exact surface an ordinary token may reach.
var taskRoutes = map[string]bool{
	"POST /v1/projects/{p}/teams/{team}/assignments":                       true,
	"GET /v1/projects/{p}/teams/{team}/assignments/{attempt}":              true,
	"POST /v1/projects/{p}/teams/{team}/assignments/{attempt}/accept":      true,
	"POST /v1/projects/{p}/teams/{team}/assignments/{attempt}/decline":     true,
	"POST /v1/projects/{p}/teams/{team}/assignments/{attempt}/withdraw":    true,
	"GET /v1/projects/{p}/teams/{team}/assignments/reserved":               true,
	"POST /v1/projects/{p}/teams/{team}/assignments/{attempt}/submit":      true,
	"POST /v1/projects/{p}/teams/{team}/assignments/{attempt}/review":      true,
	"POST /v1/projects/{p}/teams/{team}/assignments/{attempt}/block":       true,
	"POST /v1/projects/{p}/teams/{team}/assignments/{attempt}/resume-work": true,
	"POST /v1/projects/{p}/teams/{team}/assignments/{attempt}/cancel":      true,
	"POST /v1/projects/{p}/teams/{team}/assignments/{attempt}/stopped":     true,
	"POST /v1/projects/{p}/teams/{team}/assignments/{attempt}/close-stop":  true,
	"POST /v1/projects/{p}/teams/{team}/handoff":                           true,
	"POST /v1/projects/{p}/teams/{team}/tasks/{task}/edit":                 true,
	"POST /v1/projects/{p}/teams/{team}/tasks/{task}/finalize":             true,
	"POST /v1/projects/{p}/teams/{team}/messages":                          true,
	"GET /v1/projects/{p}/teams/{team}/messages":                           true,
	"GET /v1/projects/{p}/teams/{team}/inbox":                              true,
	"POST /v1/projects/{p}/teams/{team}/ack":                               true,
	"POST /v1/projects/{p}/teams/{team}/join":                              true,
	"GET /v1/projects/{p}/teams/{team}/members":                            true,
	"GET /v1/projects/{p}/teams/mine":                                      true,
	"POST /v1/projects/{p}/teams/{team}/heartbeat":                         true,
	"POST /v1/projects/{p}/teams/{team}/resume":                            true,
	"POST /v1/projects/{p}/teams/{team}/leave":                             true,
	"POST /v1/projects/{p}/teams/{team}/profile":                           true,
	"GET /v1/projects/{p}/tasks":                                           true,
	"GET /v1/projects/{p}/tasks/counts":                                    true,
	"POST /v1/projects/{p}/tasks":                                          true,
	"GET /v1/tasks/{id}":                                                   true,
	"PUT /v1/tasks/{id}":                                                   true,
	"POST /v1/tasks/{id}/triage":                                           true,
	"GET /v1/tasks/{id}/history":                                           true,
	"GET /v1/tasks/{id}/comments":                                          true,
	"POST /v1/tasks/{id}/comments":                                         true,
	"GET /v1/tasks/{id}/comments/{c}":                                      true,
	"GET /v1/tasks/{id}/reviews":                                           true,
	"POST /v1/tasks/{id}/reviews":                                          true,
	"GET /v1/tasks/{id}/reviews/{rid}":                                     true,
	"PUT /v1/tasks/{id}/feature":                                           true,
	"POST /v1/tasks/{id}/feature/tasks":                                    true,
	"GET /v1/projects/{p}/epics":                                           true,
	"POST /v1/projects/{p}/epics":                                          true,
	"GET /v1/projects/{p}/epics/{e}":                                       true,
	"PUT /v1/projects/{p}/epics/{e}":                                       true,
	"GET /v1/projects/{p}/epics/{e}/features":                              true,
	// The member reservation routes (C6a): the C5 authorizer derives the
	// actor from the individual credential and refuses every other kind.
	"POST /v1/projects/{p}/tasks/{task_id}/reservation/claim":                             true,
	"POST /v1/projects/{p}/tasks/{task_id}/reservation/transfer":                          true,
	"POST /v1/projects/{p}/tasks/{task_id}/reservation/update":                            true,
	"POST /v1/projects/{p}/tasks/{task_id}/reservation/release":                           true,
	"POST /v1/projects/{p}/tasks/{task_id}/reservation/finalize":                          true,
	"GET /v1/projects/{p}/tasks/{task_id}/reservation":                                    true,
	"GET /v1/projects/{p}/tasks/{task_id}/reservation/receipts/{operation}/{request_key}": true,
}

// ordinaryRoutes is the exact surface an ordinary (scoped user) token may
// reach besides its identity check: the task routes, whose handlers
// authorize every write themselves; the pilot's knowledge reads, whose
// handlers check the caller's grant themselves (knowledge.go); POST /mcp,
// whose dispatcher hides every other legacy tool from such a caller; and
// the project listing, read
// only, filtered for such a caller to the ordinary projects its user holds
// a grant on — the projects whose tasks it may read, which the task page
// needs for its project picker. Matched by the mux's own rules against
// these exact patterns — never by prefix — so a future route is refused
// until it is listed here (and Route.Ordinary shows it).
// repositoryReadRoute is the project repository read: on the ordinary
// surface and, through the project_repository tool, on /mcp.
const repositoryReadRoute = "GET /v1/projects/{p}/repository"

// reviewGatesReadRoute is the project review gates read, under the
// repository's rule: on the ordinary surface and, through the
// project_review_gates tool, on /mcp.
const reviewGatesReadRoute = "GET /v1/projects/{p}/review-gates"

// isIdentityRead is the caller's own identity (GET /v1/access/identity),
// which list_tasks' mine reads for the caller's user id. Every token may
// already call it directly (the bearer middleware exempts it from the
// ordinary-route table), and it answers only about the caller.
func isIdentityRead(r *http.Request) bool {
	return r.Method == http.MethodGet && r.URL.Path == "/v1/access/identity"
}

// processSetReadRoute is the stored process set: on the ordinary surface,
// served by its handler only under a current grant on the project.
const processSetReadRoute = "GET /v1/projects/{p}/process/set"

// The hub-served skills set (skills.go): the index of the imported sets
// with the effective skills, and one set's files; both on the ordinary
// surface under the same grant rule as the process set.
const (
	skillsIndexReadRoute = "GET /v1/projects/{p}/skills"
	skillsSetReadRoute   = "GET /v1/projects/{p}/skills/set"
)

var ordinaryRoutes = func() map[string]bool {
	m := maps.Clone(taskRoutes)
	maps.Copy(m, knowledgeRoute)
	m["POST /mcp"] = true
	m["GET /v1/projects"] = true
	m["GET /v1/projects/{p}/process"] = true // the selected process reference; the handler requires a grant on the project, history and the selector are admin reads
	m[repositoryReadRoute] = true            // the project's repository; the handler requires a grant on the project
	m[reviewGatesReadRoute] = true           // the project's review gates; the handler requires a grant on the project
	m[processSetReadRoute] = true            // the stored process set; the handler requires a grant on the project
	m[skillsIndexReadRoute] = true           // the imported skills sets and the effective skills; the handler requires a grant on the project
	m[skillsSetReadRoute] = true             // one skills set's files; the handler requires a grant on the project
	m["GET /v1/access/directory"] = true     // id, kind, name, enabled of every user and group: what the board labels assignees with
	m["POST /v1/identity/proofs"] = true     // identity.v1 proof receipt: the handler requires a live user-scoped token and TLS
	maps.Copy(m, roleRoutes)                 // the caller's own team roles and takings (teamroles.go)
	maps.Copy(m, hubNameOrdinaryRoutes)      // the hub's registry of hub names: the handler requires TLS and decides each credential (hubnames.go)
	maps.Copy(m, hubMessageOrdinaryRoutes)   // the hub's conversations: the handler requires TLS and decides each credential (hubmessages.go)
	maps.Copy(m, hubRightOrdinaryRoutes)     // the rights between owners and a session's directory: the handler requires TLS and decides each credential (hubrights.go)
	return m
}()

func (s *Server) ordinaryMux() *http.ServeMux {
	s.ordOnce.Do(func() {
		m := http.NewServeMux()
		for pattern := range ordinaryRoutes {
			m.HandleFunc(pattern, func(http.ResponseWriter, *http.Request) {})
		}
		s.ord = m
	})
	return s.ord
}

// canonicalPath reports whether the request path is already clean: the
// mux would otherwise match (or redirect to) the cleaned path, and the
// allow decision must be made on exactly the path a handler will see.
func canonicalPath(r *http.Request) bool {
	p := r.URL.EscapedPath()
	c := path.Clean(p)
	return p == c || p == c+"/"
}

// ordinaryAllowed reports whether r, on a canonical path, matches one of
// ordinaryRoutes exactly by the mux's own rules.
func (s *Server) ordinaryAllowed(r *http.Request) bool {
	if !canonicalPath(r) {
		return false
	}
	_, pattern := s.ordinaryMux().Handler(r)
	return ordinaryRoutes[pattern]
}

// taskActor is the trusted actor a mutation is stamped with. The unix
// socket carries no identity and is the local operator; admin credentials
// keep their name; ordinary tokens carry stable user and token IDs. Any
// other role (a legacy writer) yields an actor storage refuses, so a
// mutation handler that forgot authorizeTaskWrite still cannot write.
func taskActor(r *http.Request) store.TaskActor {
	id, ok := IdentityFrom(r.Context())
	switch {
	case !ok:
		return store.TaskActor{Kind: "admin", Name: "local"}
	case id.Role == "user":
		return store.TaskActor{Kind: "user", UserID: id.UserID, TokenID: id.TokenID, Name: id.Name}
	case id.Role == "admin":
		return store.TaskActor{Kind: "admin", Name: id.Name}
	}
	return store.TaskActor{Kind: id.Role, Name: id.Name}
}

// authorizeTaskWrite decides, for this attempt, whether the caller may
// mutate tasks in project. Admin credentials and the local operator may;
// legacy writer tokens never do; an ordinary token is decided by
// access.Store.DecideWrite, re-read every time — a grant removed a second
// ago is gone now. Outside team mode a caller who may not read the project
// gets the unknown project's answer before anything else is said about it,
// even whether its tasks are enabled; a caller who reads it is told that a
// write needs a write grant. A team conversation's answers are unchanged.
func (s *Server) authorizeTaskWrite(w http.ResponseWriter, r *http.Request, project string) bool {
	id, ok := IdentityFrom(r.Context())
	if !ok || id.Role == "admin" {
		return s.tasksEnabledFor(w, project)
	}
	if id.Role != "user" {
		if s.tasksEnabledFor(w, project) {
			s.fail(w, http.StatusForbidden, fmt.Errorf("token %q has role %q; task writes need an ordinary write token or an admin token", id.Name, id.Role))
		}
		return false
	}
	_, team := teamContextFrom(r.Context())
	if team && !s.tasksEnabledFor(w, project) {
		return false
	}
	decision, instance, ok := s.decideTaskWrite(w, id, project)
	if !ok {
		return false
	}
	if team {
		switch {
		case instance == "":
			s.fail(w, http.StatusForbidden, errors.New("project has no access identity"))
		case decision != access.WriteAllowed:
			s.fail(w, http.StatusForbidden, errors.New("token scope or current grant does not permit writes to this project"))
		default:
			return true
		}
		return false
	}
	switch decision {
	case access.WriteHidden:
		s.log.Warn("task write refused: no grant on the project", "user", id.Name, "user_id", id.UserID, "token_id", id.TokenID, "project", project)
		s.fail(w, http.StatusNotFound, errTaskProjectNotFound)
		return false
	case access.WriteReadOnly:
		if s.tasksEnabledFor(w, project) {
			s.fail(w, http.StatusForbidden, errWriteNeedsWriteGrant)
		}
		return false
	}
	return s.tasksEnabledFor(w, project)
}

// decideTaskWrite is access.Store.DecideWrite for the project's current
// instance; a project without one is hidden from every ordinary token. It
// has answered a fault when ok is false.
func (s *Server) decideTaskWrite(w http.ResponseWriter, id Identity, project string) (decision access.WriteDecision, instance string, ok bool) {
	instance, err := s.reg.ExistingProjectAccessID(project)
	if err != nil {
		s.log.Error("task write authorization", "project", project, "err", err)
		s.fail(w, http.StatusInternalServerError, errors.New("project access identity unavailable"))
		return access.WriteHidden, "", false
	}
	if instance == "" {
		return access.WriteHidden, "", true
	}
	db, ok := s.accessStore(w)
	if !ok {
		return access.WriteHidden, instance, false
	}
	if decision, err = db.DecideWrite(id.UserID, id.TokenID, instance); err != nil {
		s.log.Error("task write authorization", "project", project, "err", err)
		s.fail(w, http.StatusInternalServerError, errors.New("cannot check project access"))
		return access.WriteHidden, instance, false
	}
	return decision, instance, true
}

// errWriteNeedsWriteGrant answers a write by a caller who reads the project
// and may not write it: a read grant, or a read-only-scope token.
var errWriteNeedsWriteGrant = errors.New("this token reads the project but may not write it: a write needs a write grant on the project (`aimem access grant add` without --read) and a user- or project-scoped token")

// ErrTasksDisabled is the refusal every task mutation gets in a project
// whose tasks an admin has not enabled.
var ErrTasksDisabled = errors.New("tasks are not enabled for this project; an admin enables them on the hub (the console, or `aimem tasks on -p <project>` on the hub host)")

// tasksEnabledFor refuses a mutation in a project whose tasks are not
// enabled — for every credential, the local operator and admin tokens
// included: enablement is an admin decision recorded on the hub, and no
// caller's authority stands in for it. Read every time; a cached answer
// never authorizes a write.
func (s *Server) tasksEnabledFor(w http.ResponseWriter, project string) bool {
	db, err := s.reg.OpenExisting(project)
	if err != nil {
		s.log.Error("task enablement", "project", project, "err", err)
		s.fail(w, http.StatusInternalServerError, errors.New("task enablement unavailable"))
		return false
	}
	on, err := db.TasksEnabled()
	if err != nil {
		s.log.Error("task enablement", "project", project, "err", err)
		s.fail(w, http.StatusInternalServerError, errors.New("task enablement unavailable"))
		return false
	}
	if !on {
		s.fail(w, http.StatusForbidden, ErrTasksDisabled)
		return false
	}
	return true
}

// errTaskProjectNotFound is the one answer to a project the caller cannot
// read tasks in, whether it does not exist or the caller's user holds no
// grant on it: the refusal reveals nothing, and it names the remedy.
var errTaskProjectNotFound = errors.New("unknown project, or this token's user holds no grant on it; a hub admin grants access with `aimem access grant`")

// errTaskNotReadable is the same answer for a task id: not found, or in a
// project the caller's user holds no grant on.
var errTaskNotReadable = errors.New("task not found, or it is in a project this token's user holds no grant on; a hub admin grants access with `aimem access grant`")

// canReadTasks reports whether the caller may read project's tasks. Outside
// team mode an ordinary token needs a live grant on the project
// (access.CanReadToken); in team mode the linked profile's grant decides
// (teamGrantAllows). The admin token, a legacy writer token and the local
// socket read every project.
func (s *Server) canReadTasks(r *http.Request, project string) (bool, error) {
	id, ok := IdentityFrom(r.Context())
	if tc, team := teamContextFrom(r.Context()); team {
		return s.teamGrantAllows(id, tc, project)
	}
	if !ok || id.Role != "user" {
		return true, nil
	}
	instance, err := s.knowledgeInstance(project)
	if err != nil || instance == "" {
		return false, err
	}
	db, err := s.openAccess(false)
	if err != nil {
		return false, err
	}
	return db.CanReadToken(id.UserID, id.TokenID, instance)
}

// taskReadDenied answers a task read the caller holds no grant for. In
// team mode it is teamGrantDenied, unchanged. Outside it, the refusal is
// the not-found answer, and the hub's log records the token's user and the
// project — never task content — so an admin can see who needs a grant.
func (s *Server) taskReadDenied(w http.ResponseWriter, r *http.Request, project string, notFound error) bool {
	if _, team := teamContextFrom(r.Context()); team {
		return s.teamGrantDenied(w, r, project)
	}
	allowed, err := s.canReadTasks(r, project)
	if err != nil {
		s.log.Error("task read authorization", "project", project, "err", err)
		s.fail(w, http.StatusInternalServerError, errors.New("cannot check project access"))
		return true
	}
	if allowed {
		return false
	}
	s.logTaskReadRefused(r, project)
	s.fail(w, http.StatusNotFound, notFound)
	return true
}

// logTaskReadRefused records, for the hub's admin, a task read refused for
// want of a grant: the token's user and the project, never task content.
func (s *Server) logTaskReadRefused(r *http.Request, project string) {
	id, _ := IdentityFrom(r.Context())
	s.log.Warn("task read refused: no grant on the project", "user", id.Name, "user_id", id.UserID, "token_id", id.TokenID, "project", project)
}

// taskProject opens the ordinary project named in the path, never
// creating one: a task write into a mistyped name must not resurrect a
// dropped project as an empty husk.
func (s *Server) taskProject(w http.ResponseWriter, r *http.Request) (string, *store.DB) {
	p := r.PathValue("p")
	if store.IsReservedProject(p) {
		s.fail(w, http.StatusBadRequest, store.ErrTaskReservedScope)
		return "", nil
	}
	db, err := s.reg.OpenExisting(p)
	if errors.Is(err, store.ErrNoSuchProject) {
		s.fail(w, http.StatusNotFound, errTaskProjectNotFound)
		return "", nil
	}
	if err != nil {
		// The project exists but cannot be opened: a fault, never "absent".
		s.log.Error("task project open", "project", p, "err", err)
		s.fail(w, http.StatusInternalServerError, errors.New("task storage failure"))
		return "", nil
	}
	if s.teamGrantDenied(w, r, p) {
		return "", nil
	}
	return p, db
}

// taskReadProject is taskProject for a read: the caller also needs a
// grant on the project, and a project without one answers as unknown.
func (s *Server) taskReadProject(w http.ResponseWriter, r *http.Request) (string, *store.DB) {
	p, db := s.taskProject(w, r)
	if db == nil {
		return "", nil
	}
	// In team mode taskProject has applied the profile's grant already.
	if _, team := teamContextFrom(r.Context()); !team && s.taskReadDenied(w, r, p, errTaskProjectNotFound) {
		return "", nil
	}
	return p, db
}

// locateTask resolves a task ID to its owning project across every
// existing ordinary project: the partition is the authority, so a rename
// is reflected on the next read. A unique prefix of the task id, and of a
// comment id in the path, is replaced by the full id before anything else
// reads the path, so the handlers, retries and revision checks see only
// full ids.
//
// Outside team mode, for a read and a write alike, the caller needs a grant
// on the owning project, and a task in a project without one answers
// exactly as a task that does not exist. A prefix resolves among the tasks
// the caller may read, and a prefix that starts only tasks the caller may
// not read is refused, and logged, as that task would be. A write then has
// its own authorization (authorizeTaskWrite), which refuses a reader that
// may not write. In team mode the profile's grant decides, as before.
func (s *Server) locateTask(w http.ResponseWriter, r *http.Request) (string, *store.DB, bool) {
	var id string
	var err error
	_, team := teamContextFrom(r.Context())
	if !team {
		var denied []string
		id, denied, err = s.reg.ResolveReadableTaskID(r.PathValue("id"), func(p string) (bool, error) { return s.canReadTasks(r, p) })
		if errors.Is(err, store.ErrTaskNotFound) {
			for _, p := range denied {
				s.logTaskReadRefused(r, p)
			}
		}
	} else {
		id, err = s.reg.ResolveTaskID(r.PathValue("id"))
	}
	if err != nil {
		s.taskIDError(w, r, err, true)
		return "", nil, false
	}
	r.SetPathValue("id", id)
	project, db, err := s.reg.LocateTask(id)
	if err != nil {
		s.taskIDError(w, r, err, true)
		return "", nil, false
	}
	// taskReadDenied is teamGrantDenied in team mode.
	if s.taskReadDenied(w, r, project, errTaskNotReadable) {
		return "", nil, false
	}
	if c := r.PathValue("c"); c != "" {
		cid, err := db.ResolveTaskCommentID(id, c)
		if err != nil {
			s.taskIDError(w, r, err, false)
			return "", nil, false
		}
		r.SetPathValue("c", cid)
	}
	return project, db, true
}

// taskIDError answers a refused id: an ambiguous prefix names the ids it
// matches in the projects the caller may read and counts the others. On a
// read outside team mode, a task that is not found gets the same answer as
// one in a project the caller holds no grant on.
func (s *Server) taskIDError(w http.ResponseWriter, r *http.Request, err error, read bool) {
	_, team := teamContextFrom(r.Context())
	if read && !team && errors.Is(err, store.ErrTaskNotFound) {
		s.fail(w, http.StatusNotFound, errTaskNotReadable)
		return
	}
	var amb *store.AmbiguousIDError
	if !errors.As(err, &amb) {
		s.taskError(w, err)
		return
	}
	var shown []string
	hidden := 0
	for _, m := range amb.Matches {
		if m.Project != "" {
			if ok, gerr := s.canReadTasks(r, m.Project); gerr != nil || !ok {
				hidden++
				continue
			}
		}
		shown = append(shown, m.ID)
	}
	msg := "ambiguous id prefix " + amb.Prefix + ": it matches " + strings.Join(shown, ", ")
	switch {
	case len(shown) == 0:
		msg = fmt.Sprintf("ambiguous id prefix %s: it matches %d tasks in projects this credential cannot read", amb.Prefix, hidden)
	case hidden > 0:
		msg += fmt.Sprintf(" and %d more in projects this credential cannot read", hidden)
	}
	s.fail(w, http.StatusConflict, errors.New(msg+"; give more of the id"))
}

type taskLinks struct {
	Self     string `json:"self"`
	Project  string `json:"project"`
	History  string `json:"history"`
	Comments string `json:"comments"`
}

// taskResponse is the task as served: the storage snapshot, its owning
// project (resolved now, never stored), and origin-relative links a
// configured client resolves. Links carry no credential.
type taskResponse struct {
	store.Task
	Project string    `json:"project"`
	Links   taskLinks `json:"links"`
}

func taskView(project string, t store.Task) taskResponse {
	self := "/v1/tasks/" + t.ID
	return taskResponse{Task: t, Project: project, Links: taskLinks{
		Self: self, Project: "/v1/projects/" + project, History: self + "/history", Comments: self + "/comments",
	}}
}

// taskRow is one list entry: the bounded summary plus its own link, so a
// client never builds a task URL by hand.
type taskRow struct {
	store.TaskSummary
	Links struct {
		Self string `json:"self"`
	} `json:"links"`
}

type taskListResponse struct {
	Project string    `json:"project"`
	Tasks   []taskRow `json:"tasks"`
	Next    string    `json:"next_cursor,omitempty"`
}

type commentLinks struct {
	Self string `json:"self"`
	Task string `json:"task"`
}

type commentResponse struct {
	store.TaskComment
	Project string       `json:"project"`
	Links   commentLinks `json:"links"`
}

func commentView(project string, c store.TaskComment) commentResponse {
	return commentResponse{TaskComment: c, Project: project, Links: commentLinks{
		Self: "/v1/tasks/" + c.TaskID + "/comments/" + c.ID, Task: "/v1/tasks/" + c.TaskID,
	}}
}

// decodeTaskBody reads one bounded JSON object strictly: unknown fields,
// trailing values and oversized bodies are rejected before any field is
// looked at.
func (s *Server) decodeTaskBody(w http.ResponseWriter, r *http.Request, v any) bool {
	body := http.MaxBytesReader(w, r.Body, maxTaskRequestBytes)
	dec := json.NewDecoder(body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		var tooBig *http.MaxBytesError
		if errors.As(err, &tooBig) {
			s.fail(w, http.StatusRequestEntityTooLarge, fmt.Errorf("request body exceeds %d bytes", maxTaskRequestBytes))
			return false
		}
		s.fail(w, http.StatusBadRequest, fmt.Errorf("invalid JSON body: %v", err))
		return false
	}
	if _, err := dec.Token(); err != io.EOF {
		var tooBig *http.MaxBytesError
		if errors.As(err, &tooBig) {
			s.fail(w, http.StatusRequestEntityTooLarge, fmt.Errorf("request body exceeds %d bytes", maxTaskRequestBytes))
			return false
		}
		s.fail(w, http.StatusBadRequest, errors.New("request body must be a single JSON object"))
		return false
	}
	return true
}

// created answers 201 with a JSON body; the content type must be set
// before the status is written or net/http drops it.
func (s *Server) created(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusCreated)
	json.NewEncoder(w).Encode(v)
}

// assigneeExists refuses an assignee that names no known user or access
// group (storage checks only the shape). Existence, not state: a disabled
// user may still be named, and history stays readable either way.
func (s *Server) assigneeExists(w http.ResponseWriter, a *store.TaskAssignee) bool {
	if a == nil {
		return true
	}
	db, ok := s.accessStore(w)
	if !ok {
		return false
	}
	exists, err := db.IdentityExists(a.Kind, a.ID)
	if err != nil {
		s.log.Error("assignee lookup", "err", err)
		s.fail(w, http.StatusInternalServerError, errors.New("cannot check the assignee"))
		return false
	}
	if !exists {
		s.fail(w, http.StatusBadRequest, errors.New("assignee does not name a known user or access group"))
		return false
	}
	return true
}

// idempotencyKey is the one transport for retry keys over HTTP.
func (s *Server) idempotencyKey(w http.ResponseWriter, r *http.Request) (string, bool) {
	key := r.Header.Get("Idempotency-Key")
	if key == "" {
		s.fail(w, http.StatusBadRequest, errors.New("Idempotency-Key header is required for task writes"))
		return "", false
	}
	return key, true
}

// taskError maps storage outcomes to the documented statuses. Storage
// faults never echo internal detail.
func (s *Server) taskError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, store.ErrTaskNotFound), errors.Is(err, store.ErrEpicNotFound):
		s.fail(w, http.StatusNotFound, err)
	case errors.Is(err, store.ErrTaskArchived), errors.Is(err, store.ErrTaskRetryConflict), errors.Is(err, store.ErrManagedTask), errors.Is(err, store.ErrTaskReserved):
		s.fail(w, http.StatusConflict, err)
	case errors.Is(err, store.ErrTaskInvalid), errors.Is(err, store.ErrTaskReservedScope):
		s.fail(w, http.StatusBadRequest, err)
	default:
		s.log.Error("task storage", "err", err)
		s.fail(w, http.StatusInternalServerError, errors.New("task storage failure"))
	}
}

func queryInt(r *http.Request, name string) (int64, error) {
	v := r.URL.Query().Get(name)
	if v == "" {
		return 0, nil
	}
	n, err := strconv.ParseInt(v, 10, 64)
	if err != nil || n < 0 {
		return 0, fmt.Errorf("%s must be a non-negative integer", name)
	}
	return n, nil
}

func (s *Server) listTasks(w http.ResponseWriter, r *http.Request) {
	project, db := s.taskReadProject(w, r)
	if db == nil {
		return
	}
	var ok bool
	q := r.URL.Query()
	limit, err := queryInt(r, "limit")
	if err != nil {
		s.fail(w, http.StatusBadRequest, err)
		return
	}
	f := store.TaskFilter{State: q.Get("state"), Query: q.Get("q"), UpdatedSince: q.Get("updated_since"), Order: q.Get("order"), After: q.Get("after"), Limit: int(limit)}
	if q.Has("q") && strings.TrimSpace(f.Query) == "" { // a present but blank q is a search with no terms, not a list
		s.fail(w, http.StatusBadRequest, errors.New("search terms are blank"))
		return
	}
	switch q.Get("include_archived") {
	case "", "false", "0":
	case "true", "1":
		f.IncludeArchived = true
	default:
		s.fail(w, http.StatusBadRequest, errors.New("include_archived must be true or false"))
		return
	}
	if f.Assignee, err = assigneeFilter(q); err != nil {
		s.fail(w, http.StatusBadRequest, err)
		return
	}
	f.Epic = q.Get("epic")
	if f.Kind, f.Feature, ok = s.kindFilters(w, r, db); !ok {
		return
	}
	page, err := db.ListTasks(f)
	if err != nil {
		s.taskError(w, err)
		return
	}
	out := taskListResponse{Project: project, Tasks: make([]taskRow, 0, len(page.Tasks)), Next: page.Next}
	for _, t := range page.Tasks {
		row := taskRow{TaskSummary: t}
		row.Links.Self = "/v1/tasks/" + t.ID
		out.Tasks = append(out.Tasks, row)
	}
	s.ok(w, out)
}

// countTasks is the board's shape: the active tasks per state and the
// archived ones, under the list's assignee and epic filters.
func (s *Server) countTasks(w http.ResponseWriter, r *http.Request) {
	project, db := s.taskReadProject(w, r)
	if db == nil {
		return
	}
	q := r.URL.Query()
	assignee, err := assigneeFilter(q)
	if err != nil {
		s.fail(w, http.StatusBadRequest, err)
		return
	}
	kind, feature, ok := s.kindFilters(w, r, db)
	if !ok {
		return
	}
	counts, err := db.CountTasks(store.TaskFilter{Assignee: assignee, Epic: q.Get("epic"), Kind: kind, Feature: feature})
	if err != nil {
		s.taskError(w, err)
		return
	}
	s.ok(w, struct {
		Project string `json:"project"`
		store.TaskCounts
	}{project, counts})
}

// kindFilters reads the kind and feature query parameters. The feature is
// a feature of this project, named by its id or a unique prefix of it.
func (s *Server) kindFilters(w http.ResponseWriter, r *http.Request, db *store.DB) (kind, feature string, ok bool) {
	q := r.URL.Query()
	kind = q.Get("kind")
	switch kind {
	case "", store.TaskKindTask, store.TaskKindFeature, store.TaskKindAny:
	default:
		s.fail(w, http.StatusBadRequest, errors.New("kind must be task, feature or any"))
		return "", "", false
	}
	feature = q.Get("feature")
	if feature == "" {
		return kind, "", true
	}
	id, err := db.ResolveProjectTaskID(feature)
	var amb *store.AmbiguousIDError
	switch {
	case errors.As(err, &amb):
		s.taskIDError(w, r, err, false)
		return "", "", false
	case err != nil:
		s.fail(w, http.StatusBadRequest, errors.New("the feature filter names no feature of this project"))
		return "", "", false
	}
	return kind, id, true
}

// assigneeFilter reads the assignee query parameter, kind/id.
func assigneeFilter(q url.Values) (*store.TaskAssignee, error) {
	a := q.Get("assignee")
	if a == "" {
		return nil, nil
	}
	kind, id, ok := strings.Cut(a, "/")
	if !ok {
		return nil, errors.New("assignee filter must be kind/id")
	}
	return &store.TaskAssignee{Kind: kind, ID: id}, nil
}

func (s *Server) createTask(w http.ResponseWriter, r *http.Request) {
	project, db := s.taskProject(w, r)
	if db == nil {
		return
	}
	if !s.authorizeTaskWrite(w, r, project) {
		return
	}
	key, ok := s.idempotencyKey(w, r)
	if !ok {
		return
	}
	var body struct {
		store.TaskContent
		// Feature creates the record as a feature in one write
		// (docs/DESIGN-feature-record.md, section 6).
		Feature *store.FeatureLink `json:"feature"`
	}
	if !s.decodeTaskBody(w, r, &body) || !s.assigneeExists(w, body.Assignee) {
		return
	}
	content := body.TaskContent
	// A retry of a stored create returns its receipt unchecked: the text was
	// accepted when it was first written. The two creates keep their own
	// receipts, so each asks its own.
	replays := db.CreateReplays(content, taskActor(r), key)
	if body.Feature != nil {
		replays = db.CreateFeatureReplays(content, *body.Feature, taskActor(r), key)
	}
	if !replays {
		ref := s.checkTaskFields(r.Context(), content, nil)
		if ref == nil && body.Feature != nil {
			ref = s.checkFeatureText(r.Context(), *body.Feature, nil)
		}
		if ref != nil {
			s.refuseText(w, ref)
			return
		}
	}
	var task store.Task
	var err error
	if body.Feature != nil {
		task, err = db.CreateFeature(content, *body.Feature, taskActor(r), key)
	} else {
		task, err = db.CreateTask(content, taskActor(r), key)
	}
	if err != nil {
		s.taskError(w, err)
		return
	}
	s.log.Info("task created", "project", project, "task", task.ID, "actor", taskActor(r).Name)
	s.created(w, taskView(project, task))
}

func (s *Server) getTask(w http.ResponseWriter, r *http.Request) {
	project, db, ok := s.locateTask(w, r)
	if !ok {
		return
	}
	task, err := db.GetTask(r.PathValue("id"))
	if err != nil {
		s.taskError(w, err)
		return
	}
	s.ok(w, taskView(project, task))
}

type taskUpdateBody struct {
	store.TaskContent
	ExpectedRevision int64 `json:"expected_revision"`
}

func (s *Server) updateTask(w http.ResponseWriter, r *http.Request) {
	project, db, ok := s.locateTask(w, r)
	if !ok {
		return
	}
	if !s.authorizeTaskWrite(w, r, project) {
		return
	}
	key, ok := s.idempotencyKey(w, r)
	if !ok {
		return
	}
	var body taskUpdateBody
	if !s.decodeTaskBody(w, r, &body) || !s.assigneeExists(w, body.Assignee) {
		return
	}
	replay := db.UpdateReplays(r.PathValue("id"), body.TaskContent, body.ExpectedRevision, taskActor(r), key)
	if ref := s.checkTaskChange(r.Context(), db, r.PathValue("id"), body.TaskContent, replay); ref != nil {
		s.refuseText(w, ref)
		return
	}
	task, err := db.UpdateTask(r.PathValue("id"), body.TaskContent, body.ExpectedRevision, taskActor(r), key)
	if err != nil {
		// A revision conflict carries the current task in the same shape
		// every read serves; the caller passed read authorization already.
		var conflict *store.TaskConflict
		if errors.As(err, &conflict) {
			s.taskConflict(w, project, err, conflict)
			return
		}
		s.taskError(w, err)
		return
	}
	s.log.Info("task updated", "project", project, "task", task.ID, "revision", task.Revision, "actor", taskActor(r).Name)
	s.ok(w, taskView(project, task))
}

// taskConflict answers a stale expected revision with the current task in
// the shape every read serves; the caller passed read authorization already.
func (s *Server) taskConflict(w http.ResponseWriter, project string, err error, conflict *store.TaskConflict) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusConflict)
	json.NewEncoder(w).Encode(map[string]any{"error": err.Error(), "current": taskView(project, conflict.Current)})
}

func (s *Server) taskHistory(w http.ResponseWriter, r *http.Request) {
	project, db, ok := s.locateTask(w, r)
	if !ok {
		return
	}
	after, err := queryInt(r, "after")
	if err != nil {
		s.fail(w, http.StatusBadRequest, err)
		return
	}
	limit, err := queryInt(r, "limit")
	if err != nil {
		s.fail(w, http.StatusBadRequest, err)
		return
	}
	page, err := db.TaskHistory(r.PathValue("id"), after, int(limit))
	if err != nil {
		s.taskError(w, err)
		return
	}
	s.ok(w, struct {
		Project string             `json:"project"`
		Changes []store.TaskChange `json:"changes"`
		Next    int64              `json:"next_cursor,omitempty"`
	}{project, page.Changes, page.Next})
}

func (s *Server) listTaskComments(w http.ResponseWriter, r *http.Request) {
	project, db, ok := s.locateTask(w, r)
	if !ok {
		return
	}
	after, err := queryInt(r, "after")
	if err != nil {
		s.fail(w, http.StatusBadRequest, err)
		return
	}
	limit, err := queryInt(r, "limit")
	if err != nil {
		s.fail(w, http.StatusBadRequest, err)
		return
	}
	var desc bool
	switch r.URL.Query().Get("order") {
	case "", "asc":
	case "desc":
		desc = true
	default:
		s.fail(w, http.StatusBadRequest, errors.New("order must be asc or desc"))
		return
	}
	page, err := db.TaskCommentsOrdered(r.PathValue("id"), after, int(limit), desc)
	if err != nil {
		s.taskError(w, err)
		return
	}
	out := make([]commentResponse, 0, len(page.Comments))
	for _, c := range page.Comments {
		out = append(out, commentView(project, c))
	}
	s.ok(w, struct {
		Project  string            `json:"project"`
		Comments []commentResponse `json:"comments"`
		Next     int64             `json:"next_cursor,omitempty"`
	}{project, out, page.Next})
}

func (s *Server) addTaskComment(w http.ResponseWriter, r *http.Request) {
	project, db, ok := s.locateTask(w, r)
	if !ok {
		return
	}
	// In team mode a comment is a coordinator's triage write: role checked,
	// and refused on a held task unless the coordinator's own team holds it
	// (DESIGN-AIFORGE-PILOT-1 §4). Personal mode checks no hold.
	team, ok := s.authorizeTriageWrite(w, r, project)
	if !ok {
		return
	}
	key, ok := s.idempotencyKey(w, r)
	if !ok {
		return
	}
	var body struct {
		Body string `json:"body"`
	}
	if !s.decodeTaskBody(w, r, &body) {
		return
	}
	if ref := s.checkText(r.Context(), "body", body.Body); ref != nil {
		s.refuseText(w, ref)
		return
	}
	var c store.TaskComment
	var err error
	if team {
		tc, _ := teamContextFrom(r.Context())
		c, err = db.AddTaskCommentAsTeam(r.PathValue("id"), body.Body, taskActor(r), key, tc.ServiceID, tc.TeamID)
	} else {
		c, err = db.AddTaskComment(r.PathValue("id"), body.Body, taskActor(r), key)
	}
	if err != nil {
		if team && heldTask(err) {
			s.teamTaskHeld(w, r, project)
			return
		}
		s.taskError(w, err)
		return
	}
	s.log.Info("task comment added", "project", project, "task", c.TaskID, "comment", c.ID, "actor", taskActor(r).Name)
	s.created(w, commentView(project, c))
}

func (s *Server) getTaskComment(w http.ResponseWriter, r *http.Request) {
	project, db, ok := s.locateTask(w, r)
	if !ok {
		return
	}
	c, err := db.GetTaskComment(r.PathValue("id"), r.PathValue("c"))
	if err != nil {
		s.taskError(w, err)
		return
	}
	s.ok(w, commentView(project, c))
}

// --- MCP dispatch with the caller's own authority ---------------------

// taskMux is the route table handler, built once, used to dispatch task
// tool calls in-process.
func (s *Server) taskMux() http.Handler {
	s.muxOnce.Do(func() { s.mux = s.Handler() })
	return s.mux
}

type memResponse struct {
	status int
	header http.Header
	body   bytes.Buffer
}

func (m *memResponse) Header() http.Header { return m.header }
func (m *memResponse) Write(b []byte) (int, error) {
	if m.status == 0 {
		m.status = http.StatusOK
	}
	return m.body.Write(b)
}
func (m *memResponse) WriteHeader(code int) { m.status = code }

// MCPPrincipal tells the hub's /mcp endpoint how one request's task tools
// are served: in-process, against the task routes only, stamped with the
// very identity the bearer middleware authenticated for this request (bound
// here, whatever context the dispatcher passes) — never through the
// trusted local-socket client the legacy tools use. An ordinary token
// additionally sees task tools only. A request without identity (only the
// unix socket, where /mcp is not mounted) gets no task caller at all.
func (s *Server) MCPPrincipal(r *http.Request) (func(ctx context.Context, method, path string, headers map[string]string, body []byte) (int, []byte, error), bool) {
	id, ok := IdentityFrom(r.Context())
	if !ok {
		return nil, false
	}
	call := func(ctx context.Context, method, path string, headers map[string]string, body []byte) (int, []byte, error) {
		req, err := http.NewRequestWithContext(withIdentity(ctx, id), method, "http://aimem"+path, bytes.NewReader(body))
		if err != nil {
			return 0, nil, err
		}
		if _, pattern := s.ordinaryMux().Handler(req); !canonicalPath(req) || !(taskRoutes[pattern] || knowledgeRoute[pattern] || roleRoutes[pattern] || pattern == repositoryReadRoute || pattern == reviewGatesReadRoute || pattern == processSetReadRoute || isIdentityRead(req)) {
			return 0, nil, errors.New("not a task, project repository, review gates, process set, team role or pilot knowledge route")
		}
		req.Header.Set("Content-Type", "application/json")
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		rec := &memResponse{header: http.Header{}}
		s.taskMux().ServeHTTP(rec, req)
		return rec.status, rec.body.Bytes(), nil
	}
	return call, id.Role == "user"
}
