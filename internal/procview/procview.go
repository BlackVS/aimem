// Package procview reads a goal's process numbers from the routes the hub
// serves today (docs/DESIGN-process-views.md): the distance, each open
// task's tier, the picks by tier in a window and the support count of the
// calendar week. The client's MCP tool process_numbers and the command
// `aimem process draft` both call Read, so the two cannot disagree.
//
// Every number is exact or the call fails: a read that fails fails the
// whole call with the read named, and no partial count is returned.
package procview

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Call performs one GET against the hub with the session's own task
// credential: the signature of the MCP server's task caller.
type Call func(ctx context.Context, method, path string, headers map[string]string, body []byte) (status int, response []byte, err error)

// Params selects the goal and the window.
type Params struct {
	Project string    // the project whose tasks are counted
	Goal    string    // the goal's epic; empty: the project's one open epic with a check
	Log     string    // the goal's log; empty: the goal's task whose title starts "[goal's log]"
	Since   time.Time // the window's start; zero: the log's latest course check, else 24 hours before Until
	Until   time.Time // the window's end; zero: Now
	Now     time.Time // the time of the run; zero: time.Now()
}

// Rule names the tier rule Read computes, so an answer says which one.
const Rule = "the tier rule of the process set's handbook, \"Tiers and pickup\" (docs/DESIGN-process-views.md, section 11)"

// Numbers is the answer. Its JSON form is what process_numbers returns and
// what `aimem process draft --json` prints.
type Numbers struct {
	Project string `json:"project"`
	// Goal is nil when the project has no open goal, an ordinary state;
	// NoGoal then says what is not computed, and Distance and Week are nil.
	Goal        *Goal      `json:"goal"`
	NoGoal      string     `json:"no_goal,omitempty"`
	Window      Window     `json:"window"`
	GeneratedAt time.Time  `json:"generated_at"`
	Rule        string     `json:"rule"`
	Distance    *Distance  `json:"distance"`
	NextTask    *OpenTask  `json:"next_task"`
	NextNote    string     `json:"next_task_note,omitempty"`
	OpenTasks   []OpenTask `json:"open_tasks"`
	// Undecided lists at most UndecidedLimit tasks, oldest id first;
	// UndecidedCount is always exact, and UndecidedCut says how many the
	// list leaves out.
	Undecided      []OpenTask `json:"undecided"`
	UndecidedCount int        `json:"undecided_count"`
	UndecidedLimit int        `json:"undecided_limit"`
	UndecidedCut   int        `json:"undecided_cut"`
	Picks          Picks      `json:"picks"`
	Week           *Week      `json:"support_week"`
	Unreadable     []Missing  `json:"unreadable"`
	Reads          int        `json:"reads"`
}

// UndecidedLimit is the most undecided tasks an answer lists.
const UndecidedLimit = 25

// NoGoal is the answer's line for a project without an open goal.
const NoGoal = "no goal is open in this project: tiers, the distance and the support budget are not computed until one exists; naming a goal is the owner's"

// PlainOrder is the rule of the open tasks' order without a goal.
const PlainOrder = "the plain pickup order without a goal: READY with every dependency DONE first, then the oldest id"

// Goal is the goal's epic as read.
type Goal struct {
	ID     string `json:"id"`
	Title  string `json:"title"`
	State  string `json:"state"`
	Target string `json:"target,omitempty"`
	Log    string `json:"log,omitempty"`
}

// Window is the period the picks are counted in, and where its start came from.
type Window struct {
	Since       time.Time `json:"since"`
	Until       time.Time `json:"until"`
	SinceSource string    `json:"since_source"`
}

// Distance is how far the goal is: its open mandatory features.
type Distance struct {
	MandatoryOpen      []FeatureRef `json:"mandatory_open"`
	MandatoryOpenCount int          `json:"mandatory_open_count"`
	MandatoryTotal     int          `json:"mandatory_total"`
	OptionalOpenCount  int          `json:"optional_open_count"`
	OptionalTotal      int          `json:"optional_total"`
	// ReadyToClose lists the open features the hub marks ready to close:
	// every confirmed task DONE or CANCELLED. Closing one is a judgment of
	// its check, never the hub's.
	ReadyToClose []FeatureRef `json:"ready_to_close"`
	// GoalReady is GoalReadyLine once no mandatory feature is unfinished;
	// UnfinishedOptional then names the optional features to move, finish
	// or cancel before the goal is REACHED.
	GoalReady          string       `json:"goal_ready,omitempty"`
	UnfinishedOptional []FeatureRef `json:"unfinished_optional,omitempty"`
}

// GoalReadyLine is the distance's line when every mandatory feature is
// finished.
const GoalReadyLine = "goal ready for the owner: every mandatory feature is DONE or CANCELLED; marking the goal REACHED is the owner's"

// FeatureRef names a feature.
type FeatureRef struct {
	ID       string `json:"id"`
	Title    string `json:"title"`
	State    string `json:"state"`
	Position int    `json:"position"`
}

// OpenTask is a task with its tier, or, under undecided, the reason it has none.
type OpenTask struct {
	ID       string `json:"id"`
	Title    string `json:"title"`
	State    string `json:"state"`
	Tier     string `json:"tier,omitempty"`
	Ground   string `json:"ground"`
	Feature  string `json:"feature,omitempty"`
	Priority string `json:"priority,omitempty"`
	Eligible *bool  `json:"eligible,omitempty"`
}

// Pick is one change counted in the window or the week.
type Pick struct {
	ID     string    `json:"id"`
	Title  string    `json:"title"`
	Tier   string    `json:"tier,omitempty"`
	Ground string    `json:"ground,omitempty"`
	Event  string    `json:"event"`
	At     time.Time `json:"at"`
}

// Picks are the tasks taken and closed in the window, counted per tier.
// A task cancelled in the window is listed apart and not counted.
// Without a goal the counts are the totals only.
type Picks struct {
	TakenTotal  int            `json:"taken_total"`
	ClosedTotal int            `json:"closed_total"`
	Taken       map[string]int `json:"taken,omitempty"`
	Closed      map[string]int `json:"closed,omitempty"`
	Tasks       []Pick         `json:"tasks"`
	Cancelled   []Pick         `json:"cancelled"`
}

// Week is the support count of the calendar week that holds the window's
// end: support DONE against path DONE, by computed tier.
type Week struct {
	Week        string         `json:"week"`
	From        time.Time      `json:"from"`
	Until       time.Time      `json:"until"`
	Done        map[string]int `json:"done"`
	SupportDone int            `json:"support_done"`
	PathDone    int            `json:"path_done"`
	Ratio       *float64       `json:"support_per_path"`
	RatioNote   string         `json:"support_per_path_note,omitempty"`
	Budget      float64        `json:"budget"`
	Tasks       []Pick         `json:"tasks"`
}

// Missing is a task the hub answered "not found" for: it is not followed.
type Missing struct {
	ID       string `json:"id"`
	Needed   string `json:"needed_by"`
	Response string `json:"response"`
}

// ReadError is a read that failed; it names the read.
type ReadError struct {
	Path   string
	Status int
	Msg    string
}

func (e *ReadError) Error() string {
	if e.Status == 0 {
		return fmt.Sprintf("read GET %s failed: %s; no numbers were returned", e.Path, e.Msg)
	}
	return fmt.Sprintf("read GET %s failed: HTTP %d %s; no numbers were returned", e.Path, e.Status, e.Msg)
}

// Tiers in their order. Undecided is the key for a task without one.
const (
	Urgent    = "urgent"
	Path      = "path"
	Next      = "next"
	Support   = "support"
	Undecided = "undecided"
)

var tierRank = map[string]int{Urgent: 0, Path: 1, Next: 2, Support: 3}

func tierCounts() map[string]int {
	return map[string]int{Urgent: 0, Path: 0, Next: 0, Support: 0, Undecided: 0}
}

// record is what the reader keeps of a task.
type record struct {
	ID           string   `json:"id"`
	Title        string   `json:"title"`
	State        string   `json:"state"`
	Epic         string   `json:"epic"`
	Dependencies []string `json:"dependencies"`
}

// feature is a feature of the goal with its confirmed tasks.
type feature struct {
	FeatureRef
	Mandatory bool
	Archived  bool // archived or CANCELLED: not counted, and gives no tier
	Ready     bool // the hub's ready_to_close mark
	Confirmed []string
}

// unfinished is the hub's test for REACHED: neither DONE nor CANCELLED,
// archived or not.
func (f *feature) unfinished() bool { return f.State != "DONE" && f.State != "CANCELLED" }

// way is one feature a task is on the way of, and the task that waits for
// it there (empty when the feature confirms it directly).
type way struct {
	f   *feature
	via string
}

type reader struct {
	ctx      context.Context
	call     Call
	project  string
	reads    int
	records  map[string]*record
	missing  map[string]Missing
	features []*feature
	ways     map[string][]way
	tiers    map[string]verdict
	goalEpic string // the goal's epic: a task outside it on no feature's way is support
	logID    string // the goal's log as used, named or found: never an open task
	evals    int    // the rule's evaluations, for the test of its cost
}

// Read computes the numbers. It fails as a whole when any read fails.
func Read(ctx context.Context, call Call, p Params) (*Numbers, error) {
	if p.Project == "" {
		return nil, errors.New("project is required")
	}
	now := p.Now
	if now.IsZero() {
		now = time.Now()
	}
	now = now.UTC()
	until := p.Until.UTC()
	if p.Until.IsZero() {
		until = now
	}
	r := &reader{ctx: ctx, call: call, project: p.Project, records: map[string]*record{},
		missing: map[string]Missing{}, ways: map[string][]way{}, tiers: map[string]verdict{}}
	proj := "/v1/projects/" + url.PathEscape(p.Project)

	goal, err := r.goal(proj, p.Goal)
	if err != nil {
		return nil, err
	}
	if goal != nil {
		r.goalEpic = goal.ID
		if err := r.readFeatures(proj, goal.ID); err != nil {
			return nil, err
		}
		if err := r.closure(); err != nil {
			return nil, err
		}
	}

	// A log named by the caller, perhaps by the short id people write, is
	// read once so the reader uses its full id: for its comments and to
	// keep it out of the open tasks. A log the hub does not find fails.
	if p.Log != "" {
		var rec record
		if err := r.get("/v1/tasks/"+url.PathEscape(p.Log), &rec); err != nil {
			return nil, err
		}
		p.Log, r.logID = rec.ID, rec.ID
	}
	win := Window{Until: until}
	switch {
	case !p.Since.IsZero():
		win.Since, win.SinceSource = p.Since.UTC(), "given"
	case goal == nil:
		win.Since = until.Add(-24 * time.Hour)
		win.SinceSource = "24 hours before until: no goal, so no goal's log"
	default:
		log := p.Log
		if log == "" {
			if log, err = r.findLog(proj, goal.ID); err != nil {
				return nil, err
			}
		}
		goal.Log, r.logID = log, log
		var at time.Time
		var seq int64
		if log != "" {
			if at, seq, err = r.lastCheck(log); err != nil {
				return nil, err
			}
		}
		if at.IsZero() {
			win.Since = until.Add(-24 * time.Hour)
			win.SinceSource = "24 hours before until: no course check found on the goal's log"
			if log == "" {
				win.SinceSource = "24 hours before until: no goal's log found"
			}
		} else {
			win.Since = at.UTC()
			win.SinceSource = fmt.Sprintf("the latest course check on the goal's log %s (comment sequence %d)", log, seq)
		}
	}
	if win.Since.After(win.Until) {
		return nil, fmt.Errorf("the window's start %s is after its end %s", win.Since.Format(time.RFC3339), win.Until.Format(time.RFC3339))
	}

	out := &Numbers{Project: p.Project, Goal: goal, Window: win, GeneratedAt: now, Rule: Rule,
		OpenTasks: []OpenTask{}, Undecided: []OpenTask{}, UndecidedLimit: UndecidedLimit, Unreadable: []Missing{}}
	if goal == nil {
		out.NoGoal, out.Rule = NoGoal, PlainOrder
	} else {
		d := r.distance(goal.State == "OPEN")
		out.Distance = &d
	}

	if err := r.openTasks(proj, out); err != nil {
		return nil, err
	}
	if err := r.changes(proj, out); err != nil {
		return nil, err
	}
	for _, m := range r.missing {
		out.Unreadable = append(out.Unreadable, m)
	}
	slices.SortFunc(out.Unreadable, func(a, b Missing) int { return strings.Compare(a.ID, b.ID) })
	out.Reads = r.reads
	return out, nil
}

// get reads one path into v; any failure is the whole call's.
func (r *reader) get(path string, v any) error {
	r.reads++
	status, body, err := r.call(r.ctx, http.MethodGet, path, nil, nil)
	if err != nil {
		return &ReadError{Path: path, Msg: err.Error()}
	}
	if status != http.StatusOK {
		var e struct {
			Error string `json:"error"`
		}
		json.Unmarshal(body, &e)
		return &ReadError{Path: path, Status: status, Msg: e.Error}
	}
	if err := json.Unmarshal(body, v); err != nil {
		return &ReadError{Path: path, Status: status, Msg: "malformed answer: " + err.Error()}
	}
	return nil
}

// record reads a task once. A task the hub does not find is recorded as
// missing and returned as nil, never followed; any other failure fails.
func (r *reader) record(id, neededBy string) (*record, error) {
	if rec, ok := r.records[id]; ok {
		return rec, nil
	}
	if _, ok := r.missing[id]; ok {
		return nil, nil
	}
	var rec record
	err := r.get("/v1/tasks/"+url.PathEscape(id), &rec)
	var re *ReadError
	if errors.As(err, &re) && re.Status == http.StatusNotFound {
		r.missing[id] = Missing{ID: id, Needed: neededBy, Response: re.Msg}
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	r.records[id] = &rec
	return &rec, nil
}

func (r *reader) goal(proj, id string) (*Goal, error) {
	type epic struct {
		ID     string `json:"id"`
		Title  string `json:"title"`
		State  string `json:"state"`
		Target string `json:"target"`
		Check  string `json:"check"`
	}
	if id != "" {
		var e epic
		if err := r.get(proj+"/epics/"+url.PathEscape(id), &e); err != nil {
			return nil, err
		}
		return &Goal{ID: e.ID, Title: e.Title, State: e.State, Target: e.Target}, nil
	}
	var list struct {
		Epics []epic `json:"epics"`
	}
	if err := r.get(proj+"/epics", &list); err != nil {
		return nil, err
	}
	var open []epic
	for _, e := range list.Epics {
		if e.State == "OPEN" && strings.TrimSpace(e.Check) != "" {
			open = append(open, e)
		}
	}
	switch len(open) {
	case 1:
		e := open[0]
		return &Goal{ID: e.ID, Title: e.Title, State: e.State, Target: e.Target}, nil
	case 0:
		return nil, nil
	}
	ids := make([]string, len(open))
	for i, e := range open {
		ids[i] = e.ID
	}
	return nil, fmt.Errorf("project %s has %d open goals (%s): name the goal", r.project, len(open), strings.Join(ids, ", "))
}

func (r *reader) readFeatures(proj, goal string) error {
	var list struct {
		Features []struct {
			ID       string `json:"id"`
			Title    string `json:"title"`
			State    string `json:"state"`
			Archived bool   `json:"archived"`
			Ready    bool   `json:"ready_to_close"`
			Feature  struct {
				Position int    `json:"position"`
				Mark     string `json:"mark"`
			} `json:"feature"`
		} `json:"features"`
		Truncated bool `json:"truncated"`
	}
	path := proj + "/epics/" + url.PathEscape(goal) + "/features?include_archived=true"
	if err := r.get(path, &list); err != nil {
		return err
	}
	if list.Truncated {
		return &ReadError{Path: path, Msg: fmt.Sprintf("the goal has more features than one read returns (%d returned, truncated)", len(list.Features))}
	}
	for _, f := range list.Features {
		ft := &feature{FeatureRef: FeatureRef{ID: f.ID, Title: f.Title, State: f.State, Position: f.Feature.Position},
			Mandatory: f.Feature.Mark == "mandatory", Archived: f.Archived || f.State == "CANCELLED", Ready: f.Ready}
		r.features = append(r.features, ft)
		if f.Archived {
			continue
		}
		rec, err := r.record(f.ID, "the goal's feature list")
		if err != nil {
			return err
		}
		if rec != nil {
			ft.Confirmed = rec.Dependencies
		}
	}
	return nil
}

// closure follows each feature's confirmed tasks and their dependencies to
// any depth, across projects, and records for every task reached the
// feature and the task that waits for it.
func (r *reader) closure() error {
	for _, f := range r.features {
		if f.Archived {
			continue
		}
		seen := map[string]bool{}
		type step struct{ id, via string }
		queue := make([]step, 0, len(f.Confirmed))
		for _, id := range f.Confirmed {
			queue = append(queue, step{id, ""})
		}
		for len(queue) > 0 {
			s := queue[0]
			queue = queue[1:]
			if seen[s.id] {
				continue
			}
			seen[s.id] = true
			r.ways[s.id] = append(r.ways[s.id], way{f: f, via: s.via})
			rec, err := r.record(s.id, "feature "+f.ID)
			if err != nil {
				return err
			}
			if rec == nil {
				continue
			}
			for _, d := range rec.Dependencies {
				queue = append(queue, step{d, s.id})
			}
		}
	}
	return nil
}

// distance counts the goal's features; the goal line is given only for an
// OPEN goal that holds at least one feature.
func (r *reader) distance(goalOpen bool) Distance {
	d := Distance{MandatoryOpen: []FeatureRef{}, ReadyToClose: []FeatureRef{}}
	mandatoryUnfinished := 0
	var optional []FeatureRef
	for _, f := range r.features {
		if f.unfinished() {
			if f.Mandatory {
				mandatoryUnfinished++
			} else {
				optional = append(optional, f.FeatureRef)
			}
		}
		if f.Archived {
			continue
		}
		if f.Ready && f.State != "DONE" {
			d.ReadyToClose = append(d.ReadyToClose, f.FeatureRef)
		}
		open := f.State != "DONE"
		if f.Mandatory {
			d.MandatoryTotal++
			if open {
				d.MandatoryOpen = append(d.MandatoryOpen, f.FeatureRef)
			}
		} else {
			d.OptionalTotal++
			if open {
				d.OptionalOpenCount++
			}
		}
	}
	byPosition := func(a, b FeatureRef) int { return a.Position - b.Position }
	slices.SortStableFunc(d.MandatoryOpen, byPosition)
	slices.SortStableFunc(d.ReadyToClose, byPosition)
	d.MandatoryOpenCount = len(d.MandatoryOpen)
	if goalOpen && len(r.features) > 0 && mandatoryUnfinished == 0 {
		d.GoalReady = GoalReadyLine
		slices.SortStableFunc(optional, byPosition)
		d.UnfinishedOptional = optional
	}
	return d
}

type row struct {
	ID        string    `json:"id"`
	Title     string    `json:"title"`
	State     string    `json:"state"`
	Kind      string    `json:"kind"`
	Epic      string    `json:"epic"`
	UpdatedAt time.Time `json:"updated_at"`
}

// plan says whether a task is a record of the plan, not work to take: a
// feature, or a goal's log.
func (t row) plan() bool {
	return t.Kind == "feature" || strings.HasPrefix(strings.TrimSpace(t.Title), "[goal's log]")
}

// list reads every page of a project's task list.
func (r *reader) list(proj string, q url.Values) ([]row, error) {
	q.Set("limit", "100")
	var all []row
	for {
		var page struct {
			Tasks []row  `json:"tasks"`
			Next  string `json:"next_cursor"`
		}
		if err := r.get(proj+"/tasks?"+q.Encode(), &page); err != nil {
			return nil, err
		}
		all = append(all, page.Tasks...)
		if page.Next == "" || len(page.Tasks) == 0 {
			return all, nil
		}
		q.Set("after", page.Next)
	}
}

func (r *reader) findLog(proj, goal string) (string, error) {
	rows, err := r.list(proj, url.Values{"epic": {goal}})
	if err != nil {
		return "", err
	}
	var logs []string
	for _, t := range rows {
		if strings.HasPrefix(t.Title, "[goal's log]") {
			logs = append(logs, t.ID)
		}
	}
	if len(logs) == 1 {
		return logs[0], nil
	}
	return "", nil
}

// lastCheck is the newest comment on the log that starts "**Course check".
func (r *reader) lastCheck(log string) (time.Time, int64, error) {
	var after int64
	for {
		q := url.Values{"order": {"desc"}, "limit": {"100"}}
		if after > 0 {
			q.Set("after", strconv.FormatInt(after, 10))
		}
		var page struct {
			Comments []struct {
				Sequence  int64     `json:"sequence"`
				Body      string    `json:"body"`
				CreatedAt time.Time `json:"created_at"`
			} `json:"comments"`
			Next int64 `json:"next_cursor"`
		}
		if err := r.get("/v1/tasks/"+url.PathEscape(log)+"/comments?"+q.Encode(), &page); err != nil {
			return time.Time{}, 0, err
		}
		for _, c := range page.Comments {
			if strings.HasPrefix(strings.TrimSpace(c.Body), "**Course check") {
				return c.CreatedAt, c.Sequence, nil
			}
		}
		if page.Next == 0 || len(page.Comments) == 0 {
			return time.Time{}, 0, nil
		}
		after = page.Next
	}
}

// openTasks lists the project's READY, IN_PROGRESS and BACKLOG tasks in the
// order the tiers give, and names the first READY one whose dependencies are
// all DONE.
func (r *reader) openTasks(proj string, out *Numbers) error {
	// One list in id order, filtered here: three lists by state would
	// list a task that moves between two of them twice, or not at all.
	all, err := r.list(proj, url.Values{})
	if err != nil {
		return err
	}
	var rows []row
	for _, t := range all {
		if (t.State == "READY" || t.State == "IN_PROGRESS" || t.State == "BACKLOG") && !t.plan() && t.ID != r.logID {
			rows = append(rows, t)
		}
	}
	if out.Goal == nil {
		return r.plainOrder(rows, out)
	}
	type ranked struct {
		OpenTask
		pos int
	}
	var decided []ranked
	for _, t := range rows {
		v, err := r.tier(t.ID, t.Title, t.Epic)
		if err != nil {
			return err
		}
		ot := OpenTask{ID: t.ID, Title: t.Title, State: t.State, Tier: v.tier, Ground: v.ground, Feature: v.feature, Priority: priority(t.Title)}
		if t.State == "READY" {
			ok, err := r.eligible(t.ID)
			if err != nil {
				return err
			}
			ot.Eligible = &ok
		}
		if v.tier == "" {
			out.Undecided = append(out.Undecided, ot)
			continue
		}
		decided = append(decided, ranked{ot, v.position})
	}
	slices.SortStableFunc(decided, func(a, b ranked) int {
		if c := tierRank[a.Tier] - tierRank[b.Tier]; c != 0 {
			return c
		}
		if c := a.pos - b.pos; c != 0 {
			return c
		}
		if c := priorityRank(a.Priority) - priorityRank(b.Priority); c != 0 {
			return c
		}
		return strings.Compare(a.ID, b.ID)
	})
	for _, d := range decided {
		out.OpenTasks = append(out.OpenTasks, d.OpenTask)
	}
	slices.SortStableFunc(out.Undecided, func(a, b OpenTask) int { return strings.Compare(a.ID, b.ID) })
	out.UndecidedCount = len(out.Undecided)
	if len(out.Undecided) > UndecidedLimit {
		out.UndecidedCut = len(out.Undecided) - UndecidedLimit
		out.Undecided = out.Undecided[:UndecidedLimit]
	}
	for i := range out.OpenTasks {
		if t := out.OpenTasks[i]; t.State == "READY" && t.Eligible != nil && *t.Eligible {
			out.NextTask = &out.OpenTasks[i]
			return nil
		}
	}
	out.NextNote = "no READY task with its dependencies DONE has a tier"
	return nil
}

// plainOrder lists the open tasks of a project without a goal: READY with
// every dependency DONE first, then the oldest id; the first is the next
// task. No tier is computed.
func (r *reader) plainOrder(rows []row, out *Numbers) error {
	type plain struct {
		OpenTask
		first bool
	}
	var all []plain
	for _, t := range rows {
		ot := OpenTask{ID: t.ID, Title: t.Title, State: t.State, Ground: "no goal: the plain pickup order", Priority: priority(t.Title)}
		first := false
		if t.State == "READY" {
			ok, err := r.eligible(t.ID)
			if err != nil {
				return err
			}
			ot.Eligible, first = &ok, ok
		}
		all = append(all, plain{ot, first})
	}
	slices.SortStableFunc(all, func(a, b plain) int {
		if a.first != b.first {
			if a.first {
				return -1
			}
			return 1
		}
		return strings.Compare(a.ID, b.ID)
	})
	for _, p := range all {
		out.OpenTasks = append(out.OpenTasks, p.OpenTask)
	}
	if len(all) > 0 && all[0].first {
		out.NextTask = &out.OpenTasks[0]
	} else {
		out.NextNote = "no READY task has its dependencies DONE"
	}
	return nil
}

// eligible says whether every dependency of a task is DONE. An unreadable
// dependency is not DONE.
func (r *reader) eligible(id string) (bool, error) {
	rec, err := r.record(id, "the open tasks")
	if err != nil || rec == nil {
		return false, err
	}
	for _, d := range rec.Dependencies {
		dep, err := r.record(d, id)
		if err != nil {
			return false, err
		}
		if dep == nil || dep.State != "DONE" {
			return false, nil
		}
	}
	return true, nil
}

// changes reads the history of every task updated since the earlier of the
// window's start and the week's start, and counts the picks and the week.
func (r *reader) changes(proj string, out *Numbers) error {
	until := out.Window.Until
	tiered := out.Goal != nil
	y, w := until.ISOWeek()
	day := (int(until.Weekday()) + 6) % 7
	weekFrom := time.Date(until.Year(), until.Month(), until.Day()-day, 0, 0, 0, 0, time.UTC)
	out.Picks = Picks{Tasks: []Pick{}, Cancelled: []Pick{}}
	from := out.Window.Since
	if tiered {
		out.Week = &Week{Week: fmt.Sprintf("%d-W%02d", y, w), From: weekFrom, Until: until, Done: tierCounts(), Tasks: []Pick{}}
		out.Picks.Taken, out.Picks.Closed = tierCounts(), tierCounts()
		if weekFrom.Before(from) {
			from = weekFrom
		}
	}
	rows, err := r.list(proj, url.Values{"updated_since": {from.Format(time.RFC3339Nano)}, "include_archived": {"true"}})
	if err != nil {
		return err
	}
	// The window is (since, until]: the store keeps whole seconds, so an
	// event in the second of the last course check belongs to the window
	// that check closed. The week is [Monday 00:00, until].
	inWindow := func(t time.Time) bool { return t.After(out.Window.Since) && !t.After(until) }
	inWeek := func(t time.Time) bool { return !t.Before(weekFrom) && !t.After(until) }
	for _, t := range rows {
		hist, err := r.history(t.ID)
		if err != nil {
			return err
		}
		var takes []time.Time
		var cancelled, done time.Time
		prev := ""
		for _, h := range hist {
			if h.State != prev {
				switch h.State {
				case "IN_PROGRESS":
					if inWindow(h.UpdatedAt) {
						takes = append(takes, h.UpdatedAt)
					}
				case "CANCELLED":
					if inWindow(h.UpdatedAt) && cancelled.IsZero() {
						cancelled = h.UpdatedAt
					}
				case "DONE":
					if done.IsZero() {
						done = h.UpdatedAt
					}
				}
			}
			prev = h.State
		}
		closedIn := !done.IsZero() && inWindow(done)
		weekIn := tiered && !done.IsZero() && inWeek(done)
		if len(takes) == 0 && cancelled.IsZero() && !closedIn && !weekIn {
			continue
		}
		var v verdict
		key := ""
		if tiered {
			if v, err = r.tier(t.ID, t.Title, t.Epic); err != nil {
				return err
			}
			if key = v.tier; key == "" {
				key = Undecided
			}
		}
		pick := func(event string, at time.Time) Pick {
			return Pick{ID: t.ID, Title: t.Title, Tier: key, Ground: v.ground, Event: event, At: at}
		}
		for _, at := range takes {
			out.Picks.TakenTotal++
			if tiered {
				out.Picks.Taken[key]++
			}
			out.Picks.Tasks = append(out.Picks.Tasks, pick("taken", at))
		}
		if closedIn {
			out.Picks.ClosedTotal++
			if tiered {
				out.Picks.Closed[key]++
			}
			out.Picks.Tasks = append(out.Picks.Tasks, pick("closed", done))
		}
		if !cancelled.IsZero() {
			out.Picks.Cancelled = append(out.Picks.Cancelled, pick("cancelled", cancelled))
		}
		if weekIn {
			out.Week.Done[key]++
			out.Week.Tasks = append(out.Week.Tasks, pick("closed", done))
		}
	}
	byTime := func(a, b Pick) int {
		if c := a.At.Compare(b.At); c != 0 {
			return c
		}
		return strings.Compare(a.ID, b.ID)
	}
	slices.SortStableFunc(out.Picks.Tasks, byTime)
	slices.SortStableFunc(out.Picks.Cancelled, byTime)
	if !tiered {
		return nil
	}
	slices.SortStableFunc(out.Week.Tasks, byTime)
	out.Week.SupportDone, out.Week.PathDone = out.Week.Done[Support], out.Week.Done[Path]
	out.Week.Budget = float64(out.Week.PathDone) / 3
	if out.Week.PathDone > 0 {
		ratio := float64(out.Week.SupportDone) / float64(out.Week.PathDone)
		out.Week.Ratio = &ratio
	} else {
		out.Week.RatioNote = "no path task was DONE this week, so support has nothing to be measured against"
	}
	return nil
}

type revision struct {
	State     string    `json:"state"`
	UpdatedAt time.Time `json:"updated_at"`
}

// history reads every accepted revision of a task, in order.
func (r *reader) history(id string) ([]revision, error) {
	var all []revision
	var after int64
	for {
		q := url.Values{"limit": {"100"}}
		if after > 0 {
			q.Set("after", strconv.FormatInt(after, 10))
		}
		var page struct {
			Changes []struct {
				Task revision `json:"task"`
			} `json:"changes"`
			Next int64 `json:"next_cursor"`
		}
		if err := r.get("/v1/tasks/"+url.PathEscape(id)+"/history?"+q.Encode(), &page); err != nil {
			return nil, err
		}
		for _, c := range page.Changes {
			all = append(all, c.Task)
		}
		if page.Next == 0 || len(page.Changes) == 0 {
			return all, nil
		}
		after = page.Next
	}
}
