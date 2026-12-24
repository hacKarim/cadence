package tui

import (
	"fmt"
	"strings"
	"time"

	"github.com/charmbracelet/lipgloss"
	"github.com/hacKarim/cadence/internal/sandbox"
	"github.com/hacKarim/cadence/internal/store"
)

// View is the tab being shown.
type View int

// The tabs.
const (
	ViewRuns View = iota
	ViewWorkflows
	ViewCalendar
)

// Focus names the pane that keyboard input goes to.
type Focus int

// The panes of the Runs tab, in the order tab walks them.
const (
	FocusRuns Focus = iota
	FocusSteps
	FocusOutput
)

// Screen is everything one frame is drawn from. Rendering is a pure function
// of it, so the layout is tested without a terminal.
type Screen struct {
	Width, Height int
	View          View
	ShowHelp      bool

	// The Runs tab.
	Rows      []Row // the sidebar: section headers and runs
	RowSel    int   // index into Rows of the selected run, -1 for none
	Summaries map[int64]store.RunSummary
	Notes     map[int64]store.RunNote // deadlines and continuations, for the runs that have any
	Tree      *store.RunTree          // the selected run, nil while it loads
	StepSel   int
	Pane      Pane     // what the lower half shows
	Output    []string // that pane's lines, already wrapped
	OutScroll int
	Focus     Focus
	Filter    Filter
	Group     Group
	Search    string
	Searching bool

	// The Workflows tab.
	Workflows []Workflow
	WfSel     int

	// The Calendar tab: the week shown, as weeks from this one, and what it
	// is drawn from.
	Week int
	Defs []Definition
	Runs []store.Run

	Daemons  []store.Daemon // the schedulers that are up
	NeedsYou bool           // the selected run waits for approval
	Prompt   string         // a question waiting for y or n, shown in the footer
	Notice   string         // the outcome of the last action, shown in the footer
	Totals   Totals
	Backend  sandbox.Backend
	Enforced bool
	Now      time.Time
	Err      error
}

// Geometry is where each part of the frame sits. Rendering and mouse
// handling both read it, so a click always lands on what was drawn there.
type Geometry struct {
	SideW, MainW int // outer widths, borders included; zero when not drawn
	PaneH        int // outer height of both panes
	PaneY        int // screen row of the panes' top border

	RowY     int // screen row of the first visible sidebar row
	RowsN    int // how many sidebar rows fit
	RowFirst int // index of the first visible sidebar row

	MainX     int // screen column of the main pane's left border
	StepRowY  int // screen row of the first visible step
	StepRows  int
	StepFirst int
	OutY      int // screen row of the first output line
	OutRows   int
}

const (
	minTwoPaneWidth = 72
	sideWidth       = 42
	sideHead        = 2 // sidebar rows above the list: its title and a status line
)

// Layout computes the frame's geometry for a screen.
func Layout(s Screen) Geometry {
	w, h := s.Width, s.Height
	if w < 20 {
		w = 20
	}
	if h < 8 {
		h = 8
	}
	g := Geometry{PaneY: 1, PaneH: h - 2}
	onSide := s.View == ViewWorkflows || s.Focus == FocusRuns
	switch {
	case s.View == ViewCalendar:
		g.MainW = w
	case w >= minTwoPaneWidth:
		g.SideW = sideWidth
		if w < 110 {
			g.SideW = w * 2 / 5
		}
		g.MainW = w - g.SideW
	case onSide && !s.ShowHelp:
		g.SideW = w
	default:
		g.MainW = w
	}
	g.MainX = g.SideW
	inner := g.PaneH - 2 // rows between the borders

	g.RowY = g.PaneY + 1 + sideHead
	g.RowsN = inner - sideHead
	if g.RowsN < 0 {
		g.RowsN = 0
	}
	sel, total := s.RowSel, len(s.Rows)
	if s.View == ViewWorkflows {
		sel, total = s.WfSel, len(s.Workflows)
	}
	g.RowFirst = window(sel, total, g.RowsN)

	// Main pane of the Runs tab: title, facts, usage, an optional error, a
	// gap, the steps heading, the steps, a gap, the output heading, output.
	head := 3
	nSteps := 0
	if s.Tree != nil {
		nSteps = len(s.Tree.Steps)
		cw := g.MainW - 4
		if cw < 1 {
			cw = 1
		}
		head = len(runHead(s, cw))
	}
	g.StepRows = nSteps
	if most := (inner - head - 4) / 2; g.StepRows > most {
		g.StepRows = most
	}
	if g.StepRows < 0 {
		g.StepRows = 0
	}
	g.StepFirst = window(s.StepSel, nSteps, g.StepRows)
	g.StepRowY = g.PaneY + 1 + head + 2
	g.OutY = g.StepRowY + g.StepRows + 2
	g.OutRows = g.PaneY + g.PaneH - 1 - g.OutY
	if g.OutRows < 0 {
		g.OutRows = 0
	}
	return g
}

// window returns the first index of a view of `rows` items that keeps the
// selected one visible.
func window(sel, total, rows int) int {
	if rows <= 0 || total <= rows {
		return 0
	}
	first := sel - rows/2
	if first > total-rows {
		first = total - rows
	}
	if first < 0 {
		first = 0
	}
	return first
}

// The header's tabs, as plain text. Their widths place the click targets.
const (
	brandText = " cadence "
	tabRuns   = " 1 Runs "
	tabFlows  = " 2 Workflows "
	tabCal    = " 3 Calendar "
)

// Zone is the kind of thing under a screen position.
type Zone int

// The zones a click can land on.
const (
	ZoneNone Zone = iota
	ZoneTab
	ZoneSide
	ZoneSteps
	ZoneOutput
	ZonePane      // a tab of the pane switcher; Index is the pane
	ZoneScheduler // the scheduler's status in the header
)

// Hit names what sits under a screen position.
type Hit struct {
	Zone  Zone
	Index int  // the sidebar row or step under the pointer, or -1
	Tab   View // the tab, when Zone is ZoneTab
}

// HitTest maps a mouse position to what is drawn under it.
func HitTest(s Screen, x, y int) Hit {
	g := Layout(s)
	if y == 0 {
		runsX := lipgloss.Width(brandText) + 1
		flowsX := runsX + lipgloss.Width(tabRuns) + 1
		calX := flowsX + lipgloss.Width(tabFlows) + 1
		switch {
		case x >= calX && x < calX+lipgloss.Width(tabCal):
			return Hit{Zone: ZoneTab, Tab: ViewCalendar, Index: -1}
		case x >= runsX && x < runsX+lipgloss.Width(tabRuns):
			return Hit{Zone: ZoneTab, Tab: ViewRuns, Index: -1}
		case x >= flowsX && x < flowsX+lipgloss.Width(tabFlows):
			return Hit{Zone: ZoneTab, Tab: ViewWorkflows, Index: -1}
		}
		if from, to := schedulerSpan(s); x >= from && x < to {
			return Hit{Zone: ZoneScheduler, Index: -1}
		}
		return Hit{Index: -1}
	}
	if y < g.PaneY || y >= g.PaneY+g.PaneH {
		return Hit{Index: -1}
	}
	if g.SideW > 0 && x < g.SideW {
		h := Hit{Zone: ZoneSide, Index: -1}
		total := len(s.Rows)
		if s.View == ViewWorkflows {
			total = len(s.Workflows)
		}
		if i := y - g.RowY; i >= 0 && i < g.RowsN && g.RowFirst+i < total {
			h.Index = g.RowFirst + i
		}
		return h
	}
	if g.MainW == 0 || s.View != ViewRuns || s.ShowHelp {
		return Hit{Index: -1}
	}
	if i := y - g.StepRowY; i >= 0 && i < g.StepRows {
		return Hit{Zone: ZoneSteps, Index: g.StepFirst + i}
	}
	if y == g.OutY-1 {
		if p := paneAt(x - g.MainX - 2); p >= 0 {
			return Hit{Zone: ZonePane, Index: p}
		}
	}
	if y >= g.OutY-1 {
		return Hit{Zone: ZoneOutput, Index: -1}
	}
	return Hit{Zone: ZoneSteps, Index: -1}
}

// Render draws one frame: a header with the tabs and totals, a list on the
// left, the selected entry on the right, and a line of key help. Every line
// is exactly Width wide and there are exactly Height of them, so nothing
// wraps or scrolls the terminal.
func Render(s Screen) string {
	if s.Width < 20 {
		s.Width = 20
	}
	if s.Height < 8 {
		s.Height = 8
	}
	g := Layout(s)

	var side, main string
	if g.SideW > 0 {
		if s.View == ViewWorkflows {
			side = renderWorkflowList(s, g)
		} else {
			side = renderRunList(s, g)
		}
	}
	if g.MainW > 0 {
		cw := g.MainW - 4
		var lines []string
		focused := s.View == ViewRuns && s.Focus != FocusRuns
		switch {
		case s.ShowHelp:
			lines, focused = helpLines(), true
		case s.Err != nil:
			lines = []string{styleBad.Render("error: " + s.Err.Error())}
		case s.View == ViewWorkflows:
			lines = workflowLines(s, cw)
		case s.View == ViewCalendar:
			lines = CalendarLines(s, cw, g.PaneH-2)
		default:
			lines = runLines(s, g, cw)
		}
		main = box(lines, g.MainW, g.PaneH, focused)
	}
	panes := side + main
	if side != "" && main != "" {
		panes = lipgloss.JoinHorizontal(lipgloss.Top, side, main)
	}
	return renderHeader(s) + "\n" + panes + "\n" + renderFooter(s)
}

// headerLeft is the start of the header: the tabs, the counts, and the
// scheduler's status when there is room for it. sched is the column the
// status starts at and its width, both zero when it is not drawn.
func headerLeft(s Screen) (text string, schedX, schedW int) {
	tab := func(text string, v View) string {
		if s.View == v {
			return styleTabOn.Render(text)
		}
		return styleTabOff.Render(text)
	}
	left := styleBrand.Render(brandText) + " " + tab(tabRuns, ViewRuns) + " " + tab(tabFlows, ViewWorkflows) + " " + tab(tabCal, ViewCalendar)

	t := s.Totals
	counts := []string{styleGood.Render(fmt.Sprintf("✓ %d", t.OK))}
	if t.Failed > 0 {
		counts = append(counts, styleBad.Render(fmt.Sprintf("✗ %d", t.Failed)))
	}
	if t.Active > 0 {
		counts = append(counts, styleBusy.Render(fmt.Sprintf("● %d running", t.Active)))
	}
	if t.Waiting > 0 {
		counts = append(counts, styleWait.Render(fmt.Sprintf("◷ %d waiting", t.Waiting)))
	}
	if t.Needs > 0 {
		counts = append(counts, styleNeeds.Render(fmt.Sprintf("! %d need you", t.Needs)))
	}
	text = left + "  " + strings.Join(counts, "  ")
	status := daemonStatus(s.Daemons, s.Now)
	if lipgloss.Width(text)+3+lipgloss.Width(status) < s.Width {
		schedX, schedW = lipgloss.Width(text)+3, lipgloss.Width(status)
		text += "   " + status
	}
	return text, schedX, schedW
}

// schedulerSpan is the columns of the header that the scheduler's status
// covers, for clicks.
func schedulerSpan(s Screen) (from, to int) {
	_, x, w := headerLeft(s)
	return x, x + w
}

func renderHeader(s Screen) string {
	left, _, _ := headerLeft(s)
	t := s.Totals

	right := styleDim.Render(fmt.Sprintf("sandbox %s ", s.Backend))
	if !s.Enforced {
		right = styleWarn.Render(fmt.Sprintf("sandbox %s (not enforced) ", s.Backend))
	}
	if t.Tokens > 0 || t.Cost > 0 {
		right = styleCost.Render(money(t.Cost)) + styleDim.Render(" · ") +
			styleTokens.Render(tokens(t.Tokens)+" tok") + styleDim.Render(" · ") + right
	}
	if lipgloss.Width(left)+lipgloss.Width(right) < s.Width {
		return spread(left, right, s.Width)
	}
	// Too narrow for everything: the totals of the history give way first.
	short := styleDim.Render(fmt.Sprintf("sandbox %s ", s.Backend))
	if !s.Enforced {
		short = styleWarn.Render("sandbox not enforced ") // never dropped for room: it is a safety warning
	}
	if lipgloss.Width(left)+lipgloss.Width(short) < s.Width {
		return spread(left, short, s.Width)
	}
	return fit(left, s.Width)
}

func renderFooter(s Screen) string {
	if s.Prompt != "" {
		return fit(styleWarn.Render(" "+s.Prompt)+styleDim.Render("   y yes · any other key no"), s.Width)
	}
	var hint string
	switch {
	case s.Notice != "":
		return spread(styleAccent.Render(" "+s.Notice), styleDim.Render("? help · q quit "), s.Width)
	case s.ShowHelp:
		hint = "? or esc closes help"
	case s.Searching:
		hint = "type to filter by workflow · enter keep · esc clear"
	case s.View == ViewWorkflows:
		hint = "↑↓ select · enter show its runs · 1 runs · r refresh"
	case s.View == ViewCalendar:
		hint = "←→ week · t this week · 1 runs · 2 workflows"
	case s.NeedsYou:
		hint = "this run waits for you: a approve and continue · x reject · v view · ↑↓ select"
	case s.Focus == FocusRuns:
		hint = "↑↓ select · enter steps · v view · f filter · o group · / search · s scheduler"
	case s.Focus == FocusSteps:
		hint = "↑↓ step · v next view · enter into it · esc runs"
	default:
		hint = "↑↓ scroll · v next view · pgup/pgdn page · g/G ends · esc steps"
	}
	return spread(styleDim.Render(" "+hint), styleDim.Render("? help · q quit "), s.Width)
}

func helpLines() []string {
	key := func(k, what string) string {
		return styleKey.Render(fmt.Sprintf("%-14s", k)) + what
	}
	return []string{
		styleHeading.Render("KEYS"), "",
		styleDim.Render("Moving"),
		key("↑ ↓  j k", "move the selection, or scroll the output"),
		key("enter  →  l", "go deeper: runs → steps → output"),
		key("esc  ←  h", "go back"),
		key("tab", "next pane"),
		key("pgup pgdn", "page through the output"),
		key("g  G", "jump to the top or bottom"),
		"",
		styleDim.Render("Views"),
		key("1  2  3", "the Runs, Workflows and Calendar tabs"),
		key("← →  t", "in the calendar: previous or next week, this week"),
		key("f", "filter runs: all → failed → ok → active"),
		key("o", "group runs: day → workflow → harness → state → trigger → origin → none"),
		key("/", "search runs by workflow name"),
		key("v  V", "what the lower pane shows: output → activity → agents → files → timeline → flow"),
		key("a  x", "approve or reject the selected run, when it waits for you"),
		key("s", "turn the scheduler on or off (it asks first)"),
		key("r", "refresh now (it refreshes every second anyway)"),
		key("?", "this help"),
		key("q", "quit"),
		"",
		styleDim.Render("Mouse"),
		key("click", "a tab, a run, a workflow, a step, a view, or the scheduler status"),
		key("wheel", "scroll the list or the output under the pointer"),
		"",
		styleDim.Render("Marks"),
		styleGood.Render("+") + " succeeded   " + styleGood.Render("=") + " cached   " + styleBusy.Render(">") + " running   " +
			styleWait.Render("~") + " waiting on a usage limit",
		styleBad.Render("x") + " failed      " + styleDim.Render("-") + " skipped  " + styleDim.Render("/") + " cancelled " +
			styleDim.Render(".") + " not started",
		styleNeeds.Render("!") + " needs your approval   " + styleGood.Render("^") + " approved, continued in a later run",
		styleDim.Render("A run that stopped while waiting on a usage limit keeps its ~ : the scheduler continues it after the reset."),
		styleDim.Render("A run whose approval has a time limit is ended (/) when nobody answers in time."),
	}
}

// box draws a bordered pane of exactly the given outer size.
func box(lines []string, outerW, outerH int, focused bool) string {
	cw, ch := outerW-4, outerH-2
	if cw < 1 {
		cw = 1
	}
	for len(lines) < ch {
		lines = append(lines, "")
	}
	lines = lines[:ch]
	for i := range lines {
		lines[i] = fit(lines[i], cw)
	}
	st := lipgloss.NewStyle().Border(lipgloss.RoundedBorder()).Padding(0, 1).BorderForeground(colorDim)
	if focused {
		st = st.BorderForeground(colorAccent)
	}
	return st.Render(strings.Join(lines, "\n"))
}

func heading(name string, focused bool) string {
	if focused {
		return styleHeading.Render(name)
	}
	return styleSubtle.Render(name)
}

// ---- the Runs tab ------------------------------------------------------

func renderRunList(s Screen, g Geometry) string {
	cw := g.SideW - 4
	focused := s.Focus == FocusRuns && !s.ShowHelp

	title := heading("RUNS", focused)
	if s.Group != GroupNone {
		title = spread(title, styleDim.Render("by "+s.Group.String()), cw)
	}

	// The filter is shown as the full set of choices with the current one
	// marked, so the f key's next stop is always visible.
	var chips []string
	for f := FilterAll; f < filterCount; f++ {
		if f == s.Filter {
			chips = append(chips, styleChipOn.Render(f.String()))
		} else {
			chips = append(chips, styleDim.Render(f.String()))
		}
	}
	status := strings.Join(chips, " ")
	switch {
	case s.Searching:
		status = styleKey.Render("/"+s.Search) + styleDim.Render("▏")
	case s.Search != "":
		status = spread(status, styleKey.Render("/"+s.Search), cw)
	}

	lines := []string{title, status}
	if len(s.Rows) == 0 {
		why := "no runs yet"
		if s.Totals.Runs > 0 {
			why = "no runs match"
		}
		lines = append(lines, "", styleDim.Render(why))
	}
	for i := g.RowFirst; i < len(s.Rows) && i < g.RowFirst+g.RowsN; i++ {
		row := s.Rows[i]
		if row.Run == nil {
			lines = append(lines, spread(styleGroup.Render("▾ "+truncate(row.Header, cw-3-len([]rune(row.Detail)))), styleDim.Render(row.Detail), cw))
			continue
		}
		lines = append(lines, runRow(*row.Run, s.Summaries[row.Run.ID], s.Notes[row.Run.ID], i == s.RowSel, focused, cw, s.Group == GroupDay, s.Now))
	}
	return box(lines, g.SideW, g.PaneH, focused)
}

// runState is the state a run is shown in. A run parked on a usage limit is
// still "running" in the store; what its reader needs to know is that it waits.
// So is a run that stopped while parked and that the scheduler will continue:
// it is recorded as failed, but nothing went wrong and nothing is lost.
func runState(r store.Run, sum store.RunSummary, note store.RunNote) store.State {
	if r.State == store.StateRunning && sum.Waiting > 0 {
		return store.StateWaiting
	}
	if note.ContinuesAt != nil {
		return store.StateWaiting
	}
	return r.State
}

// runRow is one line of the sidebar. The selection marker is a character and
// not only a colour, so it survives output that carries no styling.
func runRow(r store.Run, sum store.RunSummary, note store.RunNote, selected, focused bool, width int, underDay bool, now time.Time) string {
	marker := "  "
	if selected {
		marker = "▸ "
	}
	state := runState(r, sum, note)
	id := fmt.Sprintf("#%d", r.ID)
	dur := took(r.StartedAt, r.EndedAt, now)
	tail := fmt.Sprintf("%s %6s", startLabel(r.StartedAt, underDay), dur)
	nameW := width - 2 - 2 - len(id) - 1 - 1 - len([]rune(tail))
	if nameW < 4 {
		nameW = 4
	}
	name := fmt.Sprintf("%-*s", nameW, truncate(r.Workflow, nameW))
	if selected {
		st := styleSelectedDim
		if focused {
			st = styleSelected
		}
		return st.Render(fit(marker+glyph(state)+" "+id+" "+name+" "+tail, width))
	}
	return marker + stateStyle(state).Render(glyph(state)) + " " + styleDim.Render(id) + " " + name + " " + styleDim.Render(tail)
}

// runHead is the top of the run pane: title, facts, usage, and what the run
// is waiting for or why it ended. Layout counts these lines to place the
// steps under them, so both go through here.
func runHead(s Screen, cw int) []string {
	run := s.Tree.Run
	sum := s.Summaries[run.ID]
	note := s.Notes[run.ID]
	state := runState(run, sum, note)

	title := styleTitle.Render(fmt.Sprintf("run %d · %s", run.ID, run.Workflow)) + "  " + badge(state)
	facts := []string{"started " + run.StartedAt.Local().Format("Mon Jan 2 2006 15:04:05") + " (" + agoWords(run.StartedAt, s.Now) + ")", "took " + took(run.StartedAt, run.EndedAt, s.Now)}
	if run.Trigger != "" {
		facts = append([]string{run.Trigger + " · from " + originLabel(run)}, facts...)
	}
	if run.PID != 0 && !run.State.Terminal() {
		facts = append(facts, fmt.Sprintf("pid %d", run.PID))
	}
	if run.ResumedFrom != nil {
		facts = append(facts, fmt.Sprintf("resumed from #%d", *run.ResumedFrom))
	}
	if note.ContinuedBy != 0 {
		facts = append(facts, fmt.Sprintf("continued as #%d", note.ContinuedBy))
	}
	lines := []string{title, styleDim.Render(strings.Join(facts, " · ")), usageLine(sum)}
	switch {
	case note.ContinuesAt != nil:
		// The stored error says "interrupted"; what matters is what happens next.
		for _, l := range wrapPlain(continuesLine(*note.ContinuesAt, len(s.Daemons) > 0, s.Now), cw) {
			lines = append(lines, styleWait.Render(l))
		}
	case note.ApproveBy != nil && run.State == store.StateBlocked:
		// said below, with the time left
	case run.Error != "":
		lines = append(lines, styleBad.Render(run.Error))
	}
	if note.WaitsUntil != nil {
		lines = append(lines, styleWait.Render("waiting on a usage limit until "+dueAt(*note.WaitsUntil, s.Now)+"; it carries on by itself"))
	}
	if note.ApproveBy != nil && run.State == store.StateBlocked {
		lines = append(lines, styleNeeds.Render("waits for your approval until "+dueAt(*note.ApproveBy, s.Now)+"; unanswered, the run is ended · a approve · x reject"))
	}

	return lines
}

func runLines(s Screen, g Geometry, cw int) []string {
	switch {
	case s.Totals.Runs == 0:
		return []string{styleDim.Render("Nothing has run yet."), "",
			"Start a workflow with  " + styleKey.Render("cadence run <workflow.yaml>"),
			"or schedule them with  " + styleKey.Render("cadence daemon")}
	case s.RowSel < 0 || s.RowSel >= len(s.Rows) || s.Rows[s.RowSel].Run == nil:
		return []string{styleDim.Render("No run matches the filter. Press f to change it, or esc to clear a search.")}
	case s.Tree == nil:
		return []string{styleDim.Render("loading…")}
	}
	lines := runHead(s, cw)

	cols := stepColumns(cw)
	lines = append(lines, "", heading("STEPS", s.Focus == FocusSteps)+styleDim.Render(stepHeader(cols)))
	var longest time.Duration
	for _, st := range s.Tree.Steps {
		if d := stepTook(st, s.Now); d > longest {
			longest = d
		}
	}
	for i := g.StepFirst; i < len(s.Tree.Steps) && i < g.StepFirst+g.StepRows; i++ {
		lines = append(lines, stepRow(s.Tree.Steps[i], i == s.StepSel, s.Focus == FocusSteps, cols, cw, longest, s.Now))
	}

	// The lower half is one of several views of the run, chosen with v or a
	// click. The per-step views name the step they are about.
	head := paneTabs(s.Pane, s.Focus == FocusOutput)
	about := ""
	if len(s.Tree.Steps) > 0 && s.Pane <= PaneFiles {
		about = s.Tree.Steps[clamp(s.StepSel, 0, len(s.Tree.Steps)-1)].StepID
	}
	if n := len(s.Output); n > g.OutRows && g.OutRows > 0 {
		if about != "" {
			about += " · "
		}
		about += fmt.Sprintf("%d–%d of %d", s.OutScroll+1, min(s.OutScroll+g.OutRows, n), n)
	}
	if lipgloss.Width(head)+len([]rune(about))+1 <= cw {
		head = spread(head, styleDim.Render(about), cw)
	}
	lines = append(lines, "", head)
	for i := s.OutScroll; i < len(s.Output) && i < s.OutScroll+g.OutRows; i++ {
		lines = append(lines, s.Output[i])
	}
	return lines
}

// usageLine is what a run consumed. The cached share is shown apart because
// it is usually most of the input and is billed differently.
func usageLine(sum store.RunSummary) string {
	if sum.TotalTokens() == 0 && sum.CostUSD == 0 {
		return styleDim.Render("no agent calls · " + HarnessOf(sum))
	}
	parts := []string{
		styleDim.Render("tokens ") + styleTokens.Render(tokens(sum.InputTokens)) + styleDim.Render(" in · ") +
			styleTokens.Render(tokens(sum.OutputTokens)) + styleDim.Render(" out · ") +
			styleTokens.Render(tokens(sum.CacheReadTokens+sum.CacheWriteTokens)) + styleDim.Render(" cached"),
		styleCost.Render(money(sum.CostUSD)),
		styleHarness.Render(HarnessOf(sum)),
	}
	if len(sum.Models) > 0 {
		parts = append(parts, styleDim.Render(strings.Join(sum.Models, ", ")))
	}
	return strings.Join(parts, styleDim.Render("  ·  "))
}

// columns says which optional step columns fit, and how wide the name is.
type columns struct {
	name                    int
	kind, tokens, cost, bar bool
	barW                    int
}

func stepColumns(cw int) columns {
	c := columns{name: 12}
	rest := cw - 4 - 12 - 11 - 9 - 8 // marker and glyph, name, state, items, time
	if rest >= 8 {
		c.cost, rest = true, rest-8
	}
	if rest >= 9 {
		c.kind, rest = true, rest-9
	}
	if rest >= 8 {
		c.tokens, rest = true, rest-8
	}
	if rest >= 8 {
		grow := min(rest-8, 10)
		c.name, rest = c.name+grow, rest-grow
	}
	if rest >= 6 {
		c.bar, c.barW = true, min(rest-1, 18)
	}
	return c
}

func stepHeader(c columns) string {
	// The heading itself occupies the first cells of the line; pad from there.
	h := strings.Repeat(" ", 4+c.name+1-len("STEPS")) + fmt.Sprintf("%-10s ", "state")
	if c.kind {
		h += fmt.Sprintf("%-8s ", "kind")
	}
	h += fmt.Sprintf("%-8s %-7s ", "items", "time")
	if c.tokens {
		h += fmt.Sprintf("%7s ", "tokens")
	}
	if c.cost {
		h += fmt.Sprintf("%7s ", "cost")
	}
	return h
}

func stepTook(st store.StepRun, now time.Time) time.Duration {
	if st.StartedAt == nil {
		return 0
	}
	end := now
	if st.EndedAt != nil {
		end = *st.EndedAt
	}
	return end.Sub(*st.StartedAt)
}

func stepRow(st store.StepRun, selected, focused bool, c columns, width int, longest time.Duration, now time.Time) string {
	marker := "  "
	if selected {
		marker = "▸ "
	}
	var cost float64
	var toks, done, waiting, tries int
	kind := ""
	for _, it := range st.Items {
		cost += it.CostUSD
		toks += it.InputTokens + it.OutputTokens + it.CacheReadTokens + it.CacheWriteTokens
		if it.State.OK() && it.State != store.StateSkipped {
			done++
		}
		if it.State == store.StateWaiting {
			waiting++
		}
		if it.Attempt > tries {
			tries = it.Attempt
		}
		if kind == "" {
			kind = it.Harness
		}
	}
	if kind == "" && len(st.Items) > 0 {
		kind = "shell"
		if toks > 0 || cost > 0 {
			kind = "claude"
		}
	}
	state := st.State
	if waiting > 0 {
		state = store.StateWaiting
	}
	items := ""
	if n := len(st.Items); n > 1 {
		items = fmt.Sprintf("%d/%d", done, n)
	}
	if tries > 0 {
		items += fmt.Sprintf(" ↻%d", tries)
	}
	dur := ""
	if st.StartedAt != nil {
		dur = span(stepTook(st, now))
	}

	type cell struct {
		text  string
		style lipgloss.Style
	}
	plain := lipgloss.NewStyle()
	cells := []cell{
		{fmt.Sprintf("%-*s ", c.name, truncate(st.StepID, c.name)), plain},
		{fmt.Sprintf("%-10s ", state), stateStyle(state)},
	}
	if c.kind {
		ks := styleDim
		if kind != "shell" && kind != "" {
			ks = styleHarness
		}
		cells = append(cells, cell{fmt.Sprintf("%-8s ", truncate(kind, 8)), ks})
	}
	cells = append(cells, cell{fmt.Sprintf("%-8s ", truncate(items, 8)), styleDim}, cell{fmt.Sprintf("%-7s ", dur), plain})
	if c.tokens {
		t := ""
		if toks > 0 {
			t = tokens(toks)
		}
		cells = append(cells, cell{fmt.Sprintf("%7s ", t), styleTokens})
	}
	if c.cost {
		m := ""
		if cost > 0 {
			m = money(cost)
		}
		cells = append(cells, cell{fmt.Sprintf("%7s ", m), styleCost})
	}
	if c.bar && longest > 0 {
		// The bar is each step's share of the slowest step's time, which is
		// where a reader looks to see what a run spent its time on.
		n := int(float64(c.barW)*float64(stepTook(st, now))/float64(longest) + 0.5)
		if n == 0 && st.StartedAt != nil {
			n = 1
		}
		cells = append(cells, cell{strings.Repeat("▇", n), stateStyle(state)})
	}

	if selected {
		var b strings.Builder
		b.WriteString(marker + glyph(state) + " ")
		for _, c := range cells {
			b.WriteString(c.text)
		}
		sty := styleSelectedDim
		if focused {
			sty = styleSelected
		}
		return sty.Render(fit(b.String(), width))
	}
	var b strings.Builder
	b.WriteString(marker + stateStyle(state).Render(glyph(state)) + " ")
	for _, c := range cells {
		b.WriteString(c.style.Render(c.text))
	}
	return b.String()
}

func badge(s store.State) string {
	return stateStyle(s).Bold(true).Reverse(true).Render(" " + strings.ToUpper(string(s)) + " ")
}

// ---- the Workflows tab -------------------------------------------------

// spark draws past outcomes as a strip of marks, oldest first. Each mark is
// a different character as well as a different colour.
func spark(states []store.State, width int) string {
	if len(states) > width {
		states = states[len(states)-width:]
	}
	var b strings.Builder
	for _, st := range states {
		ch := "■"
		switch {
		case st == store.StateFailed || st == store.StateCancelled:
			ch = "✗"
		case !st.Terminal():
			ch = "●"
		}
		b.WriteString(stateStyle(st).Render(ch))
	}
	return b.String()
}

func workflowUsage(w Workflow) string {
	if w.Tokens == 0 && w.Cost == 0 {
		return styleDim.Render("no agent calls")
	}
	return styleCost.Render(money(w.Cost)) + styleDim.Render(" · ") + styleTokens.Render(tokens(w.Tokens)+" tokens")
}

func renderWorkflowList(s Screen, g Geometry) string {
	cw := g.SideW - 4
	focused := !s.ShowHelp
	lines := []string{
		heading("WORKFLOWS", focused),
		spread(styleDim.Render("recent runs"), styleDim.Render("next run"), cw),
	}
	if len(s.Workflows) == 0 {
		lines = append(lines, "", styleDim.Render("no workflows yet"))
	}
	for i := g.RowFirst; i < len(s.Workflows) && i < g.RowFirst+g.RowsN; i++ {
		w := s.Workflows[i]
		marker := "  "
		if i == s.WfSel {
			marker = "▸ "
		}
		next := "manual"
		switch {
		case w.Err != "":
			next = "broken"
		case !w.Next.IsZero():
			next = until(w.Next, s.Now)
		case !w.Defined:
			next = "no file"
		}
		const sparkW = 8
		nameW := cw - 2 - 1 - sparkW - 1 - 10
		if nameW < 4 {
			nameW = 4
		}
		name := fmt.Sprintf("%-*s", nameW, truncate(w.Name, nameW))
		strip := spark(w.Recent, sparkW)
		pad := strings.Repeat(" ", sparkW-lipgloss.Width(strip))
		if i == s.WfSel {
			lines = append(lines, styleSelected.Render(marker+name)+" "+strip+pad+" "+styleSelected.Render(fmt.Sprintf("%10s", next)))
			continue
		}
		nextStyle := styleDim
		if !w.Next.IsZero() {
			nextStyle = styleAccent
		}
		if w.Err != "" {
			nextStyle = styleBad
		}
		lines = append(lines, marker+name+" "+strip+pad+" "+nextStyle.Render(fmt.Sprintf("%10s", next)))
	}
	return box(lines, g.SideW, g.PaneH, focused)
}

func workflowLines(s Screen, cw int) []string {
	if len(s.Workflows) == 0 {
		return []string{styleDim.Render("No workflows yet."), "",
			"Put workflow files in the daemon's directory, or run one with",
			styleKey.Render("cadence run <workflow.yaml>")}
	}
	w := s.Workflows[clamp(s.WfSel, 0, len(s.Workflows)-1)]
	label := func(k string) string { return styleDim.Render(fmt.Sprintf("%-10s", k)) }

	title := styleTitle.Render(w.Name)
	if len(w.History) > 0 {
		title += "  " + badge(w.History[0].State)
	} else {
		title += "  " + styleDim.Render("never run")
	}
	lines := []string{title}
	if w.Description != "" {
		lines = append(lines, styleDim.Render(w.Description))
	}

	lines = append(lines, "", styleHeading.Render("CADENCE"))
	switch {
	case w.Err != "":
		lines = append(lines, styleBad.Render("this file does not load: "+w.Err))
	case !w.Defined:
		lines = append(lines, styleDim.Render("not in the workflows directory, so the daemon does not schedule it"))
	case w.Schedule == "":
		lines = append(lines, label("schedule")+"none · manual runs only")
	default:
		zone := "local time"
		if w.Timezone != "" {
			zone = w.Timezone
		}
		lines = append(lines,
			label("schedule")+styleKey.Render(w.Schedule)+styleDim.Render("  ("+zone+")"),
			label("next run")+styleAccent.Render(w.Next.Local().Format("Mon Jan 2 15:04:05"))+styleDim.Render("  "+until(w.Next, s.Now)))
	}
	if w.Defined && w.Err == "" {
		policy := "concurrency " + w.Concurrency
		if w.LimitAction == "fail" {
			policy += " · fails on a usage limit"
		} else {
			policy += " · waits up to " + span(w.LimitMaxWait) + " on a usage limit"
		}
		lines = append(lines, label("policy")+policy)
	}
	if w.Path != "" {
		lines = append(lines, label("file")+styleDim.Render(w.Path))
	}

	lines = append(lines, "", styleHeading.Render("HISTORY"))
	if w.Runs == 0 {
		lines = append(lines, styleDim.Render("no runs recorded"))
	} else {
		done := w.OK + w.Failed
		rate := styleGood
		if w.Failed > 0 {
			rate = styleBusy
		}
		if done > 0 && w.OK*2 < done {
			rate = styleBad
		}
		counts := []string{plural(w.Runs, "run"), styleGood.Render(fmt.Sprintf("%d ok", w.OK))}
		if w.Failed > 0 {
			counts = append(counts, styleBad.Render(fmt.Sprintf("%d failed", w.Failed)))
		}
		if w.Active > 0 {
			counts = append(counts, styleBusy.Render(fmt.Sprintf("%d active", w.Active)))
		}
		lines = append(lines,
			spark(w.Recent, cw),
			strings.Join(counts, styleDim.Render(" · "))+styleDim.Render("   success ")+rate.Render(percent(w.OK, done)),
			styleDim.Render("average ")+span(w.AvgTook)+styleDim.Render("   total ")+workflowUsage(w))
		if w.LastError != "" {
			lines = append(lines, styleDim.Render("last failure: ")+styleBad.Render(w.LastError))
		}
	}

	if len(w.Steps) > 0 {
		lines = append(lines, "", styleHeading.Render("STEPS"))
		for _, st := range w.Steps {
			ks := styleDim
			if st.Kind != "shell" {
				ks = styleHarness
			}
			line := "  " + fmt.Sprintf("%-18s ", truncate(st.ID, 18)) + ks.Render(fmt.Sprintf("%-7s", st.Kind))
			if st.FanOut {
				line += styleDim.Render("fan-out ")
			}
			if len(st.Needs) > 0 {
				line += styleDim.Render("after " + strings.Join(st.Needs, ", "))
			}
			lines = append(lines, line)
		}
	}

	if len(w.History) > 0 {
		lines = append(lines, "", styleHeading.Render("RECENT RUNS"))
		for _, r := range w.History {
			sum := s.Summaries[r.ID]
			state := runState(r, sum, s.Notes[r.ID])
			lines = append(lines, "  "+stateStyle(state).Render(glyph(state)+fmt.Sprintf(" %-10s", state))+
				styleDim.Render(fmt.Sprintf(" #%-5d", r.ID))+fmt.Sprintf(" %-8s", took(r.StartedAt, r.EndedAt, s.Now))+
				styleCost.Render(fmt.Sprintf(" %8s", money(sum.CostUSD)))+styleTokens.Render(fmt.Sprintf(" %7s", tokensOrDash(sum.TotalTokens())))+
				styleDim.Render("  "+r.Trigger+" · "+agoWords(r.StartedAt, s.Now)))
		}
	}
	return lines
}
