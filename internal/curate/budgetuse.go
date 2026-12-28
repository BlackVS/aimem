package curate

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"math/big"
	"strings"
	"time"

	"aimem/internal/store"
)

// NearPercent is where the use of the monthly cap is near it. The owner set
// the number on 2026-12-27.
const NearPercent = 80

// The defaults of a run, which its projection rests on.
const (
	DefaultMaxEvents = 50
	DefaultMaxFacts  = 10
)

// The states of a Use.
const (
	UseOK          = "ok"
	UseNoCap       = "no_cap"       // no cap is set
	UseUnreadable  = "unreadable"   // the budget setting cannot be read
	UseNotComputed = "not_computed" // the stores did not answer in time, or a cost is not finite
)

// Use is the hub's own budget against what was used of it.
type Use struct {
	State   string      `json:"state"`
	Windows []WindowUse `json:"windows,omitempty"`
	// ComputedAt is when the computation began: what it read is not older.
	// It is empty when the stores did not answer.
	ComputedAt string `json:"computed_at,omitempty"`
	// StoresUnread counts the stores whose run history could not be read;
	// what they used is missing from the numbers.
	StoresUnread int `json:"stores_unread,omitempty"`
}

// WindowUse is one capped window.
type WindowUse struct {
	Window  string     `json:"window"`
	Limits  []LimitUse `json:"limits"`
	Percent int64      `json:"percent"` // of the fullest limit, rounded down
	// Near is set for the monthly window only.
	Near bool `json:"near,omitempty"`
	// Spent says that the projection of one more run does not fit.
	Spent bool `json:"spent,omitempty"`
	// Unpriced says that a USD cap refuses every run, for want of prices.
	Unpriced bool   `json:"unpriced,omitempty"`
	NextAt   string `json:"next_at"` // when the window starts again
	// Command changes the cap, for a person on the hub host. It is given
	// for the monthly window when it is near or spent, and not when it is
	// unpriced: another cap in USD is refused as well.
	Command string `json:"command,omitempty"`
}

// LimitUse is one number of a cap. Tokens are whole numbers in it.
type LimitUse struct {
	Unit string  `json:"unit"` // tokens, tokens_in, tokens_out or usd
	Used float64 `json:"used"`
	Cap  float64 `json:"cap"`
}

// GlobalUse computes the hub's budget from the stores, each read on a
// connection of its own (store.PeekCurateRuns). With no cap set it reads no
// store but the one that holds the setting.
func GlobalUse(ctx context.Context, reg *store.Registry, now time.Time) Use {
	at := now.UTC().Format(time.RFC3339)
	raw, err := reg.PeekMeta(ctx, store.UserScopeProject, budgetMetaKey)
	switch {
	case errors.Is(err, store.ErrNoSuchProject):
		return Use{State: UseNoCap, ComputedAt: at}
	case err != nil && ctx.Err() != nil:
		return Use{State: UseNotComputed}
	case err != nil:
		return Use{State: UseUnreadable, ComputedAt: at}
	case raw == "":
		return Use{State: UseNoCap, ComputedAt: at}
	}
	var b Budget
	if json.Unmarshal([]byte(raw), &b) != nil {
		return Use{State: UseUnreadable, ComputedAt: at}
	}
	type window struct {
		name  string
		cap   *Cap
		since string
		sum   *usageSum
	}
	var ws []window
	earliest := ""
	for _, w := range []window{{name: "daily", cap: b.Daily}, {name: "weekly", cap: b.Weekly}, {name: "monthly", cap: b.Monthly}} {
		// A cap without a number above 0 limits nothing (CheckBudget).
		if w.cap == nil || w.cap.Tokens <= 0 && w.cap.TokensIn <= 0 && w.cap.TokensOut <= 0 && !(w.cap.USD > 0) {
			continue
		}
		w.since, w.sum = WindowStart(w.name, now, b.Epoch), newUsageSum()
		if earliest == "" || w.since < earliest {
			earliest = w.since
		}
		ws = append(ws, w)
	}
	if len(ws) == 0 {
		return Use{State: UseNoCap, ComputedAt: at}
	}
	ids, err := reg.Projects()
	if err != nil {
		return Use{State: UseNotComputed}
	}
	u := Use{State: UseOK, ComputedAt: at}
	for _, id := range ids {
		err := reg.PeekCurateRuns(ctx, id, earliest, func(r *store.CurateRun) {
			for _, w := range ws {
				w.sum.add(r, w.since)
			}
		})
		if ctx.Err() != nil {
			return Use{State: UseNotComputed}
		}
		if err != nil && !errors.Is(err, store.ErrNoSuchProject) {
			u.StoresUnread++
		}
	}
	proj := ProjectRun(DefaultMaxEvents, DefaultMaxFacts)
	for _, w := range ws {
		// JSON has no form for a number that is not finite, and the whole
		// health answer would be lost with it.
		if w.cap.USD > 0 && !(finite(w.sum.usd) && finite(proj.USD)) {
			return Use{State: UseNotComputed, ComputedAt: at}
		}
		u.Windows = append(u.Windows, windowUse(w.name, *w.cap, w.sum, proj, now))
	}
	return u
}

func finite(f float64) bool { return !math.IsInf(f, 0) && !math.IsNaN(f) }

func windowUse(name string, c Cap, u *usageSum, proj Projection, now time.Time) WindowUse {
	w := WindowUse{Window: name, NextAt: nextWindow(name, now)}
	tokens := func(unit string, used, limit, next int64) {
		if limit <= 0 {
			return
		}
		w.Limits = append(w.Limits, LimitUse{Unit: unit, Used: float64(used), Cap: float64(limit)})
		w.Percent = max(w.Percent, tokenPercent(used, limit))
		w.Spent = w.Spent || next > limit-used
	}
	tokens("tokens", u.in+u.out, c.Tokens, proj.Tokens())
	tokens("tokens_in", u.in, c.TokensIn, proj.In)
	tokens("tokens_out", u.out, c.TokensOut, proj.Out)
	if c.USD > 0 {
		w.Limits = append(w.Limits, LimitUse{Unit: "usd", Used: u.usd, Cap: c.USD})
		w.Percent = max(w.Percent, usdPercent(u.usd, c.USD))
		w.Unpriced = !proj.Priced
		w.Spent = w.Spent || w.Unpriced || u.usd+proj.USD > c.USD
	}
	if name == "monthly" {
		w.Near = w.Percent >= NearPercent
		if (w.Near || w.Spent) && !w.Unpriced {
			w.Command = "aimem budget --monthly " + capForm(c)
		}
	}
	return w
}

// tokenPercent is used of limit in percent, rounded down.
func tokenPercent(used, limit int64) int64 {
	p := new(big.Int).Mul(big.NewInt(max(used, 0)), big.NewInt(100))
	p.Div(p, big.NewInt(limit))
	if !p.IsInt64() {
		return math.MaxInt64
	}
	return p.Int64()
}

// usdPercent is tokenPercent for money. The small addend keeps a use of
// exactly 80 % from reading as 79 for a rounding error of the division.
func usdPercent(used, limit float64) int64 {
	p := math.Floor(used/limit*100 + 1e-9)
	if !(p < 1e15) {
		return 1e15
	}
	return max(int64(p), 0)
}

// capForm is the value `aimem budget` takes for a cap like c. The command
// replaces the whole cap of a window, so every number of c is in it. It
// takes tokens or money, never both.
func capForm(c Cap) string {
	var parts []string
	for _, p := range []struct {
		n    int64
		form string
	}{{c.Tokens, "N"}, {c.TokensIn, "in:N"}, {c.TokensOut, "out:N"}} {
		if p.n > 0 {
			parts = append(parts, p.form)
		}
	}
	if len(parts) == 0 {
		return "'$N'"
	}
	return strings.Join(parts, ",")
}

// nextWindow is when the window that holds now ends and the next starts.
func nextWindow(name string, now time.Time) string {
	start, err := time.Parse(time.RFC3339, WindowStart(name, now, ""))
	if err != nil {
		return ""
	}
	switch name {
	case "daily":
		start = start.AddDate(0, 0, 1)
	case "weekly":
		start = start.AddDate(0, 0, 7)
	case "monthly":
		start = start.AddDate(0, 1, 0)
	}
	return start.Format(time.RFC3339)
}
