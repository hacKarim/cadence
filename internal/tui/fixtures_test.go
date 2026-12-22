package tui

import (
	"time"

	"github.com/hacKarim/cadence/internal/store"
)

func tree() *store.RunTree {
	now := time.Now()
	return &store.RunTree{
		Run: store.Run{ID: 7, Workflow: "research-funnel", State: store.StateRunning, StartedAt: now},
		Steps: []store.StepRun{
			{StepID: "screen", State: store.StateSucceeded, Items: []store.StepItem{
				{Index: 0, State: store.StateSucceeded},
			}},
			{StepID: "analyse", State: store.StateRunning, Items: fanItems(38, 4)},
			{StepID: "challenge", State: store.StatePending},
			{StepID: "publish", State: store.StateSkipped},
		},
	}
}

func fanItems(total, done int) []store.StepItem {
	out := make([]store.StepItem, total)
	for i := range out {
		out[i] = store.StepItem{Index: i, State: store.StatePending, CostUSD: 0.01}
		if i < done {
			out[i].State = store.StateSucceeded
		}
	}
	return out
}
