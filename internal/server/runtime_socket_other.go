//go:build !linux

package server

// accountRuntimeSocket finds nothing outside Linux: macOS and Windows
// clients and services resolve the same path without XDG_RUNTIME_DIR.
func accountRuntimeSocket() string { return "" }
