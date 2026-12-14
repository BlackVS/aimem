package wiring

import (
	"os"
	"testing"
)

// TestMain gives the waiter's version floor a fixed Claude Code version,
// so no test runs a real client.
func TestMain(m *testing.M) {
	ClaudeVersion = func() string { return WaiterFloor }
	os.Exit(m.Run())
}
