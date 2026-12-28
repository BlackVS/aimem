package llmrate

import (
	"os"
	"strings"
	"testing"
	"testing/synctest"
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

// The three Wait tests run on synctest's clock: it moves only when every
// goroutine of the test waits, so the times they read are the pacer's own
// sleeps, on any machine.

// TestWaitDoesNotHoldMutexWhileSleeping: the bug the reservation model
// fixes — a sleeping waiter must not block other llmrate users
// (Status, Penalize, another Wait's reservation).
func TestWaitDoesNotHoldMutexWhileSleeping(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		resetPacing(t, 400*time.Millisecond)
		Wait() // fires at once, reserving the first slot
		start := time.Now()
		done := make(chan struct{})
		go func() { defer close(done); Wait() }() // reserves the next slot and sleeps until it
		synctest.Wait()
		select {
		case <-done:
			t.Fatal("the second Wait did not sleep")
		default:
		}
		// Tried, not taken: blocked on a mutex, the test would stop its
		// own clock and the sleeper would never wake.
		if mu.TryLock() {
			mu.Unlock()
			Status() // locks mu internally
		} else {
			t.Error("a sleeping Wait holds the mutex Status needs")
		}
		if e := time.Since(start); e != 0 {
			t.Errorf("Status returned %s later, after the sleeping Wait", e)
		}
		<-done // the sleeper is gone before cleanup
	})
}

// TestWaitSpacingConcurrent: N concurrent callers must return spaced
// by the gap, in some order — the pacing contract.
func TestWaitSpacingConcurrent(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const pen = 120 * time.Millisecond
		resetPacing(t, pen)
		iv, _ := conf()
		gap := iv + pen
		start := time.Now()
		done := make(chan time.Duration, 3)
		for range 3 {
			go func() { Wait(); done <- time.Since(start) }()
		}
		for i := range 3 {
			if at, want := <-done, time.Duration(i)*gap; at != want {
				t.Errorf("return %d came at %s, want %s (gap %s)", i, at, want, gap)
			}
		}
	})
}

// TestPenalizeWidensQueuedWaiters: a Penalize while waiters sleep must
// widen THEIR remaining spacing, not just future reservations —
// otherwise an in-flight burst keeps hammering a blocked upstream at
// the old cadence (max-review finding on PR #17).
func TestPenalizeWidensQueuedWaiters(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		resetPacing(t, 100*time.Millisecond)
		start := time.Now()
		done := make(chan time.Duration, 2)
		for range 2 {
			go func() { Wait(); done <- time.Since(start) }()
		}
		synctest.Wait() // one has returned, the other sleeps on its slot
		if n := len(done); n != 1 {
			t.Fatalf("%d callers returned before the block, want 1", n)
		}
		Penalize("test block") // penalty jumps to the 5s floor
		<-done
		// The sleeper must be re-queued to the widened gap instead of
		// keeping its original slot.
		if at := <-done; at < penaltyStep {
			t.Fatalf("queued waiter returned at %s — old-cadence slot survived a Penalize", at)
		}
	})
}

// A caller with a deadline skips its call rather than wait past it, and
// a refused wait reserves nothing, so the next caller is not pushed back.
// The clock is synctest's: it moves only when the pacer sleeps, so any
// time that passes is a sleep, on any machine.
func TestWaitWithinSkipsAWidenedSpacing(t *testing.T) {
	synctest.Test(t, testWaitWithinSkipsAWidenedSpacing)
}

func testWaitWithinSkipsAWidenedSpacing(t *testing.T) {
	mu.Lock()
	penalty, last = time.Minute, time.Now()
	mu.Unlock()
	t.Cleanup(func() {
		mu.Lock()
		penalty, last = 0, time.Time{}
		mu.Unlock()
	})
	mu.Lock()
	before := last
	mu.Unlock()
	start := time.Now()
	if WaitWithin(time.Second) {
		t.Fatal("WaitWithin took a slot a minute away")
	}
	if slept := time.Since(start); slept != 0 {
		t.Fatalf("a refused WaitWithin slept %s", slept)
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
