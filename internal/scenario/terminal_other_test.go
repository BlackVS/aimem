//go:build scenario && !linux

package scenario

import "os/exec"

// onTerminal leaves cmd as it is: Windows does not ask an operator's
// command for a terminal, and no CI job runs the suite on macOS.
func onTerminal(*exec.Cmd) (done func(), err error) { return func() {}, nil }
