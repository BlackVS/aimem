package server

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"

	"aimem/internal/curate"
	"aimem/internal/curation"
	"aimem/internal/store"
)

func healthServer(t *testing.T) *Server {
	t.Helper()
	reg, err := store.NewRegistry(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(reg.Close)
	s := New(reg, slog.New(slog.NewTextHandler(io.Discard, nil)))
	t.Cleanup(func() { s.Close() })
	return s
}

type healthAnswer struct {
	Status   string `json:"status"`
	Curation struct {
		Mark       string             `json:"mark"`
		Runs       curation.EntryView `json:"runs"`
		Embeddings curation.EntryView `json:"embeddings"`
		Budget     curate.Use         `json:"budget"`
	} `json:"curation"`
}

func askHealth(t *testing.T, s *Server) (healthAnswer, string) {
	t.Helper()
	w := req(t, s.Handler(), "GET", "/v1/health", "")
	var a healthAnswer
	if err := json.Unmarshal(w.Body.Bytes(), &a); err != nil || w.Code != 200 {
		t.Fatalf("%d %v %s", w.Code, err, w.Body)
	}
	return a, w.Body.String()
}

// The health answer carries the last runs and the budget; its status stays
// "ok", which says that the service answers. Nothing of llmrate.json is in
// the new part.
func TestHealthCarriesCuration(t *testing.T) {
	s := healthServer(t)
	a, _ := askHealth(t, s)
	if a.Status != "ok" || a.Curation.Mark != "ok" || a.Curation.Runs.State != "no_run" || a.Curation.Budget.State != "no_cap" {
		t.Fatalf("a hub without a record: %+v", a)
	}
	if err := curation.WriteCurate(s.reg.Root(), curation.Result{Outcome: curation.Failed, Class: curation.KeyRefused, Status: 401}, true, nil, time.Now()); err != nil {
		t.Fatal(err)
	}
	a, _ = askHealth(t, s)
	if a.Status != "ok" || a.Curation.Mark != "failed" || a.Curation.Runs.Class != "key_refused" || a.Curation.Embeddings.State != "off" {
		t.Fatalf("a refused key: %+v", a)
	}
}

// A budget that is slow, or never comes, holds the answer for one wait and
// fails nothing. It is computed once at a time and used for a minute.
func TestHealthDoesNotWaitForTheBudget(t *testing.T) {
	s := healthServer(t)
	now := time.Now()
	waited, started := 0, make(chan struct{}, 10)
	result := make(chan curate.Use)
	s.budget.now = func() time.Time { return now }
	over := make(chan time.Time)
	close(over)
	s.budget.wait = func() <-chan time.Time { waited++; return over }
	s.budget.compute = func(ctx context.Context) curate.Use {
		started <- struct{}{}
		select {
		case u := <-result:
			return u
		case <-ctx.Done():
			return curate.Use{State: curate.UseNotComputed}
		}
	}
	// finish lets the computation under way end with u.
	finish := func(u curate.Use) {
		t.Helper()
		s.budget.mu.Lock()
		running := s.budget.running
		s.budget.mu.Unlock()
		if running == nil {
			t.Fatal("no computation is under way")
		}
		result <- u
		<-running
	}
	for range 3 {
		if a, _ := askHealth(t, s); a.Curation.Budget.State != "not_computed" || a.Status != "ok" {
			t.Fatalf("got %+v", a)
		}
	}
	<-started
	if waited != 3 || len(started) != 0 {
		t.Fatalf("%d waits, %d more computations", waited, len(started))
	}
	finish(curate.Use{State: "ok", ComputedAt: "first"})
	if a, _ := askHealth(t, s); a.Curation.Budget.ComputedAt != "first" || waited != 3 {
		t.Fatalf("got %+v after %d waits", a, waited)
	}
	now = now.Add(budgetFresh - time.Second)
	askHealth(t, s)
	if len(started) != 0 {
		t.Fatal("computed again within the minute")
	}
	// Past the minute a slow one gives the result before it, with its time.
	now = now.Add(time.Second)
	if a, _ := askHealth(t, s); a.Curation.Budget.ComputedAt != "first" || waited != 4 {
		t.Fatalf("got %+v after %d waits", a, waited)
	}
	<-started
	// One that fails keeps it too, and is not tried again at once.
	finish(curate.Use{State: "not_computed"})
	if a, _ := askHealth(t, s); a.Curation.Budget.ComputedAt != "first" || waited != 4 || len(started) != 0 {
		t.Fatalf("got %+v after %d waits", a, waited)
	}
}

// A cost or a price that is not finite has no form in JSON. The answer then
// goes without the budget, and not without a body.
func TestHealthWithACostThatIsNotFinite(t *testing.T) {
	month := time.Now().UTC().Format(time.RFC3339)
	huge := store.CurateRun{TS: month, CostUSD: 1e308}
	plain := store.CurateRun{TS: month, InputTokens: 5}
	for _, c := range []struct {
		name, price string
		cap         curate.Cap
		runs        []store.CurateRun
		state       string
	}{
		{"a finite sum", "1", curate.Cap{USD: 10}, []store.CurateRun{huge}, "ok"},
		{"a sum that overflows", "1", curate.Cap{USD: 10}, []store.CurateRun{huge, huge}, "not_computed"},
		{"a price of inf", "inf", curate.Cap{USD: 10}, []store.CurateRun{plain}, "not_computed"},
		{"a price of inf and no run", "inf", curate.Cap{USD: 10}, nil, "not_computed"},
		{"a price of nan", "nan", curate.Cap{USD: 10}, []store.CurateRun{plain}, "not_computed"},
		{"a price of inf under a cap in tokens", "inf", curate.Cap{Tokens: 10}, []store.CurateRun{plain}, "ok"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Setenv("AIMEM_PRICE_IN", c.price)
			t.Setenv("AIMEM_PRICE_OUT", "1")
			s := healthServer(t)
			udb, err := s.reg.Open(store.UserScopeProject)
			if err != nil {
				t.Fatal(err)
			}
			if err := curate.SaveBudget(udb, &curate.Budget{Monthly: &c.cap}); err != nil {
				t.Fatal(err)
			}
			for _, r := range c.runs {
				if err := udb.AddCurateRun(&r); err != nil {
					t.Fatal(err)
				}
			}
			s.budget.wait = func() <-chan time.Time { return nil } // until it is computed
			if a, body := askHealth(t, s); a.Status != "ok" || a.Curation.Budget.State != c.state {
				t.Fatalf("got %s", body)
			}
		})
	}
}

// A cost that stops being finite while the service runs replaces the numbers
// before it: they would stay for good.
func TestHealthDropsNumbersOnceACostIsNotFinite(t *testing.T) {
	t.Setenv("AIMEM_PRICE_IN", "1")
	t.Setenv("AIMEM_PRICE_OUT", "1")
	s := healthServer(t)
	udb, err := s.reg.Open(store.UserScopeProject)
	if err != nil {
		t.Fatal(err)
	}
	if err := curate.SaveBudget(udb, &curate.Budget{Monthly: &curate.Cap{USD: 10}}); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	s.budget.now = func() time.Time { return now }
	s.budget.wait = func() <-chan time.Time { return nil }
	for i, want := range []string{"ok", "not_computed"} {
		if i > 0 {
			for range 2 {
				if err := udb.AddCurateRun(&store.CurateRun{TS: now.UTC().Format(time.RFC3339), CostUSD: 1e308}); err != nil {
					t.Fatal(err)
				}
			}
			now = now.Add(2 * time.Minute)
		}
		if a, body := askHealth(t, s); a.Curation.Budget.State != want {
			t.Fatalf("answer %d: %s", i, body)
		}
	}
}

// Closing the server ends a computation under way and starts no other.
func TestCloseEndsTheBudgetComputation(t *testing.T) {
	s := healthServer(t)
	started, ended := make(chan struct{}, 2), false
	over := make(chan time.Time)
	close(over)
	s.budget.wait = func() <-chan time.Time { return over }
	s.budget.compute = func(ctx context.Context) curate.Use {
		started <- struct{}{}
		<-ctx.Done()
		ended = true
		return curate.Use{State: curate.UseNotComputed}
	}
	s.budget.get()
	<-started
	s.budget.close()
	if !ended {
		t.Fatal("closed while the stores were being read")
	}
	if u := s.budget.get(); u.State != curate.UseNotComputed || len(started) != 0 {
		t.Fatalf("after the close: %+v, %d computations", u, len(started))
	}
}

// The bounds an installer's wait rests on: scripts give the answer 2 s.
func TestBudgetBounds(t *testing.T) {
	if budgetWait > time.Second || budgetFresh > 5*time.Minute {
		t.Fatalf("wait %s, fresh %s", budgetWait, budgetFresh)
	}
	page := string(adminHTML)
	if !strings.Contains(page, "const HEALTH_EVERY=5*60*1000;") {
		t.Fatal("the page's refresh interval is not five minutes")
	}
}

// A store that another request works in, or that a writer has locked, does
// not hold the budget back: the numbers come over connections of their own.
func TestHealthWhileAStoreIsLocked(t *testing.T) {
	s := healthServer(t)
	udb, err := s.reg.Open(store.UserScopeProject)
	if err != nil {
		t.Fatal(err)
	}
	if err := curate.SaveBudget(udb, &curate.Budget{Monthly: &curate.Cap{Tokens: 1000}}); err != nil {
		t.Fatal(err)
	}
	db, err := s.reg.Open("busy")
	if err != nil {
		t.Fatal(err)
	}
	if err := db.AddCurateRun(&store.CurateRun{TS: time.Now().UTC().Format(time.RFC3339), InputTokens: 800}); err != nil {
		t.Fatal(err)
	}
	// The write transaction holds both the lock and the store's one connection.
	err = db.MetaTx(func(_ func(string) (string, error), _ func(string, string) error) error {
		u := s.budget.compute(t.Context())
		if u.State != "ok" || u.StoresUnread != 0 || !u.Windows[0].Near || u.Windows[0].Limits[0].Used != 800 {
			t.Errorf("got %+v", u)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
