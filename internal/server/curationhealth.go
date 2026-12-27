package server

import (
	"context"
	"sync"
	"time"

	"aimem/internal/curate"
	"aimem/internal/curation"
)

// The health answer's curation part: how the last runs ended, from the
// record they write, and the hub's budget, computed from the stores.
//
// The answer is what installers and monitors wait for, so it never waits
// long for the budget and never fails because of it. The budget is computed
// apart from the answer, at most once at a time, and its result is used for
// budgetFresh. An answer that finds none waits budgetWait and then gives
// the result before it, or says that there is none.
const (
	budgetFresh = time.Minute
	budgetWait  = 500 * time.Millisecond
	budgetLimit = 30 * time.Second // of one computation
)

type budgetView struct {
	mu      sync.Mutex
	last    curate.Use
	at      time.Time     // when last was set; zero for never
	running chan struct{} // closed when the computation under way ends
	closed  bool
	ctx     context.Context // ended by close
	stop    context.CancelFunc
	// compute, now and wait are replaced in tests.
	compute func(context.Context) curate.Use
	now     func() time.Time
	wait    func() <-chan time.Time
}

// get answers the budget, within the wait.
func (b *budgetView) get() curate.Use {
	b.mu.Lock()
	if !b.at.IsZero() && b.now().Sub(b.at) < budgetFresh || b.closed {
		defer b.mu.Unlock()
		return b.value()
	}
	if b.running == nil {
		b.running = make(chan struct{})
		go b.run(b.running)
	}
	running := b.running
	b.mu.Unlock()
	select {
	case <-running:
	case <-b.wait():
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.value()
}

func (b *budgetView) value() curate.Use {
	if b.last.State == "" {
		return curate.Use{State: curate.UseNotComputed}
	}
	return b.last
}

// close ends the computation under way and waits for it, so that no store
// is open afterwards.
func (b *budgetView) close() {
	b.mu.Lock()
	b.closed = true
	running := b.running
	b.mu.Unlock()
	b.stop()
	if running != nil {
		<-running
	}
}

func (b *budgetView) run(done chan struct{}) {
	ctx, cancel := context.WithTimeout(b.ctx, budgetLimit)
	defer cancel()
	u := b.compute(ctx)
	b.mu.Lock()
	defer b.mu.Unlock()
	// When the stores did not answer, the result before it stays, whose time
	// the answer carries; that too is not tried again before budgetFresh.
	if u.State != curate.UseNotComputed || u.ComputedAt != "" || b.last.State == "" {
		b.last = u
	}
	b.at, b.running = b.now(), nil
	close(done)
}

type curationHealth struct {
	curation.View
	Budget curate.Use `json:"budget"`
}

func (s *Server) curationHealth() curationHealth {
	return curationHealth{View: curation.Look(s.reg.Root(), time.Now(), startedAt), Budget: s.budget.get()}
}
