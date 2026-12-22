//go:build unix

package runner

import (
	"os/exec"
	"syscall"
)

// ownGroup puts the step in a process group of its own and makes cancelling
// it kill the whole group. Killing only the direct child leaves whatever it
// started still running: an agent's shell, a renderer, a command talking to a
// device. A step that is stopped has to be stopped all the way down.
func ownGroup(cmd *exec.Cmd) {
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.Setpgid = true
	cmd.Cancel = func() error { return killGroup(cmd) }
}

// killGroup kills every process still in the step's group. It is also called
// when the step ends by itself, so nothing it left in the background outlives
// it.
func killGroup(cmd *exec.Cmd) error {
	if cmd.Process == nil {
		return nil
	}
	return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
}
