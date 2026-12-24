package tui

import (
	"fmt"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/hacKarim/cadence/internal/sandbox"
	"github.com/hacKarim/cadence/internal/store"
)

type tickMsg time.Time

// Model is the Bubble Tea state. It holds no rendering logic of its own: the
// pure functions in this package do that, which is why they are testable.
type Model struct {
	st       *store.Store
	backend  sandbox.Backend
	enforced bool
	dir      string // the workflows directory, for the Workflows tab

	view     View
	showHelp bool

	runs  []store.Run
	sums  map[int64]store.RunSummary
	notes map[int64]store.RunNote
	defs  []Definition
	rows  []Row
	flows []Workflow

	// The selection is a run, not a row: new runs arrive at the top every
	// tick, and the reader must stay on the run they chose. follow is set
	// while the selection rests on the newest run, so the interface tracks
	// live work until the reader picks something older.
	selID  int64
	follow bool
	wfName string
	week   int // the calendar's week, as weeks from this one

	filter    Filter
	group     Group
	search    string
	searching bool

	// ctl starts and stops the scheduler. confirm holds the action waiting
	// for a yes, and notice the outcome of the last one.
	ctl        Control
	confirm    string
	confirmRun int64 // the run an approve or reject question is about
	notice     string

	// pane is what the lower half shows. While paneAuto is set the interface
	// picks: the live activity of an agent that is working, the output of
	// anything else. tail keeps a live view on its newest line until the
	// reader scrolls away from it.
	pane     Pane
	paneAuto bool
	tail     bool
	daemons  []store.Daemon
	acts     map[int64]cachedActivity

	tree          *store.RunTree
	stepSel       int
	focus         Focus
	outScroll     int
	width, height int
	err           error

	// output caches the wrapped output of the selected step. Rendering it
	// means running a markdown renderer, which is too slow to repeat on
	// every one-second refresh of a run that is not changing.
	output    []string
	outputKey string
}

// New builds the model. dir is the directory of workflow files the daemon
// watches; it may be empty.
func New(st *store.Store, backend sandbox.Backend, enforced bool, dir string) Model {
	return Model{st: st, backend: backend, enforced: enforced, dir: dir, width: 100, height: 30, follow: true, paneAuto: true, tail: true}
}

// Init starts the refresh ticker.
func (m Model) Init() tea.Cmd { return tea.Batch(tick(), m.reload) }

func tick() tea.Cmd {
	return tea.Tick(time.Second, func(t time.Time) tea.Msg { return tickMsg(t) })
}

// cachedActivity is an item's parsed log and the stamp of the log it was
// parsed from, so a log is read again only when it has grown.
type cachedActivity struct {
	stamp string
	act   Activity
	ok    bool
}

// Control is how the interface acts on the scheduler. Either function may be
// nil, which turns the s key into an explanation.
type Control struct {
	// StartScheduler starts a scheduler and says how, in words that finish
	// the sentence "scheduler started ".
	StartScheduler func() (how string, err error)
	// StopScheduler asks the scheduler with this pid to stop.
	StopScheduler func(pid int) error
	// Approve continues a run that waits for approval, in a process of its
	// own, and returns where that process logs. Reject ends the run.
	Approve func(runID int64) (logPath string, err error)
	Reject  func(runID int64) error
}

// WithControl returns the model able to start and stop the scheduler.
func (m Model) WithControl(c Control) Model {
	m.ctl = c
	return m
}

// WithRun returns the model opened on one run instead of following the
// newest. Zero keeps the default.
func (m Model) WithRun(id int64) Model {
	if id > 0 {
		m.selID, m.follow = id, false
	}
	return m
}

// schedulerMsg is the outcome of starting or stopping the scheduler.
type schedulerMsg struct{ notice string }

type loadedMsg struct {
	daemons []store.Daemon
	runs    []store.Run
	sums    map[int64]store.RunSummary
	notes   map[int64]store.RunNote
	defs    []Definition
	err     error
}

type treeMsg struct {
	id   int64
	tree *store.RunTree
	err  error
}

// reload reads the run history, what each run used, and the workflow files.
func (m Model) reload() tea.Msg {
	// A run whose process died is closed here, so the list never shows work
	// in progress that nothing is doing. An error only means it is not known.
	_, _ = m.st.SweepInterrupted()
	_, _ = m.st.ExpireBlocked(time.Now())
	runs, err := m.st.ListRuns("", 3000) // enough for the calendar to show past weeks of an every-15-minutes job
	if err != nil {
		return loadedMsg{err: err}
	}
	sums, err := m.st.RunSummaries()
	if err != nil {
		return loadedMsg{err: err}
	}
	var defs []Definition
	if m.dir != "" {
		defs = LoadDefinitions(m.dir)
	}
	daemons, _ := m.st.Daemons()                          // absent is the honest reading of an error here
	notes, _ := m.st.RunNotes(time.Now(), 7*24*time.Hour) // without them the list is still right, only less precise
	return loadedMsg{runs: runs, sums: sums, notes: notes, defs: defs, daemons: daemons}
}

func (m Model) loadTree() tea.Cmd {
	id := m.selID
	if id == 0 || m.st == nil {
		return nil
	}
	return func() tea.Msg {
		tree, err := m.st.RunTree(id)
		return treeMsg{id: id, tree: tree, err: err}
	}
}

// Update handles input and refresh messages.
func (m Model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width, m.height = msg.Width, msg.Height
		m.outputKey = ""
		m.refreshOutput()
	case tickMsg:
		return m, tea.Batch(tick(), m.reload)
	case loadedMsg:
		m.err = msg.err
		if msg.err == nil {
			m.runs, m.sums, m.notes, m.defs, m.daemons = msg.runs, msg.sums, msg.notes, msg.defs, msg.daemons
			m.rebuild()
		}
		return m, m.loadTree()
	case treeMsg:
		if msg.id != m.selID {
			return m, nil // an answer for a run the reader has since left
		}
		if msg.err != nil {
			m.err = msg.err
			return m, nil
		}
		m.tree = msg.tree
		m.refreshOutput()
	case schedulerMsg:
		m.notice = msg.notice
		return m, m.reload
	case tea.KeyMsg:
		return m.key(msg)
	case tea.MouseMsg:
		return m.mouse(msg)
	}
	return m, nil
}

// rebuild recomputes the sidebar from the history and the current filter,
// grouping and search, and puts the selection back on the same run.
func (m *Model) rebuild() {
	now := time.Now()
	m.rows = BuildRows(m.runs, m.sums, m.filter, m.group, m.search, now)
	m.flows = BuildWorkflows(m.defs, m.runs, m.sums, m.notes, now)

	first, found := -1, -1
	for i, r := range m.rows {
		if r.Run == nil {
			continue
		}
		if first < 0 {
			first = i
		}
		if r.Run.ID == m.selID {
			found = i
		}
	}
	pick := found
	if m.follow || found < 0 {
		pick = first
	}
	id := int64(0)
	if pick >= 0 {
		id = m.rows[pick].Run.ID
	}
	m.setRun(id)
	if pick < 0 || pick == first {
		m.follow = true
	}
}

// setRun moves the selection to a run. The steps on screen belong to the
// previous run, so they are dropped: showing them under the new run's row,
// even for a moment, would be showing the wrong run.
func (m *Model) setRun(id int64) {
	if id == m.selID {
		return
	}
	m.selID = id
	m.tree, m.stepSel, m.outScroll, m.tail = nil, 0, 0, true
	m.refreshOutput()
}

func (m Model) rowSel() int {
	for i, r := range m.rows {
		if r.Run != nil && r.Run.ID == m.selID {
			return i
		}
	}
	return -1
}

func (m Model) wfSel() int {
	for i, w := range m.flows {
		if w.Name == m.wfName {
			return i
		}
	}
	return 0
}

func (m Model) key(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	if m.confirm != "" {
		return m.answer(msg.String() == "y" || msg.String() == "Y")
	}
	m.notice = ""
	if m.searching {
		return m.searchKey(msg)
	}
	if m.showHelp {
		switch msg.String() {
		case "q", "ctrl+c":
			return m, tea.Quit
		default:
			m.showHelp = false
		}
		return m, nil
	}
	if m.view == ViewCalendar {
		switch msg.String() {
		case "left", "h", "pgup":
			m.week--
			return m, nil
		case "right", "l", "pgdown", " ":
			m.week++
			return m, nil
		case "t", "home", "g":
			m.week = 0
			return m, nil
		case "esc", "backspace":
			m.view = ViewRuns
			return m, nil
		}
	}
	switch msg.String() {
	case "q", "ctrl+c":
		return m, tea.Quit
	case "?":
		m.showHelp = true
	case "1":
		m.view = ViewRuns
	case "2", "w":
		m.view = ViewWorkflows
	case "3", "c":
		m.view = ViewCalendar
	case "up", "k":
		return m.move(-1)
	case "down", "j":
		return m.move(1)
	case "pgup":
		return m.move(-m.page())
	case "pgdown", " ":
		return m.move(m.page())
	case "g", "home":
		return m.move(-1 << 30)
	case "G", "end":
		return m.move(1 << 30)
	case "enter", "right", "l":
		if m.view == ViewWorkflows {
			return m.openWorkflow()
		}
		if m.focus < FocusOutput && m.tree != nil {
			m.focus++
		}
	case "esc", "backspace", "left", "h":
		switch {
		case m.view == ViewWorkflows:
			m.view = ViewRuns
		case m.focus > FocusRuns:
			m.focus--
		case m.search != "":
			m.search = ""
			m.rebuild()
			return m, m.loadTree()
		}
	case "tab":
		if m.view == ViewRuns {
			m.focus = (m.focus + 1) % 3
		}
	case "shift+tab":
		if m.view == ViewRuns {
			m.focus = (m.focus + 2) % 3
		}
	case "v":
		m.setPane((m.currentPane() + 1) % paneCount)
	case "V":
		m.setPane((m.currentPane() + paneCount - 1) % paneCount)
	case "s":
		m.askScheduler()
	case "a":
		m.askDecision("approve")
	case "x":
		m.askDecision("reject")
	case "f":
		m.view, m.focus = ViewRuns, FocusRuns
		m.filter = (m.filter + 1) % filterCount
		m.rebuild()
		return m, m.loadTree()
	case "o":
		m.view, m.focus = ViewRuns, FocusRuns
		m.group = (m.group + 1) % groupCount
		m.rebuild()
		return m, m.loadTree()
	case "/":
		m.view, m.focus, m.searching = ViewRuns, FocusRuns, true
	case "r":
		return m, m.reload
	}
	return m, nil
}

func (m Model) searchKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	switch msg.Type {
	case tea.KeyEnter:
		m.searching = false
		return m, nil
	case tea.KeyEsc, tea.KeyCtrlC:
		m.searching, m.search = false, ""
	case tea.KeyBackspace:
		if r := []rune(m.search); len(r) > 0 {
			m.search = string(r[:len(r)-1])
		}
	case tea.KeyRunes, tea.KeySpace:
		m.search += string(msg.Runes)
	default:
		return m, nil
	}
	m.rebuild()
	return m, m.loadTree()
}

// openWorkflow shows the selected workflow's runs in the Runs tab.
func (m Model) openWorkflow() (tea.Model, tea.Cmd) {
	if len(m.flows) == 0 {
		return m, nil
	}
	m.search = m.flows[m.wfSel()].Name
	m.view, m.focus, m.filter, m.follow = ViewRuns, FocusRuns, FilterAll, true
	m.rebuild()
	return m, m.loadTree()
}

func (m Model) page() int {
	if m.view == ViewRuns && m.focus == FocusOutput {
		if n := Layout(m.screen()).OutRows - 1; n > 1 {
			return n
		}
	}
	return 10
}

// move shifts the focused list's selection, or scrolls the output.
func (m Model) move(d int) (tea.Model, tea.Cmd) {
	if m.view == ViewWorkflows {
		if len(m.flows) > 0 {
			m.wfName = m.flows[clamp(clampAdd(m.wfSel(), d), 0, len(m.flows)-1)].Name
		}
		return m, nil
	}
	switch m.focus {
	case FocusRuns:
		return m.selectRow(m.stepRuns(d))
	case FocusSteps:
		if m.tree != nil {
			m.selectStep(clamp(clampAdd(m.stepSel, d), 0, len(m.tree.Steps)-1))
		}
	default:
		m.scrollOutput(d)
	}
	return m, nil
}

// stepRuns returns the row d runs away from the selection. Section headers
// are not runs and are stepped over.
func (m Model) stepRuns(d int) int {
	var runs []int
	at := 0
	for i, r := range m.rows {
		if r.Run == nil {
			continue
		}
		if r.Run.ID == m.selID {
			at = len(runs)
		}
		runs = append(runs, i)
	}
	if len(runs) == 0 {
		return -1
	}
	return runs[clamp(clampAdd(at, d), 0, len(runs)-1)]
}

func (m Model) selectRow(i int) (tea.Model, tea.Cmd) {
	if i < 0 || i >= len(m.rows) || m.rows[i].Run == nil {
		return m, nil
	}
	first := -1
	for j, r := range m.rows {
		if r.Run != nil {
			first = j
			break
		}
	}
	m.follow = i == first
	if m.rows[i].Run.ID == m.selID {
		return m, nil
	}
	m.setRun(m.rows[i].Run.ID)
	return m, m.loadTree()
}

func (m *Model) selectStep(i int) {
	if i != m.stepSel {
		m.stepSel, m.outScroll, m.tail = i, 0, true
		m.refreshOutput()
	}
}

func (m *Model) scrollOutput(d int) {
	last := len(m.output) - Layout(m.screen()).OutRows
	m.outScroll = clamp(clampAdd(m.outScroll, d), 0, last)
	m.tail = m.outScroll >= last
}

func (m Model) mouse(msg tea.MouseMsg) (tea.Model, tea.Cmd) {
	hit := HitTest(m.screen(), msg.X, msg.Y)
	wheel := 0
	switch msg.Button {
	case tea.MouseButtonWheelUp:
		wheel = -1
	case tea.MouseButtonWheelDown:
		wheel = 1
	}
	if wheel != 0 {
		switch hit.Zone {
		case ZoneSide:
			if m.view == ViewRuns {
				m.focus = FocusRuns
			}
			return m.move(wheel)
		case ZoneSteps, ZoneOutput:
			m.scrollOutput(wheel * 3)
		}
		return m, nil
	}
	if msg.Button != tea.MouseButtonLeft || msg.Action != tea.MouseActionPress {
		return m, nil
	}
	m.confirm, m.notice = "", "" // a click elsewhere is a no
	m.showHelp = false
	switch hit.Zone {
	case ZoneTab:
		m.view = hit.Tab
	case ZoneSide:
		if m.view == ViewWorkflows {
			if hit.Index >= 0 && hit.Index < len(m.flows) {
				m.wfName = m.flows[hit.Index].Name
			}
			return m, nil
		}
		m.focus = FocusRuns
		return m.selectRow(hit.Index)
	case ZoneSteps:
		m.focus = FocusSteps
		if hit.Index >= 0 {
			m.selectStep(hit.Index)
		}
	case ZoneOutput:
		m.focus = FocusOutput
	case ZonePane:
		m.setPane(Pane(hit.Index))
	case ZoneScheduler:
		m.askScheduler()
	}
	return m, nil
}

// refreshOutput rebuilds the selected step's output when what it is drawn
// from has changed.
func (m *Model) refreshOutput() {
	if m.tree == nil || len(m.tree.Steps) == 0 {
		m.output, m.outputKey = nil, ""
		return
	}
	m.stepSel = clamp(m.stepSel, 0, len(m.tree.Steps)-1)
	step := m.tree.Steps[m.stepSel]
	g := Layout(m.screen())
	width := g.MainW - 4
	key := fmt.Sprintf("%d/%s/%s/%d/%d", m.tree.Run.ID, step.StepID, step.State, width, len(step.Items))
	for _, it := range step.Items {
		key += fmt.Sprintf("/%s:%d:%d", it.State, len(it.Result)+len(it.Excerpt), len(it.Error))
	}
	pane := m.currentPane()
	live := !m.tree.Run.State.Terminal()
	if pane == PaneOutput {
		if key != m.outputKey {
			m.output, m.outputKey = OutputLines(step, width), key
		}
	} else {
		// The other views are cheap to draw and show durations that move
		// while the run does, so they are rebuilt whenever the run is live.
		key = fmt.Sprintf("%s/%s/%d", key, pane, m.stepSel)
		if live || key != m.outputKey {
			m.output, m.outputKey = m.paneLines(pane, step, width), key
		}
	}
	last := len(m.output) - g.OutRows
	if live && m.tail && pane == PaneActivity {
		m.outScroll = last // follow the newest line of work in progress
	}
	m.outScroll = clamp(m.outScroll, 0, last)
}

// currentPane is the pane on screen: the reader's choice, or the automatic
// one for the selected step.
func (m Model) currentPane() Pane {
	if !m.paneAuto || m.tree == nil || len(m.tree.Steps) == 0 {
		return m.pane
	}
	return AutoPane(m.tree.Steps[clamp(m.stepSel, 0, len(m.tree.Steps)-1)])
}

// setPane shows a pane because the reader asked for it, which ends the
// automatic choice.
func (m *Model) setPane(p Pane) {
	m.view = ViewRuns
	m.pane, m.paneAuto, m.outScroll, m.tail, m.outputKey = p, false, 0, true, ""
	m.refreshOutput()
}

// activities reads the logs of the given steps' items, reusing what was
// read before from a log that has not changed.
func (m *Model) activities(steps []store.StepRun) Activities {
	if m.acts == nil {
		m.acts = map[int64]cachedActivity{}
	}
	out := Activities{}
	for _, st := range steps {
		if stepKind(st) == "shell" {
			continue
		}
		for _, it := range st.Items {
			stamp := logStamp(it)
			c, ok := m.acts[it.ID]
			if !ok || c.stamp != stamp {
				c = cachedActivity{stamp: stamp}
				c.act, c.ok = ItemActivity(it)
				m.acts[it.ID] = c
			}
			if c.ok {
				out[it.ID] = c.act
			}
		}
	}
	return out
}

// paneLines draws one of the views that are not a step's plain output.
func (m *Model) paneLines(pane Pane, step store.StepRun, width int) []string {
	now := time.Now()
	switch pane {
	case PaneTimeline:
		return TimelineLines(m.tree, m.activities(m.tree.Steps), m.stepSel, width, now)
	case PaneFlow:
		var def *Definition
		for i := range m.defs {
			if m.defs[i].Name == m.tree.Run.Workflow && m.defs[i].Err == "" {
				def = &m.defs[i]
			}
		}
		return FlowLines(m.tree, def, m.stepSel, width, now)
	}
	if pane == PaneFiles {
		var def *DefinitionStep
		for i := range m.defs {
			if m.defs[i].Name != m.tree.Run.Workflow || m.defs[i].Err != "" {
				continue
			}
			for k := range m.defs[i].Steps {
				if m.defs[i].Steps[k].ID == step.StepID {
					def = &m.defs[i].Steps[k]
				}
			}
		}
		return FileLines(step, def, m.activities([]store.StepRun{step}), width)
	}
	return stepActivityLines(step, m.activities([]store.StepRun{step}), pane, width, now)
}

func (m Model) screen() Screen {
	return Screen{
		Width: m.width, Height: m.height, View: m.view, ShowHelp: m.showHelp,
		Rows: m.rows, RowSel: m.rowSel(), Summaries: m.sums, Notes: m.notes,
		Tree: m.tree, StepSel: m.stepSel, Pane: m.currentPane(), Daemons: m.daemons, Output: m.output, OutScroll: m.outScroll, Focus: m.focus,
		Filter: m.filter, Group: m.group, Search: m.search, Searching: m.searching,
		Workflows: m.flows, WfSel: m.wfSel(),
		Week: m.week, Defs: m.defs, Runs: m.runs,
		Prompt: m.prompt(), Notice: m.notice, NeedsYou: m.needsYou(),
		Totals:  Sum(m.runs, m.sums).WithNotes(m.runs, m.notes),
		Backend: m.backend, Enforced: m.enforced, Now: time.Now(), Err: m.err,
	}
}

// View renders the current screen.
func (m Model) View() string { return Render(m.screen()) }

// clampAdd adds without overflowing, so "jump to the end" can be expressed
// as a very large step.
func clampAdd(v, d int) int {
	const big = 1 << 30
	if d >= big {
		return big
	}
	if d <= -big {
		return 0
	}
	return v + d
}

func clamp(v, lo, hi int) int {
	if hi < lo {
		return lo
	}
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

// askScheduler begins turning the scheduler on or off. Both change what the
// machine does unattended, so both wait for a yes.
func (m *Model) askScheduler() {
	m.notice = ""
	switch {
	case len(m.daemons) == 0 && m.ctl.StartScheduler == nil, len(m.daemons) > 0 && m.ctl.StopScheduler == nil:
		m.notice = "the scheduler cannot be controlled from here; use cadence daemon"
	case len(m.daemons) == 0:
		m.confirm = "start"
	case m.daemons[0].Origin == store.OriginDaemonService:
		// The service manager would start it again at once.
		m.notice = "the scheduler runs as a service; turn it off with: cadence daemon uninstall"
	default:
		m.confirm = "stop"
	}
}

// selectedRun is the run the selection rests on, if any.
func (m Model) selectedRun() *store.Run {
	for i := range m.runs {
		if m.runs[i].ID == m.selID {
			return &m.runs[i]
		}
	}
	return nil
}

// needsYou reports whether the selected run waits for approval.
func (m Model) needsYou() bool {
	r := m.selectedRun()
	return r != nil && r.State == store.StateBlocked && m.view == ViewRuns
}

// blockedNote says what the selected run is asking, from the step that
// stopped it.
func (m Model) blockedNote() string {
	if m.tree == nil {
		return ""
	}
	for _, st := range m.tree.Steps {
		if st.State == store.StateBlocked {
			return fmt.Sprintf("(step %s — %s)", st.StepID, st.Note)
		}
	}
	return ""
}

// askDecision begins approving or rejecting the selected run. Both act on
// the world outside the interface, so both wait for a yes.
func (m *Model) askDecision(action string) {
	m.notice = ""
	switch {
	case !m.needsYou():
		m.notice = "the selected run is not waiting for approval"
	case m.ctl.Approve == nil || m.ctl.Reject == nil:
		m.notice = fmt.Sprintf("use: cadence %s %d", action, m.selID)
	default:
		m.confirm, m.confirmRun = action, m.selID
	}
}

// prompt is the question on screen while an action waits for its answer.
func (m Model) prompt() string {
	switch m.confirm {
	case "start":
		n := 0
		for _, d := range m.defs {
			if d.Schedule != "" && d.Err == "" {
				n++
			}
		}
		return fmt.Sprintf("Start the scheduler? %s will run on schedule.", plural(n, "workflow"))
	case "approve":
		return fmt.Sprintf("Approve run %d and continue it? %s", m.confirmRun, m.blockedNote())
	case "reject":
		return fmt.Sprintf("Reject run %d? Nothing will continue from it.", m.confirmRun)
	case "stop":
		if len(m.daemons) == 0 {
			return "The scheduler has stopped by itself."
		}
		q := fmt.Sprintf("Stop the scheduler (pid %d)?", m.daemons[0].PID)
		active := 0
		for _, r := range m.runs {
			if !r.State.Terminal() && r.Trigger == "schedule" {
				active++
			}
		}
		if active > 0 {
			q += fmt.Sprintf(" %s it is running will be cancelled.", plural(active, "run"))
		}
		return q
	}
	return ""
}

// answer carries out, or drops, the action that was waiting.
func (m Model) answer(yes bool) (tea.Model, tea.Cmd) {
	action := m.confirm
	m.confirm = ""
	if !yes {
		return m, nil
	}
	ctl := m.ctl
	id := m.confirmRun
	switch {
	case action == "approve":
		m.notice = fmt.Sprintf("approving run %d…", id)
		return m, func() tea.Msg {
			logPath, err := ctl.Approve(id)
			if err != nil {
				return schedulerMsg{fmt.Sprintf("could not approve run %d: %v", id, err)}
			}
			return schedulerMsg{fmt.Sprintf("run %d approved; it continues as a new run (log: %s)", id, logPath)}
		}
	case action == "reject":
		return m, func() tea.Msg {
			if err := ctl.Reject(id); err != nil {
				return schedulerMsg{fmt.Sprintf("could not reject run %d: %v", id, err)}
			}
			return schedulerMsg{fmt.Sprintf("run %d rejected", id)}
		}
	case action == "start":
		m.notice = "starting the scheduler…"
		return m, func() tea.Msg {
			how, err := ctl.StartScheduler()
			if err != nil {
				return schedulerMsg{"could not start the scheduler: " + err.Error()}
			}
			return schedulerMsg{"scheduler started " + how}
		}
	case action == "stop" && len(m.daemons) > 0:
		pid := m.daemons[0].PID
		m.notice = "stopping the scheduler…"
		return m, func() tea.Msg {
			if err := ctl.StopScheduler(pid); err != nil {
				return schedulerMsg{"could not stop the scheduler: " + err.Error()}
			}
			return schedulerMsg{"scheduler asked to stop"}
		}
	}
	return m, nil
}

// Run starts the interactive interface.
func Run(st *store.Store, backend sandbox.Backend, enforced bool, dir string, ctl Control, focus int64) error {
	p := tea.NewProgram(New(st, backend, enforced, dir).WithControl(ctl).WithRun(focus), tea.WithAltScreen(), tea.WithMouseCellMotion())
	_, err := p.Run()
	return err
}
