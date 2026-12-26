package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"time"

	"aimem/internal/newrelease"
	"aimem/internal/upgrade"
)

// Replaced in tests: the test binary is not the installed client, and no
// test waits for the schedule.
var (
	releaseCheckApplies = newrelease.Applies
	releaseCheckWait    = newrelease.Wait
)

// newerRelease is the newer release the local service has learned of, or
// "". It reads the kept answer and makes no request.
func newerRelease() string {
	self, err := os.Executable()
	if err != nil || !releaseCheckApplies(version, self) {
		return ""
	}
	return newrelease.Newer(stateRoot(), upgrade.DefaultSource(), version, time.Now())
}

// versionCmd prints the version. Programs read this output (the
// installers, and `aimem upgrade` of released clients, take all of it for
// the version), so the notice is for a terminal only.
func versionCmd(out io.Writer, terminal bool) {
	fmt.Fprintln(out, "aimem", version)
	if !terminal {
		return
	}
	if v := newerRelease(); v != "" {
		fmt.Fprintf(out, "A newer aimem release is out: %s. To upgrade, run: aimem upgrade\n", v)
	}
}

// newReleaseNotice is the session-start line. The agent reads it and the
// person does not, so it asks the agent to pass the news on, once, and
// keeps the upgrade with the person.
func newReleaseNotice() string {
	v := newerRelease()
	if v == "" {
		return ""
	}
	return fmt.Sprintf("\n\naimem: a newer aimem release is out: %s (this machine runs %s). "+
		"This is news for the person at this computer, not a task for you. "+
		"Do not run the upgrade and do not ask whether to run it. "+
		"If a person reads this session, tell them once that they can upgrade with `aimem upgrade`.", v, version)
}

// startReleaseCheck runs the service's lookup of the newest release beside
// it, where it applies, and returns the function that ends it. That one
// does not wait: a read of an export on a dead network share cannot be
// interrupted, and the kept file is replaced whole or not at all.
func startReleaseCheck(root string) context.CancelFunc {
	ctx, cancel := context.WithCancel(context.Background())
	if self, err := os.Executable(); err == nil && releaseCheckApplies(version, self) {
		go newrelease.Checker{Root: root, Release: upgrade.DefaultSource(), Now: time.Now}.Run(ctx, releaseCheckWait)
	}
	return cancel
}
