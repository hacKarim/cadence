package engine

import (
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/hacKarim/cadence/internal/runner"
	"github.com/hacKarim/cadence/internal/spec"
	"github.com/hacKarim/cadence/internal/store"
)

const (
	// limitMargin is added to the reset the CLI reports, so the retry does
	// not land a moment before the window actually reopens.
	limitMargin = time.Minute
	// limitProbe is how long to wait when the CLI named no reset time.
	limitProbe = 30 * time.Minute
	// maxLimitWaits stops an item that keeps being refused from waiting
	// forever on a limit that never seems to lift.
	maxLimitWaits = 8
)

// limitGate is the run-wide record of a usage limit on one agent backend. A
// limit belongs to the account, not to the step that met it, so one item
// finding it holds back every other item of that backend until the reset.
type limitGate struct {
	mu    sync.Mutex
	until time.Time
}

func (g *limitGate) get() time.Time {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.until
}

func (g *limitGate) raise(t time.Time) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if t.After(g.until) {
		g.until = t
	}
}

// limitGates keeps one gate per agent backend. Backends answer to different
// accounts and providers, so a limit met on one says nothing about another.
type limitGates struct {
	mu sync.Mutex
	m  map[string]*limitGate
}

func (g *limitGates) reset() {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.m = map[string]*limitGate{}
}

func (g *limitGates) of(backend string) *limitGate {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.m == nil {
		g.m = map[string]*limitGate{}
	}
	if g.m[backend] == nil {
		g.m[backend] = &limitGate{}
	}
	return g.m[backend]
}

// limitDeadline decides when to try again after a usage limit. A non-empty
// reason means the run should not wait, and says why.
func (e *Engine) limitDeadline(l *runner.UsageLimit, waited time.Duration, waits int) (time.Time, string) {
	if e.limit.Action == spec.LimitFail {
		return time.Time{}, fmt.Sprintf("%s (usage_limit.action is fail, so the run did not wait)", l)
	}
	if waits >= maxLimitWaits {
		return time.Time{}, fmt.Sprintf("%s; gave up after waiting %d times", l, waits)
	}
	now := e.opt.Clock.Now()
	until := now.Add(limitProbe)
	if !l.ResetAt.IsZero() {
		until = l.ResetAt.Add(limitMargin)
		if until.Before(now) {
			// The reset is already behind us, so the limit should be gone.
			until = now.Add(limitMargin)
		}
	}
	if total := waited + until.Sub(now); total > e.limit.MaxWait {
		return time.Time{}, fmt.Sprintf(
			"%s; waiting would take %s, more than usage_limit.max_wait (%s)",
			l, total.Round(time.Minute), e.limit.MaxWait)
	}
	return until, ""
}

// park holds an item until the given instant. It gives up the item's
// execution slot for the duration, so shell steps are not queued behind agent
// items that are only waiting, and it records the wait where a reader of the
// run can see it.
func (e *Engine) park(ctx context.Context, stepID string, item *store.StepItem, until time.Time, why string) {
	prevState, prevErr := item.State, item.Error
	item.State = store.StateWaiting
	item.Error = fmt.Sprintf("%s; waiting until %s", why, until.Local().Format("Mon 15:04 MST"))
	_ = e.store.UpdateItem(item)
	e.logf("step %q item %d parked: %s", stepID, item.Index, item.Error)

	<-e.sem
	e.sleepUntil(ctx, until)
	e.sem <- struct{}{}

	item.State, item.Error = prevState, prevErr
	_ = e.store.UpdateItem(item)
}

// sleep waits for d, returning early if the run is cancelled.
func (e *Engine) sleep(ctx context.Context, d time.Duration) {
	if _, real := e.opt.Clock.(realClock); !real {
		e.opt.Clock.Sleep(d)
		return
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
	case <-ctx.Done():
	}
}

// sleepUntil waits for a wall-clock instant. It polls rather than setting one
// long timer: timers follow the monotonic clock, which stops while a laptop
// is asleep, so a five-hour timer set before the lid closed would fire hours
// after the limit had already reset.
func (e *Engine) sleepUntil(ctx context.Context, until time.Time) {
	if _, real := e.opt.Clock.(realClock); !real {
		e.opt.Clock.Sleep(until.Sub(e.opt.Clock.Now()))
		return
	}
	const step = 20 * time.Second
	for {
		left := until.Sub(time.Now().Round(0))
		if left <= 0 || ctx.Err() != nil {
			return
		}
		if left > step {
			left = step
		}
		e.sleep(ctx, left)
	}
}
