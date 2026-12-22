package schedule

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/hacKarim/cadence/internal/spec"
	"github.com/hacKarim/cadence/internal/store"
)

// Executor runs one workflow. The engine satisfies it; tests substitute a fake.
type Executor interface {
	Execute(ctx context.Context, wf *spec.Workflow, hash string) error
}

// Launcher applies a workflow's concurrency policy and then runs it. The lock
// lives in the database, so the policy holds across processes: a manual
// cadence run and the daemon cannot start the same workflow twice.
type Launcher struct {
	// Origin is recorded on the runs the launcher itself writes.
	Origin       string
	Store        *store.Store
	Exec         Executor
	PollInterval time.Duration
}

func (l *Launcher) poll() time.Duration {
	if l.PollInterval > 0 {
		return l.PollInterval
	}
	return time.Second
}

// Launch runs the workflow unless its concurrency policy says otherwise. It
// reports whether the workflow actually ran.
func (l *Launcher) Launch(ctx context.Context, wf *spec.Workflow, hash string) (bool, error) {
	switch wf.Concurrency {
	case spec.ConcurrencyAllow:
		return true, l.Exec.Execute(ctx, wf, hash)

	case spec.ConcurrencyQueue:
		for {
			ok, err := l.Store.AcquireWorkflowLock(wf.Name, 0)
			if err != nil {
				return false, err
			}
			if ok {
				defer l.Store.ReleaseWorkflowLock(wf.Name)
				return true, l.Exec.Execute(ctx, wf, hash)
			}
			select {
			case <-ctx.Done():
				return false, ctx.Err()
			case <-time.After(l.poll()):
			}
		}

	default: // skip
		ok, err := l.Store.AcquireWorkflowLock(wf.Name, 0)
		if err != nil {
			return false, err
		}
		if !ok {
			// A skip leaves a record. A scheduled run that silently did not
			// happen is the kind of thing nobody notices until it matters.
			return false, l.recordSkip(wf)
		}
		defer l.Store.ReleaseWorkflowLock(wf.Name)
		return true, l.Exec.Execute(ctx, wf, hash)
	}
}

func (l *Launcher) recordSkip(wf *spec.Workflow) error {
	now := time.Now()
	r := &store.Run{
		Workflow: wf.Name, State: store.StateSkipped, Trigger: "schedule", Origin: l.Origin, PID: os.Getpid(),
		StartedAt: now, EndedAt: &now,
		Error: "skipped: a previous run of this workflow was still going (concurrency: skip)",
	}
	return l.Store.CreateRun(r)
}

// Daemon watches a directory of workflow files and launches the ones that
// become due.
type Daemon struct {
	Dir      string
	Store    *store.Store
	Launcher *Launcher
	Now      func() time.Time
	Log      io.Writer
	// Resume continues a run that stopped while it waited for a usage limit.
	// It starts the continuation and returns; nil turns the feature off.
	Resume func(run store.Run) error
	// Resuming reports whether a continuation this scheduler started for a
	// run is still running. It may wait a long time for the workflow's lock
	// before it appears as a run, and must not be started twice meanwhile.
	Resuming func(runID int64) bool

	resumed   map[int64]time.Time
	lastSweep time.Time

	mu        sync.Mutex
	baselines map[string]time.Time
	inflight  map[string]bool
	wg        sync.WaitGroup
}

// Wait blocks until every launch this daemon started has finished. Production
// does not need it; tests do, because Tick returns as soon as the launches are
// under way.
func (d *Daemon) Wait() { d.wg.Wait() }

// claim marks a workflow as launching. It returns false when a previous
// launch is still in flight, so a slow workflow does not accumulate one
// goroutine per tick.
func (d *Daemon) claim(name string) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.inflight == nil {
		d.inflight = map[string]bool{}
	}
	if d.inflight[name] {
		return false
	}
	d.inflight[name] = true
	return true
}

func (d *Daemon) release(name string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	delete(d.inflight, name)
}

// Seed sets the instant a workflow is considered to have last run, used when
// the daemon starts and when tests drive it directly.
func (d *Daemon) Seed(workflow string, t time.Time) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.baselines == nil {
		d.baselines = map[string]time.Time{}
	}
	d.baselines[workflow] = t
}

func (d *Daemon) baseline(workflow string, fallback time.Time) time.Time {
	d.mu.Lock()
	defer d.mu.Unlock()
	if t, ok := d.baselines[workflow]; ok {
		return t
	}
	return fallback
}

func (d *Daemon) now() time.Time {
	if d.Now != nil {
		return d.Now()
	}
	return time.Now()
}

func (d *Daemon) logf(format string, args ...any) {
	if d.Log != nil {
		fmt.Fprintf(d.Log, format+"\n", args...)
	}
}

// Tick evaluates every workflow in the directory once and starts the ones
// that are due. Evaluation is sequential and cheap; the runs themselves go to
// their own goroutines, because a workflow with a twenty minute agent step
// must not stop every other schedule from even being looked at.
//
// A file that does not parse is reported but never stops the others: one bad
// edit should not silence every other schedule.
func (d *Daemon) Tick(ctx context.Context) error {
	// Runs whose process died are closed here too, not only when someone
	// looks at the list: a run that died waiting for a usage limit has to be
	// known as stopped before it can be continued.
	now := d.now()
	d.mu.Lock()
	sweep := now.Sub(d.lastSweep) >= 30*time.Second
	if sweep {
		d.lastSweep = now
	}
	d.mu.Unlock()
	if sweep {
		_, _ = d.Store.SweepInterrupted()
	}
	d.resumeParked(now)

	paths, err := workflowFiles(d.Dir)
	if err != nil {
		return err
	}
	var problems []string
	for _, p := range paths {
		if err := d.tickOne(ctx, p, now); err != nil {
			problems = append(problems, fmt.Sprintf("%s: %v", filepath.Base(p), err))
			d.logf("cadence: %s: %v", filepath.Base(p), err)
		}
	}
	if len(problems) > 0 {
		return fmt.Errorf("%s", strings.Join(problems, "; "))
	}
	return nil
}

func (d *Daemon) tickOne(ctx context.Context, path string, now time.Time) error {
	b, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	wf, err := spec.Parse(b)
	if err != nil {
		return err
	}
	if err := wf.Validate(); err != nil {
		return err
	}
	if wf.Schedule == "" {
		return nil
	}
	wf.SourcePath = path

	loc := time.Local
	if wf.Timezone != "" {
		if l, err := time.LoadLocation(wf.Timezone); err == nil {
			loc = l
		}
	}

	last := d.baseline(wf.Name, d.lastRunAt(wf.Name, now))
	fire, next, err := Due(wf.Schedule, loc, last, now, wf.Catchup)
	if err != nil {
		return err
	}
	d.Seed(wf.Name, next)
	if !fire {
		return nil
	}

	// A run of this workflow is waiting for a person. Starting another would
	// only pile up more of the same question, so the schedule waits too.
	// One that has waited past its approval_timeout is ended first.
	if expired, err := d.Store.ExpireBlocked(now); err == nil {
		for _, r := range expired {
			d.logf("cadence: run %d of %s waited for approval past its limit; ended as expired", r.ID, r.Workflow)
		}
	}
	if blocked, err := d.Store.BlockedRun(wf.Name); err == nil && blocked != nil {
		d.logf("cadence: %s is due, but run %d waits for your approval; not starting another (cadence approve %d, or cadence reject %d)",
			wf.Name, blocked.ID, blocked.ID, blocked.ID)
		return nil
	}

	if !d.claim(wf.Name) {
		d.logf("cadence: %s is still running, not starting another", wf.Name)
		return nil
	}
	sum := sha256.Sum256(b)
	hash := hex.EncodeToString(sum[:])
	d.logf("cadence: launching %s", wf.Name)
	d.wg.Add(1)
	go func() {
		defer d.wg.Done()
		defer d.release(wf.Name)
		if _, err := d.Launcher.Launch(ctx, wf, hash); err != nil {
			d.logf("cadence: %s: %v", wf.Name, err)
		}
	}()
	return nil
}

// parkedMaxAge is how long after its limit reset a stopped run is still
// continued on its own. Older than that, it is more likely forgotten than
// awaited, and resuming it is left to a person.
const parkedMaxAge = 7 * 24 * time.Hour

// resumeParked continues the runs that stopped while they waited for a usage
// limit: the process running them died, or the scheduler was stopped. Each is
// continued once its limit has reset, by a run that carries on the same agent
// sessions. Without this a wait only lasted as long as one process did.
func (d *Daemon) resumeParked(now time.Time) {
	if d.Resume == nil {
		return
	}
	parked, err := d.Store.ParkedRuns()
	if err != nil {
		return
	}
	d.mu.Lock()
	if d.resumed == nil {
		d.resumed = map[int64]time.Time{}
	}
	d.mu.Unlock()
	for _, p := range parked {
		if now.Before(p.Until) || now.Sub(p.Until) > parkedMaxAge {
			continue
		}
		if d.Resuming != nil && d.Resuming(p.ID) {
			_ = d.Store.TouchResumeClaim(p.ID, now)
			continue
		}
		d.mu.Lock()
		last, tried := d.resumed[p.ID]
		d.mu.Unlock()
		// One attempt is given time to appear as a run before another is made.
		if tried && (last.IsZero() || now.Sub(last) < 10*time.Minute) {
			continue
		}
		mark := func(t time.Time) {
			d.mu.Lock()
			d.resumed[p.ID] = t
			d.mu.Unlock()
		}
		b, err := os.ReadFile(p.WorkflowPath)
		if err != nil {
			d.logf("cadence: run %d of %s stopped while waiting for a usage limit, but its workflow file %q cannot be read; resume it by hand", p.ID, p.Workflow, p.WorkflowPath)
			mark(time.Time{}) // not again while this scheduler lives
			continue
		}
		sum := sha256.Sum256(b)
		if hex.EncodeToString(sum[:]) != p.WorkflowHash {
			d.logf("cadence: run %d of %s stopped while waiting for a usage limit, but its workflow changed since; not continuing it (cadence run --resume %d --force %s starts it over)",
				p.ID, p.Workflow, p.ID, p.WorkflowPath)
			mark(time.Time{})
			continue
		}
		// Taken in the database, not in this process: another scheduler may
		// be looking at the same run in the same second.
		if ok, err := d.Store.ClaimResume(p.ID, now, 10*time.Minute); err != nil || !ok {
			mark(now)
			continue
		}
		if err := d.Resume(p.Run); err != nil {
			d.logf("cadence: could not continue run %d of %s: %v", p.ID, p.Workflow, err)
			mark(now)
			continue
		}
		d.logf("cadence: the usage limit run %d of %s was waiting for has reset; continuing it", p.ID, p.Workflow)
		mark(now)
	}
}

// lastRunAt returns when this workflow last started, so a restarted daemon
// does not immediately re-fire a schedule that already ran.
func (d *Daemon) lastRunAt(name string, fallback time.Time) time.Time {
	runs, err := d.Store.ListRuns(name, 1)
	if err != nil || len(runs) == 0 {
		return fallback
	}
	return runs[0].StartedAt
}

// Run evaluates the directory on an interval until the context is cancelled.
func (d *Daemon) Run(ctx context.Context, interval time.Duration) error {
	if interval <= 0 {
		interval = time.Second
	}
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-t.C:
			_ = d.Tick(ctx)
		}
	}
}

func workflowFiles(dir string) ([]string, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		if ext := filepath.Ext(e.Name()); ext == ".yaml" || ext == ".yml" {
			out = append(out, filepath.Join(dir, e.Name()))
		}
	}
	sort.Strings(out)
	return out, nil
}
