package curate

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"aimem/internal/store"
)

var useNow = time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC) // a Sunday

func useStore(t *testing.T, b *Budget, runs map[string][]store.CurateRun) *store.Registry {
	t.Helper()
	reg, err := store.NewRegistry(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(reg.Close)
	if b != nil {
		db, err := reg.Open(store.UserScopeProject)
		if err != nil {
			t.Fatal(err)
		}
		if err := SaveBudget(db, b); err != nil {
			t.Fatal(err)
		}
	}
	for p, rs := range runs {
		db, err := reg.Open(p)
		if err != nil {
			t.Fatal(err)
		}
		for _, r := range rs {
			if err := db.AddCurateRun(&r); err != nil {
				t.Fatal(err)
			}
		}
	}
	return reg
}

func used(in, out int64) map[string][]store.CurateRun {
	return map[string][]store.CurateRun{"p": {{TS: "2026-12-02T00:00:00Z", InputTokens: in, OutputTokens: out}}}
}

// The hint to change the monthly cap starts at 80 % and not below it. The
// command names every number of the cap, since it replaces the whole cap.
func TestMonthlyCapHint(t *testing.T) {
	const m = 1_000_000
	for _, c := range []struct {
		name    string
		cap     Cap
		in, out int64
		percent int64
		near    bool
		command string
	}{
		{"nothing used", Cap{Tokens: 10 * m}, 0, 0, 0, false, ""},
		{"one token below 80 percent", Cap{Tokens: 10 * m}, 7_999_999, 0, 79, false, ""},
		{"exactly 80 percent", Cap{Tokens: 10 * m}, 8 * m, 0, 80, true, "aimem budget --monthly N"},
		{"100 percent", Cap{Tokens: 10 * m}, 9 * m, m, 100, true, "aimem budget --monthly N"},
		{"above the cap", Cap{Tokens: 10 * m}, 25 * m, 0, 250, true, "aimem budget --monthly N"},
		{"the input alone, below", Cap{TokensIn: 10 * m}, 7_999_999, 9 * m, 79, false, ""},
		{"the input alone, at", Cap{TokensIn: 10 * m}, 8 * m, 0, 80, true, "aimem budget --monthly in:N"},
		{"the output alone, at", Cap{TokensOut: 10 * m}, 0, 8 * m, 80, true, "aimem budget --monthly out:N"},
		{"the fullest of two decides", Cap{TokensIn: 100 * m, TokensOut: 10 * m}, m, 8 * m, 80, true, "aimem budget --monthly in:N,out:N"},
		{"all three", Cap{Tokens: 100 * m, TokensIn: 10 * m, TokensOut: 10 * m}, 8 * m, 0, 80, true, "aimem budget --monthly N,in:N,out:N"},
		{"the largest cap there is", Cap{Tokens: 1<<63 - 1}, 1 << 62, 0, 50, false, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			reg := useStore(t, &Budget{Monthly: &c.cap}, used(c.in, c.out))
			u := GlobalUse(context.Background(), reg, useNow)
			if u.State != UseOK || len(u.Windows) != 1 || u.ComputedAt != "2026-12-27T12:00:00Z" {
				t.Fatalf("got %+v", u)
			}
			w := u.Windows[0]
			if w.Percent != c.percent || w.Near != c.near || w.Command != c.command || w.NextAt != "2027-01-01T00:00:00Z" {
				t.Fatalf("got %+v", w)
			}
		})
	}
}

// A small cap is spent below 80 %, for the next run must fit whole. The
// command shows then too, at the use where CheckBudget starts to refuse.
func TestSpentIsWhereARunIsRefused(t *testing.T) {
	next := ProjectRun(DefaultMaxEvents, DefaultMaxFacts).Tokens()
	b := &Budget{Monthly: &Cap{Tokens: 100_000}}
	for _, c := range []struct {
		used  int64
		spent bool
	}{{100_000 - next, false}, {100_000 - next + 1, true}} {
		reg := useStore(t, b, used(c.used, 0))
		w := GlobalUse(context.Background(), reg, useNow).Windows[0]
		db, _ := reg.Open("p")
		err := CheckBudget(reg, db, b, true, ProjectRun(DefaultMaxEvents, DefaultMaxFacts), useNow)
		if w.Near || w.Spent != c.spent || (w.Command != "") != c.spent || (err != nil) != c.spent {
			t.Fatalf("%d used: %+v, CheckBudget: %v", c.used, w, err)
		}
	}
}

func TestUSDCap(t *testing.T) {
	cost := func(usd float64) map[string][]store.CurateRun {
		return map[string][]store.CurateRun{"p": {{TS: "2026-12-02T00:00:00Z", CostUSD: usd}}}
	}
	t.Setenv("AIMEM_PRICE_IN", "0.000001")
	t.Setenv("AIMEM_PRICE_OUT", "0.000001")
	// 9.04 of 11.3 is exactly 80 %, and a little less in floating point.
	for _, c := range []struct {
		used, cap float64
		near      bool
	}{{7.99, 10, false}, {8, 10, true}, {9.04, 11.3, true}, {9.0399, 11.3, false}} {
		w := GlobalUse(context.Background(), useStore(t, &Budget{Monthly: &Cap{USD: c.cap}}, cost(c.used)), useNow).Windows[0]
		if w.Near != c.near || w.Unpriced || w.Spent || c.near && w.Command != "aimem budget --monthly '$N'" {
			t.Fatalf("%v of %v: %+v", c.used, c.cap, w)
		}
	}
}

// Without prices a cap in USD refuses every run, whatever its number: no
// command that sets another one is given, below 80 % and above it.
func TestUnpricedCapGivesNoCommand(t *testing.T) {
	for _, prices := range [][2]string{{"", ""}, {"1", ""}, {"", "1"}} {
		t.Setenv("AIMEM_PRICE_IN", prices[0])
		t.Setenv("AIMEM_PRICE_OUT", prices[1])
		for _, used := range []float64{1, 9} {
			reg := useStore(t, &Budget{Monthly: &Cap{USD: 10}}, map[string][]store.CurateRun{"p": {{TS: "2026-12-02T00:00:00Z", CostUSD: used}}})
			if w := GlobalUse(context.Background(), reg, useNow).Windows[0]; !w.Unpriced || !w.Spent || w.Command != "" {
				t.Errorf("prices %q, %v used: %+v", prices, used, w)
			}
		}
	}
}

// Daily and weekly caps show their use and never a command.
func TestOtherWindowsGiveNoCommand(t *testing.T) {
	reg := useStore(t, &Budget{Daily: &Cap{Tokens: 1000}, Weekly: &Cap{Tokens: 1000}}, map[string][]store.CurateRun{"p": {
		{TS: "2026-12-27T00:00:00Z", InputTokens: 900},
		{TS: "2026-12-26T23:59:59Z", InputTokens: 90},
		{TS: "2026-12-20T23:59:59Z", InputTokens: 7000},
	}})
	u := GlobalUse(context.Background(), reg, useNow)
	var got []string
	for _, w := range u.Windows {
		got = append(got, fmt.Sprint(w.Window, " ", w.Limits[0].Used, " ", w.Near, w.Command, " ", w.NextAt))
	}
	if s := strings.Join(got, " "); s != "daily 900 false 2026-12-28T00:00:00Z weekly 990 false 2026-12-28T00:00:00Z" {
		t.Fatalf("got %q", s)
	}
}

func TestNoCap(t *testing.T) {
	for name, b := range map[string]*Budget{"no setting": nil, "cleared": {}, "all numbers 0": {Monthly: &Cap{}},
		"below 0": {Monthly: &Cap{Tokens: -5, USD: -1}}} {
		reg := useStore(t, b, used(5, 5))
		if u := GlobalUse(context.Background(), reg, useNow); u.State != UseNoCap || len(u.Windows) != 0 || u.ComputedAt != "2026-12-27T12:00:00Z" {
			t.Errorf("%s: %+v", name, u)
		}
		// Reading creates nothing: a machine without a budget has no user store.
		if ok, _ := reg.HasJournal(store.UserScopeProject); ok != (b != nil) {
			t.Errorf("%s: the user store exists: %v", name, ok)
		}
	}
	// The usual hub: the user store exists, and no budget was ever set.
	reg := useStore(t, nil, map[string][]store.CurateRun{store.UserScopeProject: nil})
	if ok, _ := reg.HasJournal(store.UserScopeProject); !ok {
		t.Fatal("the user store does not exist")
	}
	if u := GlobalUse(context.Background(), reg, useNow); u.State != UseNoCap || u.ComputedAt != "2026-12-27T12:00:00Z" {
		t.Errorf("never set: %+v", u)
	}
}

// The numbers are WindowUsage's own: another host's runs, the epoch and a
// run a second before the window count the same way.
func TestGlobalUseIsWindowUsage(t *testing.T) {
	self, _ := os.Hostname()
	b := &Budget{Monthly: &Cap{Tokens: 1000}, Epoch: "2026-12-05T00:00:00Z"}
	reg := useStore(t, b, map[string][]store.CurateRun{
		"p": {{TS: "2026-12-05T00:00:00Z", Host: self, InputTokens: 100}, {TS: "2026-12-04T23:59:59Z", InputTokens: 1},
			{TS: "2026-12-06T00:00:00Z", Host: "another-host", InputTokens: 10}},
		"group-q": {{TS: "2026-12-07T00:00:00Z", OutputTokens: 1000}},
	})
	u := GlobalUse(context.Background(), reg, useNow)
	db, _ := reg.Open("p")
	in, out, _, err := WindowUsage(reg, db, true, "monthly", useNow, b.Epoch)
	if err != nil || in+out != 1100 || u.Windows[0].Limits[0].Used != 1100 {
		t.Fatalf("WindowUsage %d+%d (%v), GlobalUse %+v", in, out, err, u)
	}
}

// A store that does not open is counted and the rest is added up; a setting
// that is no JSON is said; a cut-off gives no number.
func TestGlobalUseWithoutEveryStore(t *testing.T) {
	reg := useStore(t, &Budget{Monthly: &Cap{Tokens: 1000}}, used(700, 0))
	broken := filepath.Join(reg.Root(), "projects", "broken")
	os.MkdirAll(broken, 0o700)
	if err := os.WriteFile(filepath.Join(broken, "journal.db"), []byte(strings.Repeat("no database ", 500)), 0o600); err != nil {
		t.Fatal(err)
	}
	os.MkdirAll(filepath.Join(reg.Root(), "projects", "empty"), 0o700)
	if u := GlobalUse(context.Background(), reg, useNow); u.State != UseOK || u.StoresUnread != 1 || u.Windows[0].Limits[0].Used != 700 {
		t.Fatalf("got %+v", u)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if u := GlobalUse(ctx, reg, useNow); u.State != UseNotComputed || len(u.Windows) != 0 {
		t.Fatalf("cut off: %+v", u)
	}
	db, _ := reg.Open(store.UserScopeProject)
	db.SetMeta(budgetMetaKey, "{cut")
	if u := GlobalUse(context.Background(), reg, useNow); u.State != UseUnreadable || u.ComputedAt == "" {
		t.Fatalf("got %+v", u)
	}
}

// A service that has just started has opened no store yet.
func TestGlobalUseReadsClosedStores(t *testing.T) {
	first := useStore(t, &Budget{Monthly: &Cap{Tokens: 1000}}, used(700, 0))
	first.Close()
	reg, err := store.NewRegistry(first.Root())
	if err != nil {
		t.Fatal(err)
	}
	defer reg.Close()
	if u := GlobalUse(context.Background(), reg, useNow); u.State != UseOK || u.StoresUnread != 0 || u.Windows[0].Limits[0].Used != 700 {
		t.Fatalf("got %+v", u)
	}
}
