//go:build !windows

package ident

// spelled is abs: elsewhere two spellings are two directories.
func spelled(abs string) (path string, drive bool) { return abs, false }
