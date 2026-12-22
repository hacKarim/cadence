package tui

import (
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/hacKarim/cadence/internal/schedule"
	"github.com/hacKarim/cadence/internal/spec"
	"github.com/hacKarim/cadence/internal/store"
)

// Filter narrows the runs list by outcome.
type Filter int

// The filters, in the order the f key cycles them.
const (
	FilterAll Filter = iota
	FilterFailed
	FilterOK
	FilterActive
	filterCount
)

func (f Filter) String() string {
	return [...]string{"all", "failed", "ok", "active"}[f]
}

func (f Filter) keeps(s store.State) bool {
	switch f {
	case FilterFailed:
		return s == store.StateFailed || s == store.StateCancelled
	case FilterOK:
		return s == store.StateSucceeded
	case FilterActive:
		// A run waiting for approval is not finished business.
		return !s.Terminal() || s == store.StateBlocked
	}
	return true
}

// Group decides how the runs list is sectioned.
type Group int

// The groupings, in the order the o key cycles them.
const (
	GroupDay Group = iota // the default: a run is first of all something that happened on a day
	GroupWorkflow
	GroupHarness
	GroupState
	GroupTrigger
	GroupOrigin
	GroupNone
	groupCount
)

func (g Group) String() string {
	return [...]string{"day", "workflow", "harness", "state", "trigger", "origin", "none"}[g]
}

// Row is one line of the runs sidebar: a section header or a run.
type Row struct {
	Header string     // set on a section header
	Detail string     // the header's summary, such as "9 runs · 89% ok"
	Run    *store.Run // set on a run row
}

// HarnessOf names what executed a run: the agent backends its steps used, or
// "shell" when it had no agent step at all.
func HarnessOf(sum store.RunSummary) string {
	var agents []string
	for _, h := range sum.Harnesses {
		if h != "shell" && h != "" {
			agents = append(agents, h)
		}
	}
	if len(agents) == 0 {
		if sum.Items == 0 {
			return "none"
		}
		return "shell"
	}
	return strings.Join(agents, "+")
}

func groupKey(g Group, r store.Run, sum store.RunSummary, now time.Time) string {
	switch g {
	case GroupWorkflow:
		return r.Workflow
	case GroupHarness:
		return HarnessOf(sum)
	case GroupState:
		return string(r.State)
	case GroupTrigger:
		return r.Trigger
	case GroupOrigin:
		return originLabel(r)
	case GroupDay:
		return dayLabel(r.StartedAt, now)
	}
	return ""
}

// BuildRows turns the run history into the sidebar's rows: filtered, searched
// and sectioned. Runs arrive newest first and keep that order within a
// section; sections are ordered by their newest run.
func BuildRows(runs []store.Run, sums map[int64]store.RunSummary, f Filter, g Group, search string, now time.Time) []Row {
	search = strings.ToLower(strings.TrimSpace(search))
	var kept []int
	for i, r := range runs {
		if !f.keeps(r.State) {
			continue
		}
		if search != "" && !strings.Contains(strings.ToLower(r.Workflow), search) {
			continue
		}
		kept = append(kept, i)
	}
	if g == GroupNone {
		rows := make([]Row, 0, len(kept))
		for _, i := range kept {
			rows = append(rows, Row{Run: &runs[i]})
		}
		return rows
	}

	var order []string
	members := map[string][]int{}
	for _, i := range kept {
		k := groupKey(g, runs[i], sums[runs[i].ID], now)
		if _, seen := members[k]; !seen {
			order = append(order, k)
		}
		members[k] = append(members[k], i)
	}
	var rows []Row
	for _, k := range order {
		ok, done := 0, 0
		for _, i := range members[k] {
			if runs[i].State.Terminal() {
				done++
				if runs[i].State == store.StateSucceeded {
					ok++
				}
			}
		}
		detail := plural(len(members[k]), "run")
		if done > 0 && g != GroupState {
			detail += " · " + percent(ok, done) + " ok"
		}
		rows = append(rows, Row{Header: k, Detail: detail})
		for _, i := range members[k] {
			rows = append(rows, Row{Run: &runs[i]})
		}
	}
	return rows
}

// Totals is the whole history added up, for the header.
type Totals struct {
	Runs, OK, Failed, Active, Waiting int
	Needs                             int // runs waiting for approval
	Cost                              float64
	Tokens                            int
}

// WithNotes counts a run that stopped while parked on a usage limit, and that
// the scheduler will continue, as waiting and not as failed.
func (t Totals) WithNotes(runs []store.Run, notes map[int64]store.RunNote) Totals {
	for _, r := range runs {
		if notes[r.ID].ContinuesAt != nil && (r.State == store.StateFailed || r.State == store.StateCancelled) {
			t.Failed--
			t.Waiting++
		}
	}
	return t
}

// Sum adds up the run history.
func Sum(runs []store.Run, sums map[int64]store.RunSummary) Totals {
	var t Totals
	for _, r := range runs {
		t.Runs++
		s := sums[r.ID]
		switch {
		case r.State == store.StateSucceeded:
			t.OK++
		case r.State == store.StateFailed || r.State == store.StateCancelled:
			t.Failed++
		case r.State == store.StateBlocked:
			t.Needs++
		case !r.State.Terminal():
			if s.Waiting > 0 {
				t.Waiting++
			} else {
				t.Active++
			}
		}
		t.Cost += s.CostUSD
		t.Tokens += s.TotalTokens()
	}
	return t
}

// Definition is a workflow file as the interface needs it.
type Definition struct {
	Name, Path, Description string
	Schedule, Timezone      string
	Concurrency             string
	LimitAction             string
	LimitMaxWait            time.Duration
	Steps                   []DefinitionStep
	Err                     string // why the file could not be used
}

// DefinitionStep is one step of a workflow file.
type DefinitionStep struct {
	ID, Kind  string
	Needs     []string
	FanOut    bool
	NoSandbox bool     // the step runs without the OS sandbox
	Cwd       string   // where such a step runs, when not its own folder
	Workdir   string   // the project directory copied into the step's folder
	Allow     []string // paths outside its folder the step may read and write
}

// LoadDefinitions reads the workflow files in a directory. A file that does
// not parse is still listed, with the reason, so a broken schedule is seen
// rather than silently absent.
func LoadDefinitions(dir string) []Definition {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	var out []Definition
	for _, e := range entries {
		ext := filepath.Ext(e.Name())
		if e.IsDir() || (ext != ".yaml" && ext != ".yml") {
			continue
		}
		path := filepath.Join(dir, e.Name())
		d := Definition{Name: strings.TrimSuffix(e.Name(), ext), Path: path}
		b, err := os.ReadFile(path)
		if err != nil {
			d.Err = err.Error()
			out = append(out, d)
			continue
		}
		wf, err := spec.Parse(b)
		if err == nil {
			err = wf.Validate()
		}
		if err != nil {
			d.Err = firstLine(err.Error())
			out = append(out, d)
			continue
		}
		d.Name, d.Description = wf.Name, wf.Description
		d.Schedule, d.Timezone = wf.Schedule, wf.Timezone
		d.Concurrency = string(wf.Concurrency)
		d.LimitAction, d.LimitMaxWait = string(wf.UsageLimit.Action), wf.UsageLimit.MaxWait
		for _, s := range wf.Steps {
			kind := "shell"
			if s.IsAgent() {
				kind = "claude"
			}
			d.Steps = append(d.Steps, DefinitionStep{ID: s.ID, Kind: kind, Needs: s.Needs, FanOut: s.ForEach != "", Workdir: s.Workdir, Allow: s.Allow, NoSandbox: s.NoSandbox, Cwd: s.Cwd})
		}
		out = append(out, d)
	}
	return out
}

func firstLine(s string) string {
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		return s[:i]
	}
	return s
}

// Workflow is one workflow as the Workflows tab shows it: its definition, if
// it has a file, and what its history says about it.
type Workflow struct {
	Definition
	Defined bool      // it has a file in the workflows directory
	Next    time.Time // the next scheduled start, zero when there is none

	Runs, OK, Failed, Active int
	AvgTook                  time.Duration
	Cost                     float64
	Tokens                   int
	Recent                   []store.State // oldest first
	History                  []store.Run   // newest first
	LastError                string
}

// maxSpark is how many past runs a workflow's history strip can show.
const maxSpark = 60

// BuildWorkflows joins the workflow files with the run history. A workflow
// with runs but no file is still listed: it ran, so its history matters.
// Scheduled workflows come first, soonest next run on top.
func BuildWorkflows(defs []Definition, runs []store.Run, sums map[int64]store.RunSummary, notes map[int64]store.RunNote, now time.Time) []Workflow {
	byName := map[string]*Workflow{}
	var order []string
	for _, d := range defs {
		w := &Workflow{Definition: d, Defined: true}
		if d.Schedule != "" && d.Err == "" {
			loc := time.Local
			if d.Timezone != "" {
				if l, err := time.LoadLocation(d.Timezone); err == nil {
					loc = l
				}
			}
			if next, err := schedule.Next(d.Schedule, loc, now); err == nil {
				w.Next = next
			}
		}
		byName[d.Name] = w
		order = append(order, d.Name)
	}
	var took time.Duration
	finished := map[string]int{}
	tookBy := map[string]time.Duration{}
	for _, r := range runs { // newest first
		w, ok := byName[r.Workflow]
		if !ok {
			w = &Workflow{Definition: Definition{Name: r.Workflow}}
			byName[r.Workflow] = w
			order = append(order, r.Workflow)
		}
		if r.State == store.StateSkipped {
			continue // a skipped trigger is not a run of the workflow
		}
		// A run that stopped while parked on a usage limit, and that the
		// scheduler will continue, is waiting: it did not fail.
		if notes[r.ID].ContinuesAt != nil {
			r.State, r.Error = store.StateWaiting, ""
		}
		w.Runs++
		w.History = append(w.History, r)
		switch {
		case r.State == store.StateSucceeded:
			w.OK++
		case r.State == store.StateFailed || r.State == store.StateCancelled:
			w.Failed++
			if w.LastError == "" {
				w.LastError = r.Error
			}
		case !r.State.Terminal():
			w.Active++
		}
		if r.EndedAt != nil {
			took = r.EndedAt.Sub(r.StartedAt)
			tookBy[r.Workflow] += took
			finished[r.Workflow]++
		}
		s := sums[r.ID]
		w.Cost += s.CostUSD
		w.Tokens += s.TotalTokens()
		if len(w.Recent) < maxSpark {
			w.Recent = append(w.Recent, r.State)
		}
	}
	out := make([]Workflow, 0, len(order))
	for _, name := range order {
		w := byName[name]
		if n := finished[name]; n > 0 {
			w.AvgTook = tookBy[name] / time.Duration(n)
		}
		for i, j := 0, len(w.Recent)-1; i < j; i, j = i+1, j-1 {
			w.Recent[i], w.Recent[j] = w.Recent[j], w.Recent[i]
		}
		out = append(out, *w)
	}
	sort.SliceStable(out, func(i, j int) bool {
		a, b := out[i], out[j]
		switch {
		case a.Next.IsZero() != b.Next.IsZero():
			return !a.Next.IsZero()
		case !a.Next.IsZero():
			return a.Next.Before(b.Next)
		}
		return a.Name < b.Name
	})
	return out
}
