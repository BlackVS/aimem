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
	if got := ids(n.Undecided, func(o OpenTask) string { return o.ID }); got != "L1 Q1 R2 T1 Z1" {
		t.Errorf("undecided %q, want L1 Q1 R2 T1 Z1", got)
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

// TestReadGoalChoice: no open goal or two of them is an error that says so.
func TestReadGoalChoice(t *testing.T) {
	h := procviewtest.Example()
	h.Epics = append(h.Epics, map[string]any{"id": "goal2", "state": "OPEN", "check": "another"})
	if _, err := Read(t.Context(), h.Call, Params{Project: "alpha"}); err == nil || !strings.Contains(err.Error(), "2 open goals (goal, goal2)") {
		t.Errorf("two goals: %v", err)
	}
	h.Epics = h.Epics[:1]
	if _, err := Read(t.Context(), h.Call, Params{Project: "alpha"}); err == nil || !strings.Contains(err.Error(), "no open goal") {
		t.Errorf("no goal: %v", err)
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
		"no bracket [support]":   "",
		"[P10/S] x":              "",
		"  [P3/M, process] x":    "P3",
		"[feature] 2. something": "",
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
	for _, id := range []string{"P2", "P3", "U1", "N1", "S1", "L1"} {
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
