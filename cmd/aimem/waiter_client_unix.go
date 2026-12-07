//go:build !windows

package main

import (
	"os"
	"time"
)

// watchClient returns a channel closed when the client that ran the hook
// is gone. The entry's command execs the waiter, so its parent is the
// client; when the client dies the waiter is given to another parent.
func watchClient() <-chan struct{} {
	ppid := os.Getppid()
	if ppid <= 1 {
		return nil
	}
	gone := make(chan struct{})
	go func() {
		defer quietOnPanic()
		for {
			time.Sleep(2 * time.Second)
			if os.Getppid() != ppid {
				close(gone)
				return
			}
		}
	}()
	return gone
}
