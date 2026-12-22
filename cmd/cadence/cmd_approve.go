package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"

	"github.com/hacKarim/cadence/internal/engine"
	"github.com/hacKarim/cadence/internal/schedule"
	"github.com/hacKarim/cadence/internal/store"
)

func parseRunID(args []string, usage string, stderr io.Writer) (int64, bool) {
	if len(args) != 1 {
		fmt.Fprintln(stderr, usage)
		return 0, false
	}
	id, err := strconv.ParseInt(strings.TrimPrefix(args[0], "#"), 10, 64)
	if err != nil || id <= 0 {
		fmt.Fprintf(stderr, "%q is not a run number\n%s\n", args[0], usage)
		return 0, false
	}
	return id, true
}

// cmdApprove gives a blocked run its yes and continues it: a new run that
// reuses everything the blocked one finished and goes on from the step that
// was waiting.
func cmdApprove(args []string, stdout, stderr io.Writer) int {
	id, ok := parseRunID(args, "usage: cadence approve <run>", stderr)
	if !ok {
		return 2
	}
	st, err := openStore()
	if err != nil {
		fmt.Fprintf(stderr, "open store: %v\n", err)
		return 1
	}
	defer st.Close()

	reportInterrupted(st, stderr)
	run, err := st.GetRun(id)
	if err != nil {
		fmt.Fprintf(stderr, "run %d not found\n", id)
		return 1
	}
	if run.State != store.StateBlocked {
		if strings.HasPrefix(run.Error, store.ExpiredNote) {
			fmt.Fprintf(stderr, "run %d waited for approval past its limit and was ended (%s); the next run of %s picks the work up again\n", id, run.Error, run.Workflow)
			return 1
		}
		fmt.Fprintf(stderr, "run %d is %s, not waiting for approval\n", id, run.State)
		return 1
	}
	// Everything that could stop the continuation is checked before the yes
	// is recorded, so an approval is never spent on a run that cannot go on.
	if run.WorkflowPath == "" {
		fmt.Fprintf(stderr, "run %d does not record which file it came from; continue it with: cadence run <workflow.yaml> --resume %d\n", id, id)
		return 1
	}
	wf, hash, err := loadWorkflow(run.WorkflowPath)
	if err != nil {
		fmt.Fprintf(stderr, "%v\n", err)
		return 1
	}
	if hash != run.WorkflowHash {
		fmt.Fprintf(stderr, "%s changed since run %d stopped, so what you would be approving is no longer what would run. Reject it (cadence reject %d) and start a new run.\n",
			run.WorkflowPath, id, id)
		return 1
	}
	steps, err := st.Approve(id)
	if err != nil {
		fmt.Fprintf(stderr, "%v\n", err)
		return 1
	}
	fmt.Fprintf(stdout, "approved %s of run %d; continuing\n", strings.Join(steps, ", "), id)

	e := newEngine(st, engine.Options{
		MaxParallel: 4,
		ResumeFrom:  id,
		RunRoot:     filepath.Join(dataDir(), "runs"),
		Trigger:     "approval",
		Origin:      runOrigin(),
		Log:         stderr,
	})
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	exec := &manualExecutor{engine: e, store: st, wf: wf, out: stdout}
	launched, err := (&schedule.Launcher{Store: st, Exec: exec}).Launch(ctx, wf, hash)
	if err != nil {
		fmt.Fprintf(stderr, "%v\n", err)
		return 1
	}
	if !launched || exec.run == nil {
		fmt.Fprintf(stdout, "approved, but another run of %q is going; continue it later with: cadence run %s --resume %d\n", wf.Name, run.WorkflowPath, id)
		return 1
	}
	next := exec.run
	_ = notifyRun(context.Background(), st, wf, next, stdout)
	printRunTree(stdout, st, next.ID)
	fmt.Fprintf(stdout, "\nrun %d %s\n", next.ID, next.State)
	if next.Error != "" {
		fmt.Fprintf(stdout, "%s\n", next.Error)
	}
	switch next.State {
	case store.StateSucceeded:
		return 0
	case store.StateBlocked:
		return exitNeedsApproval
	}
	return 1
}

// cmdReject gives a blocked run its no. Nothing continues from it.
func cmdReject(args []string, stdout, stderr io.Writer) int {
	id, ok := parseRunID(args, "usage: cadence reject <run>", stderr)
	if !ok {
		return 2
	}
	st, err := openStore()
	if err != nil {
		fmt.Fprintf(stderr, "open store: %v\n", err)
		return 1
	}
	defer st.Close()
	if err := st.Reject(id); err != nil {
		fmt.Fprintf(stderr, "%v\n", err)
		return 1
	}
	fmt.Fprintf(stdout, "rejected run %d\n", id)
	return 0
}
