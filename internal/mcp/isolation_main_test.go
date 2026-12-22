package mcp

import (
	"io"
	"os"
	"testing"
	"time"

	"aimem/internal/adapter"
	"aimem/internal/isolation"
	"aimem/internal/processctx"
	"aimem/internal/taskcred"
	"aimem/internal/textcheck"
	"aimem/internal/wiring"
)

// hangGuard is the package's bound of a request to an in-process hub: no
// working path reaches it, on a machine however slow; a request that hangs
// ends there.
const hangGuard = 10 * time.Minute

// TestMain starts every test of the package without the developer's
// installation: an inherited AIMEM_SOCKET, AIMEM_STATE_DIR or
// XDG_RUNTIME_DIR outside the temporary directory is cleared, so the local
// socket and state root resolve inside each test's own temporary
// directory. A test that still resolves one outside it panics (package
// isolation).
func TestMain(m *testing.M) {
	if os.Getenv(claudeHelper) != "" {
		io.Copy(io.Discard, os.Stdin) // claudeProcess's program: runs until its test ends
		return
	}
	isolation.ClearInherited()
	// The fake hubs answer on loopback, later than these bounds on a
	// loaded machine, which no test here is about.
	taskCheckTimeout = hangGuard
	adapter.PushTimeout = hangGuard
	taskcred.ClientTimeout = hangGuard
	// The process context's and a team conversation's reads (internal/
	// processctx, 1.5s each) against the in-process hubs.
	processctx.SetTimeoutsForTest(hangGuard)
	os.Setenv(textcheck.ModelKey, "") // no real model behind an in-process hub
	os.Setenv(textcheck.FilterKey, "")
	wiring.ClaudeVersion = func() string { return wiring.WaiterFloor } // never a real client
	os.Exit(m.Run())
}
