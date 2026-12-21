package process

import (
	"os"
	"testing"
	"time"
)

// The tests run a real git, which a slow runner can keep past the
// product's GitTimeout without anything being wrong. No test here is
// about that budget: the timeout's own behaviour is tested with a child
// that never answers (TestKilledChildNamesTheDeadline). So for this
// package's run the budget is a hang guard that a working git never
// reaches, and a git that does hang is still stopped and reported.
func TestMain(m *testing.M) {
	GitTimeout = 10 * time.Minute
	os.Exit(m.Run())
}
