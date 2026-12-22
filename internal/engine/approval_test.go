package engine

import (
	"context"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hacKarim/cadence/internal/runner"
	"github.com/hacKarim/cadence/internal/sandbox"
	"github.com/hacKarim/cadence/internal/spec"
	"github.com/hacKarim/cadence/internal/store"
)

const gatedWorkflow = `name: release
steps:
  - id: make
    run: render
  - id: notes
    run: write notes
  - id: post
    needs: [make]
    approval: "Publish this release?"
    run: post it
  - id: log
    needs: [post]
    run: log it
`

func stepStates(t *testing.T, st *store.Store, id int64) map[string]store.StepRun {
	t.Helper()
	tree, err := st.RunTree(id)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]store.StepRun{}
	for _, s := range tree.Steps {
		out[s.StepID] = s
	}
	return out
}

// A gated step does not run until a person says so. Everything that does not
// depend on it still runs, and the run ends as blocked, not failed.
func TestRunStopsAtAnApprovalGate(t *testing.T) {
	e, f, st := harness(t, nil)
	run, err := e.Run(context.Background(), parse(t, gatedWorkflow), "h")
	if err != nil {
		t.Fatal(err)
	}
	if run.State != store.StateBlocked || !strings.Contains(run.Error, "waiting for your approval of post") || !strings.Contains(run.Error, "cadence approve") {
		t.Fatalf("run = %s %q, want blocked and saying how to approve", run.State, run.Error)
	}
	if f.CallCount("post") != 0 || f.CallCount("log") != 0 {
		t.Fatalf("post ran %d times and log %d before any approval", f.CallCount("post"), f.CallCount("log"))
	}
	if f.CallCount("make") != 1 || f.CallCount("notes") != 1 {
		t.Errorf("make ran %d times, notes %d; the ungated steps must still run", f.CallCount("make"), f.CallCount("notes"))
	}
	steps := stepStates(t, st, run.ID)
	if s := steps["post"]; s.State != store.StateBlocked || !strings.Contains(s.Note, "Publish this release?") {
		t.Errorf("post = %s %q, want blocked with the question", s.State, s.Note)
	}
	if s := steps["log"]; s.State != store.StatePending || !strings.Contains(s.Note, "waits for the approval of post") {
		t.Errorf("log = %s %q, want pending behind the approval, not skipped", s.State, s.Note)
	}
	if b, _ := st.BlockedRun("release"); b == nil || b.ID != run.ID {
		t.Errorf("BlockedRun = %+v, want run %d", b, run.ID)
	}
}

func resumeEngine(t *testing.T, st *store.Store, f *runner.Fake, from int64) *Engine {
	t.Helper()
	return New(st, map[string]runner.Runner{"shell": f, "agent": f}, sandbox.Confined{},
		Options{MaxParallel: 4, RunRoot: filepath.Join(t.TempDir(), "runs"), ResumeFrom: from})
}

// Resuming without the approval reaches the same gate. Approving lets the
// continuation through, and it reuses what the blocked run already did.
func TestApprovalLetsTheContinuationThrough(t *testing.T) {
	e, f, st := harness(t, nil)
	wf := parse(t, gatedWorkflow)
	first, _ := e.Run(context.Background(), wf, "h")

	again, _ := resumeEngine(t, st, f, first.ID).Run(context.Background(), wf, "h")
	if again.State != store.StateBlocked || f.CallCount("post") != 0 {
		t.Fatalf("resuming without approval: run = %s, post ran %d times; want blocked again", again.State, f.CallCount("post"))
	}

	steps, err := st.Approve(again.ID)
	if err != nil || len(steps) != 1 || steps[0] != "post" {
		t.Fatalf("Approve = %v, %v", steps, err)
	}
	if r, _ := st.GetRun(again.ID); r.State != store.StateApproved {
		t.Errorf("the approved run reads %s", r.State)
	}
	if b, _ := st.BlockedRun("release"); b == nil || b.ID != first.ID {
		t.Errorf("the first, unanswered run should still be waiting: %+v", b)
	}
	done, _ := resumeEngine(t, st, f, again.ID).Run(context.Background(), wf, "h")
	if done.State != store.StateSucceeded {
		t.Fatalf("after approval: run = %s %q", done.State, done.Error)
	}
	if f.CallCount("post") != 1 || f.CallCount("log") != 1 {
		t.Errorf("post ran %d times, log %d; want once each", f.CallCount("post"), f.CallCount("log"))
	}
	if f.CallCount("make") != 1 {
		t.Errorf("make ran %d times; the continuation must reuse it", f.CallCount("make"))
	}

	if _, err := st.Approve(done.ID); err == nil {
		t.Error("a run that is not waiting was approved")
	}
	if err := st.Reject(first.ID); err != nil {
		t.Fatal(err)
	}
	if r, _ := st.GetRun(first.ID); r.State != store.StateCancelled || !strings.HasPrefix(r.Error, "rejected") {
		t.Errorf("rejected run = %s %q", r.State, r.Error)
	}
	if s := stepStates(t, st, first.ID); s["post"].State != store.StateCancelled || s["log"].State != store.StateCancelled {
		t.Errorf("rejected run's steps: post=%s log=%s", s["post"].State, s["log"].State)
	}
	if b, _ := st.BlockedRun("release"); b != nil {
		t.Errorf("nothing should be waiting now: %+v", b)
	}
}

// A real failure is the news even when another step is also waiting, and a
// gate behind a false `if` asks nothing.
func TestGateInteractions(t *testing.T) {
	e, _, _ := harness(t, map[string]runner.FakeResponse{"broken": {ExitCode: 1}})
	run, _ := e.Run(context.Background(), parse(t, "name: w\nsteps:\n  - id: broken\n    run: x\n  - id: gated\n    approval: true\n    run: y\n"), "h")
	if run.State != store.StateFailed || !strings.Contains(run.Error, "broken") {
		t.Errorf("run = %s %q, want failed because of broken", run.State, run.Error)
	}

	e, f, _ := harness(t, nil)
	run, _ = e.Run(context.Background(), parse(t, "name: w\nsteps:\n  - id: gated\n    if: \"false\"\n    approval: true\n    run: y\n"), "h")
	if run.State != store.StateSucceeded || f.CallCount("gated") != 0 {
		t.Errorf("run = %s, gated ran %d times; a step that would not run needs no approval", run.State, f.CallCount("gated"))
	}
}

// Two workflows that name the same resource never use it at the same time.
func TestAResourceIsHeldByOneStepAtATime(t *testing.T) {
	old := resourcePoll
	resourcePoll = 10 * time.Millisecond
	t.Cleanup(func() { resourcePoll = old })

	e1, f, st := harness(t, map[string]runner.FakeResponse{
		"post": {Delay: 120 * time.Millisecond}, "reply": {Delay: 120 * time.Millisecond}, "free": {Delay: 120 * time.Millisecond},
	})
	e2 := New(st, map[string]runner.Runner{"shell": f, "agent": f}, sandbox.Confined{},
		Options{MaxParallel: 4, RunRoot: filepath.Join(t.TempDir(), "runs")})
	builder := parse(t, "name: builder\nsteps:\n  - id: post\n    resources: [gpu]\n    run: x\n")
	other := parse(t, "name: trainer\nsteps:\n  - id: reply\n    resources: [gpu]\n    run: y\n  - id: free\n    run: z\n")

	var wg sync.WaitGroup
	states := make([]store.State, 2)
	for i, job := range []struct {
		e  *Engine
		wf string
	}{{e1, "builder"}, {e2, "trainer"}} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			wf := builder
			if job.wf == "trainer" {
				wf = other
			}
			r, err := job.e.Run(context.Background(), wf, job.wf)
			if err == nil {
				states[i] = r.State
			}
		}()
	}
	start := time.Now()
	wg.Wait()
	if states[0] != store.StateSucceeded || states[1] != store.StateSucceeded {
		t.Fatalf("states = %v, want both succeeded", states)
	}
	if took := time.Since(start); took < 230*time.Millisecond {
		t.Errorf("both gpu steps finished in %s; one must have waited for the other", took)
	}
	for _, id := range []string{"post", "reply", "free"} {
		if n := f.CallCount(id); n != 1 {
			t.Fatalf("%s ran %d times", id, n)
		}
	}
	if ok, h, _ := st.AcquireResource("gpu", 99, "x"); !ok {
		t.Errorf("the gpu was not given back: held by %+v", h)
	}
}

func TestWaitingForAResourceEndsWhenTheRunIsCancelled(t *testing.T) {
	old := resourcePoll
	resourcePoll = 10 * time.Millisecond
	t.Cleanup(func() { resourcePoll = old })
	e, f, st := harness(t, nil)
	if ok, _, _ := st.AcquireResource("gpu", 500, "someone"); !ok {
		t.Fatal("could not take the gpu")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 80*time.Millisecond)
	defer cancel()
	run, _ := e.Run(ctx, parse(t, "name: w\nsteps:\n  - id: post\n    resources: [gpu]\n    run: x\n"), "h")
	if run.State != store.StateCancelled || f.CallCount("post") != 0 {
		t.Errorf("run = %s, post ran %d times; want cancelled without running", run.State, f.CallCount("post"))
	}
}

// A gate with approval_timeout records a deadline; past it the run is ended
// as expired, cannot be approved any more, and no longer holds the schedule.
func TestApprovalExpires(t *testing.T) {
	wf := parse(t, `
name: inbox
steps:
  - id: draft
    run: echo draft
  - id: send
    needs: [draft]
    approval: "Send?"
    approval_timeout: 30m
    run: echo send
`)
	if got, _ := wf.Step("send"); got.ApprovalTimeout != 30*time.Minute {
		t.Fatalf("ApprovalTimeout = %v", got.ApprovalTimeout)
	}
	e, _, st := harness(t, nil)
	run, err := e.Run(context.Background(), wf, "h1")
	if err != nil {
		t.Fatal(err)
	}
	if run.State != store.StateBlocked || !strings.Contains(run.Error, " until ") {
		t.Fatalf("run = %s %q, want blocked with a deadline", run.State, run.Error)
	}
	at, err := st.ApprovalDeadline(run.ID)
	if err != nil || at == nil || time.Until(*at) < 29*time.Minute || time.Until(*at) > 31*time.Minute {
		t.Fatalf("deadline = %v, %v", at, err)
	}
	if got, _ := st.ExpireBlocked(time.Now().Add(29 * time.Minute)); len(got) != 0 {
		t.Fatalf("expired early: %+v", got)
	}
	got, err := st.ExpireBlocked(time.Now().Add(31 * time.Minute))
	if err != nil || len(got) != 1 || got[0].ID != run.ID {
		t.Fatalf("ExpireBlocked = %+v, %v", got, err)
	}
	after, _ := st.GetRun(run.ID)
	if after.State != store.StateCancelled || !strings.HasPrefix(after.Error, store.ExpiredNote) {
		t.Errorf("after expiry: %s %q", after.State, after.Error)
	}
	if b, _ := st.BlockedRun("inbox"); b != nil {
		t.Errorf("an expired run still blocks the schedule: %+v", b)
	}
	if _, err := st.Approve(run.ID); err == nil {
		t.Error("an expired run could still be approved")
	}
	if again, _ := st.ExpireBlocked(time.Now().Add(time.Hour)); len(again) != 0 {
		t.Errorf("expired twice: %+v", again)
	}
}

// Without approval_timeout a blocked run waits for ever.
func TestApprovalWithoutTimeoutNeverExpires(t *testing.T) {
	wf := parse(t, "name: w\nsteps:\n  - id: a\n    approval: true\n    run: echo a\n")
	e, _, st := harness(t, nil)
	run, _ := e.Run(context.Background(), wf, "h")
	if got, _ := st.ExpireBlocked(time.Now().Add(1000 * time.Hour)); len(got) != 0 {
		t.Fatalf("expired a run with no limit: %+v", got)
	}
	if r, _ := st.GetRun(run.ID); r.State != store.StateBlocked {
		t.Errorf("state = %s", r.State)
	}
}

func TestApprovalTimeoutNeedsApproval(t *testing.T) {
	wf, err := spec.Parse([]byte("name: w\nsteps:\n  - id: a\n    approval_timeout: 5m\n    run: echo a\n"))
	if err == nil {
		err = wf.Validate()
	}
	if err == nil || !strings.Contains(err.Error(), "approval_timeout") {
		t.Errorf("err = %v, want a complaint about approval_timeout", err)
	}
}

// The yes belongs to the run that stopped at the gate, and a run further down
// the chain of continuations still has it: a continuation that is itself
// interrupted and resumed must not ask again.
func TestApprovalIsInheritedDownTheChainOfContinuations(t *testing.T) {
	e, f, st := harness(t, nil)
	wf := parse(t, gatedWorkflow)
	first, _ := e.Run(context.Background(), wf, "h")
	if _, err := st.Approve(first.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := st.Approve(first.ID); err == nil {
		t.Error("the same run was approved twice")
	}
	if err := st.Reject(first.ID); err == nil {
		t.Error("an approved run was rejected")
	}
	second, _ := resumeEngine(t, st, f, first.ID).Run(context.Background(), wf, "h")
	if second.State != store.StateSucceeded {
		t.Fatalf("continuation = %s %q", second.State, second.Error)
	}
	if ok, err := st.Approved(second.ID, "post"); err != nil || !ok {
		t.Errorf("Approved(continuation) = %v, %v; want the approval inherited", ok, err)
	}
	if ok, _ := st.Approved(second.ID, "make"); ok {
		t.Error("a step nobody approved reads as approved")
	}
}
