package tui

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/hacKarim/cadence/internal/sandbox"
	"github.com/hacKarim/cadence/internal/store"
)

var screenNow = time.Date(2026, 12, 22, 20, 0, 0, 0, time.Local)

// someRuns builds a history, newest first. Every fifth run failed, the
// workflows alternate, and the odd workflow has no agent step.
func someRuns(n int) ([]store.Run, map[int64]store.RunSummary) {
	runs := make([]store.Run, n)
	sums := map[int64]store.RunSummary{}
	for i := range runs {
		id := int64(n - i)
		start := screenNow.Add(-time.Duration(i) * time.Hour)
		end := start.Add(3 * time.Second)
		r := store.Run{ID: id, Workflow: "nightly", State: store.StateSucceeded, Trigger: "schedule", StartedAt: start, EndedAt: &end}
		sum := store.RunSummary{RunID: id, Items: 3, InputTokens: 100, OutputTokens: 50, CacheReadTokens: 12000,
			CostUSD: 0.01, Harnesses: []string{"claude", "shell"}, Models: []string{"claude-haiku-5-5"}}
		if id%2 == 1 {
			r.Workflow, r.Trigger = "backup", "manual"
			sum = store.RunSummary{RunID: id, Items: 1, Harnesses: []string{"shell"}}
		}
		if id%5 == 0 {
			r.State, r.Error = store.StateFailed, "step \"a\" failed"
		}
		runs[i], sums[id] = r, sum
	}
	return runs, sums
}

func testScreen(w, h int) Screen {
	runs, sums := someRuns(30)
	t := tree()
	t.Run.ID, t.Run.StartedAt = runs[0].ID, screenNow.Add(-90*time.Second)
	sums[t.Run.ID] = store.RunSummary{RunID: t.Run.ID, Items: 41, InputTokens: 1200, OutputTokens: 340,
		CacheReadTokens: 80000, CostUSD: 0.38, Harnesses: []string{"claude", "shell"}, Models: []string{"claude-haiku-5-5"}}
	out := make([]string, 60)
	for i := range out {
		out[i] = fmt.Sprintf("output line %d", i+1)
	}
	return Screen{
		Width: w, Height: h, Rows: BuildRows(runs, sums, FilterAll, GroupNone, "", screenNow), Summaries: sums,
		Tree: t, Output: out, Totals: Sum(runs, sums),
		Workflows: BuildWorkflows(nil, runs, sums, nil, screenNow),
		Backend:   sandbox.BackendSeatbelt, Enforced: true, Now: screenNow,
	}
}

// Every frame fills the terminal exactly. A line too wide wraps and a frame
// too tall scrolls, and either one tears the whole layout.
func TestRenderFillsTheTerminalExactly(t *testing.T) {
	sizes := [][2]int{{160, 50}, {120, 40}, {100, 30}, {80, 24}, {72, 20}, {60, 20}, {30, 10}, {220, 60}}
	for _, size := range sizes {
		for variant := 0; variant < 7; variant++ {
			s := testScreen(size[0], size[1])
			switch variant {
			case 1:
				s.Focus = FocusSteps
			case 2:
				s.Focus = FocusOutput
			case 3:
				s.View = ViewWorkflows
			case 4:
				s.ShowHelp = true
			case 5:
				s.Rows = BuildRows(runsOf(s), s.Summaries, FilterAll, GroupHarness, "", screenNow)
				s.Searching, s.Search = true, "night"
			case 6:
				s.Rows, s.RowSel, s.Tree = nil, -1, nil
			}
			lines := strings.Split(Render(s), "\n")
			if len(lines) != size[1] {
				t.Errorf("%dx%d variant %d: %d lines, want %d", size[0], size[1], variant, len(lines), size[1])
			}
			for i, l := range lines {
				if w := lipgloss.Width(l); w != size[0] {
					t.Errorf("%dx%d variant %d: line %d is %d wide, want %d: %q", size[0], size[1], variant, i, w, size[0], l)
					break
				}
			}
		}
	}
}

func runsOf(s Screen) []store.Run {
	var out []store.Run
	for _, r := range s.Rows {
		if r.Run != nil {
			out = append(out, *r.Run)
		}
	}
	return out
}

func TestRenderShowsRunsBesideTheSelectedRun(t *testing.T) {
	out := Render(testScreen(140, 40))
	for _, want := range []string{
		"cadence", "1 Runs", "2 Workflows", "✓ 24", "✗ 6",
		"RUNS", "all", "failed", "▸ x #30 nightly", "#29 backup",
		"run 30 · research-funnel", "RUNNING", "STEPS", "state", "kind", "tokens", "cost",
		"screen", "analyse", "4/38",
		"tokens", "1.2k", "340", "80.0k", "cached", "$0.3800", "claude", "claude-haiku-5-5",
		" output ", " activity ", " agents ", " files ", " timeline ", " flow ", "output line 1", "scheduler off", "sandbox seatbelt", "? help",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("frame lacks %q", want)
		}
	}
	for _, l := range strings.Split(out, "\n") {
		if strings.Contains(l, "#29 backup") && strings.Count(l, "│") < 4 {
			t.Errorf("run row is not beside the detail pane: %q", l)
		}
	}
}

func TestRenderEmptyStoreExplainsItself(t *testing.T) {
	out := Render(Screen{Width: 100, Height: 20, RowSel: -1, Backend: sandbox.BackendSeatbelt, Enforced: true, Now: screenNow})
	if !strings.Contains(out, "no runs yet") || !strings.Contains(out, "cadence run") {
		t.Errorf("empty frame does not say how to start:\n%s", out)
	}
}

func TestRenderBadgesUnenforcedSandbox(t *testing.T) {
	s := testScreen(120, 30)
	s.Backend, s.Enforced = sandbox.BackendConfined, false
	if !strings.Contains(Render(s), "not enforced") {
		t.Error("an unenforced sandbox is not flagged in the header")
	}
}

// A step parked on a usage limit reads as waiting, which is what its reader
// needs to know, though the step row in the store still says running.
func TestRenderShowsAParkedStepAsWaiting(t *testing.T) {
	s := testScreen(120, 30)
	s.Tree.Steps[1].Items[5].State = store.StateWaiting
	found := false
	for _, l := range strings.Split(Render(s), "\n") {
		if strings.Contains(l, "analyse") && strings.Contains(l, "waiting") {
			found = true
		}
	}
	if !found {
		t.Error("parked step is not shown as waiting")
	}
}

// The selected run stays on screen however far down the list it is.
func TestSidebarScrollsToKeepTheSelectionVisible(t *testing.T) {
	s := testScreen(120, 20)
	s.RowSel = 27
	if out := Render(s); !strings.Contains(out, "▸ + #3 backup") {
		t.Errorf("selected run scrolled out of view:\n%s", out)
	}
}

func TestOutputScrolls(t *testing.T) {
	s := testScreen(120, 30)
	s.OutScroll = 40
	out := Render(s)
	if !strings.Contains(out, "output line 41") || strings.Contains(out, "output line 1 ") {
		t.Errorf("output did not scroll to line 41:\n%s", out)
	}
}

func TestFilterKeepsOnlyMatchingRuns(t *testing.T) {
	runs, sums := someRuns(30)
	for f, want := range map[Filter]int{FilterAll: 30, FilterFailed: 6, FilterOK: 24, FilterActive: 0} {
		if got := len(BuildRows(runs, sums, f, GroupNone, "", screenNow)); got != want {
			t.Errorf("filter %s: %d rows, want %d", f, got, want)
		}
	}
	if got := len(BuildRows(runs, sums, FilterAll, GroupNone, "BACK", screenNow)); got != 15 {
		t.Errorf("search: %d rows, want the 15 backup runs (case ignored)", got)
	}
}

// Grouping by harness separates the runs that called an agent from the ones
// that only ran commands, each section with its own count and success rate.
func TestGroupByHarness(t *testing.T) {
	runs, sums := someRuns(30)
	rows := BuildRows(runs, sums, FilterAll, GroupHarness, "", screenNow)
	var headers []string
	n := 0
	for _, r := range rows {
		if r.Run == nil {
			headers = append(headers, r.Header+": "+r.Detail)
		} else {
			n++
		}
	}
	if n != 30 {
		t.Errorf("%d runs listed, want all 30", n)
	}
	want := []string{"claude: 15 runs · 80% ok", "shell: 15 runs · 80% ok"}
	if strings.Join(headers, " | ") != strings.Join(want, " | ") {
		t.Errorf("sections = %q, want %q", headers, want)
	}
	if out := Render(Screen{Width: 120, Height: 30, Rows: rows, Summaries: sums, Group: GroupHarness, Totals: Sum(runs, sums),
		Backend: sandbox.BackendSeatbelt, Enforced: true, Now: screenNow}); !strings.Contains(out, "▾ claude") || !strings.Contains(out, "by harness") {
		t.Errorf("grouped sidebar lacks its section header:\n%s", out)
	}
}

func TestGroupingsSectionTheSameRuns(t *testing.T) {
	runs, sums := someRuns(30)
	for g := GroupDay; g < groupCount; g++ {
		if g == GroupNone {
			continue
		}
		n := 0
		rows := BuildRows(runs, sums, FilterAll, g, "", screenNow)
		for _, r := range rows {
			if r.Run != nil {
				n++
			}
		}
		if n != 30 || len(rows) <= 30 {
			t.Errorf("group %s: %d runs in %d rows; want 30 runs plus section headers", g, n, len(rows))
		}
	}
}

func TestWorkflowsTabShowsTheCadence(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "nightly.yaml"), []byte(`name: nightly
description: The nightly thing.
schedule: "0 0 2 * * *"
steps:
  - id: gather
    run: echo hi
  - id: think
    needs: [gather]
    agent:
      prompt: think
`), 0o644)
	os.WriteFile(filepath.Join(dir, "broken.yaml"), []byte("name: broken\nsteps: [\n"), 0o644)

	runs, sums := someRuns(30)
	s := testScreen(140, 44)
	s.View = ViewWorkflows
	s.Workflows = BuildWorkflows(LoadDefinitions(dir), runs, sums, nil, screenNow)
	if s.Workflows[0].Name != "nightly" {
		t.Fatalf("first workflow = %q, want the scheduled one on top", s.Workflows[0].Name)
	}
	out := Render(s)
	for _, want := range []string{
		"WORKFLOWS", "nightly", "backup", "broken",
		"The nightly thing.", "CADENCE", "0 0 2 * * *", "next run", "in 6h00m",
		"concurrency skip", "waits up to 6h00m on a usage limit",
		"HISTORY", "15 runs", "12 ok", "3 failed", "success", "80%", "average", "3.0s",
		"STEPS", "gather", "think", "claude", "after gather",
		"RECENT RUNS", "#30",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("workflows tab lacks %q", want)
		}
	}
	s.WfSel = len(s.Workflows) - 1
	for i, w := range s.Workflows {
		if w.Name == "broken" {
			s.WfSel = i
		}
	}
	if out := Render(s); !strings.Contains(out, "does not load") {
		t.Errorf("a workflow file that does not parse is not explained:\n%s", out)
	}
}

func TestSparkMarksFailuresWithADifferentCharacter(t *testing.T) {
	got := spark([]store.State{store.StateSucceeded, store.StateFailed, store.StateRunning}, 10)
	if got != "■✗●" {
		t.Errorf("spark = %q, want a distinct mark per outcome", got)
	}
	if got := spark(make([]store.State, 50), 8); lipgloss.Width(got) != 8 {
		t.Errorf("spark is %d wide, want it cut to 8", lipgloss.Width(got))
	}
}

func TestNumbersAreFormattedForScanning(t *testing.T) {
	for n, want := range map[int]string{842: "842", 12345: "12.3k", 250000: "250k", 1500000: "1.5M"} {
		if got := tokens(n); got != want {
			t.Errorf("tokens(%d) = %q, want %q", n, got, want)
		}
	}
	for usd, want := range map[float64]string{0: "–", 0.0025: "$0.0025", 12.5: "$12.50"} {
		if got := money(usd); got != want {
			t.Errorf("money(%v) = %q, want %q", usd, got, want)
		}
	}
	for d, want := range map[time.Duration]string{120 * time.Millisecond: "120ms", 3700 * time.Millisecond: "3.7s",
		95 * time.Second: "1m35s", 3 * time.Hour: "3h00m"} {
		if got := span(d); got != want {
			t.Errorf("span(%v) = %q, want %q", d, got, want)
		}
	}
}

// A click lands on what is drawn under it. The test finds each thing in the
// rendered frame and checks the hit test agrees.
func TestHitTestAgreesWithWhatIsDrawn(t *testing.T) {
	s := testScreen(140, 30)
	lines := strings.Split(Render(s), "\n")
	find := func(text string) (x, y int) {
		for y, l := range lines {
			if i := strings.Index(l, text); i >= 0 {
				return lipgloss.Width(l[:i]), y
			}
		}
		t.Fatalf("%q is not on screen", text)
		return 0, 0
	}

	x, y := find("#28 nightly")
	if h := HitTest(s, x, y); h.Zone != ZoneSide || h.Index != 2 {
		t.Errorf("click on run #28 = %+v, want the third sidebar row", h)
	}
	x, y = find("challenge")
	if h := HitTest(s, x, y); h.Zone != ZoneSteps || h.Index != 2 {
		t.Errorf("click on step challenge = %+v, want the third step", h)
	}
	x, y = find("output line 3")
	if h := HitTest(s, x, y); h.Zone != ZoneOutput {
		t.Errorf("click on the output = %+v, want the output", h)
	}
	x, y = find("2 Workflows")
	if h := HitTest(s, x, y); h.Zone != ZoneTab || h.Tab != ViewWorkflows {
		t.Errorf("click on the Workflows tab = %+v", h)
	}
	x, y = find("1 Runs")
	if h := HitTest(s, x, y); h.Zone != ZoneTab || h.Tab != ViewRuns {
		t.Errorf("click on the Runs tab = %+v", h)
	}
	if h := HitTest(s, 2, 0); h.Zone != ZoneNone {
		t.Errorf("click on the brand = %+v, want nothing", h)
	}
}

func loadedModel() Model {
	m := New(nil, sandbox.BackendSeatbelt, true, "")
	m.width, m.height = 140, 30
	m.runs, m.sums = someRuns(30)
	m.rebuild()
	m.tree = tree()
	m.tree.Run.ID = m.selID
	m.refreshOutput()
	return m
}

func send(m Model, msg tea.Msg) Model {
	next, _ := m.Update(msg)
	return next.(Model)
}

func press(m Model, k string) Model {
	switch k {
	case "enter":
		return send(m, tea.KeyMsg{Type: tea.KeyEnter})
	case "esc":
		return send(m, tea.KeyMsg{Type: tea.KeyEsc})
	case "down":
		return send(m, tea.KeyMsg{Type: tea.KeyDown})
	case "up":
		return send(m, tea.KeyMsg{Type: tea.KeyUp})
	}
	return send(m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(k)})
}

func clickAt(m Model, x, y int) Model {
	return send(m, tea.MouseMsg{X: x, Y: y, Button: tea.MouseButtonLeft, Action: tea.MouseActionPress})
}

func TestClickingARunSelectsIt(t *testing.T) {
	m := loadedModel()
	g := Layout(m.screen())
	at := -1
	for i, r := range m.rows {
		if r.Run != nil && r.Run.ID == 26 {
			at = i
		}
	}
	if at < 0 || m.rows[0].Run != nil {
		t.Fatalf("run 26 is at row %d and the first row is a run; want it listed under a day heading", at)
	}
	m = clickAt(m, 6, g.RowY+at)
	if m.selID != 26 || m.focus != FocusRuns {
		t.Errorf("selected run = %d, focus = %d; want run 26 in the runs pane", m.selID, m.focus)
	}
	if m.tree != nil {
		t.Error("the previous run's steps are still shown under the newly selected run")
	}
}

func TestClickingAStepSelectsItAndShowsItsOutput(t *testing.T) {
	m := loadedModel()
	g := Layout(m.screen())
	m = clickAt(m, g.MainX+6, g.StepRowY+1)
	if m.stepSel != 1 || m.focus != FocusSteps {
		t.Errorf("stepSel = %d, focus = %d; want the second step selected", m.stepSel, m.focus)
	}
	about := ""
	for _, l := range strings.Split(m.View(), "\n") {
		if strings.Contains(l, " activity ") {
			about = l
		}
	}
	if !strings.Contains(about, "analyse") {
		t.Errorf("the lower pane did not switch to the clicked step: %q", about)
	}
}

func TestClickingATabSwitchesView(t *testing.T) {
	m := loadedModel()
	m = clickAt(m, 22, 0)
	if m.view != ViewWorkflows || !strings.Contains(m.View(), "WORKFLOWS") {
		t.Errorf("view = %d, want the Workflows tab", m.view)
	}
}

func TestKeysMoveBetweenPanesAndScroll(t *testing.T) {
	m := loadedModel()
	m = press(press(m, "enter"), "down")
	if m.focus != FocusSteps || m.stepSel != 1 {
		t.Fatalf("after enter, down: focus = %d, stepSel = %d; want steps pane, second step", m.focus, m.stepSel)
	}
	m = press(m, "enter")
	m.output = make([]string, 100)
	m = press(m, "G")
	if m.focus != FocusOutput || m.outScroll == 0 {
		t.Errorf("after enter, G: focus = %d, outScroll = %d; want the output scrolled to its end", m.focus, m.outScroll)
	}
	if m = press(press(m, "esc"), "esc"); m.focus != FocusRuns {
		t.Errorf("after esc, esc: focus = %d, want the runs pane", m.focus)
	}
}

func TestFilterGroupAndSearchKeys(t *testing.T) {
	m := press(loadedModel(), "f")
	failed := 0
	for _, r := range m.rows {
		if r.Run != nil {
			failed++
		}
	}
	if m.filter != FilterFailed || failed != 6 || m.selID != 30 {
		t.Errorf("after f: filter = %s, %d runs, selected %d; want the 6 failed runs with the newest (30) selected", m.filter, failed, m.selID)
	}
	m = press(press(m, "f"), "o")
	if m.group != GroupWorkflow || m.rows[0].Run != nil {
		t.Errorf("after o: group = %s, first row is a run; want sections by workflow", m.group)
	}
	// Moving down from the last run of one section lands on the first run of
	// the next, never on the header between them.
	for i := 0; i < 40; i++ {
		m = press(m, "down")
		if r := m.rows[m.rowSel()]; r.Run == nil {
			t.Fatal("the selection landed on a section header")
		}
	}
	m = press(press(press(press(press(m, "/"), "b"), "a"), "c"), "enter")
	if m.search != "bac" || m.searching {
		t.Errorf("search = %q, searching = %v; want the typed text kept", m.search, m.searching)
	}
	for _, r := range m.rows {
		if r.Run != nil && r.Run.Workflow != "backup" {
			t.Fatalf("search kept a run of %q", r.Run.Workflow)
		}
	}
	if m = press(m, "esc"); m.search != "" {
		t.Errorf("esc did not clear the search: %q", m.search)
	}
}

// New runs arrive at the top every second. The reader stays on the run they
// picked, unless they were on the newest, in which case they follow it.
func TestSelectionFollowsTheRunNotTheRow(t *testing.T) {
	m := loadedModel()
	arrive := func(m Model) Model {
		runs, sums := someRuns(31)
		return send(m, loadedMsg{runs: runs, sums: sums})
	}
	if m = arrive(m); m.selID != 31 {
		t.Errorf("on the newest run: selected %d after a new run arrived, want to follow it to 31", m.selID)
	}
	m = press(press(m, "down"), "down")
	picked := m.selID
	runs, sums := someRuns(32)
	if m = send(m, loadedMsg{runs: runs, sums: sums}); m.selID != picked {
		t.Errorf("on an older run: selected %d after a new run arrived, want to stay on %d", m.selID, picked)
	}
}

func TestEnterOnAWorkflowShowsItsRuns(t *testing.T) {
	m := press(loadedModel(), "2")
	m = press(press(m, "down"), "enter")
	if m.view != ViewRuns || m.search != "nightly" {
		t.Errorf("view = %d, search = %q; want the Runs tab narrowed to nightly", m.view, m.search)
	}
}

func TestHelpOpensAndCloses(t *testing.T) {
	m := press(loadedModel(), "?")
	if !strings.Contains(m.View(), "KEYS") || !strings.Contains(m.View(), "group runs") {
		t.Error("? did not show the key help")
	}
	if m = press(m, "esc"); m.showHelp {
		t.Error("esc did not close the help")
	}
}

func TestOutputLinesWrapToTheWidth(t *testing.T) {
	step := store.StepRun{StepID: "a", State: store.StateFailed, Error: "1 of 1 items failed", Items: []store.StepItem{
		{Index: 0, State: store.StateFailed, Error: strings.Repeat("a long error message ", 12), Result: strings.Repeat("word ", 80)},
	}}
	lines := OutputLines(step, 50)
	if len(lines) < 8 {
		t.Fatalf("got %d lines, want the text wrapped over several", len(lines))
	}
	for _, l := range lines {
		if w := lipgloss.Width(l); w > 50 {
			t.Errorf("line is %d wide, want at most 50: %q", w, l)
		}
	}
}

// A command's output keeps its lines. Rendered as markdown they would be
// joined into one paragraph.
func TestShellOutputKeepsItsLines(t *testing.T) {
	step := store.StepRun{StepID: "gather", State: store.StateSucceeded, Items: []store.StepItem{
		{Index: 0, State: store.StateSucceeded, Result: "host: mac\ntime: 19:58\nuptime: 18h\n"},
	}}
	lines := OutputLines(step, 60)
	if len(lines) != 3 || lines[0] != "host: mac" || lines[2] != "uptime: 18h" {
		t.Errorf("lines = %q, want the three lines as printed", lines)
	}
}

func TestPreview(t *testing.T) {
	if os.Getenv("CADENCE_TUI_PREVIEW") == "" {
		t.Skip("set CADENCE_TUI_PREVIEW=1 to print sample frames")
	}
	s := testScreen(132, 30)
	s.Focus, s.StepSel = FocusSteps, 1
	s.Rows = BuildRows(runsOf(s), s.Summaries, FilterAll, GroupHarness, "", screenNow)
	s.Group = GroupHarness
	s.RowSel = 1
	t.Log("\n" + Render(s))
	s.View = ViewWorkflows
	t.Log("\n" + Render(s))
}

func TestRunsAreListedByDayWithTheirStartTime(t *testing.T) {
	now := time.Date(2026, 12, 22, 20, 0, 0, 0, time.Local)
	at := func(d, h, m int) time.Time { return time.Date(2026, 12, d, h, m, 0, 0, time.Local) }
	runs := []store.Run{
		{ID: 4, Workflow: "demo", State: store.StateSucceeded, StartedAt: at(22, 19, 58)},
		{ID: 3, Workflow: "demo", State: store.StateFailed, StartedAt: at(22, 7, 5)},
		{ID: 2, Workflow: "demo", State: store.StateSucceeded, StartedAt: at(21, 23, 30)},
		{ID: 1, Workflow: "demo", State: store.StateSucceeded, StartedAt: at(18, 9, 0)},
	}
	var m Model
	if m.group != GroupDay {
		t.Fatalf("a new model groups by %s, want day", m.group)
	}
	rows := BuildRows(runs, nil, FilterAll, GroupDay, "", now)
	var headers []string
	for _, r := range rows {
		if r.Run == nil {
			headers = append(headers, r.Header+": "+r.Detail)
		}
	}
	want := []string{"today · Tue Dec 22: 2 runs · 50% ok", "yesterday · Mon Dec 21: 1 run · 100% ok", "Fri Dec 18: 1 run · 100% ok"}
	if strings.Join(headers, " | ") != strings.Join(want, " | ") {
		t.Errorf("day sections = %q, want %q", headers, want)
	}
	out := Render(Screen{Width: 120, Height: 30, Rows: rows, Group: GroupDay, Totals: Sum(runs, nil), Now: now})
	for _, s := range []string{"▾ today · Tue Dec 22", "#4 demo", "19:58", "07:05", "23:30"} {
		if !strings.Contains(out, s) {
			t.Errorf("day-grouped list lacks %q:\n%s", s, out)
		}
	}
	flat := Render(Screen{Width: 120, Height: 30, Rows: BuildRows(runs, nil, FilterAll, GroupWorkflow, "", now), Group: GroupWorkflow, Totals: Sum(runs, nil), Now: now})
	if !strings.Contains(flat, "Dec 21 23:30") {
		t.Errorf("outside day grouping a row must carry its date:\n%s", flat)
	}
}

func TestRenderSaysUntilWhenARunWaitsForApproval(t *testing.T) {
	s := testScreen(140, 40)
	s.Tree.Run.State = store.StateBlocked
	by := screenNow.Add(12 * time.Minute)
	s.Notes = map[int64]store.RunNote{s.Tree.Run.ID: {ApproveBy: &by}}
	out := Render(s)
	if !strings.Contains(out, "waits for your approval until 20:12 (in 12m00s)") {
		t.Errorf("the approval deadline is not shown:\n%s", out)
	}
}

func TestRenderShowsARunTheSchedulerWillContinueAsWaiting(t *testing.T) {
	s := testScreen(170, 40)
	id := s.Tree.Run.ID
	s.Tree.Run.State, s.Tree.Run.Error = store.StateFailed, "interrupted: the process running it exited"
	at := screenNow.Add(2 * time.Hour)
	s.Notes = map[int64]store.RunNote{id: {ContinuesAt: &at, ContinuedBy: 0}}
	if got := runState(s.Tree.Run, s.Summaries[id], s.Notes[id]); got != store.StateWaiting {
		t.Errorf("shown as %s, want waiting", got)
	}
	out := Render(s)
	if !strings.Contains(out, "The scheduler is off") {
		t.Errorf("with no scheduler up, the reader is not told to turn it on:\n%s", out)
	}
	s.Daemons = []store.Daemon{{PID: 1}}
	out = Render(s)
	if !strings.Contains(out, "the scheduler continues it after 22:00") || strings.Contains(out, "interrupted: the process") {
		t.Errorf("the continuation is not shown in place of the interruption:\n%s", out)
	}
}

func TestRenderNamesTheRunThatContinuedThisOne(t *testing.T) {
	s := testScreen(170, 40)
	s.Notes = map[int64]store.RunNote{s.Tree.Run.ID: {ContinuedBy: 77}}
	if out := Render(s); !strings.Contains(out, "continued as #77") {
		t.Errorf("the continuing run is not named:\n%s", out)
	}
}

// The steps sit under however many lines the run's header takes, so a click
// must be placed by the same count that drew them.
func TestLayoutPlacesTheStepsUnderEveryHeaderLine(t *testing.T) {
	s := testScreen(140, 40)
	base := Layout(s).StepRowY
	until := screenNow.Add(time.Hour)
	s.Notes = map[int64]store.RunNote{s.Tree.Run.ID: {WaitsUntil: &until}}
	g := Layout(s)
	if g.StepRowY != base+1 {
		t.Fatalf("StepRowY = %d with a usage-limit line, want %d", g.StepRowY, base+1)
	}
	rows := strings.Split(Render(s), "\n")
	if first := s.Tree.Steps[0].StepID; !strings.Contains(rows[g.StepRowY], first) {
		t.Errorf("row %d, where a click selects the first step, shows %q, not step %q", g.StepRowY, rows[g.StepRowY], first)
	}
}

func TestWorkflowsCountARunToBeContinuedAsWaiting(t *testing.T) {
	end := screenNow
	runs := []store.Run{{ID: 4, Workflow: "audit", State: store.StateFailed, Error: "interrupted", StartedAt: screenNow.Add(-time.Minute), EndedAt: &end}}
	at := screenNow.Add(time.Hour)
	ws := BuildWorkflows(nil, runs, nil, map[int64]store.RunNote{4: {ContinuesAt: &at}}, screenNow)
	if len(ws) != 1 || ws[0].Failed != 0 || ws[0].Active != 1 || ws[0].LastError != "" {
		t.Errorf("workflow = %+v; want no failure and one run in progress", ws)
	}
}
