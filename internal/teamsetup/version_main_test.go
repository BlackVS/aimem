package teamsetup

import (
	"aimem/internal/wiring"
	"os"
	"testing"
)

// TestMain gives the waiter's version floor a fixed Claude Code version,
// so no test runs a real client.
func TestMain(m *testing.M) {
	wiring.ClaudeVersion = func() string { return wiring.WaiterFloor }
	os.Exit(m.Run())
}
