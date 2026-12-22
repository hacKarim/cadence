package runner

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/hacKarim/cadence/internal/jail"
	"github.com/hacKarim/cadence/internal/sandbox"
	"github.com/hacKarim/cadence/internal/spec"
)

func newJail(t *testing.T) *jail.Jail {
	t.Helper()
	j, err := jail.Create(t.TempDir(), "step", 0)
	if err != nil {
		t.Fatal(err)
	}
	return j
}

func shellReq(t *testing.T, cmd string) Request {
	return Request{
		Step:    spec.Step{ID: "s", Run: cmd},
		Jail:    newJail(t),
		Env:     []string{"PATH=" + os.Getenv("PATH")},
		Timeout: 30 * time.Second,
	}
}

func TestShellCapturesStdout(t *testing.T) {
	r := shellReq(t, "echo hello")
	res, err := NewShell(sandbox.Confined{}).Run(context.Background(), r)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if strings.TrimSpace(res.Stdout) != "hello" {
		t.Errorf("Stdout = %q", res.Stdout)
	}
	if res.ExitCode != 0 {
		t.Errorf("ExitCode = %d, want 0", res.ExitCode)
	}
}

func TestShellWritesLogsToMeta(t *testing.T) {
	r := shellReq(t, "echo out; echo err 1>&2")
	if _, err := NewShell(sandbox.Confined{}).Run(context.Background(), r); err != nil {
		t.Fatalf("Run: %v", err)
	}
	for _, f := range []string{"stdout.log", "stderr.log"} {
		if _, err := os.Stat(filepath.Join(r.Jail.Meta, f)); err != nil {
			t.Errorf("%s not written: %v", f, err)
		}
	}
}

func TestShellNonZeroExitIsReported(t *testing.T) {
	r := shellReq(t, "echo boom 1>&2; exit 3")
	res, err := NewShell(sandbox.Confined{}).Run(context.Background(), r)
	if err != nil {
		t.Fatalf("Run returned a transport error: %v", err)
	}
	if res.ExitCode != 3 {
		t.Errorf("ExitCode = %d, want 3", res.ExitCode)
	}
	if !strings.Contains(res.Stderr, "boom") {
		t.Errorf("Stderr = %q", res.Stderr)
	}
}

func TestShellTimeoutMarksTimedOut(t *testing.T) {
	r := shellReq(t, "sleep 5")
	r.Timeout = 150 * time.Millisecond
	res, err := NewShell(sandbox.Confined{}).Run(context.Background(), r)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if !res.TimedOut {
		t.Error("TimedOut = false, want true")
	}
}

// A step that prints far more than fits in memory must still run: the full
// output belongs in the log file, and only a capped excerpt is kept in RAM.
func TestShellOutputIsCappedAndStreamed(t *testing.T) {
	r := shellReq(t, "dd if=/dev/zero bs=1024 count=20000 2>/dev/null | tr '\\0' 'x'")
	res, err := NewShell(sandbox.Confined{}).Run(context.Background(), r)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if len(res.Stdout) > MaxCaptureBytes+256 {
		t.Errorf("captured %d bytes in memory, cap is %d", len(res.Stdout), MaxCaptureBytes)
	}
	if !strings.Contains(res.Stdout, "truncated") {
		t.Error("capped output does not say it was truncated")
	}
	st, err := os.Stat(filepath.Join(r.Jail.Meta, "stdout.log"))
	if err != nil {
		t.Fatalf("stdout.log: %v", err)
	}
	if st.Size() < 20_000_000 {
		t.Errorf("stdout.log is %d bytes, want the full ~20MB stream", st.Size())
	}
}

// A step that leaves a background child keeps the stdout pipe open, so
// cmd.Run blocks on the copier even after the deadline kills the direct
// child. Without a wait delay the item never returns and the scheduler wedges.
func TestShellTimeoutReturnsEvenWithABackgroundChild(t *testing.T) {
	r := shellReq(t, "sleep 60 & echo started; sleep 60")
	r.Timeout = 300 * time.Millisecond
	done := make(chan *Result, 1)
	go func() {
		res, err := NewShell(sandbox.Confined{}).Run(context.Background(), r)
		if err != nil {
			t.Error(err)
		}
		done <- res
	}()
	select {
	case res := <-done:
		if !res.TimedOut {
			t.Error("TimedOut = false, want true")
		}
	case <-time.After(10 * time.Second):
		t.Fatal("Run did not return after the timeout: a background child held the output pipe open")
	}
}

// alive reports whether a process still exists.
func alive(pid int) bool {
	return exec.Command("kill", "-0", strconv.Itoa(pid)).Run() == nil
}

func childPid(t *testing.T, j *jail.Jail) int {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(j.Out, "pid"))
	if err != nil {
		t.Fatalf("the step did not record its child's pid: %v", err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(b)))
	if err != nil {
		t.Fatal(err)
	}
	return pid
}

// Stopping a step has to stop what it started. Killing only the shell left
// its children running: a renderer, an agent's command, something holding a
// device.
func TestStoppingAStepKillsWhatItStarted(t *testing.T) {
	r := shellReq(t, "sleep 60 & echo $! > out/pid; wait")
	r.Timeout = 500 * time.Millisecond
	res, err := NewShell(sandbox.Confined{}).Run(context.Background(), r)
	if err != nil || !res.TimedOut {
		t.Fatalf("res = %+v, err = %v; want a timeout", res, err)
	}
	pid := childPid(t, r.Jail)
	for i := 0; i < 20 && alive(pid); i++ {
		time.Sleep(50 * time.Millisecond)
	}
	if alive(pid) {
		exec.Command("kill", "-9", strconv.Itoa(pid)).Run()
		t.Errorf("the step's child (pid %d) outlived the step being stopped", pid)
	}
}

// The same holds for a step that ends by itself and leaves something behind.
func TestAFinishedStepLeavesNothingRunning(t *testing.T) {
	r := shellReq(t, "(sleep 60 >/dev/null 2>&1 &  echo $! > out/pid); echo done")
	res, err := NewShell(sandbox.Confined{}).Run(context.Background(), r)
	if err != nil || res.ExitCode != 0 || strings.TrimSpace(res.Stdout) != "done" {
		t.Fatalf("res = %+v, err = %v", res, err)
	}
	pid := childPid(t, r.Jail)
	for i := 0; i < 20 && alive(pid); i++ {
		time.Sleep(50 * time.Millisecond)
	}
	if alive(pid) {
		exec.Command("kill", "-9", strconv.Itoa(pid)).Run()
		t.Errorf("a background process (pid %d) outlived the step that started it", pid)
	}
}

// refusing stands in for an enforcing sandbox: it refuses to run anything, so
// a step that still runs did not go through it.
type refusing struct{ sandbox.Confined }

func (refusing) Wrap(context.Context, *jail.Jail, []string, sandbox.Policy) (*exec.Cmd, error) {
	return nil, fmt.Errorf("the sandbox was used")
}

// A step may turn the sandbox off, and may then run in a folder of its
// choosing. Every other step still goes through the sandbox.
func TestAStepCanRunOutsideTheSandboxInAFolderItNames(t *testing.T) {
	project := t.TempDir()
	r := shellReq(t, "pwd -P; echo made > here.txt; echo result > \"$CADENCE_OUT/r.txt\"")
	r.Env = append(r.Env, "CADENCE_OUT="+r.Jail.Out)
	r.Step.NoSandbox, r.Step.Cwd = true, project
	res, err := NewShell(refusing{}).Run(context.Background(), r)
	if err != nil || res.ExitCode != 0 {
		t.Fatalf("res = %+v, err = %v", res, err)
	}
	real, _ := filepath.EvalSymlinks(project)
	if got := strings.TrimSpace(res.Stdout); got != real {
		t.Errorf("ran in %q, want %q", got, real)
	}
	if _, err := os.Stat(filepath.Join(project, "here.txt")); err != nil {
		t.Errorf("the step did not write in its cwd: %v", err)
	}
	if _, err := os.Stat(filepath.Join(r.Jail.Out, "r.txt")); err != nil {
		t.Errorf("results no longer land in the step's out folder: %v", err)
	}

	// Without a cwd it runs in its own folder, as any step does.
	r2 := shellReq(t, "pwd -P")
	r2.Step.NoSandbox = true
	res, _ = NewShell(refusing{}).Run(context.Background(), r2)
	work, _ := filepath.EvalSymlinks(r2.Jail.Work)
	if strings.TrimSpace(res.Stdout) != work {
		t.Errorf("ran in %q, want its own folder %q", strings.TrimSpace(res.Stdout), work)
	}

	if _, err := NewShell(refusing{}).Run(context.Background(), shellReq(t, "true")); err == nil {
		t.Error("an ordinary step ran without going through the sandbox")
	}
	r3 := shellReq(t, "true")
	r3.Step.NoSandbox, r3.Step.Cwd = true, filepath.Join(project, "missing")
	if _, err := NewShell(refusing{}).Run(context.Background(), r3); err == nil || !strings.Contains(err.Error(), "not a folder") {
		t.Errorf("a missing cwd: err = %v", err)
	}
}
