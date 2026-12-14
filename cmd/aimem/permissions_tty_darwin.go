package main

import "golang.org/x/sys/unix"

// isTerminal reports whether fd is a terminal: /dev/null, a pipe or a file
// is not, so an install with no terminal is never asked a question.
func isTerminal(fd uintptr) bool {
	_, err := unix.IoctlGetTermios(int(fd), unix.TIOCGETA)
	return err == nil
}
