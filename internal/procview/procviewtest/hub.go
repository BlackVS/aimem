// Package procviewtest is a stand-in hub for the process numbers' tests:
// the routes the reader uses, answered from records kept in memory, with
// small pages so that paging is exercised.
package procviewtest

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Task is one record of the stand-in hub.
type Task = task

// Ready says whether a record is READY now.
func (h *Hub) Ready(t *Task) bool { return t.state() == "READY" }

// ID is a task's id.
func ID(t *Task) string { return t.id }

// readyToClose is the hub's mark: an open feature with at least one
// confirmed task, each one a task (not a feature) that is DONE or
// CANCELLED.
func (h *Hub) readyToClose(f *task) bool {
	if s := f.state(); s == "DONE" || s == "CANCELLED" || len(f.deps) == 0 {
		return false
	}
	for _, id := range f.deps {
		t := h.task(id)
		if t == nil || t.feature != nil || t.state() != "DONE" && t.state() != "CANCELLED" {
			return false
		}
	}
	return true
}

type task struct {
	id, project, epic, title string
	deps                     []string
	hist                     []rev_ // in order; the last is the current state
	feature                  *feature
	archived                 bool
}

type rev_ struct {
	state string
	at    string
}

type feature struct {
	goal     string
	position int
	mark     string
}

type comment struct {
	seq  int64
	body string
	at   string
}

type Hub struct {
	Epics    []map[string]any
	Tasks    []*task
	Comments map[string][]comment
	Fail     string // a path prefix answered with HTTP 500
	Reads    []string
	// Truncated marks the features answer as cut at the hub's cap.
	Truncated bool
	// After runs once after the first answer to a read of exactly this path.
	After map[string]func(*Hub)
	// ListFeatures puts the feature records in the task list, as a hub
	// asked for kind=any would; by default the list holds tasks only.
	ListFeatures bool
}

// task finds a record by its id, or, as the hub does for the short form
// people write, by a prefix only one id starts with.
func (h *Hub) task(id string) *task {
	var byPrefix []*task
	for _, t := range h.Tasks {
		if t.id == id {
			return t
		}
		if len(id) >= 4 && strings.HasPrefix(t.id, id) {
			byPrefix = append(byPrefix, t)
		}
	}
	if len(byPrefix) == 1 {
		return byPrefix[0]
	}
	return nil
}

// TS parses an RFC 3339 time.
func TS(s string) time.Time {
	t, err := time.Parse(time.RFC3339, s)
	if err != nil {
		panic(err)
	}
	return t
}

func (t *task) state() string { return t.hist[len(t.hist)-1].state }

func (t *task) updated() string { return t.hist[len(t.hist)-1].at }

// Call answers one request as the hub would.
func (h *Hub) Call(_ context.Context, method, path string, _ map[string]string, _ []byte) (int, []byte, error) {
	h.Reads = append(h.Reads, path)
	if f := h.After[path]; f != nil {
		delete(h.After, path)
		defer f(h)
	}
	if method != http.MethodGet {
		return 0, nil, fmt.Errorf("unexpected %s", method)
	}
	if h.Fail != "" && strings.HasPrefix(path, h.Fail) {
		return http.StatusInternalServerError, []byte(`{"error":"storage fault"}`), nil
	}
	u, _ := url.Parse(path)
	q := u.Query()
	parts := strings.Split(strings.Trim(u.Path, "/"), "/")
	ok := func(v any) (int, []byte, error) {
		b, _ := json.Marshal(v)
		return http.StatusOK, b, nil
	}
	notFound := func() (int, []byte, error) {
		return http.StatusNotFound, []byte(`{"error":"task not found"}`), nil
	}
	switch {
	case len(parts) == 4 && parts[1] == "projects" && parts[3] == "epics":
		return ok(map[string]any{"epics": h.Epics})
	case len(parts) == 5 && parts[3] == "epics":
		for _, e := range h.Epics {
			if e["id"] == parts[4] {
				return ok(e)
			}
		}
		return notFound()
	case len(parts) == 6 && parts[5] == "features":
		var out []map[string]any
		for _, t := range h.Tasks {
			if t.feature != nil && t.feature.goal == parts[4] {
				out = append(out, map[string]any{"id": t.id, "title": t.title, "state": t.state(), "archived": t.archived, "ready_to_close": h.readyToClose(t),
					"feature": map[string]any{"goal": t.feature.goal, "position": t.feature.position, "mark": t.feature.mark}})
			}
		}
		return ok(map[string]any{"features": out, "truncated": h.Truncated})
	case len(parts) == 4 && parts[3] == "tasks":
		var rows []map[string]any
		for _, t := range h.Tasks {
			if t.project != parts[2] || t.feature != nil && !h.ListFeatures {
				continue
			}
			if t.archived && q.Get("include_archived") != "true" {
				continue
			}
			if s := q.Get("state"); s != "" && t.state() != s {
				continue
			}
			if e := q.Get("epic"); e != "" && t.epic != e {
				continue
			}
			if s := q.Get("updated_since"); s != "" {
				since, err := time.Parse(time.RFC3339Nano, s)
				if err != nil {
					return http.StatusBadRequest, []byte(`{"error":"bad time"}`), nil
				}
				if TS(t.updated()).Before(since) {
					continue
				}
			}
			kind := "task"
			if t.feature != nil {
				kind = "feature"
			}
			rows = append(rows, map[string]any{"id": t.id, "title": t.title, "state": t.state(), "kind": kind, "epic": t.epic, "updated_at": t.updated()})
		}
		start, _ := strconv.Atoi(q.Get("after"))
		end := min(start+2, len(rows))
		page := map[string]any{"tasks": rows[start:end]}
		if end < len(rows) {
			page["next_cursor"] = strconv.Itoa(end)
		}
		return ok(page)
	case len(parts) == 3 && parts[1] == "tasks":
		t := h.task(parts[2])
		if t == nil {
			return notFound()
		}
		return ok(map[string]any{"id": t.id, "title": t.title, "state": t.state(), "dependencies": t.deps, "project": t.project, "epic": t.epic})
	case len(parts) == 4 && parts[3] == "history":
		t := h.task(parts[2])
		if t == nil {
			return notFound()
		}
		after, _ := strconv.Atoi(q.Get("after"))
		var changes []map[string]any
		for i := after; i < min(after+2, len(t.hist)); i++ {
			changes = append(changes, map[string]any{"task": map[string]any{"id": t.id, "revision": i + 1, "state": t.hist[i].state, "updated_at": t.hist[i].at}})
		}
		page := map[string]any{"changes": changes}
		if after+2 < len(t.hist) {
			page["next_cursor"] = after + 2
		}
		return ok(page)
	case len(parts) == 4 && parts[3] == "comments":
		if q.Get("order") != "desc" {
			return http.StatusBadRequest, nil, nil
		}
		cs := slices.Clone(h.Comments[parts[2]])
		slices.Reverse(cs)
		after, _ := strconv.Atoi(q.Get("after"))
		var out []map[string]any
		for i := after; i < min(after+1, len(cs)); i++ {
			out = append(out, map[string]any{"sequence": cs[i].seq, "body": cs[i].body, "created_at": cs[i].at})
		}
		page := map[string]any{"comments": out}
		if after+1 < len(cs) {
			page["next_cursor"] = after + 1
		}
		return ok(page)
	}
	return http.StatusNotFound, []byte(`{"error":"no such route"}`), nil
}

func revs(pairs ...string) []rev_ {
	var out []rev_
	for i := 0; i < len(pairs); i += 2 {
		out = append(out, rev_{pairs[i], pairs[i+1]})
	}
	return out
}

// Example is a goal like the design's worked example, extended for the
// review's rule. The run is on Wednesday 2026-12-02 at 12:00 UTC; the ISO
// week began on Monday 2026-11-30; the goal's last course check was at
// 2026-12-01T09:00Z, which is the window's start.
func Example() *Hub {
	const G = "goal"
	old := "2026-11-20T10:00:00Z"
	feat := func(id, title string, pos int, mark string, state string, deps ...string) *task {
		return &task{id: id, project: "alpha", epic: G, title: title, deps: deps, hist: revs(state, old),
			feature: &feature{goal: G, position: pos, mark: mark}}
	}
	mk := func(id, title string, hist []rev_, deps ...string) *task {
		return &task{id: id, project: "alpha", epic: G, title: title, deps: deps, hist: hist}
	}
	f5 := feat("F5", "[feature] archived", 2, "mandatory", "BACKLOG", "Z1")
	f5.archived = true
	return &Hub{
		Epics: []map[string]any{
			{"id": "old", "title": "Old epic", "state": "OPEN", "check": ""},
			{"id": G, "title": "The goal", "state": "OPEN", "target": "the target", "check": "the check"},
		},
		Comments: map[string][]comment{"L1": {
			{4, "**Course check 2026-11-30**", "2026-11-30T09:00:00Z"},
			{5, "**Course check 2026-12-01**", "2026-12-01T09:00:00Z"},
			{6, "a note, not a check", "2026-12-01T10:00:00Z"},
		}},
		Tasks: []*task{
			// Features: mandatory 1 (DONE), 2 and 5 (no confirmed task);
			// optional 3 and 3 again (a tie); an archived mandatory one and a
			// cancelled one, which count for nothing.
			feat("F1", "[feature] 1", 1, "mandatory", "DONE", "A1"),
			feat("F2", "[feature] 2", 2, "mandatory", "BACKLOG", "P1", "D1", "LATE"),
			feat("F3", "[feature] 3", 3, "optional", "BACKLOG", "N1", "T1"),
			feat("F4", "[feature] 3b", 3, "optional", "BACKLOG", "T1"),
			f5,
			feat("F7", "[feature] 5", 5, "mandatory", "BACKLOG"),
			feat("F8", "[feature] cancelled", 1, "mandatory", "CANCELLED", "S2"),

			// Open tasks.
			mk("U1", "[P0/S, hotfix] urgent", revs("BACKLOG", old)),
			mk("P1", "[P1/M, x] path one", revs("BACKLOG", old), "P2", "X1", "gone"),
			mk("P2", "[P2/S, x] a prerequisite", revs("READY", old)),
			mk("P3", "[P1/S, support] prerequisite of another project's task", revs("READY", old)),
			mk("R1", "[P1/S, release] v1", revs("READY", old), "P2"),
			mk("R2", "[P1/XS, release] empty", revs("BACKLOG", old)),
			mk("N1", "[P2/S] next one", revs("READY", old)),
			mk("T1", "[P1/S] on two features at one position", revs("BACKLOG", old)),
			mk("S1", "[P2/S, support] cleanup", revs("READY", old)),
			mk("S2", "[P3/S, support] old cleanup", revs("BACKLOG", old)),
			mk("Q1", "no bracket", revs("BACKLOG", old)),
			mk("Z1", "[P1/S] only an archived feature's", revs("BACKLOG", old)),
			mk("L1", "[goal's log] The goal: course checks", revs("IN_PROGRESS", old)),
			{id: "X1", project: "beta", title: "[P1/S] another project's path task", hist: revs("BACKLOG", old), deps: []string{"P3"}},

			// Changes in the week and the window.
			mk("A1", "[P1/S] done Monday, before the window", revs("BACKLOG", old, "IN_PROGRESS", "2026-11-29T10:00:00Z", "DONE", "2026-11-30T10:00:00Z")),
			mk("D1", "[P1/S] path, taken and done in the window", revs("BACKLOG", old, "IN_PROGRESS", "2026-12-01T10:00:00Z", "DONE", "2026-12-01T15:00:00Z")),
			mk("D2", "[P2/S, support] support done in the window", revs("BACKLOG", old, "IN_PROGRESS", "2026-11-29T10:00:00Z", "DONE", "2026-12-02T08:00:00Z")),
			mk("D3", "[P1/XS, release] a release of D1", revs("BACKLOG", old, "IN_PROGRESS", "2026-12-02T08:30:00Z", "IN_PROGRESS", "2026-12-02T08:40:00Z", "DONE", "2026-12-02T09:00:00Z"), "D1"),
			mk("D4", "plain, done in the window", revs("BACKLOG", old, "DONE", "2026-12-01T20:00:00Z")),
			mk("D5", "[P2/S, support] support done Monday", revs("BACKLOG", old, "DONE", "2026-11-30T12:00:00Z")),
			mk("LATE", "[P1/S] done long ago, edited in the window", revs("BACKLOG", old, "DONE", "2026-11-21T10:00:00Z", "DONE", "2026-12-01T12:00:00Z")),
			mk("C1", "[P2/S] dropped", revs("BACKLOG", old, "CANCELLED", "2026-12-01T11:00:00Z")),
		},
	}
}

// ServeHTTP serves the same answers over HTTP, for the tests that run the
// client against a hub.
func (h *Hub) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path == "/v1/access/identity" {
		json.NewEncoder(w).Encode(map[string]any{"scope": "project", "task_write": true, "tasks_enabled": true})
		return
	}
	body, _ := io.ReadAll(r.Body)
	status, resp, err := h.Call(r.Context(), r.Method, r.URL.RequestURI(), nil, body)
	if err != nil {
		w.WriteHeader(http.StatusBadGateway)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	w.Write(resp)
}

// Add files an open task of project alpha in the goal's epic.
func (h *Hub) Add(id, title, state string, deps ...string) {
	h.Tasks = append(h.Tasks, &task{id: id, project: "alpha", epic: "goal", title: title, deps: deps, hist: revs(state, "2026-11-20T10:00:00Z")})
}

// AddHist files a task of project alpha in the goal's epic with its
// revisions as state, time pairs.
func (h *Hub) AddHist(id, title string, hist []string, deps ...string) {
	h.Tasks = append(h.Tasks, &task{id: id, project: "alpha", epic: "goal", title: title, deps: deps, hist: revs(hist...)})
}

// AddFeature files a feature of project alpha in the goal, at a position,
// mandatory or optional, with its confirmed tasks.
func (h *Hub) AddFeature(id string, pos int, mark string, confirmed ...string) {
	h.Tasks = append(h.Tasks, &task{id: id, project: "alpha", epic: "goal", title: "[feature] " + id, deps: confirmed,
		hist: revs("BACKLOG", "2026-11-20T10:00:00Z"), feature: &feature{goal: "goal", position: pos, mark: mark}})
}

// Confirm adds a task to a feature's confirmed tasks.
func (h *Hub) Confirm(feature, id string) {
	f := h.task(feature)
	f.deps = append(f.deps, id)
}

// Archive archives a record, as the hub allows for DONE or CANCELLED.
func (h *Hub) Archive(id string) { h.task(id).archived = true }

// Move gives a task a new revision in state at the time.
func (h *Hub) Move(id, state, at string) {
	t := h.task(id)
	t.hist = append(t.hist, rev_{state, at})
}

// AddIn files a task of project alpha in the given epic ("" for none).
func (h *Hub) AddIn(epic, id, title string, hist []string) {
	h.Tasks = append(h.Tasks, &task{id: id, project: "alpha", epic: epic, title: title, hist: revs(hist...)})
}
