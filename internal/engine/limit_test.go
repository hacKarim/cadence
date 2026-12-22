package engine

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/hacKarim/cadence/internal/runner"
	"github.com/hacKarim/cadence/internal/store"
)

// clockNow is the instant fakeClock reports.
var clockNow = time.Date(2026, 3, 4, 9, 0, 0, 0, time.UTC)

func resetIn(d time.Duration) *runner.UsageLimit {
	return &runner.UsageLimit{Kind: "five_hour", ResetAt: clockNow.Add(d)}
}

const agentWorkflow = "name: w\nsteps:\n  - id: a\n    agent:\n      prompt: do it\n"

// A usage limit is waited out, not failed, and the wait runs to the reset the
// CLI reported plus a margin.
func TestUsageLimitIsWaitedOut(t *testing.T) {
	e, f, _, c := harnessClock(t, map[string]runner.FakeResponse{
		"a": {LimitTimes: 1, Limit: resetIn(2 * time.Hour), Stdout: "done"},
	})
	run, err := e.Run(context.Background(), parse(t, agentWorkflow), "h")
	if err != nil {
		t.Fatal(err)
	}
	if run.State != store.StateSucceeded {
		t.Fatalf("state = %q (%s), want succeeded after the limit reset", run.State, run.Error)
	}
	if f.CallCount("a") != 2 {
		t.Errorf("ran %d times, want 2", f.CallCount("a"))
	}
	if len(c.slept) == 0 || c.slept[0] != 2*time.Hour+limitMargin {
		t.Errorf("slept %v, want one wait of 2h plus the margin", c.slept)
	}
}

// The step has no retries at all. Waiting on a limit must not need one.
func TestUsageLimitDoesNotSpendARetry(t *testing.T) {
	e, f, _, _ := harnessClock(t, map[string]runner.FakeResponse{
		"a": {LimitTimes: 2, Limit: resetIn(time.Hour), FailTimes: 1, ExitCode: 1},
	})
	wf := parse(t, "name: w\nsteps:\n  - id: a\n    retries: 1\n    agent:\n      prompt: do it\n")
	run, _ := e.Run(context.Background(), wf, "h")
	if run.State != store.StateSucceeded {
		t.Fatalf("state = %q (%s), want succeeded: two limit waits, one real failure, one retry", run.State, run.Error)
	}
	if f.CallCount("a") != 4 {
		t.Errorf("ran %d times, want 4", f.CallCount("a"))
	}
}

// After a limit the next attempt continues the interrupted session rather
// than paying for the same work again.
func TestUsageLimitContinuesTheSession(t *testing.T) {
	e, f, _, _ := harnessClock(t, map[string]runner.FakeResponse{
		"a": {LimitTimes: 1, Limit: resetIn(time.Hour)},
	})
	e.Run(context.Background(), parse(t, agentWorkflow), "h")
	calls := f.CallsFor("a")
	if len(calls) != 2 {
		t.Fatalf("ran %d times, want 2", len(calls))
	}
	if calls[0].ResumeSession != "" {
		t.Errorf("first attempt resumed %q, want a fresh session", calls[0].ResumeSession)
	}
	if calls[1].ResumeSession != "session-a" {
		t.Errorf("second attempt resumed %q, want session-a", calls[1].ResumeSession)
	}
}

// If the session cannot be continued the step starts again, and that costs
// no retry either: the step itself has not failed yet.
func TestFailedSessionResumeFallsBackToAFreshAttempt(t *testing.T) {
	e, f, _, _ := harnessClock(t, map[string]runner.FakeResponse{
		"a": {LimitTimes: 1, Limit: resetIn(time.Hour), ResumeFails: true},
	})
	run, _ := e.Run(context.Background(), parse(t, agentWorkflow), "h")
	if run.State != store.StateSucceeded {
		t.Fatalf("state = %q (%s), want succeeded on the fresh attempt", run.State, run.Error)
	}
	calls := f.CallsFor("a")
	if len(calls) != 3 || calls[2].ResumeSession != "" {
		t.Errorf("calls = %d, last resumed %q; want 3 with the last one fresh", len(calls), calls[len(calls)-1].ResumeSession)
	}
}

func TestUsageLimitBeyondMaxWaitFails(t *testing.T) {
	e, f, st, c := harnessClock(t, map[string]runner.FakeResponse{
		"a": {LimitTimes: 9, Limit: &runner.UsageLimit{Kind: "seven_day", ResetAt: clockNow.Add(72 * time.Hour)}},
	})
	run, _ := e.Run(context.Background(), parse(t, agentWorkflow), "h")
	if run.State != store.StateFailed {
		t.Fatalf("state = %q, want failed: a three-day wait exceeds the default max_wait", run.State)
	}
	if f.CallCount("a") != 1 || len(c.slept) != 0 {
		t.Errorf("calls = %d, slept %v; want one call and no waiting", f.CallCount("a"), c.slept)
	}
	tree, _ := st.RunTree(run.ID)
	msg := tree.Steps[0].Items[0].Error
	if !strings.Contains(msg, "seven_day") || !strings.Contains(msg, "max_wait") {
		t.Errorf("error = %q, want it to name the limit and max_wait", msg)
	}
}

func TestUsageLimitMaxWaitIsConfigurable(t *testing.T) {
	e, _, _, _ := harnessClock(t, map[string]runner.FakeResponse{
		"a": {LimitTimes: 1, Limit: resetIn(72 * time.Hour)},
	})
	wf := parse(t, "name: w\nusage_limit:\n  max_wait: 100h\nsteps:\n  - id: a\n    agent:\n      prompt: do it\n")
	run, _ := e.Run(context.Background(), wf, "h")
	if run.State != store.StateSucceeded {
		t.Errorf("state = %q (%s), want succeeded with max_wait raised", run.State, run.Error)
	}
}

func TestUsageLimitActionFail(t *testing.T) {
	e, f, _, c := harnessClock(t, map[string]runner.FakeResponse{
		"a": {LimitTimes: 1, Limit: resetIn(time.Hour)},
	})
	wf := parse(t, "name: w\nusage_limit:\n  action: fail\nsteps:\n  - id: a\n    agent:\n      prompt: do it\n")
	run, _ := e.Run(context.Background(), wf, "h")
	if run.State != store.StateFailed {
		t.Errorf("state = %q, want failed", run.State)
	}
	if f.CallCount("a") != 1 || len(c.slept) != 0 {
		t.Errorf("calls = %d, slept %v; want one call and no waiting", f.CallCount("a"), c.slept)
	}
}

// With no reset time to go on, the engine probes again after a fixed delay.
func TestUsageLimitWithoutResetTimeProbes(t *testing.T) {
	e, _, _, c := harnessClock(t, map[string]runner.FakeResponse{
		"a": {LimitTimes: 1, Limit: &runner.UsageLimit{}},
	})
	run, _ := e.Run(context.Background(), parse(t, agentWorkflow), "h")
	if run.State != store.StateSucceeded {
		t.Fatalf("state = %q (%s)", run.State, run.Error)
	}
	if len(c.slept) == 0 || c.slept[0] != limitProbe {
		t.Errorf("slept %v, want one probe delay", c.slept)
	}
}

// A limit that never lifts must not hold a run forever.
func TestUsageLimitThatNeverLiftsGivesUp(t *testing.T) {
	e, f, _, _ := harnessClock(t, map[string]runner.FakeResponse{
		"a": {LimitTimes: 1000, Limit: resetIn(time.Minute)},
	})
	run, _ := e.Run(context.Background(), parse(t, agentWorkflow), "h")
	if run.State != store.StateFailed {
		t.Errorf("state = %q, want failed", run.State)
	}
	if f.CallCount("a") > maxLimitWaits+1 {
		t.Errorf("ran %d times, want at most %d", f.CallCount("a"), maxLimitWaits+1)
	}
}

// The limit is the account's. Once one item meets it, an agent step that
// starts afterwards waits for the reset instead of calling out to be refused.
func TestUsageLimitHoldsBackLaterAgentSteps(t *testing.T) {
	e, f, _, c := harnessClock(t, map[string]runner.FakeResponse{
		"a": {LimitTimes: 1, Limit: resetIn(time.Hour)},
	})
	wf := parse(t, `
name: w
steps:
  - id: a
    agent:
      prompt: first
  - id: b
    needs: [a]
    agent:
      prompt: second
  - id: c
    needs: [b]
    run: echo c
`)
	run, _ := e.Run(context.Background(), wf, "h")
	if run.State != store.StateSucceeded {
		t.Fatalf("state = %q (%s)", run.State, run.Error)
	}
	if f.CallCount("b") != 1 {
		t.Errorf("b ran %d times, want 1", f.CallCount("b"))
	}
	// One wait by a when it met the limit, and one by b at the gate. The
	// shell step c does not wait: a usage limit is no concern of its.
	if len(c.slept) != 2 {
		t.Errorf("slept %v, want two waits (a at the limit, b at the gate)", c.slept)
	}
}

func TestParkedItemIsRecordedAsWaiting(t *testing.T) {
	e, _, st, _ := harnessClock(t, map[string]runner.FakeResponse{
		"a": {LimitTimes: 1, Limit: resetIn(time.Hour)},
	})
	var seen store.State
	var note string
	e.opt.Clock = &hookClock{fakeClock: &fakeClock{}, onSleep: func() {
		runs, _ := st.ListRuns("w", 1)
		tree, _ := st.RunTree(runs[0].ID)
		seen, note = tree.Steps[0].Items[0].State, tree.Steps[0].Items[0].Error
	}}
	run, _ := e.Run(context.Background(), parse(t, agentWorkflow), "h")
	if seen != store.StateWaiting || !strings.Contains(note, "five_hour") {
		t.Errorf("while parked: state = %q, note = %q; want waiting with the reason", seen, note)
	}
	tree, _ := st.RunTree(run.ID)
	if it := tree.Steps[0].Items[0]; it.State != store.StateSucceeded || it.Error != "" {
		t.Errorf("afterwards: state = %q, error = %q; want succeeded with the note cleared", it.State, it.Error)
	}
}

// hookClock runs a callback during each sleep, so a test can look at the
// store while an item is parked.
type hookClock struct {
	*fakeClock
	onSleep func()
}

func (c *hookClock) Sleep(d time.Duration) {
	c.fakeClock.Sleep(d)
	c.onSleep()
}

// A limit met on one agent backend does not hold back another: they answer to
// different accounts.
func TestLimitGatesAreSeparatePerBackend(t *testing.T) {
	var g limitGates
	until := time.Date(2026, 3, 4, 14, 0, 0, 0, time.UTC)
	g.of("agent:opencode").raise(until)
	if got := g.of("agent").get(); !got.IsZero() {
		t.Errorf("a limit on opencode holds claude until %v", got)
	}
	if got := g.of("agent:opencode").get(); !got.Equal(until) {
		t.Errorf("opencode gate = %v, want %v", got, until)
	}
}
