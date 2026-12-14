package main

import "errors"

// checkCodexSocket refuses on Windows: the waiter was not observed on
// Codex for Windows, so a Windows session is not woken until it is.
func checkCodexSocket(string) error {
	return errors.New("Codex's waiter was not observed on Windows, so it wakes nothing there")
}
