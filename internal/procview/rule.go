package procview

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
)

// verdict is a task's tier and its ground. An empty tier is undecided, and
// the ground then says why.
type verdict struct {
	tier     string
	ground   string
	feature  string
	position int
}

// tier is the reader's tier rule, in this file (tier, direct and the
// release pass). The process set states the same seven cases in the same
// order (processes/aimem/handbook.md, "Tiers and pickup"), and
// TestHandbookStatesTheRule holds the two together: a change to one is a
// change to both. The rule (the architect's answer of 2026-11-30 on the
// owner's review decision 3, docs/DESIGN-process-views.md section 11):
//
//  1. Urgent: the title's bracket starts with P0.
//  2. Path: on the way of a mandatory feature of the goal that is not
//     cancelled or archived (its confirmed tasks and their dependencies, to
//     any depth, across projects).
//  3. Next: the same for an optional feature.
//  4. A task on a feature's way takes that tier even when marked support:
//     what the task serves, not its label.
//  5. A release (`release` in the bracket) on no feature's way takes the
//     best tier among its own dependencies; with none, it is undecided.
//  6. Support: the bracket says `support`, or the task is on no feature's
//     way and not in the goal's epic: it serves nothing of the goal.
//  7. Otherwise undecided: a task in the goal's epic that nobody said what
//     it serves; so is a task whose earliest feature of its best tier, by
//     position, shares that position with another feature of that tier it
//     is on the way of.
func (r *reader) tier(id, title, epic string) (verdict, error) {
	if v, ok := r.tiers[id]; ok {
		return v, nil
	}
	v, release := r.direct(id, title, epic)
	if !release {
		r.tiers[id] = v
		return v, nil
	}
	if err := r.releases(id, &scc{index: map[string]int{}, low: map[string]int{}, on: map[string]bool{}}); err != nil {
		return verdict{}, err
	}
	return r.tiers[id], nil
}

// direct is the rule for a task whose verdict needs no other task's:
// everything but a release on no feature's way, for which release is true.
func (r *reader) direct(id, title, epic string) (v verdict, release bool) {
	r.evals++
	b := parseBracket(title)
	ways := r.ways[id]
	if b.urgent {
		v := verdict{tier: Urgent, ground: "P0 in the title's bracket"}
		for _, w := range ways {
			if v.feature == "" || w.f.Position < v.position {
				v.feature, v.position = w.f.ID, w.f.Position
			}
		}
		return v, false
	}
	if len(ways) > 0 {
		best := wayTier(ways[0])
		for _, w := range ways[1:] {
			if t := wayTier(w); tierRank[t] < tierRank[best] {
				best = t
			}
		}
		var top []way
		for _, w := range ways {
			if wayTier(w) == best {
				top = append(top, w)
			}
		}
		slices.SortStableFunc(top, func(a, b way) int { return a.f.Position - b.f.Position })
		if len(top) > 1 && top[0].f.Position == top[1].f.Position {
			return verdict{ground: fmt.Sprintf("a tie: it is on the way of features %s and %s, both at position %d",
				top[0].f.ID, top[1].f.ID, top[0].f.Position)}, false
		}
		w := top[0]
		ground := fmt.Sprintf("confirmed on feature %s (position %d, %s)", w.f.ID, w.f.Position, markOf(w.f))
		if w.via != "" {
			ground = fmt.Sprintf("on the way of feature %s (position %d, %s): %s depends on it", w.f.ID, w.f.Position, markOf(w.f), w.via)
		}
		if b.support {
			ground += "; marked support, but the feature's tier wins"
		}
		return verdict{tier: best, ground: ground, feature: w.f.ID, position: w.f.Position}, false
	}
	if b.release {
		return verdict{}, true
	}
	if b.support {
		return verdict{tier: Support, ground: "marked support in the title's bracket"}, false
	}
	if epic != r.goalEpic {
		return verdict{tier: Support, ground: "outside the goal: on no feature's way and not in the goal's epic"}, false
	}
	return verdict{ground: "in the goal's epic, on no feature's way, and not marked support or release"}, false
}

// scc is Tarjan's walk over the releases a release depends on.
type scc struct {
	index, low map[string]int
	on         map[string]bool
	stack      []string
	n          int
}

// releases gives every release reachable from id its verdict, each in one
// step: the releases of one strongly connected component (a cycle) reach
// the same tasks, so they share the best tier among those tasks, and a
// component is resolved after every component it depends on.
func (r *reader) releases(id string, w *scc) error {
	w.index[id], w.low[id] = w.n, w.n
	w.n++
	w.stack = append(w.stack, id)
	w.on[id] = true
	rec, err := r.record(id, "a release's tier")
	if err != nil {
		return err
	}
	var deps []string
	if rec != nil {
		deps = rec.Dependencies
	}
	for _, d := range deps {
		if _, ok := r.tiers[d]; ok {
			continue
		}
		dep, err := r.record(d, id)
		if err != nil {
			return err
		}
		if dep == nil {
			continue
		}
		if v, release := r.direct(d, dep.Title, dep.Epic); !release {
			r.tiers[d] = v
			continue
		}
		if _, seen := w.index[d]; !seen {
			if err := r.releases(d, w); err != nil {
				return err
			}
			w.low[id] = min(w.low[id], w.low[d])
		} else if w.on[d] {
			w.low[id] = min(w.low[id], w.index[d])
		}
	}
	if w.low[id] != w.index[id] {
		return nil
	}
	in := map[string]bool{}
	var members []string
	for {
		m := w.stack[len(w.stack)-1]
		w.stack = w.stack[:len(w.stack)-1]
		w.on[m] = false
		in[m] = true
		members = append(members, m)
		if m == id {
			break
		}
	}
	// The component's best: the best verdict among the tasks outside it
	// that its members depend on, all of them decided by now.
	// The component's best, and the dependency outside it that gives it,
	// so a ground leads out of the cycle and not round it.
	var shared verdict
	var source string
	for _, m := range members {
		for _, d := range r.deps(m) {
			if b := better(shared, r.tiers[d]); !in[d] && b != shared {
				shared, source = b, d
			}
		}
	}
	for _, m := range members {
		deps := r.deps(m)
		if r.records[m] == nil || len(deps) == 0 {
			r.tiers[m] = verdict{ground: "a release with no dependencies: what it carries is not read from its text"}
			continue
		}
		// The dependencies outside the component first: on a tie the one
		// that gives the tier is named, not the cycle's edge.
		var best verdict
		var from string
		for _, inside := range []bool{false, true} {
			for _, d := range deps {
				if in[d] != inside {
					continue
				}
				v, ok := r.tiers[d]
				if inside {
					v, ok = shared, true
				}
				if ok && better(best, v) != best {
					best, from = v, d
				}
			}
		}
		if best.tier == "" {
			r.tiers[m] = verdict{ground: "a release none of whose dependencies has a tier"}
			continue
		}
		ground := fmt.Sprintf("a release: the best tier among its dependencies, %s (%s)", from, best.tier)
		if in[from] {
			ground = fmt.Sprintf("a release: the best tier among its dependencies, through %s, from %s (%s)", from, source, best.tier)
		}
		r.tiers[m] = verdict{tier: best.tier, ground: ground, feature: best.feature, position: best.position}
	}
	return nil
}

// deps are a task's dependencies as read; a task not read has none.
func (r *reader) deps(id string) []string {
	if rec := r.records[id]; rec != nil {
		return rec.Dependencies
	}
	return nil
}

// better is the better of two verdicts: the higher tier, then the earlier
// position; on a tie the first stays.
func better(a, b verdict) verdict {
	if b.tier != "" && (a.tier == "" || tierRank[b.tier] < tierRank[a.tier] ||
		(b.tier == a.tier && b.position < a.position)) {
		return b
	}
	return a
}

func wayTier(w way) string {
	if w.f.Mandatory {
		return Path
	}
	return Next
}

func markOf(f *feature) string {
	if f.Mandatory {
		return "mandatory"
	}
	return "optional"
}

type bracket struct{ urgent, support, release bool }

// parseBracket reads the title's leading bracket, as in [P1/S, support].
func parseBracket(title string) bracket {
	inner, ok := bracketText(title)
	if !ok {
		return bracket{}
	}
	b := bracket{urgent: strings.HasPrefix(inner, "P0")}
	for _, term := range strings.FieldsFunc(strings.ToLower(inner), func(r rune) bool { return r == ',' || r == '/' || r == ' ' }) {
		switch term {
		case "support":
			b.support = true
		case "release":
			b.release = true
		}
	}
	return b
}

// bracketText is the title's bracket of terms: at its start, or at its end
// when the start has none, as in "... [P2/S, support]". A leading
// [feature] or [goal's log] marks a record of the plan, not terms.
func bracketText(title string) (string, bool) {
	t := strings.TrimSpace(title)
	if strings.HasPrefix(t, "[") {
		if end := strings.Index(t, "]"); end > 0 {
			inner := strings.TrimSpace(t[1:end])
			if !planMark(inner) {
				return inner, true
			}
		}
	}
	if strings.HasSuffix(t, "]") {
		if open := strings.LastIndex(t, "["); open >= 0 {
			if inner := strings.TrimSpace(t[open+1 : len(t)-1]); !planMark(inner) {
				return inner, true
			}
		}
	}
	return "", false
}

func planMark(inner string) bool {
	switch strings.ToLower(inner) {
	case "feature", "goal's log":
		return true
	}
	return false
}

var priorityRE = regexp.MustCompile(`^P[0-3]\b`)

// priority is the P0 to P3 at the start of the title's bracket, or empty.
func priority(title string) string {
	inner, ok := bracketText(title)
	if !ok {
		return ""
	}
	return priorityRE.FindString(inner)
}

func priorityRank(p string) int {
	if p == "" {
		return 4
	}
	return int(p[1] - '0')
}
