package procid

import "testing"

// TestLaunchd reads launchd, which every macOS runs as process 1 from boot.
func TestLaunchd(t *testing.T) {
	p, st := Lookup(1)
	if st != Alive || p.Exe != "launchd" || p.Start == "" {
		t.Fatalf("process 1 reads as %v %+v", st, p)
	}
}
