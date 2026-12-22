package engine

import (
	"context"
	"fmt"
	"slices"
	"sort"
	"time"

	"github.com/hacKarim/cadence/internal/spec"
	"github.com/hacKarim/cadence/internal/store"
)

// resourcePoll is how often a step waiting for a resource looks again.
var resourcePoll = 2 * time.Second

// holdResources takes every resource a step names before one of its items
// runs, waiting for whoever holds them. Only one step at a time, across every
// workflow on the machine, holds a given name: that is what keeps two
// workflows from using the same GPU at once.
//
// Names are taken in sorted order, so two steps that want the same pair
// cannot each hold one and wait for the other. While it waits the item gives
// up its execution slot and reads as waiting, with the holder named.
func (e *Engine) holdResources(ctx context.Context, st *spec.Step, rs *runState, item *store.StepItem) error {
	if len(st.Resources) == 0 {
		return nil
	}
	// A name listed twice is taken once: the second take would wait for the first.
	var names []string
	for _, n := range st.Resources {
		if !slices.Contains(names, n) {
			names = append(names, n)
		}
	}
	sort.Strings(names)
	for i, name := range names {
		parked := false
		for {
			ok, holder, err := e.store.AcquireResource(name, rs.run.ID, st.ID)
			if err != nil {
				if parked {
					e.sem <- struct{}{} // take the slot back: the caller gives it up again
				}
				for _, held := range names[:i] {
					_ = e.store.ReleaseResource(held, rs.run.ID)
				}
				return fmt.Errorf("resource %q: %v", name, err)
			}
			if ok {
				break
			}
			if !parked {
				parked = true
				item.State = store.StateWaiting
				item.Error = fmt.Sprintf("waiting for %q, in use by run %d (step %s) since %s",
					name, holder.RunID, holder.StepID, holder.Since.Local().Format("15:04:05"))
				_ = e.store.UpdateItem(item)
				e.logf("step %q item %d: %s", st.ID, item.Index, item.Error)
				<-e.sem
			}
			e.sleep(ctx, resourcePoll)
			if ctx.Err() != nil {
				e.sem <- struct{}{}
				for _, held := range names[:i] {
					_ = e.store.ReleaseResource(held, rs.run.ID)
				}
				return fmt.Errorf("cancelled while waiting for %q", name)
			}
		}
		if parked {
			e.sem <- struct{}{}
			item.State, item.Error = store.StateRunning, ""
			_ = e.store.UpdateItem(item)
		}
	}
	return nil
}

// releaseResources gives back what a step's item held.
func (e *Engine) releaseResources(st *spec.Step, rs *runState) {
	for _, name := range st.Resources {
		if err := e.store.ReleaseResource(name, rs.run.ID); err != nil {
			e.logf("step %q: could not release %q: %v", st.ID, name, err)
		}
	}
}
