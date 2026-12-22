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

// runOrigin is where a `cadence run` was started from.
func runOrigin() string {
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
