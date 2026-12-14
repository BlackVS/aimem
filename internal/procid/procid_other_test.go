//go:build !linux && !darwin && !windows

package procid

import (
	"os"
	"testing"
)

// Without a lookup every look is Unknown, so a claim there is never
// replaced automatically.
func TestNoLookupIsUnknown(t *testing.T) {
	if _, st := Lookup(int64(os.Getpid())); st != Unknown {
		t.Fatalf("Lookup: %v", st)
	}
	if st := Check(Process{PID: int64(os.Getpid()), Start: "x"}); st != Unknown {
		t.Fatalf("Check: %v", st)
	}
	if _, ok := Client(); ok {
		t.Fatal("Client found a process")
	}
}
