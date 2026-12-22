// Package engine drives a workflow run: it walks the dependency graph, builds
// an isolated jail for every step item, executes it through a runner, and
// records every state transition in the store.
package engine

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/hacKarim/cadence/internal/extract"
	"github.com/hacKarim/cadence/internal/graph"
	"github.com/hacKarim/cadence/internal/jail"
	"github.com/hacKarim/cadence/internal/runner"
	"github.com/hacKarim/cadence/internal/sandbox"
	"github.com/hacKarim/cadence/internal/spec"
	"github.com/hacKarim/cadence/internal/store"
	"github.com/hacKarim/cadence/internal/template"
)

// Options tunes one run.
type Options struct {
	MaxParallel int
	Force       bool
	ResumeFrom  int64
	RunRoot     string
	Trigger     string
	Origin      string // where the run is started from; see store.Origin*
	Clock       Clock
	Log         io.Writer
}

// Engine executes workflows. Runners are injected by kind ("shell", "agent")
// so the engine never knows whether a step is a model call or a command.
type Engine struct {
	store   *store.Store
	runners map[string]runner.Runner
	sb      sandbox.Sandbox
	opt     Options
	sem     chan struct{}
	limit   spec.UsageLimitSpec
	gates   limitGates
}

// New builds an engine.
func New(st *store.Store, runners map[string]runner.Runner, sb sandbox.Sandbox, opt Options) *Engine {
	if opt.MaxParallel <= 0 {
		opt.MaxParallel = 4
	}
	if opt.Trigger == "" {
		opt.Trigger = "manual"
	}
	if opt.Clock == nil {
		opt.Clock = realClock{}
	}
	return &Engine{store: st, runners: runners, sb: sb, opt: opt}
}

// Backend reports which sandbox backend this engine will confine steps with.
func (e *Engine) Backend() sandbox.Backend { return e.sb.Name() }

// logf reports something that went wrong but does not change the run's own
// outcome, such as a bookkeeping write for an already-terminal step.
func (e *Engine) logf(format string, args ...any) {
	if e.opt.Log != nil {
		fmt.Fprintf(e.opt.Log, "cadence: "+format+"\n", args...)
	}
}

// runState carries the mutable bookkeeping of one run. Ready steps execute
// concurrently, so every field here is guarded.
type runState struct {
	mu       sync.Mutex
	run      *store.Run
	views    map[string]template.StepView
	done     map[string]bool
	failed   map[string]bool
	stepRows map[string]*store.StepRun
	// inherited holds the items of steps that already succeeded in the run
	// being resumed. Those steps are not executed again.
	inherited map[string][]store.StepItem
	// blocked lists the steps that stopped for approval; held is the same
	// set, for telling them apart from the steps that failed.
	blocked []string
	held    map[string]bool
}

// scope snapshots the completed steps a template may read.
func (rs *runState) scope() template.Scope {
	rs.mu.Lock()
	defer rs.mu.Unlock()
	views := make(map[string]template.StepView, len(rs.views))
	for k, v := range rs.views {
		views[k] = v
	}
	return template.Scope{Steps: views}
}

func (rs *runState) setView(id string, v template.StepView) {
	rs.mu.Lock()
	defer rs.mu.Unlock()
	rs.views[id] = v
}

func (rs *runState) stepRow(id string) *store.StepRun {
	rs.mu.Lock()
	defer rs.mu.Unlock()
	return rs.stepRows[id]
}

func (rs *runState) setStepRow(id string, row *store.StepRun) {
	rs.mu.Lock()
	defer rs.mu.Unlock()
	rs.stepRows[id] = row
}

// Run executes the workflow and returns the recorded run.
func (e *Engine) Run(ctx context.Context, wf *spec.Workflow, wfHash string) (*store.Run, error) {
	if wf.RequireSandbox {
		if err := sandbox.Require(e.sb); err != nil {
			return nil, err
		}
	}

	inherited, err := e.inheritable(wfHash)
	if err != nil {
		return nil, err
	}

	runDir := filepath.Join(e.opt.RunRoot, wf.Name, time.Now().Format("20060102-150405.000"))
	if err := os.MkdirAll(runDir, 0o750); err != nil {
		return nil, fmt.Errorf("create run directory: %w", err)
	}

	run := &store.Run{
		Workflow: wf.Name, WorkflowHash: wfHash, State: store.StateRunning,
		Trigger: e.opt.Trigger, Origin: e.opt.Origin, PID: os.Getpid(), WorkflowPath: wf.SourcePath, RunDir: runDir, StartedAt: time.Now(),
	}
	if e.opt.ResumeFrom != 0 {
		from := e.opt.ResumeFrom
		run.ResumedFrom = &from
	}
	if err := e.store.CreateRun(run); err != nil {
		return nil, err
	}

	rs := &runState{
		run:       run,
		views:     map[string]template.StepView{},
		done:      map[string]bool{},
		failed:    map[string]bool{},
		stepRows:  map[string]*store.StepRun{},
		inherited: inherited,
		held:      map[string]bool{},
	}

	// One global semaphore bounds how many step items execute at once, across
	// every step that happens to be ready together.
	e.sem = make(chan struct{}, e.opt.MaxParallel)
	e.limit = wf.UsageLimit
	if e.limit.Action == "" {
		e.limit.Action = spec.LimitWait
	}
	if e.limit.MaxWait == 0 {
		e.limit.MaxWait = spec.DefaultLimitMaxWait
	}
	e.gates.reset()

	g := graph.New(wf.Steps)
	cancelled := false

	for {
		if ctx.Err() != nil {
			cancelled = true
			break
		}
		ready := g.Ready(rs.done, rs.failed)
		if len(ready) == 0 {
			break
		}
		type outcome struct {
			id    string
			state store.State
			err   error
		}
		results := make([]outcome, len(ready))
		var wg sync.WaitGroup
		for i, id := range ready {
			wg.Add(1)
			go func(i int, id string) {
				defer wg.Done()
				st, _ := wf.Step(id)
				state, err := e.runStep(ctx, wf, st, rs)
				results[i] = outcome{id: id, state: state, err: err}
			}(i, id)
		}
		wg.Wait()

		for _, o := range results {
			if o.err != nil {
				return e.finish(run, store.StateFailed, o.err.Error()), nil
			}
			rs.done[o.id] = true
			if o.state == store.StateBlocked {
				// Nothing after a step waiting for approval may run, which
				// is what a failure also means to the graph; but it is
				// remembered apart, because nothing went wrong.
				rs.blocked = append(rs.blocked, o.id)
				rs.held[o.id] = true
			}
			if !o.state.OK() {
				rs.failed[o.id] = true
			}
			if o.state == store.StateCancelled {
				cancelled = true
			}
		}
		if cancelled {
			break
		}
	}

	e.markUnreached(wf, rs, cancelled)

	switch {
	case cancelled || ctx.Err() != nil:
		return e.finish(run, store.StateCancelled, "run cancelled"), nil
	case len(rs.failed) > len(rs.held):
		// Something really failed. That is the news, even if another step
		// is also waiting for approval; resuming will reach the gate again.
		for id := range rs.held {
			delete(rs.failed, id)
		}
		return e.finish(run, store.StateFailed, e.failureSummary(rs)), nil
	case len(rs.blocked) > 0:
		sort.Strings(rs.blocked)
		// The run waits as long as its most impatient gate allows.
		var wait time.Duration
		for _, id := range rs.blocked {
			if st, ok := wf.Step(id); ok && st.ApprovalTimeout > 0 && (wait == 0 || st.ApprovalTimeout < wait) {
				wait = st.ApprovalTimeout
			}
		}
		until := ""
		if wait > 0 {
			deadline := time.Now().Add(wait)
			if err := e.store.SetApprovalDeadline(run.ID, deadline); err == nil {
				until = " until " + deadline.Local().Format("15:04")
			}
		}
		return e.finish(run, store.StateBlocked, fmt.Sprintf("waiting for your approval of %s%s; approve with: cadence approve %d",
			strings.Join(rs.blocked, ", "), until, run.ID)), nil
	case len(rs.failed) > 0:
		return e.finish(run, store.StateFailed, e.failureSummary(rs)), nil
	default:
		return e.finish(run, store.StateSucceeded, ""), nil
	}
}

// markUnreached records the steps that never became ready. A step blocked by a
// failure is skipped, which is a terminal state a reader can act on, rather
// than being left silently absent from the run.
func (e *Engine) markUnreached(wf *spec.Workflow, rs *runState, cancelled bool) {
	state := store.StateSkipped
	if cancelled {
		state = store.StateCancelled
	}
	// A step that only waits behind an approval has not been skipped: it
	// will run once the approval is given.
	onlyHeld := !cancelled && len(rs.blocked) > 0 && len(rs.failed) == len(rs.held)
	for i := range wf.Steps {
		id := wf.Steps[i].ID
		if rs.done[id] {
			continue
		}
		row := &store.StepRun{RunID: rs.run.ID, StepID: id, State: state}
		switch {
		case onlyHeld:
			row.State, row.Note = store.StatePending, "waits for the approval of "+strings.Join(rs.blocked, ", ")
		case state == store.StateSkipped:
			row.Note = "skipped: an earlier step failed"
		}
		if err := e.store.CreateStepRun(row); err != nil {
			e.logf("could not record skipped step %q: %v", id, err)
		}
	}
}

func (e *Engine) failureSummary(rs *runState) string {
	for id := range rs.failed {
		if row, ok := rs.stepRows[id]; ok && row.Error != "" {
			return fmt.Sprintf("step %q failed: %s", id, row.Error)
		}
		return fmt.Sprintf("step %q failed", id)
	}
	return "run failed"
}

func (e *Engine) finish(run *store.Run, state store.State, msg string) *store.Run {
	end := time.Now()
	run.State, run.EndedAt, run.Error = state, &end, msg
	_ = e.store.UpdateRun(run)
	return run
}

// inheritable loads the steps that already succeeded in the run being
// resumed. Resuming creates a NEW run that references those results, so the
// failed run stays on record exactly as it happened.
func (e *Engine) inheritable(wfHash string) (map[string][]store.StepItem, error) {
	if e.opt.ResumeFrom == 0 {
		return nil, nil
	}
	prior, err := e.store.GetRun(e.opt.ResumeFrom)
	if err != nil {
		return nil, fmt.Errorf("resume: run %d not found", e.opt.ResumeFrom)
	}
	if prior.WorkflowHash != wfHash {
		if !e.opt.Force {
			return nil, fmt.Errorf(
				"cannot resume run %d: the workflow file changed since it ran, so reusing its results would mix two definitions; re-run with --force to start over",
				prior.ID)
		}
		return nil, nil
	}
	if e.opt.Force {
		return nil, nil
	}
	tree, err := e.store.RunTree(prior.ID)
	if err != nil {
		return nil, err
	}
	out := map[string][]store.StepItem{}
	for _, s := range tree.Steps {
		if s.State == store.StateSucceeded || s.State == store.StateCached {
			out[s.StepID] = s.Items
		}
	}
	return out, nil
}

// inheritStep records a step whose results are carried over from the run being
// resumed, without executing anything.
func (e *Engine) inheritStep(rs *runState, st *spec.Step, items []store.StepItem) (store.State, error) {
	row, err := e.newStepRow(rs, st.ID, store.StateCached)
	if err != nil {
		return store.StateFailed, err
	}
	row.Note = fmt.Sprintf("inherited from run %d", e.opt.ResumeFrom)
	_ = e.store.UpdateStepRun(row)

	copies := make([]*store.StepItem, 0, len(items))
	for _, old := range items {
		now := time.Now()
		it := &store.StepItem{
			StepRunID: row.ID, Index: old.Index, State: store.StateCached,
			JailDir: old.JailDir, CacheKey: old.CacheKey, Result: old.Result,
			Excerpt: old.Excerpt, Outputs: old.Outputs,
			Harness: old.Harness, Model: old.Model,
			StartedAt: &now, EndedAt: &now,
		}
		_ = e.store.CreateItem(it)
		copies = append(copies, it)
	}
	rs.setView(st.ID, viewFor(copies))
	return store.StateCached, nil
}

// runStep executes one step: it gates on `if`, expands `for_each`, and runs
// every item in its own jail under the parallelism bounds.
func (e *Engine) runStep(ctx context.Context, wf *spec.Workflow, st *spec.Step, rs *runState) (store.State, error) {
	if items, ok := rs.inherited[st.ID]; ok {
		return e.inheritStep(rs, st, items)
	}

	sc := rs.scope()

	if st.If != "" {
		ok, evalErr := evalBool(st.If, sc)
		if evalErr != nil {
			row, err := e.newStepRow(rs, st.ID, store.StateRunning)
			if err != nil {
				return store.StateFailed, err
			}
			return e.finishStep(row, store.StateFailed, fmt.Sprintf("if: %v", evalErr)), nil
		}
		if !ok {
			row, err := e.newStepRow(rs, st.ID, store.StateSkipped)
			if err != nil {
				return store.StateFailed, err
			}
			row.Error = "skipped: the step's if condition was false"
			_ = e.store.UpdateStepRun(row)
			rs.setView(st.ID, template.StepView{})
			return store.StateSkipped, nil
		}
	}

	// The gate comes after `if`: a step that would not run asks nothing.
	if st.NeedsApproval {
		approved := false
		if e.opt.ResumeFrom != 0 {
			ok, err := e.store.Approved(e.opt.ResumeFrom, st.ID)
			if err != nil {
				return store.StateFailed, err
			}
			approved = ok
		}
		if !approved {
			row, err := e.newStepRow(rs, st.ID, store.StateBlocked)
			if err != nil {
				return store.StateFailed, err
			}
			row.Note = "needs your approval"
			if st.Approval != "" {
				row.Note += ": " + st.Approval
			}
			_ = e.store.UpdateStepRun(row)
			e.logf("step %q needs approval; the run stops here", st.ID)
			return store.StateBlocked, nil
		}
	}

	row, err := e.newStepRow(rs, st.ID, store.StateRunning)
	if err != nil {
		return store.StateFailed, err
	}

	items, err := e.expand(st, sc)
	if err != nil {
		return e.finishStep(row, store.StateFailed, err.Error()), nil
	}

	results := make([]*store.StepItem, len(items))
	var stop atomic.Bool
	var wg sync.WaitGroup
	perStep := make(chan struct{}, perStepBound(st, e.opt.MaxParallel))

	for i, input := range items {
		// Cancellation and fail-fast both stop the spawn loop, but they are
		// not the same outcome. Recording a cancelled step as succeeded would
		// let --resume inherit it and skip the work for good.
		if ctx.Err() != nil {
			results[i] = e.recordItem(rs, st, i, store.StateCancelled, "cancelled before it started")
			continue
		}
		if stop.Load() {
			results[i] = e.recordSkippedItem(rs, st, i, "not started: an earlier item failed")
			continue
		}
		wg.Add(1)
		go func(i int, input any) {
			defer wg.Done()

			itemScope := sc
			itemScope.Item = input
			if st.WhenItem != "" {
				keep, err := evalBool(st.WhenItem, itemScope)
				if err != nil {
					results[i] = e.recordFailedItem(rs, st, i, fmt.Sprintf("when_item: %v", err))
					return
				}
				if !keep {
					results[i] = e.recordSkippedItem(rs, st, i, "skipped: when_item was false")
					return
				}
			}

			perStep <- struct{}{}
			defer func() { <-perStep }()
			e.sem <- struct{}{}
			defer func() { <-e.sem }()

			if ctx.Err() != nil {
				results[i] = e.recordItem(rs, st, i, store.StateCancelled, "cancelled before it started")
				return
			}
			if stop.Load() {
				results[i] = e.recordSkippedItem(rs, st, i, "not started: an earlier item failed")
				return
			}

			it, err := e.runItem(ctx, st, rs, itemScope, i, input)
			if err != nil {
				results[i] = e.recordFailedItem(rs, st, i, err.Error())
				return
			}
			results[i] = it
			if it.State == store.StateFailed && st.OnItemFailure == spec.ItemFailureFailFast {
				stop.Store(true)
			}
		}(i, input)
	}
	wg.Wait()

	state, msg := aggregate(results)
	e.finishStep(row, state, msg)
	rs.setView(st.ID, viewFor(results))
	return state, nil
}

// AgentHarness names the default agent backend; shell steps are "shell".
const AgentHarness = spec.BackendClaude

func harnessFor(st *spec.Step) string {
	if st.IsAgent() {
		return st.AgentBackend()
	}
	return "shell"
}

// runnerKind is the key a step's runner is registered under: "shell",
// "agent" for the default backend, "agent:<backend>" for any other.
func runnerKind(st *spec.Step) string {
	switch b := st.AgentBackend(); b {
	case "":
		return "shell"
	case spec.BackendClaude:
		return "agent"
	default:
		return "agent:" + b
	}
}

func perStepBound(st *spec.Step, global int) int {
	if st.MaxParallel > 0 {
		return st.MaxParallel
	}
	return global
}

// newStepRow records a step. A failure here is fatal to the step: the store
// is the run's only record, and a step whose row does not exist would report a
// state nobody can see.
func (e *Engine) newStepRow(rs *runState, stepID string, state store.State) (*store.StepRun, error) {
	start := time.Now()
	row := &store.StepRun{RunID: rs.run.ID, StepID: stepID, State: state, StartedAt: &start}
	if err := e.store.CreateStepRun(row); err != nil {
		return nil, fmt.Errorf("record step %q: %w", stepID, err)
	}
	rs.setStepRow(stepID, row)
	return row, nil
}

func (e *Engine) recordItem(rs *runState, st *spec.Step, index int, state store.State, msg string) *store.StepItem {
	now := time.Now()
	it := &store.StepItem{
		StepRunID: rs.stepRow(st.ID).ID, Index: index, State: state,
		Error: msg, StartedAt: &now, EndedAt: &now,
	}
	if err := e.store.CreateItem(it); err != nil {
		// The item is still returned so aggregation sees the outcome, but it
		// is downgraded to a failure: nothing about it was recorded.
		it.State, it.Error = store.StateFailed, fmt.Sprintf("could not record item %d: %v", index, err)
	}
	return it
}

func (e *Engine) recordSkippedItem(rs *runState, st *spec.Step, index int, msg string) *store.StepItem {
	return e.recordItem(rs, st, index, store.StateSkipped, msg)
}

func (e *Engine) recordFailedItem(rs *runState, st *spec.Step, index int, msg string) *store.StepItem {
	return e.recordItem(rs, st, index, store.StateFailed, msg)
}

// aggregate reduces item states to the step's state. A step is only
// successful when nothing inside it failed or was cancelled.
func aggregate(items []*store.StepItem) (store.State, string) {
	var firstErr string
	failed, cancelled := 0, 0
	for _, it := range items {
		if it == nil {
			continue
		}
		switch it.State {
		case store.StateFailed:
			failed++
			if firstErr == "" {
				firstErr = it.Error
			}
		case store.StateCancelled:
			cancelled++
		}
	}
	switch {
	case cancelled > 0:
		return store.StateCancelled, "cancelled"
	case failed > 0:
		return store.StateFailed, fmt.Sprintf("%d of %d items failed: %s", failed, len(items), firstErr)
	default:
		return store.StateSucceeded, ""
	}
}

// viewFor builds what downstream steps may read about a finished step. Only
// items that actually produced a result appear in Items, so a for_each over
// them does not have to filter out skipped ones.
func viewFor(items []*store.StepItem) template.StepView {
	v := template.StepView{}
	for _, it := range items {
		if it == nil || !it.State.OK() || it.State == store.StateSkipped {
			continue
		}
		v.Items = append(v.Items, template.ItemView{
			Index: it.Index, Result: it.Result, Outputs: it.Outputs,
		})
	}
	if len(v.Items) == 1 {
		v.Result = v.Items[0].Result
		v.Outputs = v.Items[0].Outputs
	}
	for _, it := range items {
		if it != nil && it.JailDir != "" {
			v.Dir = it.JailDir
			break
		}
	}
	return v
}

func (e *Engine) finishStep(row *store.StepRun, state store.State, msg string) store.State {
	end := time.Now()
	row.State, row.EndedAt, row.Error = state, &end, msg
	_ = e.store.UpdateStepRun(row)
	return state
}

// runItem executes a single step item inside its own jail: stage, consult the
// cache, run with retries, then extract.
func (e *Engine) runItem(ctx context.Context, st *spec.Step, rs *runState, sc template.Scope, index int, input any) (*store.StepItem, error) {
	// An item that was waiting for a usage limit when the run being resumed
	// stopped goes back into the folder it was working in and continues its
	// agent session there: the session belongs to that folder, and what the
	// agent had already written is in it.
	runDir, session := rs.run.RunDir, ""
	// --force asks for the work to be done again, so nothing is continued.
	if e.opt.ResumeFrom != 0 && !e.opt.Force && st.IsAgent() {
		if p, err := e.store.ParkedItem(e.opt.ResumeFrom, st.ID, index); err == nil && p != nil && p.Session != "" {
			// JailDir is <run dir>/<step>/<index>/work/out.
			if prior := filepath.Dir(filepath.Dir(filepath.Dir(filepath.Dir(p.JailDir)))); prior != "." && prior != "/" {
				if _, err := os.Stat(filepath.Join(prior, st.ID, strconv.Itoa(index), "work")); err == nil {
					runDir, session = prior, p.Session
					e.logf("step %q item %d: continuing the session it had when run %d stopped", st.ID, index, e.opt.ResumeFrom)
				}
			}
		}
	}
	j, err := jail.Create(runDir, st.ID, index)
	if err != nil {
		return nil, err
	}
	if st.NoSandbox && index == 0 {
		e.logf("step %q runs without the sandbox, as its workflow asks", st.ID)
	}
	start := time.Now()
	item := &store.StepItem{
		StepRunID: rs.stepRow(st.ID).ID, Index: index, State: store.StateRunning,
		JailDir: j.Out, StartedAt: &start,
		// Recorded before the item runs, not after: a reader watching a step
		// at work needs to know it is an agent to follow what it is doing.
		Harness: harnessFor(st),
	}
	if err := e.store.CreateItem(item); err != nil {
		return nil, err
	}

	fail := func(msg string) (*store.StepItem, error) {
		end := time.Now()
		item.State, item.Error, item.EndedAt = store.StateFailed, msg, &end
		_ = e.store.UpdateItem(item)
		return item, nil
	}

	// A folder being continued was staged by the run that began it, and its
	// staged files are read-only: staging again would fail on them.
	if session == "" {
		if err := j.Stage(*st, sc); err != nil {
			return fail(err.Error())
		}
	}
	env, err := j.Env(*st, sc, os.Environ())
	if err != nil {
		return fail(err.Error())
	}
	// A step may need to know which run it belongs to, to keep its own
	// records straight across runs.
	env = append(env, fmt.Sprintf("CADENCE_RUN_ID=%d", rs.run.ID), "CADENCE_WORKFLOW="+rs.run.Workflow)

	req := runner.Request{Step: *st, Jail: j, Env: env, Timeout: st.Timeout, ResumeSession: session}
	kind := runnerKind(st)
	rendered := ""
	if st.IsAgent() {
		if req.Prompt, err = template.Render(st.Agent.Prompt, sc); err != nil {
			return fail(fmt.Sprintf("render prompt: %v", err))
		}
		rendered = req.Prompt
	} else {
		if req.Script, err = template.Render(st.Run, sc); err != nil {
			return fail(fmt.Sprintf("render command: %v", err))
		}
		rendered = req.Script
	}

	item.Harness = harnessFor(st)
	rn, ok := e.runners[kind]
	if !ok {
		return fail(fmt.Sprintf("no runner for %q steps: this build of cadence cannot run that agent backend", kind))
	}

	digest, err := stagedDigest(j.Work)
	if err != nil {
		return fail(fmt.Sprintf("hash staged inputs: %v", err))
	}
	// Environment values derived from the current item are part of what this
	// item was given, so they belong in the key. Static values do not: they
	// are where secrets live, and rotating one must not invalidate the cache.
	renderedEnv, err := j.RenderedEnv(*st, sc)
	if err != nil {
		return fail(fmt.Sprintf("render env: %v", err))
	}
	digest = mixEnv(digest, renderedEnv)
	item.CacheKey = store.CacheKey(*st, rendered, digest, rs.run.WorkflowHash, st.Cache, e.opt.Clock.Now())

	if item.CacheKey != "" && !e.opt.Force {
		if entry, hit, err := e.store.LookupCache(item.CacheKey); err == nil && hit {
			if err := store.RestoreCache(entry, j); err != nil {
				return fail(fmt.Sprintf("restore cached artifacts: %v", err))
			}
			end := time.Now()
			item.State, item.Result, item.Outputs, item.EndedAt = store.StateCached, entry.Result, entry.Outputs, &end
			item.Excerpt = excerpt(entry.Result)
			_ = e.store.UpdateItem(item)
			return item, nil
		}
	}

	// What the working directory holds is noted before and after, so a reader
	// can see what the step created, changed and removed. It is a record for
	// people: failing to write it does not fail the step.
	if err := e.holdResources(ctx, st, rs, item); err != nil {
		return fail(err.Error())
	}
	staged, _ := j.RecordStaged()
	res, runErr := e.attempt(ctx, rn, req, st, item)
	_ = j.RecordChanges(staged)
	e.releaseResources(st, rs)
	if runErr != nil {
		return fail(runErr.Error())
	}

	end := time.Now()
	item.EndedAt = &end
	item.ExitCode = res.ExitCode
	item.InputTokens, item.OutputTokens, item.CostUSD = res.InputTokens, res.OutputTokens, res.CostUSD
	item.CacheReadTokens, item.CacheWriteTokens = res.CacheReadTokens, res.CacheWriteTokens
	item.Turns, item.Model = res.Turns, res.Model
	item.Excerpt = excerpt(res.Stdout)

	if ctx.Err() != nil {
		item.State, item.Error = store.StateCancelled, "cancelled"
		_ = e.store.UpdateItem(item)
		return item, nil
	}
	if res.TimedOut {
		item.State, item.Error = store.StateFailed, fmt.Sprintf("timed out after %s", st.Timeout)
		_ = e.store.UpdateItem(item)
		return item, nil
	}
	if res.ExitCode != 0 {
		item.State = store.StateFailed
		item.Error = fmt.Sprintf("exit status %d: %s", res.ExitCode, excerpt(res.Stderr))
		_ = e.store.UpdateItem(item)
		return item, nil
	}

	var ex *spec.Extract
	if st.Agent != nil {
		ex = st.Agent.Extract
	}
	// Extraction runs once, outside the retry loop: the same output would
	// fail to parse every time, so retrying only spends another model call.
	primary, err := extract.Primary(res.Stdout, ex)
	if err != nil {
		return fail(err.Error())
	}
	item.Result = primary

	outs := map[string]any{}
	src := extract.Sources{Stdout: res.Stdout, Result: primary, Dir: j.Out}
	for name, o := range st.Outputs {
		v, err := extract.Output(o, src)
		if err != nil {
			return fail(fmt.Sprintf("output %q: %v", name, err))
		}
		outs[name] = v
	}
	item.Outputs = outs
	item.State = store.StateSucceeded
	_ = e.store.UpdateItem(item)

	if item.CacheKey != "" {
		_ = e.store.SaveCache(item.CacheKey, st.ID, j, outs, primary)
	}
	return item, nil
}

// attempt runs the request, retrying execution failures with backoff. Retries
// are per item: a step fanning out over forty candidates gives each of them
// its own budget.
//
// A usage limit is not a failure and does not spend a retry. The item is
// parked until the limit resets and then continues the same agent session.
func (e *Engine) attempt(ctx context.Context, rn runner.Runner, req runner.Request, st *spec.Step, item *store.StepItem) (*runner.Result, error) {
	attempts := st.Retries + 1
	if attempts < 1 {
		attempts = 1
	}
	var base, max time.Duration
	var factor float64
	if st.Backoff != nil {
		base, factor, max = st.Backoff.Base, st.Backoff.Factor, st.Backoff.Max
	}

	var res *runner.Result
	var lastErr error
	var waited time.Duration
	limitWaits := 0
	var parkedUntil time.Time
	for n := 0; n < attempts; {
		item.Attempt = n
		if st.IsAgent() {
			// Another item may already have found the limit. Starting this one
			// only to be refused would spend a call to learn nothing.
			// An instant this item has already waited for is not waited for
			// twice.
			if until := e.gates.of(runnerKind(st)).get(); until.After(e.opt.Clock.Now()) && until.After(parkedUntil) {
				_ = e.store.MarkParked(item.ID, req.ResumeSession, until)
				e.park(ctx, st.ID, item, until, "usage limit reached by another step")
				if ctx.Err() == nil {
					_ = e.store.ClearParked(item.ID)
				}
				parkedUntil = until
			}
			if ctx.Err() != nil {
				break
			}
		}
		res, lastErr = rn.Run(ctx, req)
		if lastErr == nil && res != nil && res.ExitCode == 0 && !res.TimedOut {
			return res, nil
		}
		if ctx.Err() != nil {
			break
		}
		if res != nil && res.Limit != nil {
			until, why := e.limitDeadline(res.Limit, waited, limitWaits)
			if why != "" {
				res.Stderr = why
				return res, nil
			}
			waited += until.Sub(e.opt.Clock.Now())
			limitWaits++
			e.gates.of(runnerKind(st)).raise(until)
			// Written down before the wait, with the session to continue: if
			// this process does not live to see the reset, the run can still
			// be picked up where it stopped.
			_ = e.store.MarkParked(item.ID, res.SessionID, until)
			e.park(ctx, st.ID, item, until, res.Limit.String())
			if ctx.Err() == nil {
				_ = e.store.ClearParked(item.ID)
			}
			parkedUntil = until
			if ctx.Err() != nil {
				break
			}
			req.ResumeSession = res.SessionID
			continue
		}
		if req.ResumeSession != "" {
			// Continuing the interrupted session did not work, which says
			// nothing about the step itself. Start it afresh, for free.
			e.logf("step %q item %d: could not continue its session, starting again", st.ID, item.Index)
			req.ResumeSession = ""
			continue
		}
		if n < attempts-1 {
			e.sleep(ctx, backoffFor(base, factor, max, n))
		}
		n++
	}
	if res == nil {
		if lastErr == nil {
			lastErr = fmt.Errorf("runner returned no result")
		}
		return nil, lastErr
	}
	return res, nil
}

// stagedDigest hashes the staged input tree so the cache key changes whenever
// what the step was given changes.
func stagedDigest(dir string) (string, error) {
	h := sha256.New()
	err := filepath.Walk(dir, func(p string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		if info.IsDir() || !info.Mode().IsRegular() {
			return nil
		}
		rel, err := filepath.Rel(dir, p)
		if err != nil {
			return err
		}
		fmt.Fprintf(h, "%s\x00", rel)
		f, err := os.Open(p)
		if err != nil {
			return err
		}
		defer f.Close()
		_, err = io.Copy(h, f)
		return err
	})
	if err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// mixEnv folds templated environment values into the staged digest in a
// stable order.
func mixEnv(digest string, env map[string]string) string {
	if len(env) == 0 {
		return digest
	}
	keys := make([]string, 0, len(env))
	for k := range env {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	h := sha256.New()
	fmt.Fprint(h, digest)
	for _, k := range keys {
		fmt.Fprintf(h, "\x00%s=%s", k, env[k])
	}
	return hex.EncodeToString(h.Sum(nil))
}

const excerptBytes = 4096

func excerpt(s string) string {
	if len(s) <= excerptBytes {
		return s
	}
	return s[:excerptBytes] + "\n... truncated ..."
}
