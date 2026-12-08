//go:build !linux && !darwin && !windows

package main

// isTerminal is false where aimem has no terminal check: no question is
// asked there, and AIMEM_MESSAGE_TOOLS or `aimem permissions allow` sets
// the answer.
func isTerminal(uintptr) bool { return false }
