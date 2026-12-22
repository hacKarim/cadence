//go:build !windows

package main

import (
	"os/exec"
	"syscall"
)

// detach puts the child in its own session, so closing the terminal the
// interface runs in does not take the scheduler with it.
func detach(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
}
