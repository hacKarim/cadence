package engine

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/hacKarim/cadence/internal/runner"
	"github.com/hacKarim/cadence/internal/sandbox"
	"github.com/hacKarim/cadence/internal/store"
)

// stopClock ends the run the moment it starts to wait, the way a process
// that is killed while parked never sees the reset.
type stopClock struct{ stop context.CancelFunc }

func (c stopClock) Now() time.Time      { return clockNow }
func (c stopClock) Sleep(time.Duration) { c.stop() }

// A run that stops while it waits for a usage limit leaves behind what is
// needed to continue it: the session, the folder and the reset time. The run
// that resumes it continues that session in that folder, instead of paying
// for the work a second time.
func TestAWaitForALimitSurvivesTheRunThatBeganIt(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(filepath.Join(dir, "cadence.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	f := runner.NewFake(map[string]runner.FakeResponse{
		"a": {LimitTimes: 1, Limit: resetIn(2 * time.Hour), Stdout: "done"},
	})
	runners := map[string]runner.Runner{"shell": f, "agent": f}
	root := filepath.Join(dir, "runs")
	wf := parse(t, agentWorkflow)

	ctx, cancel := context.WithCancel(context.Background())
	first := New(st, runners, sandbox.Confined{}, Options{
		MaxParallel: 4, RunRoot: root, Clock: stopClock{cancel}, Origin: store.OriginDaemonTerminal,
	})
	a, _ := first.Run(ctx, wf, "h")
	if a.State != store.StateCancelled {
		t.Fatalf("first run = %s (%s), want cancelled while it waited", a.State, a.Error)
	}
	p, err := st.ParkedItem(a.ID, "a", 0)
	if err != nil || p == nil {
		t.Fatalf("ParkedItem = %+v, %v; the wait left no record", p, err)
	}
	want := clockNow.Add(2*time.Hour + limitMargin)
	if p.Session != "session-a" || !p.Until.Equal(want) {
		t.Errorf("parked record = %q until %s, want session-a until %s", p.Session, p.Until, want)
	}
	parked, err := st.ParkedRuns()
	if err != nil || len(parked) != 1 || parked[0].ID != a.ID || !parked[0].Until.Equal(want) {
		t.Fatalf("ParkedRuns = %+v, %v; want run %d until %s", parked, err, a.ID, want)
	}

	second := New(st, runners, sandbox.Confined{}, Options{
		MaxParallel: 4, RunRoot: root, Clock: &fakeClock{}, ResumeFrom: a.ID,
	})
	b, err := second.Run(context.Background(), wf, "h")
	if err != nil || b.State != store.StateSucceeded {
		t.Fatalf("resumed run = %+v, %v; want succeeded", b, err)
	}
	calls := f.CallsFor("a")
	if len(calls) != 2 {
		t.Fatalf("the step ran %d times, want 2", len(calls))
	}
	if calls[1].ResumeSession != "session-a" {
		t.Errorf("the resumed run continued session %q, want session-a", calls[1].ResumeSession)
	}
	if calls[1].Jail.Work != calls[0].Jail.Work {
		t.Errorf("the resumed run worked in %s, want the folder the session belongs to, %s", calls[1].Jail.Work, calls[0].Jail.Work)
	}
	if left, _ := st.ParkedRuns(); len(left) != 0 {
		t.Errorf("run %d is still listed as waiting to be continued after run %d continued it", a.ID, b.ID)
	}
}

// A step with a workdir stages read-only copies into its folder. Continuing in
// that folder must not stage them again, which would fail on those copies, and
// --force starts over instead of continuing.
func TestAParkedStepWithAWorkdirIsContinuedAndForceStartsOver(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "project")
	if err := os.MkdirAll(src, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, "main.txt"), []byte("hello"), 0o644); err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(filepath.Join(dir, "cadence.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	f := runner.NewFake(map[string]runner.FakeResponse{
		"a": {LimitTimes: 1, Limit: resetIn(2 * time.Hour), Stdout: "done"},
	})
	runners := map[string]runner.Runner{"shell": f, "agent": f}
	root := filepath.Join(dir, "runs")
	wf := parse(t, "name: w\nsteps:\n  - id: a\n    workdir: "+src+"\n    agent:\n      prompt: do it\n")

	ctx, cancel := context.WithCancel(context.Background())
	first := New(st, runners, sandbox.Confined{}, Options{
		MaxParallel: 4, RunRoot: root, Clock: stopClock{cancel}, Origin: store.OriginDaemonTerminal,
	})
	a, _ := first.Run(ctx, wf, "h")
	if a.State != store.StateCancelled {
		t.Fatalf("first run = %s (%s), want cancelled while it waited", a.State, a.Error)
	}
	forced := New(st, runners, sandbox.Confined{}, Options{
		MaxParallel: 4, RunRoot: root, Clock: &fakeClock{}, ResumeFrom: a.ID, Force: true,
	})
	c, err := forced.Run(context.Background(), wf, "h")
	if err != nil || c.State != store.StateSucceeded {
		t.Fatalf("forced run = %+v, %v; want succeeded", c, err)
	}
	calls := f.CallsFor("a")
	if last := calls[len(calls)-1]; last.ResumeSession != "" || last.Jail.Work == calls[0].Jail.Work {
		t.Errorf("--force continued session %q in %s; want a fresh start in a new folder", last.ResumeSession, last.Jail.Work)
	}
	second := New(st, runners, sandbox.Confined{}, Options{
		MaxParallel: 4, RunRoot: root, Clock: &fakeClock{}, ResumeFrom: a.ID,
	})
	b, err := second.Run(context.Background(), wf, "h")
	if err != nil || b.State != store.StateSucceeded {
		t.Fatalf("resumed run = %+v, %v; want succeeded", b, err)
	}
	calls = f.CallsFor("a")
	if last := calls[len(calls)-1]; last.ResumeSession != "session-a" || last.Jail.Work != calls[0].Jail.Work {
		t.Errorf("the resumed run continued %q in %s, want session-a in %s", last.ResumeSession, last.Jail.Work, calls[0].Jail.Work)
	}
}

// A wait that ends normally leaves nothing to pick up.
func TestAFinishedWaitLeavesNoParkedRecord(t *testing.T) {
	e, _, st, _ := harnessClock(t, map[string]runner.FakeResponse{
		"a": {LimitTimes: 1, Limit: resetIn(time.Hour), Stdout: "done"},
	})
	run, _ := e.Run(context.Background(), parse(t, agentWorkflow), "h")
	if run.State != store.StateSucceeded {
		t.Fatalf("state = %s", run.State)
	}
	if p, _ := st.ParkedItem(run.ID, "a", 0); p != nil {
		t.Errorf("a finished wait is still recorded: %+v", p)
	}
}

// A run someone stopped by hand in a terminal is theirs to resume.
func TestARunStoppedByHandIsNotContinuedOnItsOwn(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(filepath.Join(dir, "cadence.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	f := runner.NewFake(map[string]runner.FakeResponse{"a": {LimitTimes: 1, Limit: resetIn(time.Hour)}})
	ctx, cancel := context.WithCancel(context.Background())
	e := New(st, map[string]runner.Runner{"shell": f, "agent": f}, sandbox.Confined{}, Options{
		MaxParallel: 4, RunRoot: filepath.Join(dir, "runs"), Clock: stopClock{cancel}, Origin: store.OriginTerminal,
	})
	e.Run(ctx, parse(t, agentWorkflow), "h")
	if parked, _ := st.ParkedRuns(); len(parked) != 0 {
		t.Errorf("ParkedRuns = %+v, want none for a run cancelled in a terminal", parked)
	}
}
