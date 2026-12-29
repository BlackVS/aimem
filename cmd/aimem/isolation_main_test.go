package main

import (
	"io"
	"os"
	"testing"

	"aimem/internal/adapter"
	"aimem/internal/isolation"
	"aimem/internal/processctx"
	"aimem/internal/procid/procidtest"
	"aimem/internal/server"
	"aimem/internal/taskcred"
	"aimem/internal/textcheck"
	"aimem/internal/wiring"
)

// TestMain starts every test of the package without the developer's
// installation: an inherited AIMEM_SOCKET, AIMEM_STATE_DIR or
// XDG_RUNTIME_DIR outside the temporary directory is cleared, so the local
// socket and state root resolve inside each test's own temporary
// directory. A test that still resolves one outside it panics (package
// isolation). `aimem hub add` makes no identity call either, so a test that
// adds an example.com-style hub never reaches the network; the hub add
// warning tests restore it against their own httptest hubs.
func TestMain(m *testing.M) {
	if procidtest.Main() {
		return // a client process of a test
	}
	isolation.ClearInherited()
	if os.Getenv(argvEnv) != "" {
		os.Exit(printWireArgv())
	}
	os.Setenv(textcheck.ModelKey, "") // no real model behind an in-process hub
	os.Setenv(textcheck.FilterKey, "")
	wiring.ClaudeVersion = func() string { return wiring.StepFloor } // never a real client
	hubAddWarn = func(io.Writer, string, *adapter.HubConfig) {}
	// The fake hubs answer on loopback, later than these bounds on a
	// loaded machine, which no test here is about.
	adapter.PushTimeout = hangGuard
	sourceTimeout = hangGuard
	taskcred.ClientTimeout = hangGuard
	localClientTimeout = hangGuard // a service the test paused still answers
	groupMetaTimeout = hangGuard   // a fake hub the machine paused still answers
	hubAddProbeTimeout = hangGuard
	server.LocalDeadline = hangGuard // the in-process local service, paused, still answers
	// The process context's and a team conversation's reads at session
	// start (internal/processctx, 1.5s each) against the in-process hubs.
	processctx.SetTimeoutsForTest(hangGuard)
	os.Exit(m.Run())
}
