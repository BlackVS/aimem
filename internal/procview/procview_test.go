package procview

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"aimem/internal/procview/procviewtest"
)

func readExample(t *testing.T, h *procviewtest.Hub) *Numbers {
	t.Helper()
	n, err := Read(t.Context(), h.Call, Params{Project: "alpha", Now: procviewtest.TS("2026-12-02T12:00:00Z")})
	if err != nil {
		t.Fatal(err)
	}
	return n
}

func ids[T any](xs []T, id func(T) string) string {
	out := make([]string, len(xs))
	for i, x := range xs {
		out[i] = id(x)
	}
	return strings.Join(out, " ")
}

// TestReadExample writes the expected numbers by hand.
func TestReadExample(t *testing.T) {
	n := readExample(t, procviewtest.Example())

	if n.Goal.ID != "goal" || n.Goal.Log != "L1" {
		t.Errorf("goal %+v: want the one open epic with a check, and its log L1", n.Goal)
	}
	if !n.Window.Since.Equal(procviewtest.TS("2026-12-01T09:00:00Z")) || !strings.Contains(n.Window.SinceSource, "sequence 5") {
		t.Errorf("window %+v: want the start at the latest course check, sequence 5", n.Window)
	}

	d := n.Distance
	if got := ids(d.MandatoryOpen, func(f FeatureRef) string { return f.ID }); got != "F2 F7" || d.MandatoryOpenCount != 2 ||
		d.MandatoryTotal != 3 || d.OptionalOpenCount != 2 || d.OptionalTotal != 2 {
		t.Errorf("distance %+v (%s): want F2 F7 open of 3 mandatory, 2 of 2 optional open; the archived F5 and the cancelled F8 not counted", d, got)
	}

	// Urgent first; then path at position 2, by priority then id (P1, P3
	// and R1 are P1; P2 is P2); then next; then support by priority.
	wantOrder := "U1 P1 P3 R1 P2 N1 S1 S2"
	if got := ids(n.OpenTasks, func(o OpenTask) string { return o.ID }); got != wantOrder {
		t.Errorf("open order %q, want %q", got, wantOrder)
	}
	wantTier := map[string]string{"U1": Urgent, "P1": Path, "P3": Path, "R1": Path, "P2": Path, "N1": Next, "S1": Support, "S2": Support}
	for _, o := range n.OpenTasks {
		if o.Tier != wantTier[o.ID] {
			t.Errorf("%s: tier %q, want %q (%s)", o.ID, o.Tier, wantTier[o.ID], o.Ground)
		}
	}
	ground := map[string]string{}
	for _, o := range append(slices.Clone(n.OpenTasks), n.Undecided...) {
		ground[o.ID] = o.Ground
	}
	for id, want := range map[string]string{
		"P2": "feature F2 (position 2, mandatory): P1 depends on it",
		"P3": "X1 depends on it; marked support, but the feature's tier wins",
		"R1": "a release: the best tier among its dependencies, P2 (path)",
		"T1": "a tie: it is on the way of features F3 and F4, both at position 3",
		"R2": "a release with no dependencies",
		"Q1": "on no feature's way",
		"Z1": "on no feature's way",
	} {
		if !strings.Contains(ground[id], want) {
			t.Errorf("%s: ground %q, want it to contain %q", id, ground[id], want)
		}
	}
	if got := ids(n.Undecided, func(o OpenTask) string { return o.ID }); got != "Q1 R2 T1 Z1" {
		t.Errorf("undecided %q, want Q1 R2 T1 Z1 (L1, the goal's log, is not an open task)", got)
	}
	if n.UndecidedCount != 4 || n.UndecidedCut != 0 || n.UndecidedLimit != UndecidedLimit {
		t.Errorf("undecided count %d cut %d limit %d", n.UndecidedCount, n.UndecidedCut, n.UndecidedLimit)
	}

	// The task the tiers give: the first READY entry with its dependencies
	// DONE. P3 has none; R1 waits on P2, which is READY, not DONE.
	if n.NextTask == nil || n.NextTask.ID != "P3" {
		t.Errorf("next task %+v, want P3", n.NextTask)
	}
	for _, o := range n.OpenTasks {
		if o.ID == "R1" && (o.Eligible == nil || *o.Eligible) {
			t.Errorf("R1 eligible %v, want false: P2 is not DONE", o.Eligible)
		}
	}

	// The window from 2026-12-01T09:00Z: D1 taken and closed (path), D2
	// closed (support; taken before the window), D3 closed (a release of D1:
	// path; taken twice in revisions but entered IN_PROGRESS once), D4
	// closed (undecided). A1 and D5 were DONE before the window; LATE's
	// first DONE was long before, its later edit does not count. C1 was
	// cancelled and is listed apart.
	p := n.Picks
	wantTaken := map[string]int{Urgent: 0, Path: 2, Next: 0, Support: 0, Undecided: 0}
	wantClosed := map[string]int{Urgent: 0, Path: 2, Next: 0, Support: 1, Undecided: 1}
	if fmt.Sprint(p.Taken) != fmt.Sprint(wantTaken) || fmt.Sprint(p.Closed) != fmt.Sprint(wantClosed) {
		t.Errorf("picks taken %v closed %v, want %v and %v", p.Taken, p.Closed, wantTaken, wantClosed)
	}
	if got := ids(p.Tasks, func(k Pick) string { return k.ID + ":" + k.Event }); got != "D1:taken D1:closed D4:closed D2:closed D3:taken D3:closed" {
		t.Errorf("pick list %q", got)
	}
	if got := ids(p.Cancelled, func(k Pick) string { return k.ID }); got != "C1" {
		t.Errorf("cancelled %q, want C1", got)
	}

	// The week from Monday 2026-11-30: path A1, D1, D3; support D2, D5;
	// undecided D4. Support per path 2/3, budget 1.
	w := n.Week
	if w.Week != "2026-W49" || !w.From.Equal(procviewtest.TS("2026-11-30T00:00:00Z")) {
		t.Errorf("week %s from %s, want 2026-W49 from Monday 2026-11-30", w.Week, w.From)
	}
	if w.PathDone != 3 || w.SupportDone != 2 || w.Done[Undecided] != 1 || w.Done[Urgent] != 0 || w.Done[Next] != 0 {
		t.Errorf("week done %v: want path 3, support 2, undecided 1", w.Done)
	}
	if w.Ratio == nil || fmt.Sprintf("%.4f", *w.Ratio) != "0.6667" || w.Budget != 1 {
		t.Errorf("ratio %v budget %v, want 0.6667 and 1", w.Ratio, w.Budget)
	}

	if len(n.Unreadable) != 1 || n.Unreadable[0].ID != "gone" || n.Unreadable[0].Needed != "feature F2" {
		t.Errorf("unreadable %+v, want gone, needed by feature F2", n.Unreadable)
	}
}

// TestReadNamedGoalAndWindow: a named goal and a given window are used as
// given, and the log is not read.
func TestReadNamedGoalAndWindow(t *testing.T) {
	h := procviewtest.Example()
	n, err := Read(t.Context(), h.Call, Params{Project: "alpha", Goal: "goal", Since: procviewtest.TS("2026-11-30T00:00:00Z"),
		Until: procviewtest.TS("2026-12-01T00:00:00Z"), Now: procviewtest.TS("2026-12-02T12:00:00Z")})
	if err != nil {
		t.Fatal(err)
	}
	if n.Window.SinceSource != "given" {
		t.Errorf("since source %q", n.Window.SinceSource)
	}
	for _, r := range h.Reads {
		if strings.Contains(r, "/comments") {
			t.Errorf("read %s: a given window needs no log", r)
		}
	}
	// In that window only A1 (path) and D5 (support) were DONE; the week is
	// the one holding the window's end, Monday 2026-11-30 again.
	if n.Picks.Closed[Path] != 1 || n.Picks.Closed[Support] != 1 || n.Week.PathDone != 1 || n.Week.SupportDone != 1 {
		t.Errorf("closed %v week %v", n.Picks.Closed, n.Week.Done)
	}
}

// TestReadFailsWhole: a read that fails mid-way fails the call, names the
// read, and returns no numbers.
func TestReadFailsWhole(t *testing.T) {
	for _, path := range []string{"/v1/tasks/D3/history", "/v1/projects/alpha/tasks?after=2&limit=100", "/v1/tasks/X1", "/v1/tasks/L1/comments"} {
		h := procviewtest.Example()
		h.Fail = path
		n, err := Read(t.Context(), h.Call, Params{Project: "alpha", Now: procviewtest.TS("2026-12-02T12:00:00Z")})
		var re *ReadError
		if n != nil || !errors.As(err, &re) || !strings.HasPrefix(re.Path, path) || !strings.Contains(err.Error(), "no numbers were returned") {
			t.Errorf("fail %s: numbers %v, err %v; want no numbers and the read named", path, n != nil, err)
		}
	}
	// A transport error is named the same way.
	h := procviewtest.Example()
	n, err := Read(t.Context(), func(ctx context.Context, m, p string, hd map[string]string, b []byte) (int, []byte, error) {
		if strings.Contains(p, "/features") {
			return 0, nil, errors.New("connection reset")
		}
		return h.Call(ctx, m, p, hd, b)
	}, Params{Project: "alpha"})
	if n != nil || err == nil || !strings.Contains(err.Error(), "/features") || !strings.Contains(err.Error(), "connection reset") {
		t.Errorf("transport: %v %v", n != nil, err)
	}
}

// TestReadGoalChoice: two open goals is an error that names both; choosing
// between goals is the caller's.
func TestReadGoalChoice(t *testing.T) {
	h := procviewtest.Example()
	h.Epics = append(h.Epics, map[string]any{"id": "goal2", "state": "OPEN", "check": "another"})
	if _, err := Read(t.Context(), h.Call, Params{Project: "alpha"}); err == nil || !strings.Contains(err.Error(), "2 open goals (goal, goal2)") {
		t.Errorf("two goals: %v", err)
	}
}

// TestReadNoGoal: a project without an open goal gets an ordinary answer:
// the line that no goal is open, no tier, distance or week, the open tasks
// in the plain pickup order with the first as the next task, and the
// window's picks as counts without tiers.
func TestReadNoGoal(t *testing.T) {
	h := procviewtest.Example()
	h.Epics = h.Epics[:1] // only the epic without a check
	n := readExample(t, h)
	if n.Goal != nil || n.NoGoal != NoGoal || n.Distance != nil || n.Week != nil || n.Rule != PlainOrder {
		t.Fatalf("goal %v no_goal %q distance %v week %v rule %q", n.Goal, n.NoGoal, n.Distance, n.Week, n.Rule)
	}
	// READY with every dependency DONE first (N1, P2, P3, S1; R1 waits for
	// P2), then the oldest id; L1, the goal's log, is not listed.
	want := "N1 P2 P3 S1 P1 Q1 R1 R2 S2 T1 U1 Z1"
	if got := ids(n.OpenTasks, func(o OpenTask) string { return o.ID }); got != want {
		t.Errorf("plain order %q, want %q", got, want)
	}
	for _, o := range n.OpenTasks {
		if o.Tier != "" {
			t.Errorf("%s has tier %q without a goal", o.ID, o.Tier)
		}
	}
	if n.NextTask == nil || n.NextTask.ID != "N1" {
		t.Errorf("next task %+v, want N1", n.NextTask)
	}
	if len(n.Undecided) != 0 || n.UndecidedCount != 0 {
		t.Errorf("undecided %d/%d without a goal", len(n.Undecided), n.UndecidedCount)
	}
	// The window is the 24 hours before its end: D3 taken in it (D1 was
	// taken before; D3 twice in a row is one take), D1, D2, D3 and D4 closed.
	if n.Picks.TakenTotal != 1 || n.Picks.ClosedTotal != 4 || n.Picks.Taken != nil || n.Picks.Closed != nil {
		t.Errorf("picks taken %d closed %d, per tier %v %v", n.Picks.TakenTotal, n.Picks.ClosedTotal, n.Picks.Taken, n.Picks.Closed)
	}
	for _, p := range n.Picks.Tasks {
		if p.Tier != "" {
			t.Errorf("pick %s has tier %q without a goal", p.ID, p.Tier)
		}
	}
	if !strings.Contains(n.Window.SinceSource, "no goal") {
		t.Errorf("window %+v", n.Window)
	}
}

// TestPlanRecordsNotOpen: feature records and the goal's log are records of
// the plan: never open tasks, even when the hub lists the features.
func TestPlanRecordsNotOpen(t *testing.T) {
	base := readExample(t, procviewtest.Example())
	h := procviewtest.Example()
	h.ListFeatures = true
	n := readExample(t, h)
	for _, o := range append(slices.Clone(n.OpenTasks), n.Undecided...) {
		if strings.HasPrefix(o.ID, "F") || o.ID == "L1" {
			t.Errorf("%s (%s) listed as an open task", o.ID, o.Title)
		}
	}
	if len(n.OpenTasks) != len(base.OpenTasks) || n.UndecidedCount != base.UndecidedCount {
		t.Errorf("open %d undecided %d, want %d and %d", len(n.OpenTasks), n.UndecidedCount, len(base.OpenTasks), base.UndecidedCount)
	}
}

// TestUndecidedBound: the undecided list holds at most UndecidedLimit
// tasks, oldest id first; the count stays exact and the cut is stated; the
// decided tasks are never cut.
func TestUndecidedBound(t *testing.T) {
	h := procviewtest.Example()
	for i := range UndecidedLimit + 7 {
		h.Add(fmt.Sprintf("Y%03d", i), "an unmarked task", "BACKLOG")
	}
	base := readExample(t, procviewtest.Example())
	n := readExample(t, h)
	if n.UndecidedCount != 4+UndecidedLimit+7 || len(n.Undecided) != UndecidedLimit || n.UndecidedCut != n.UndecidedCount-UndecidedLimit {
		t.Fatalf("count %d listed %d cut %d", n.UndecidedCount, len(n.Undecided), n.UndecidedCut)
	}
	if n.Undecided[0].ID != "Q1" || n.Undecided[UndecidedLimit-1].ID != fmt.Sprintf("Y%03d", UndecidedLimit-4) {
		t.Errorf("first %s last %s: want the oldest ids", n.Undecided[0].ID, n.Undecided[UndecidedLimit-1].ID)
	}
	if len(n.OpenTasks) != len(base.OpenTasks) {
		t.Errorf("decided %d, want %d", len(n.OpenTasks), len(base.OpenTasks))
	}
}

// TestReleaseTiersPolynomial: releases that split and rejoin above a cycle
// take path, and each task is evaluated once. K levels of two releases each
// over a two-release cycle that reaches X1: the walk of #424 evaluated the
// cycle once per path through the levels, 2^K times.
func TestReleaseTiersPolynomial(t *testing.T) {
	const K = 12
	h := procviewtest.Example()
	h.Add("CA", "[P1/S, release] cycle a", "BACKLOG", "CB")
	h.Add("CB", "[P1/S, release] cycle b", "BACKLOG", "CA", "X1")
	below := []string{"CA"}
	for k := range K {
		a, b := fmt.Sprintf("LA%02d", k), fmt.Sprintf("LB%02d", k)
		h.Add(a, "[P1/S, release] level", "BACKLOG", below...)
		h.Add(b, "[P1/S, release] level", "BACKLOG", below...)
		below = []string{a, b}
	}
	r := &reader{ctx: t.Context(), call: h.Call, project: "alpha", records: map[string]*record{},
		missing: map[string]Missing{}, ways: map[string][]way{}, tiers: map[string]verdict{}}
	if _, err := r.goal("/v1/projects/alpha", ""); err != nil {
		t.Fatal(err)
	}
	r.goalEpic = "goal"
	if err := r.readFeatures("/v1/projects/alpha", "goal"); err != nil {
		t.Fatal(err)
	}
	if err := r.closure(); err != nil {
		t.Fatal(err)
	}
	r.evals = 0
	for _, top := range below {
		v, err := r.tier(top, "[P1/S, release] level", "goal")
		if err != nil {
			t.Fatal(err)
		}
		if v.tier != Path {
			t.Errorf("top release %s: %+v, want path", top, v)
		}
	}
	releases := []string{"CA", "CB"}
	for k := range K {
		releases = append(releases, fmt.Sprintf("LA%02d", k), fmt.Sprintf("LB%02d", k))
	}
	for _, id := range releases {
		if r.tiers[id].tier != Path {
			t.Errorf("%s: %+v, want path", id, r.tiers[id])
		}
	}
	if len(releases) != 2*K+2 {
		t.Fatalf("%d releases, want %d", len(releases), 2*K+2)
	}
	// 2K+2 releases and X1: one direct evaluation each, plus the edges'
	// lookups, far below 2^K.
	if limit := 4 * (2*K + 3); r.evals > limit {
		t.Errorf("%d evaluations for %d releases, want at most %d", r.evals, 2*K+2, limit)
	}
}

// TestReadNoCheckYet: without a course check on the log the window is the
// 24 hours before its end.
func TestReadNoCheckYet(t *testing.T) {
	h := procviewtest.Example()
	delete(h.Comments, "L1")
	n := readExample(t, h)
	if !n.Window.Since.Equal(procviewtest.TS("2026-12-01T12:00:00Z")) || !strings.Contains(n.Window.SinceSource, "no course check") {
		t.Errorf("window %+v", n.Window)
	}
}

func TestBracket(t *testing.T) {
	for title, want := range map[string]string{
		"[P0/S, hotfix] x":       "urgent P0",
		"[P1/S, support] x":      "support P1",
		"[P2/XS, Release] x":     "release P2",
		"[release] x":            "release",
		"no bracket [support]":   "support",
		"[P10/S] x":              "",
		"  [P3/M, process] x":    "P3",
		"[feature] 2. something": "",
		"a fix [P2/S, support]":  "support P2",
		"a fix [P0/XS]  ":        "urgent P0",
		"[feature] f [P1/M]":     "P1",
		"[goal's log] g":         "",
		"[P1/S] start [support]": "P1",
		"a [b] c":                "",
	} {
		b := parseBracket(title)
		var got []string
		if b.urgent {
			got = append(got, "urgent")
		}
		if b.support {
			got = append(got, "support")
		}
		if b.release {
			got = append(got, "release")
		}
		if p := priority(title); p != "" {
			got = append(got, p)
		}
		if strings.Join(got, " ") != want {
			t.Errorf("%q: %v, want %q", title, got, want)
		}
	}
}

// TestReleaseCycle: two releases that depend on each other, RA also on a
// path task. RA is read first; RB's verdict inside RA's read is cut short by
// the cycle and must not be kept, so RB read on its own takes path from RA.
func TestReleaseCycle(t *testing.T) {
	h := procviewtest.Example()
	h.Add("RA", "[P1/S, release] a", "BACKLOG", "RB", "P2")
	h.Add("RB", "[P1/S, release] b", "BACKLOG", "RA")
	n := readExample(t, h)
	tiers := map[string]string{}
	for _, o := range n.OpenTasks {
		tiers[o.ID] = o.Tier
	}
	if tiers["RA"] != Path || tiers["RB"] != Path {
		t.Errorf("RA %q RB %q, want both path", tiers["RA"], tiers["RB"])
	}
	// The grounds lead out of the cycle to P2, which gives the tier.
	for _, o := range n.OpenTasks {
		want := map[string]string{
			"RA": "a release: the best tier among its dependencies, P2 (path)",
			"RB": "a release: the best tier among its dependencies, through RA, from P2 (path)",
		}[o.ID]
		if want != "" && o.Ground != want {
			t.Errorf("%s: ground %q, want %q", o.ID, o.Ground, want)
		}
	}
}

// B1: a features answer cut at the hub's cap fails the call, naming it.
func TestReadTruncatedFeatures(t *testing.T) {
	h := procviewtest.Example()
	h.Truncated = true
	n, err := Read(t.Context(), h.Call, Params{Project: "alpha", Now: procviewtest.TS("2026-12-02T12:00:00Z")})
	var re *ReadError
	if n != nil || !errors.As(err, &re) || !strings.Contains(re.Path, "/features") || !strings.Contains(err.Error(), "truncated") {
		t.Fatalf("numbers %v, err %v; want no numbers and the features read named", n != nil, err)
	}
}

// B2: a prerequisite two releases reach is not a cycle. RS1 depends on X1
// (another project's path task, so not among the open tasks and first met
// inside RS1's walk) and on RS2; RS2 on RS3; RS3 on X1. RS1 is read first;
// all three take path. A true cycle of three releases, one of them also on
// X1, gives all three path too.
func TestReleaseSharedPrerequisite(t *testing.T) {
	h := procviewtest.Example()
	h.Add("RS1", "[P1/S, release] s1", "BACKLOG", "X1", "RS2")
	h.Add("RS2", "[P1/S, release] s2", "BACKLOG", "RS3")
	h.Add("RS3", "[P1/S, release] s3", "BACKLOG", "X1")
	h.Add("RX", "[P1/S, release] x", "BACKLOG", "RY")
	h.Add("RY", "[P1/S, release] y", "BACKLOG", "RZ")
	h.Add("RZ", "[P1/S, release] z", "BACKLOG", "RX", "X1")
	n := readExample(t, h)
	tiers := map[string]string{}
	for _, o := range n.OpenTasks {
		tiers[o.ID] = o.Tier
	}
	for _, id := range []string{"RS1", "RS2", "RS3", "RX", "RY", "RZ"} {
		if tiers[id] != Path {
			t.Errorf("%s: tier %q, want path", id, tiers[id])
		}
	}
}

// B3: urgent tasks are ordered by their feature's position: UX1 is the
// older id, on feature 2; UY1 is on feature 1 and comes first, and is the
// task the tiers give.
func TestUrgentByPosition(t *testing.T) {
	h := procviewtest.Example()
	h.Add("UX1", "[P0/S] urgent on feature 2", "READY")
	h.Add("UY1", "[P0/S] urgent on feature 1", "READY")
	h.Confirm("F2", "UX1")
	h.Confirm("F1", "UY1")
	n := readExample(t, h)
	if got := ids(n.OpenTasks[:3], func(o OpenTask) string { return o.ID }); got != "U1 UY1 UX1" {
		t.Errorf("urgent order %q, want U1 (no feature) UY1 (position 1) UX1 (position 2)", got)
	}
	if n.NextTask == nil || n.NextTask.ID != "UY1" {
		t.Errorf("next task %+v, want UY1", n.NextTask)
	}
}

// B4: a task that changes state while the open tasks are read is listed
// once, in the state its page showed; it is never listed twice, nor lost.
func TestOpenTasksOnceWhileTheyMove(t *testing.T) {
	h := procviewtest.Example()
	move := func(h *procviewtest.Hub) { h.Move("P2", "IN_PROGRESS", "2026-12-02T11:00:00Z") }
	h.After = map[string]func(*procviewtest.Hub){
		"/v1/projects/alpha/tasks?limit=100":             move, // the reader's one list
		"/v1/projects/alpha/tasks?limit=100&state=READY": move, // a list by state
	}
	n := readExample(t, h)
	seen := map[string]int{}
	for _, o := range append(slices.Clone(n.OpenTasks), n.Undecided...) {
		seen[o.ID]++
	}
	for id, c := range seen {
		if c != 1 {
			t.Errorf("%s listed %d times", id, c)
		}
	}
	for _, id := range []string{"P2", "P3", "U1", "N1", "S1"} {
		if seen[id] != 1 {
			t.Errorf("%s listed %d times, want once", id, seen[id])
		}
	}
}

// B5: every entry into IN_PROGRESS in the window is a take; a revision that
// keeps the state is not.
func TestTakenTwice(t *testing.T) {
	h := procviewtest.Example()
	h.AddHist("TW", "[P1/S, support] taken, blocked, taken", []string{"BACKLOG", "2026-11-20T10:00:00Z",
		"IN_PROGRESS", "2026-12-01T10:30:00Z", "IN_PROGRESS", "2026-12-01T10:40:00Z",
		"BLOCKED", "2026-12-01T11:00:00Z", "IN_PROGRESS", "2026-12-01T11:30:00Z"})
	n := readExample(t, h)
	if n.Picks.Taken[Support] != 2 {
		t.Errorf("support taken %d, want 2", n.Picks.Taken[Support])
	}
	var at []string
	for _, p := range n.Picks.Tasks {
		if p.ID == "TW" {
			at = append(at, p.Event+"@"+p.At.Format("15:04"))
		}
	}
	if strings.Join(at, " ") != "taken@10:30 taken@11:30" {
		t.Errorf("TW events %v", at)
	}
}

// The window is (since, until]: an event in the second of the last course
// check belongs to the window before. The week starts at Monday 00:00
// inclusive.
func TestWindowEnds(t *testing.T) {
	h := procviewtest.Example()
	h.AddHist("EDGE", "[P1/S, support] done in the check's second", []string{"BACKLOG", "2026-11-20T10:00:00Z", "DONE", "2026-12-01T09:00:00Z"})
	h.AddHist("MON", "[P1/S, support] done at the week's first second", []string{"BACKLOG", "2026-11-20T10:00:00Z", "DONE", "2026-11-30T00:00:00Z"})
	h.AddHist("END", "[P1/S, support] taken at the window's end", []string{"BACKLOG", "2026-11-20T10:00:00Z", "IN_PROGRESS", "2026-12-02T12:00:00Z"})
	n := readExample(t, h)
	got := map[string]bool{}
	for _, p := range n.Picks.Tasks {
		got[p.ID+":"+p.Event] = true
	}
	if got["EDGE:closed"] || !got["END:taken"] {
		t.Errorf("window picks %v: want EDGE out (at since), END in (at until)", got)
	}
	week := map[string]bool{}
	for _, p := range n.Week.Tasks {
		week[p.ID] = true
	}
	if !week["EDGE"] || !week["MON"] || n.Week.SupportDone != 4 {
		t.Errorf("week %v support %d: want EDGE and MON in, support 2 + 2", week, n.Week.SupportDone)
	}
}

// TestOutsideTheGoal: a task on no feature's way outside the goal's epic is
// support without a mark; an unmarked one inside the goal's epic stays
// undecided; the week counts one of each DONE by that tier.
func TestOutsideTheGoal(t *testing.T) {
	base := readExample(t, procviewtest.Example())
	h := procviewtest.Example()
	h.AddIn("other", "OUT1", "older work in another epic", []string{"BACKLOG", "2026-11-20T10:00:00Z"})
	h.AddIn("", "OUT2", "older work in no epic", []string{"BACKLOG", "2026-11-20T10:00:00Z"})
	h.AddIn("goal", "IN1", "filed for the goal, unmarked", []string{"BACKLOG", "2026-11-20T10:00:00Z"})
	h.AddIn("other", "OUTD", "outside the goal, done this week", []string{"BACKLOG", "2026-11-20T10:00:00Z", "DONE", "2026-12-01T11:00:00Z"})
	h.AddIn("goal", "IND", "inside the goal, done this week", []string{"BACKLOG", "2026-11-20T10:00:00Z", "DONE", "2026-12-01T11:00:00Z"})
	n := readExample(t, h)
	byID := map[string]OpenTask{}
	for _, o := range append(slices.Clone(n.OpenTasks), n.Undecided...) {
		byID[o.ID] = o
	}
	for _, id := range []string{"OUT1", "OUT2"} {
		if o := byID[id]; o.Tier != Support || o.Ground != "outside the goal: on no feature's way and not in the goal's epic" {
			t.Errorf("%s: %q %q, want support outside the goal", id, o.Tier, o.Ground)
		}
	}
	if o := byID["IN1"]; o.Tier != "" || !strings.Contains(o.Ground, "in the goal's epic") {
		t.Errorf("IN1: %q %q, want undecided in the goal's epic", o.Tier, o.Ground)
	}
	if got, want := n.Week.Done[Support], base.Week.Done[Support]+1; got != want {
		t.Errorf("week support %d, want %d", got, want)
	}
	if got, want := n.Week.Done[Undecided], base.Week.Done[Undecided]+1; got != want {
		t.Errorf("week undecided %d, want %d", got, want)
	}
}

// A log named by the caller is never an open task, whatever its title, by
// its full id or by the short id people write; one the hub does not find
// fails the call.
func TestNamedLogNotOpen(t *testing.T) {
	const full = "01a17718-4ca9-7000-8000-000000000001"
	for _, named := range []string{full, "01a17718-4ca9"} {
		h := procviewtest.Example()
		h.Add(full, "[P0/S] Course notes", "READY")
		n, err := Read(t.Context(), h.Call, Params{Project: "alpha", Log: named, Now: procviewtest.TS("2026-12-02T12:00:00Z")})
		if err != nil {
			t.Fatal(err)
		}
		for _, o := range append(slices.Clone(n.OpenTasks), n.Undecided...) {
			if o.ID == full {
				t.Errorf("log named %q is listed as an open task (%s)", named, o.Tier)
			}
		}
		if n.NextTask == nil || n.NextTask.ID == full || n.Goal.Log != full {
			t.Errorf("log named %q: next %+v, log %q", named, n.NextTask, n.Goal.Log)
		}
	}
	h := procviewtest.Example()
	n, err := Read(t.Context(), h.Call, Params{Project: "alpha", Log: "01a1ffff-0000", Now: procviewtest.TS("2026-12-02T12:00:00Z")})
	var re *ReadError
	if n != nil || !errors.As(err, &re) || re.Status != 404 {
		t.Errorf("an unknown log: numbers %v, err %v", n != nil, err)
	}
}

// Without a goal and with no READY task whose dependencies are DONE, there
// is no next task: a BACKLOG task is listed first, but it is not the next.
func TestNoGoalBacklogOnly(t *testing.T) {
	h := procviewtest.Example()
	h.Epics = h.Epics[:1]
	var keep []*procviewtest.Task
	for _, tk := range h.Tasks {
		if !h.Ready(tk) {
			keep = append(keep, tk)
		}
	}
	h.Tasks = keep
	n := readExample(t, h)
	if len(n.OpenTasks) == 0 || n.OpenTasks[0].State != "BACKLOG" {
		t.Fatalf("open tasks %v", ids(n.OpenTasks, func(o OpenTask) string { return o.ID + ":" + o.State }))
	}
	if n.NextTask != nil || n.NextNote != "no READY task has its dependencies DONE" {
		t.Errorf("next %+v note %q, want none with the note", n.NextTask, n.NextNote)
	}
}

// The distance lists the features the hub marks ready to close, and says
// the goal is ready for the owner only once no mandatory feature is
// unfinished (an archived one included), naming the unfinished optional
// features.
func TestReadyToCloseAndGoalReady(t *testing.T) {
	h := procviewtest.Example()
	read := func() *Distance {
		t.Helper()
		n, err := Read(t.Context(), h.Call, Params{Project: "alpha", Now: procviewtest.TS("2026-12-02T12:00:00Z")})
		if err != nil {
			t.Fatal(err)
		}
		return n.Distance
	}
	ids := func(fs []FeatureRef) string {
		var out []string
		for _, f := range fs {
			out = append(out, f.ID)
		}
		return strings.Join(out, " ")
	}
	const at = "2026-12-02T11:00:00Z"
	if d := read(); len(d.ReadyToClose) != 0 || d.GoalReady != "" {
		t.Fatalf("at the start: ready %q, goal %q", ids(d.ReadyToClose), d.GoalReady)
	}
	for _, id := range []string{"P1", "D1", "LATE"} {
		h.Move(id, "DONE", at)
	}
	if d := read(); ids(d.ReadyToClose) != "F2" || d.GoalReady != "" {
		t.Fatalf("F2's tasks DONE: ready %q, goal %q", ids(d.ReadyToClose), d.GoalReady)
	}
	h.Move("F7", "CANCELLED", at)
	if d := read(); d.GoalReady != "" {
		t.Fatalf("F2 open and the archived F5 unfinished: goal %q", d.GoalReady)
	}
	h.Move("F2", "DONE", at)
	if d := read(); d.GoalReady != "" || len(d.ReadyToClose) != 0 {
		t.Fatalf("F2 DONE and the archived F5 unfinished: ready %q, goal %q", ids(d.ReadyToClose), d.GoalReady)
	}
	h.Move("F5", "CANCELLED", at)
	d := read()
	if d.GoalReady != GoalReadyLine || ids(d.UnfinishedOptional) != "F3 F4" || len(d.ReadyToClose) != 0 {
		t.Fatalf("every mandatory feature finished: goal %q, optional %q, ready %q", d.GoalReady, ids(d.UnfinishedOptional), ids(d.ReadyToClose))
	}
	// Finished mandatory features that are archived still finish the goal.
	h.Archive("F1")
	h.Archive("F2")
	if d := read(); d.GoalReady != GoalReadyLine {
		t.Fatalf("the finished mandatory features archived: goal %q", d.GoalReady)
	}
	// A goal already REACHED, named explicitly, gets no line.
	h.Epics[1]["state"] = "REACHED"
	n, err := Read(t.Context(), h.Call, Params{Project: "alpha", Goal: h.Epics[1]["id"].(string), Now: procviewtest.TS("2026-12-02T12:00:00Z")})
	if err != nil {
		t.Fatal(err)
	}
	if n.Distance.GoalReady != "" || n.Distance.UnfinishedOptional != nil {
		t.Fatalf("a REACHED goal: goal %q, optional %v", n.Distance.GoalReady, n.Distance.UnfinishedOptional)
	}
}

// A goal of optional features only is ready for the owner once none is
// mandatory and unfinished, naming the open optional ones; a goal with no
// feature at all gets no line.
func TestGoalReadyOptionalOnlyAndEmpty(t *testing.T) {
	for _, c := range []struct {
		name string
		keep map[string]bool
		line string
		opt  int
	}{
		{"optional only", map[string]bool{"F3": true, "F4": true}, GoalReadyLine, 2},
		{"no feature", map[string]bool{}, "", 0},
	} {
		h := procviewtest.Example()
		var keep []*procviewtest.Task
		for _, tk := range h.Tasks {
			if id := procviewtest.ID(tk); !strings.HasPrefix(id, "F") || c.keep[id] {
				keep = append(keep, tk)
			}
		}
		h.Tasks = keep
		n, err := Read(t.Context(), h.Call, Params{Project: "alpha", Now: procviewtest.TS("2026-12-02T12:00:00Z")})
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if d := n.Distance; d.GoalReady != c.line || len(d.UnfinishedOptional) != c.opt {
			t.Fatalf("%s: goal %q, optional %v", c.name, d.GoalReady, d.UnfinishedOptional)
		}
	}
}

// A position tie counts only among the features of a task's best tier: a
// task on a mandatory and an optional feature at the same position is path.
// Two features of that tier at one position leave it undecided.
func TestTieOnlyWithinTheBestTier(t *testing.T) {
	h := procviewtest.Example()
	h.Add("M1", "[P1/S] on a mandatory and an optional feature at position 2", "READY")
	h.Confirm("F2", "M1")
	h.AddFeature("FO", 2, "optional", "M1")
	h.Add("M2", "[P1/S] on two mandatory features at position 6", "READY")
	h.AddFeature("FA", 6, "mandatory", "M2")
	h.AddFeature("FB", 6, "mandatory", "M2")
	n := readExample(t, h)
	byID := map[string]OpenTask{}
	for _, o := range append(slices.Clone(n.OpenTasks), n.Undecided...) {
		byID[o.ID] = o
	}
	if o := byID["M1"]; o.Tier != Path {
		t.Errorf("M1: %q %q, want path: the optional feature at the same position is not of its best tier", o.Tier, o.Ground)
	}
	if o := byID["M2"]; o.Tier != "" || !strings.Contains(o.Ground, "a tie") {
		t.Errorf("M2: %q %q, want undecided by a tie", o.Tier, o.Ground)
	}
}
