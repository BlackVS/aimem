//go:build !linux && !darwin && !windows

package procid

// lookup cannot tell on this platform: every claim of a held name there
// needs a take-over.
func lookup(int64) (info, State) { return info{}, Unknown }
