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

// tier is the reader's tier rule, in this one function until the process
// text carries the tiers; the check against that text changes only this
// function. The rule (the architect's answer of 2026-11-30 on the owner's
// review decision 3, docs/DESIGN-process-views.md section 11):
//
//  1. Urgent: the title's bracket starts with P0.
//  2. Path: on the way of a mandatory feature of the goal (its confirmed
//     tasks and their dependencies, to any depth, across projects).
//  3. Next: the same for an optional feature.
//  4. A task on a feature's way takes that tier even when marked support:
//     what the task serves, not its label.
//  5. A release (`release` in the bracket) on no feature's way takes the
//     best tier among its own dependencies; with none, it is undecided.
//  6. Support: the bracket says `support`.
//  7. Otherwise undecided; so is a task whose earliest feature, by position,
//     shares that position with another feature it is on the way of.
func (r *reader) tier(id, title string) (verdict, error) {
	v, _, err := r.tierOn(id, title, map[string]bool{})
	return v, err
}

// tierOn computes a task's verdict with stack holding the releases being
// resolved above it. cut reports that a dependency was skipped because it is
// on that stack (a cycle): such a verdict depends on where the walk started,
// so it is not kept, and neither is any verdict that was computed from it.
func (r *reader) tierOn(id, title string, stack map[string]bool) (v verdict, cut bool, err error) {
	if v, ok := r.tiers[id]; ok {
		return v, false, nil
	}
	if stack[id] {
		return verdict{}, true, nil
	}
	stack[id] = true
	defer delete(stack, id)
	v, cut, err = r.rule(id, title, stack)
	if err == nil && !cut {
		r.tiers[id] = v
	}
	return v, cut, err
}

// rule is the rule itself, for one task.
func (r *reader) rule(id, title string, stack map[string]bool) (verdict, bool, error) {
	b := parseBracket(title)
	ways := r.ways[id]
	if b.urgent {
		v := verdict{tier: Urgent, ground: "P0 in the title's bracket"}
		for _, w := range ways {
			if v.feature == "" || w.f.Position < v.position {
				v.feature, v.position = w.f.ID, w.f.Position
			}
		}
		return v, false, nil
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
				top[0].f.ID, top[1].f.ID, top[0].f.Position)}, false, nil
		}
		w := top[0]
		ground := fmt.Sprintf("confirmed on feature %s (position %d, %s)", w.f.ID, w.f.Position, markOf(w.f))
		if w.via != "" {
			ground = fmt.Sprintf("on the way of feature %s (position %d, %s): %s depends on it", w.f.ID, w.f.Position, markOf(w.f), w.via)
		}
		if b.support {
			ground += "; marked support, but the feature's tier wins"
		}
		return verdict{tier: best, ground: ground, feature: w.f.ID, position: w.f.Position}, false, nil
	}
	if b.release {
		rec, err := r.record(id, "a release's tier")
		if err != nil {
			return verdict{}, false, err
		}
		if rec == nil || len(rec.Dependencies) == 0 {
			return verdict{ground: "a release with no dependencies: what it carries is not read from its text"}, false, nil
		}
		var best verdict
		var from string
		cut := false
		for _, d := range rec.Dependencies {
			dep, err := r.record(d, id)
			if err != nil {
				return verdict{}, false, err
			}
			if dep == nil {
				continue
			}
			v, c, err := r.tierOn(d, dep.Title, stack)
			if err != nil {
				return verdict{}, false, err
			}
			cut = cut || c
			if v.tier != "" && (best.tier == "" || tierRank[v.tier] < tierRank[best.tier] ||
				(v.tier == best.tier && v.position < best.position)) {
				best, from = v, d
			}
		}
		if best.tier == "" {
			return verdict{ground: "a release none of whose dependencies has a tier"}, cut, nil
		}
		return verdict{tier: best.tier, ground: fmt.Sprintf("a release: the best tier among its dependencies, %s (%s)", from, best.tier),
			feature: best.feature, position: best.position}, cut, nil
	}
	if b.support {
		return verdict{tier: Support, ground: "marked support in the title's bracket"}, false, nil
	}
	return verdict{ground: "on no feature's way, and not marked support or release"}, false, nil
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

func bracketText(title string) (string, bool) {
	t := strings.TrimSpace(title)
	if !strings.HasPrefix(t, "[") {
		return "", false
	}
	end := strings.Index(t, "]")
	if end < 0 {
		return "", false
	}
	return strings.TrimSpace(t[1:end]), true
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
