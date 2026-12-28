package hubchan

import (
	"os"
	"path/filepath"
	"testing"

	"aimem/internal/procid"
	"aimem/internal/procid/procidtest"
)

func TestMain(m *testing.M) {
	if procidtest.Main() {
		return
	}
	os.Exit(m.Run())
}

// The session start's claim of a hub name records the client process that
// a hook finds, also after the client's file was renamed, so the MCP server
// that the client started before goes on acting as the session it runs now.
func TestHubHolderInARenamedClient(t *testing.T) {
	c := procidtest.Start(t, "claude")
	server := c.Look().Client
	w := newWorld(t, "")
	w.ch.lookup, w.ch.check = procid.Lookup, procid.Check
	w.hub.set(routeClaim, claimed(handleA))
	w.point(sessA, c.Look().Client.PID, PointStart)
	c.Rename(filepath.Base(c.File) + ".old.1798085260303.37340")
	w.point(sessA, c.Look().Client.PID, PointStart) // a compaction
	if got, err := w.ch.HolderIn(w.checkout, server); err != nil || got != sessA {
		t.Fatalf("%q %v, want %q", got, err, sessA)
	}
}
