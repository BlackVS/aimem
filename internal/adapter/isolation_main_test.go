package adapter

import (
	"os"
	"testing"
	"time"

	"aimem/internal/isolation"
)

// hangGuard bounds a request to an in-process hub or service, and ends a
// hook run whose deadline a test is not about. No working path reaches it, on a machine however
// slow; a request that hangs ends there.
const hangGuard = 10 * time.Minute

// inTime is a client in a hook run that does not run out of time.
func inTime(root string) *Client { return NewClient(root).WithDeadline(time.Now().Add(hangGuard)) }

// TestMain starts every test of the package without the developer's
// installation: an inherited AIMEM_SOCKET, AIMEM_STATE_DIR or
// XDG_RUNTIME_DIR outside the temporary directory is cleared, so the local
// socket and state root resolve inside each test's own temporary
// directory. A test that still resolves one outside it panics (package
// isolation). The fake hubs and services answer on loopback, later than
// the clients' bounds on a loaded machine, which no test here is about.
func TestMain(m *testing.M) {
	// A copy of this binary named git stands in for a git that does not
	// answer (TestAutoGateWhenGitCannotTell).
	if os.Getenv("AIMEM_TEST_GIT_STANDIN") == "sleep" {
		time.Sleep(hangGuard) // killed at the caller's timeout, long before
		os.Exit(0)
	}
	isolation.ClearInherited()
	PushTimeout = hangGuard
	localTimeout = hangGuard
	os.Exit(m.Run())
}
