package llmrate

import (
	"os"
	"slices"
	"strings"
	"testing"
	"time"
)

// TestMain pins a tiny base interval BEFORE conf()'s sync.Once latches,
// so the Wait tests measure their own gaps, not the 2s default.
func TestMain(m *testing.M) {
	os.Setenv("AIMEM_LLM_INTERVAL", "0.05")
	os.Exit(m.Run())
}

func TestBlockedClassification(t *testing.T) {
	cases := []struct {
		status  int
		body    string
		decoded bool
		want    bool
	}{
		{200, `{"data":[]}`, true, false},
		{429, `{}`, true, true},
		{503, `whatever`, false, true},
		{200, `<!DOCTYPE html><html>blocked</html>`, false, true},
		{400, `{"error":{"message":"bad request"}}`, true, false},
		// An answer is never a block page, whatever it talks about.
		{200, `{"choices":[{"message":{"content":"Attention Required: the Cloudflare proxy in front of <html> pages"}}]}`, true, false},
		// The same words in a failed response still are.
		{403, `{"error":{"message":"Attention Required! | Cloudflare"}}`, true, true},
	}
	for _, c := range cases {
		if got := Blocked(c.status, c.body, c.decoded); got != c.want {
			t.Errorf("Blocked(%d, %.20q, %v) = %v, want %v", c.status, c.body, c.decoded, got, c.want)
		}
	}
	if !BlockedMessage("upstream said: <html><title>Attention Required! | Cloudflare</title>...") {
		t.Error("HTML smuggled in an error message must classify as a block")
	}
	if BlockedMessage("connection refused") {
		t.Error("ordinary errors are not blocks")
	}
}

func TestPenaltyAdaptsAndPersists(t *testing.T) {
	dir := t.TempDir()
	SetStateDir(dir)
	t.Cleanup(func() { SetStateDir("") })

	mu.Lock()
	penalty, blocks, lastHit = 0, 0, ""
	mu.Unlock()

	Penalize("test block")
	Penalize("test block")
	mu.Lock()
	p, b := penalty, blocks
	mu.Unlock()
	if p != 10*time.Second || b != 2 {
		t.Fatalf("after two blocks: penalty=%v blocks=%d; want 10s/2", p, b)
	}

	// A fresh "process" (state reset + reload) inherits the penalty.
	mu.Lock()
	penalty, blocks = 0, 0
	mu.Unlock()
	SetStateDir(dir)
	st := Status()
	if st["penalty_s"].(float64) != 10 || st["blocks"].(int) != 2 {
		t.Fatalf("persisted state not reloaded: %+v", st)
	}

	// Successes decay it back to zero.
	for range 8 {
		Recover()
	}
	if s := Status(); s["penalty_s"].(float64) != 0 {
		t.Fatalf("penalty should decay to 0, got %+v", s)
	}
}

func TestClip(t *testing.T) {
	if got := Clip(strings.Repeat("x", 500), 100); len(got) > 120 || !strings.HasSuffix(got, "(truncated)") {
		t.Fatalf("clip: %q", got)
	}
}

// resetPacing puts the pacer into a known state for a Wait test.
func resetPacing(t *testing.T, pen time.Duration) {
	t.Helper()
	mu.Lock()
	last = time.Time{}
	penalty = pen
	penGen = 0
	mu.Unlock()
	t.Cleanup(func() {
		mu.Lock()
		last, penalty, penGen = time.Time{}, 0, 0
		mu.Unlock()
	})
}

// TestWaitDoesNotHoldMutexWhileSleeping: the bug the reservation model
// fixes — a sleeping waiter must not block other llmrate users
// (Status, Penalize, another Wait's reservation).
func TestWaitDoesNotHoldMutexWhileSleeping(t *testing.T) {
	resetPacing(t, 400*time.Millisecond)
	// A reservation in the future is a Wait that sleeps (or is about to);
	// taking mu while one shows proves the sleeper does not hold it. A
	// slow runner can miss a round's window, so rounds repeat until one
	// shows it; the guard only ends a pacer that always holds mu.
	guard := time.Now().Add(time.Minute)
	for {
		mu.Lock()
		last, penGen = time.Time{}, 0
		mu.Unlock()
		done := make(chan struct{}, 2)
		for range 2 {
			go func() { Wait(); done <- struct{}{} }() // the first fires at once, the second sleeps a gap
		}
		seen := false
		for !seen && len(done) < 2 {
			if mu.TryLock() {
				seen = last.After(time.Now())
				mu.Unlock()
			}
			time.Sleep(time.Millisecond)
		}
		if seen {
			Status() // locks mu internally
		}
		<-done
		<-done
		if seen {
			return
		}
		if !time.Now().Before(guard) {
			t.Fatal("mu was never free while a Wait slept")
		}
	}
}

// TestWaitSpacingConcurrent: N concurrent callers must return spaced
// by at least the gap, in some order — the pacing contract.
func TestWaitSpacingConcurrent(t *testing.T) {
	const gap = 120 * time.Millisecond
	resetPacing(t, gap) // interval defaults may add more; only a lower bound is asserted
	done := make(chan time.Time, 3)
	for range 3 {
		go func() { Wait(); done <- time.Now() }()
	}
	var times []time.Time
	for range 3 {
		times = append(times, <-done)
	}
	slices.SortFunc(times, func(a, b time.Time) int { return a.Compare(b) })
	for i := 1; i < len(times); i++ {
		if d := times[i].Sub(times[i-1]); d < gap-30*time.Millisecond {
			t.Fatalf("returns %d and %d only %s apart (gap %s)", i-1, i, d, gap)
		}
	}
}

// TestPenalizeWidensQueuedWaiters: a Penalize while waiters sleep must
// widen THEIR remaining spacing, not just future reservations —
// otherwise an in-flight burst keeps hammering a blocked upstream at
// the old cadence (max-review finding on PR #17).
func TestPenalizeWidensQueuedWaiters(t *testing.T) {
	resetPacing(t, 100*time.Millisecond)
	// A round counts only when the Penalize returned before the second
	// caller's slot, while that caller still slept on it; a slow runner
	// can miss that window, so rounds repeat until one counts.
	guard := time.Now().Add(time.Minute)
	for {
		mu.Lock()
		last, penalty, penGen = time.Time{}, 100*time.Millisecond, 0
		mu.Unlock()
		done := make(chan time.Time, 2)
		for range 2 {
			go func() { Wait(); done <- time.Now() }()
		}
		var slot time.Time
		for slot.IsZero() && len(done) < 2 {
			mu.Lock()
			if last.After(time.Now()) {
				slot = last // the second caller's reservation, slept on
			}
			mu.Unlock()
			time.Sleep(time.Millisecond)
		}
		counts := false
		if !slot.IsZero() {
			Penalize("test block") // penalty jumps to the 5s floor
			counts = time.Now().Before(slot)
		}
		latest := <-done
		if at := <-done; at.After(latest) {
			latest = at
		}
		if counts {
			// The second caller must have been re-queued to the widened
			// gap (>=5s floor) instead of keeping its ~100ms slot.
			if latest.Sub(slot) < time.Second {
				t.Fatalf("queued waiter returned %s after its slot: old-cadence slot survived a Penalize", latest.Sub(slot))
			}
			return
		}
		if !time.Now().Before(guard) {
			t.Fatal("no round put the Penalize before the queued caller's slot")
		}
	}
}

// A caller with a deadline skips its call rather than wait past it, and
// a refused wait reserves nothing, so the next caller is not pushed back.
func TestWaitWithinSkipsAWidenedSpacing(t *testing.T) {
	mu.Lock()
	penalty, last = time.Hour, time.Now()
	mu.Unlock()
	t.Cleanup(func() {
		mu.Lock()
		penalty, last = 0, time.Time{}
		mu.Unlock()
	})
	mu.Lock()
	before := last
	mu.Unlock()
	// The slot is an hour away and the deadline a minute: a refusal that
	// slept to its deadline takes a minute, twice the bound.
	start := time.Now()
	if WaitWithin(time.Minute) {
		t.Fatal("WaitWithin took a slot an hour away")
	}
	if time.Since(start) > 30*time.Second {
		t.Fatalf("a refused WaitWithin slept %s", time.Since(start))
	}
	mu.Lock()
	after := last
	penalty = 0
	mu.Unlock()
	if !after.Equal(before) {
		t.Fatal("a refused WaitWithin reserved a slot")
	}
	if !WaitWithin(time.Second) {
		t.Fatal("WaitWithin refused a slot within the base interval")
	}
}
