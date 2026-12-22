package main

import (
	"os"

	"github.com/hacKarim/cadence/internal/store"
)

// onTerminal reports whether a person is plausibly watching: standard output
// or standard error is a terminal.
func onTerminal() bool {
	for _, f := range []*os.File{os.Stdout, os.Stderr} {
		if st, err := f.Stat(); err == nil && st.Mode()&os.ModeCharDevice != 0 {
			return true
		}
	}
	return false
}

// resumedByScheduler marks, in its environment, a `cadence run --resume`
// that the scheduler started. Such a run is the scheduler's to continue again
// if it stops while waiting a second time.
const resumedByScheduler = "CADENCE_RESUMED_BY_SCHEDULER"

// runOrigin is where a `cadence run` was started from.
func runOrigin() string {
	if os.Getenv(resumedByScheduler) == "1" {
		return store.OriginDaemonResume
	}
	if onTerminal() {
		return store.OriginTerminal
	}
	return store.OriginBackground
}

// daemonOrigin is how the scheduler is being run. launchd and systemd both
// mark the processes they start; a scheduler with no terminal and no such
// mark was started detached, and can be stopped by whoever started it.
func daemonOrigin() string {
	if os.Getenv("XPC_SERVICE_NAME") == serviceLabel || os.Getenv("INVOCATION_ID") != "" {
		return store.OriginDaemonService
	}
	if !onTerminal() {
		return store.OriginDaemonBackground
	}
	return store.OriginDaemonTerminal
}
