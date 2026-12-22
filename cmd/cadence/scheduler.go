package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/hacKarim/cadence/internal/store"
)

// startScheduler starts `cadence daemon` for the interface, and says how.
//
// On macOS it opens a Terminal window running it, so the scheduler is
// something the user can see and close. Elsewhere, or when that fails, or
// when CADENCE_SCHEDULER=background asks for it, it starts a detached
// process that logs to the data directory.
func startScheduler(dir string) (string, error) {
	exe, err := os.Executable()
	if err != nil {
		return "", err
	}
	if _, err := os.Stat(dir); err != nil {
		return "", fmt.Errorf("no workflow directory at %s", dir)
	}
	if runtime.GOOS == "darwin" && os.Getenv("CADENCE_SCHEDULER") != "background" {
		if err := exec.Command("osascript", "-e", terminalScript(exe, dir)).Run(); err == nil {
			return "in a new Terminal window", nil
		}
	}
	logPath := filepath.Join(dataDir(), "daemon.log")
	logFile, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return "", err
	}
	defer logFile.Close()
	cmd := exec.Command(exe, "daemon", "--dir", dir)
	cmd.Stdout, cmd.Stderr = logFile, logFile
	detach(cmd)
	if err := cmd.Start(); err != nil {
		return "", err
	}
	// The child outlives the interface. It is still waited for, so that if
	// it dies first it does not linger as a zombie that looks alive.
	go func() { _ = cmd.Wait() }()
	return "in the background, logging to " + logPath, nil
}

// terminalScript is the AppleScript that opens a Terminal window running the
// scheduler. The command is quoted twice: once for the shell, once for
// AppleScript.
func terminalScript(exe, dir string) string {
	// A new Terminal window starts from the login shell's environment, not
	// this process's, so cadence's own settings are carried over.
	sh := ""
	env := serviceEnv()
	for _, k := range sortedKeys(env) {
		if k != "PATH" {
			sh += k + "=" + shellQuote(env[k]) + " "
		}
	}
	if sh != "" {
		sh = "env " + sh
	}
	sh += shellQuote(exe) + " daemon --dir " + shellQuote(dir)
	as := strings.ReplaceAll(strings.ReplaceAll(sh, `\`, `\\`), `"`, `\"`)
	return `tell application "Terminal" to do script "` + as + `"`
}

func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// stopScheduler asks a scheduler to stop the way Ctrl+C does: it finishes by
// cancelling its runs and releasing its locks.
func stopScheduler(pid int) error {
	p, err := os.FindProcess(pid)
	if err != nil {
		return err
	}
	return p.Signal(syscall.SIGTERM)
}

// resuming holds the runs whose continuation, started by this scheduler, is
// still running.
var resuming sync.Map

func stillResuming(runID int64) bool {
	_, ok := resuming.Load(runID)
	return ok
}

// resumeDetached continues a run that stopped while it waited for a usage
// limit: `cadence run --resume` in a process of its own, so the continuation
// does not end with the scheduler, with its output in the data directory.
func resumeDetached(run store.Run) error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	logFile, err := os.OpenFile(filepath.Join(dataDir(), "resume.log"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	defer logFile.Close()
	fmt.Fprintf(logFile, "\n== %s continuing run %d of %s\n", time.Now().Format("2006-01-02 15:04:05"), run.ID, run.Workflow)
	cmd := exec.Command(exe, "run", "--resume", fmt.Sprint(run.ID), run.WorkflowPath)
	cmd.Stdout, cmd.Stderr = logFile, logFile
	cmd.Env = append(os.Environ(), resumedByScheduler+"=1")
	detach(cmd)
	if err := cmd.Start(); err != nil {
		return err
	}
	// Waited for, so a continuation that dies is reaped and is seen to be
	// gone, and so the scheduler knows while one is still at work.
	resuming.Store(run.ID, true)
	go func() {
		_ = cmd.Wait()
		resuming.Delete(run.ID)
	}()
	return nil
}

// approveDetached continues a blocked run for the interface: `cadence
// approve` in a process of its own, so the run outlives the interface, with
// its output in the data directory.
func approveDetached(runID int64) (string, error) {
	exe, err := os.Executable()
	if err != nil {
		return "", err
	}
	logPath := filepath.Join(dataDir(), "approve.log")
	logFile, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return "", err
	}
	defer logFile.Close()
	cmd := exec.Command(exe, "approve", fmt.Sprint(runID))
	cmd.Stdout, cmd.Stderr = logFile, logFile
	detach(cmd)
	if err := cmd.Start(); err != nil {
		return "", err
	}
	go func() { _ = cmd.Wait() }()
	return logPath, nil
}
