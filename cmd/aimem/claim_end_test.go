package main

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"testing"
	"time"

	"aimem/internal/procid"
	"aimem/internal/waitstate"
)

// processLookup reports whether procid can look up a process here; on
// other platforms a start records no client process.
func processLookup() bool {
	switch runtime.GOOS {
	case "linux", "darwin", "windows":
		return true
	}
	return false
}

// clientProc starts a stand-in client process that runs until stop is
// called, and returns how the start hook reports it.
func clientProc(t *testing.T) (report func() (procid.Process, bool), stop func()) {
	t.Helper()
	if !processLookup() {
		t.Skip("no process lookup on " + runtime.GOOS)
	}
	c := exec.Command(os.Args[0], "-test.run=^TestClientStandIn$")
	c.Env = append(os.Environ(), "AIMEM_TEST_CLIENT=wait")
	in, err := c.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Start(); err != nil {
		t.Fatal(err)
	}
	stopped := false
	stop = func() {
		if !stopped {
			stopped = true
			in.Close()
			c.Wait()
		}
	}
	t.Cleanup(stop)
	p, st := procid.Lookup(int64(c.Process.Pid))
	if st != procid.Alive {
		t.Fatalf("the stand-in client reads as %v", st)
	}
	return func() (procid.Process, bool) { return p, true }, stop
}

// TestClientStandIn is the stand-in client above; a plain run does nothing.
func TestClientStandIn(t *testing.T) {
	if os.Getenv("AIMEM_TEST_CLIENT") == "wait" {
		io.Copy(io.Discard, os.Stdin)
		os.Exit(0)
	}
}

// thisProcess reports this test process as the client: it lives through
// the test.
func thisProcess() (procid.Process, bool) {
	p, st := procid.Lookup(int64(os.Getpid()))
	return p, st == procid.Alive
}

func (w *namesWorld) claimLine(name string) string {
	w.t.Helper()
	for _, line := range strings.Split(w.ok("list"), "\n") {
		if f := strings.Fields(line); len(f) > 0 && f[0] == "local:"+name {
			return line
		}
	}
	w.t.Fatalf("no line for %s in:\n%s", name, w.ok("list"))
	return ""
}

// Criteria 1 and 2: a clean end releases the claim and records it; the
// next session in the checkout claims at its start without --take-over,
// gets what waited, and its turn's end arms a waiter that wakes it.
func TestCleanEndFreesTheName(t *testing.T) {
	w := waiterWorld(t, true)
	if out := w.hook("SessionEnd", "S1", map[string]any{"reason": "prompt_input_exit"}); out != "" {
		t.Fatalf("the end printed %q", out)
	}
	if line := w.claimLine("b"); !strings.Contains(line, "  no  ") {
		t.Fatalf("after the end: %q", line)
	}
	if h := w.history("b"); !strings.HasSuffix(h, "released") {
		t.Fatalf("history: %s", h)
	}
	if show := w.ok("show", "b"); !strings.Contains(show, "released at ") || !strings.Contains(show, "by the end of session S1") {
		t.Fatalf("show:\n%s", show)
	}
	w.mail(true, "waited for S2")
	if ctx := w.start("S2"); !strings.Contains(ctx, "waited for S2") {
		t.Fatalf("the new session's start: %q", ctx)
	}
	if !strings.Contains(w.ok("status", "b", "--session", "S2"), "holds local:b") {
		t.Fatal("S2 does not hold b")
	}
	w.hook("Stop", "S2", nil)
	ch := armed(w.waiter("Stop", "S2", nil))
	w.armedAt("S2", "")
	time.Sleep(testSettle)
	w.mail(true, "wake S2")
	if !answer(t, ch) {
		t.Fatal("the new session was not woken")
	}
}

// Criterion 3: the end of a session whose claim was taken over, or
// replaced automatically, changes nothing.
func TestEndOfAReplacedSessionChangesNothing(t *testing.T) {
	w := waiterWorld(t, false)
	w.ok("claim", "b", "--session", "S2", "--take-over")
	before := w.history("b")
	w.hook("SessionEnd", "S1", map[string]any{"reason": "other"})
	if !strings.Contains(w.ok("status", "b", "--session", "S2"), "holds local:b") || w.history("b") != before {
		t.Fatalf("the replaced session's end changed the claim: %s", w.history("b"))
	}

	report, stop := clientProc(t)
	w.client = report
	w.hook("SessionEnd", "S2", nil)
	w.start("S3")
	stop()
	w.client = thisProcess
	w.start("S4")
	if !strings.HasSuffix(w.history("b"), "replaced") {
		t.Fatalf("history: %s", w.history("b"))
	}
	before = w.history("b")
	w.hook("SessionEnd", "S3", nil)
	if !strings.Contains(w.ok("status", "b", "--session", "S4"), "holds local:b") || w.history("b") != before {
		t.Fatalf("the replaced session's end changed the claim: %s", w.history("b"))
	}
}

// Criterion 4: a session whose client was killed keeps its claim until
// the next session's start, which replaces it when the recorded process
// is gone, gets what waited and is armed; the record says automatic.
func TestKilledClientIsReplacedAtTheNextStart(t *testing.T) {
	w := newNamesWorld(t)
	w.agent("a")
	w.ok("register", "b", "--client", "claude-code", "--role", "test b")
	w.env["AIMEM_NAME"] = "b"
	w.env["CLAUDE_PROJECT_DIR"] = w.checkout
	w.env["CLAUDE_CODE_ENTRYPOINT"] = interactiveEntrypoint
	report, kill := clientProc(t)
	w.client = report
	w.start("S1")
	p, _ := report()
	if show := w.ok("show", "b"); !strings.Contains(show, "process:  "+p.Exe+", process ") {
		t.Fatalf("show:\n%s", show)
	}
	kill() // no SessionEnd
	if !strings.Contains(w.ok("status", "b", "--session", "S1"), "holds local:b") {
		t.Fatal("the killed session lost its claim before another claimed")
	}
	w.setWake(true)
	w.mail(true, "waited for S2")
	w.client = thisProcess
	if ctx := w.start("S2"); !strings.Contains(ctx, "waited for S2") {
		t.Fatalf("the new session's start: %q", ctx)
	}
	h := w.history("b")
	if !strings.HasSuffix(h, "replaced") || strings.Contains(h, "taken_over") {
		t.Fatalf("history: %s", h)
	}
	w.hook("Stop", "S2", nil)
	ch := armed(w.waiter("Stop", "S2", nil))
	w.armedAt("S2", "")
	time.Sleep(testSettle)
	w.mail(true, "wake S2")
	if !answer(t, ch) {
		t.Fatal("the new session was not woken")
	}

	// Criterion 7: the killed session resumed with its old id, while S2's
	// client lives, is refused as any second session is and holds nothing.
	report, _ = clientProc(t)
	w.client = report
	if ctx := w.start("S1"); !strings.Contains(ctx, "the name local:b is held by another session") {
		t.Fatalf("the resumed session's start: %q", ctx)
	}
	if _, err := w.run("status", "b", "--session", "S1"); err == nil {
		t.Fatal("the resumed session holds b")
	}
}

// Criterion 5: while the holder's client lives, or with no process
// recorded, the next start is refused with today's line.
func TestLivingOrUnrecordedHolderRefused(t *testing.T) {
	for _, recorded := range []bool{true, false} {
		if recorded && !processLookup() {
			continue // the repeated claim could record no process
		}
		w := waiterWorld(t, false) // S1's start sent no process
		if recorded {
			w.client = thisProcess
			w.start("S1") // the repeated claim records it
			if show := w.ok("show", "b"); !strings.Contains(show, ", process ") {
				t.Fatalf("show:\n%s", show)
			}
		} else if show := w.ok("show", "b"); !strings.Contains(show, "none recorded") {
			t.Fatalf("show:\n%s", show)
		}
		w.client = thisProcess
		if ctx := w.start("S2"); !strings.Contains(ctx, "the name local:b is held by another session") {
			t.Fatalf("recorded %v: %q", recorded, ctx)
		}
		if !strings.Contains(w.ok("status", "b", "--session", "S1"), "holds local:b") {
			t.Fatalf("recorded %v: S1 lost the claim", recorded)
		}
	}
}

// Criterion 7 and the headless row: a session that ends and comes back
// with its own id (`claude -p --resume`, `claude --resume` after /exit)
// takes its claim back with the same generation.
func TestResumedSessionTakesItsClaimBack(t *testing.T) {
	w := waiterWorld(t, false)
	gen := w.ok("show", "b")
	w.hook("SessionEnd", "S1", map[string]any{"reason": "other"})
	w.start("S1")
	show := w.ok("show", "b")
	if !strings.Contains(show, "claim:    session S1, claim 1,") || !strings.Contains(gen, "claim:    session S1, claim 1,") {
		t.Fatalf("before:\n%s\nafter:\n%s", gen, show)
	}
	if !strings.HasSuffix(w.history("b"), "released,claimed") {
		t.Fatalf("history: %s", w.history("b"))
	}
}

// Criterion 9: the release waits for the service at most until releaseBy
// and prints nothing; a service that is down, or that does not know the
// route, is quiet too.
func TestReleaseWithinItsBudget(t *testing.T) {
	w := waiterWorld(t, false)
	raw, _ := json.Marshal(map[string]any{"hook_event_name": "SessionEnd", "session_id": "S1"})
	calls := map[string]operatorCall{
		"hangs": func(string, string, any) (int, []byte, error) { select {} },
		"down":  func(string, string, any) (int, []byte, error) { return 0, nil, errSocketUnreachable },
		"older": func(string, string, any) (int, []byte, error) {
			return http.StatusNotFound, []byte("404 page not found"), nil
		},
	}
	for name, call := range calls {
		var out bytes.Buffer
		done := make(chan error, 1)
		go func() {
			done <- runDeliver(deliverEnv{call: call, root: w.root, dir: w.checkout, getenv: func(k string) string { return w.env[k] },
				in: bytes.NewReader(raw), out: &out, deadline: time.Now().Add(time.Hour), releaseBy: time.Now().Add(300 * time.Millisecond)})
		}()
		select {
		case err := <-done:
			if err != nil || out.Len() != 0 {
				t.Fatalf("%s: %v %q", name, err, out.String())
			}
		case <-time.After(hangGuard): // the hook's deadline is an hour: only its release budget ends it
			t.Fatalf("%s: the release still waited after %s", name, hangGuard)
		}
	}
	if !strings.Contains(w.ok("status", "b", "--session", "S1"), "holds local:b") {
		t.Fatal("a failed release changed the claim")
	}
}

// Reads that took the whole budget send no release at all.
func TestReleaseNotSentAfterItsBudget(t *testing.T) {
	w := waiterWorld(t, false)
	raw, _ := json.Marshal(map[string]any{"hook_event_name": "SessionEnd", "session_id": "S1"})
	called := make(chan struct{}, 1)
	call := func(string, string, any) (int, []byte, error) {
		called <- struct{}{}
		return 0, nil, errSocketUnreachable
	}
	err := runDeliver(deliverEnv{call: call, root: w.root, dir: w.checkout, getenv: func(k string) string { return w.env[k] },
		in: bytes.NewReader(raw), out: io.Discard, deadline: time.Now().Add(time.Minute), releaseBy: time.Now().Add(-time.Millisecond)})
	if err != nil {
		t.Fatal(err)
	}
	// A request begun in the background would arrive within this time.
	select {
	case <-called:
		t.Fatal("a release past its budget was sent")
	case <-time.After(500 * time.Millisecond):
	}
}

// A service older than the claim's pid refuses the unknown field; the
// start claims again without it.
func TestClaimWithAnOlderService(t *testing.T) {
	w := newNamesWorld(t)
	w.agent("a")
	w.ok("register", "b", "--client", "claude-code", "--role", "test b")
	w.env["AIMEM_NAME"] = "b"
	older := func(method, path string, body any) (int, []byte, error) {
		if m, ok := body.(map[string]any); ok {
			if _, has := m["pid"]; has {
				return http.StatusBadRequest, []byte(`{"error":"the request body is not valid: json: unknown field \"pid\"","code":"invalid"}`), nil
			}
		}
		return namesSocket(method, path, body)
	}
	raw, _ := json.Marshal(map[string]any{"hook_event_name": "SessionStart", "session_id": "S1", "source": "startup"})
	var out bytes.Buffer
	if err := runDeliver(deliverEnv{call: older, root: w.root, dir: w.checkout, getenv: func(k string) string { return w.env[k] },
		in: bytes.NewReader(raw), out: &out, deadline: time.Now().Add(time.Minute), client: thisProcess}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(w.ok("status", "b", "--session", "S1"), "holds local:b") {
		t.Fatalf("the start did not claim: %q", out.String())
	}
	if show := w.ok("show", "b"); !strings.Contains(show, "none recorded") {
		t.Fatalf("show:\n%s", show)
	}
}

// The waiter's own SessionEnd entry and the delivery's are separate: the
// release leaves the waiter's state file to the waiter.
func TestReleaseLeavesTheWaiterState(t *testing.T) {
	w := waiterWorld(t, false)
	w.hook("Stop", "S1", nil)
	if _, ok, _ := waitstate.Read(w.root, "S1"); !ok {
		t.Skip("no state file to keep")
	}
	w.hook("SessionEnd", "S1", nil)
	if _, ok, _ := waitstate.Read(w.root, "S1"); !ok {
		t.Fatal("the release removed the waiter's state file")
	}
}
