package main

import "golang.org/x/sys/windows"

// isTerminal reports whether fd is a console: NUL, a pipe or a file is
// not, so an install with no terminal is never asked a question.
func isTerminal(fd uintptr) bool {
	var mode uint32
	return windows.GetConsoleMode(windows.Handle(fd), &mode) == nil
}
