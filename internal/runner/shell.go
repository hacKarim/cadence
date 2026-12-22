package runner

import (
	"context"
	"fmt"
	"os"
	"os/exec"

	"github.com/hacKarim/cadence/internal/sandbox"
	"github.com/hacKarim/cadence/internal/spec"
)

type shellRunner struct{ sb sandbox.Sandbox }

// NewShell returns a Runner that executes a step's run command through the
// given sandbox backend.
func NewShell(sb sandbox.Sandbox) Runner { return shellRunner{sb: sb} }

func (s shellRunner) Run(ctx context.Context, r Request) (*Result, error) {
	ctx, cancel := withTimeout(ctx, r.Timeout)
	defer cancel()

	cmd, err := backendFor(s.sb, r.Step).Wrap(ctx, r.Jail, []string{"/bin/sh", "-c", r.command()}, policyFor(r.Step, false))
	if err != nil {
		return nil, err
	}
	cmd.Env = r.Env
	if err := useCwd(cmd, r.Step); err != nil {
		return nil, err
	}
	return capture(ctx, cmd, r.Jail, r.Timeout, "")
}

// command is the shell command to run. The engine renders any template in it
// before the request is built; the raw step text is only a fallback for tests.
func (r Request) command() string {
	if r.Script != "" {
		return r.Script
	}
	return r.Step.Run
}

// backendFor is the sandbox a step runs under: the machine's, unless the
// step turned it off, in which case nothing confines it.
func backendFor(sb sandbox.Sandbox, st spec.Step) sandbox.Sandbox {
	if st.NoSandbox {
		return sandbox.Confined{}
	}
	return sb
}

// useCwd runs an unsandboxed step in the folder it asked for. The folder has
// to exist: starting a command somewhere else instead would be a surprise.
func useCwd(cmd *exec.Cmd, st spec.Step) error {
	if !st.NoSandbox || st.Cwd == "" {
		return nil
	}
	dir := expandHome(st.Cwd)
	if info, err := os.Stat(dir); err != nil || !info.IsDir() {
		return fmt.Errorf("cwd %q is not a folder", st.Cwd)
	}
	cmd.Dir = dir
	return nil
}
