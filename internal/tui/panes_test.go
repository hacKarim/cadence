package tui

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/hacKarim/cadence/internal/jail"
	"github.com/hacKarim/cadence/internal/store"
)

func sampleActivity(t *testing.T) Activity {
	t.Helper()
	f, err := os.Open("testdata/agent-stream.ndjson")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	return ParseActivity(f)
}

func TestParseActivityReadsToolsTextAndSubAgents(t *testing.T) {
	act := sampleActivity(t)
	if !act.Done || act.Failed || act.Turns != 3 || act.Model != "claude-haiku-5-5" || act.Session != "sess-1" || act.Tools != 3 {
		t.Errorf("done=%v failed=%v turns=%d model=%q session=%q tools=%d", act.Done, act.Failed, act.Turns, act.Model, act.Session, act.Tools)
	}
	var kinds []EventKind
	for _, ev := range act.Events {
		kinds = append(kinds, ev.Kind)
	}
	want := []EventKind{EventTool, EventSpawn, EventTool, EventText, EventResult}
	if len(kinds) != len(want) {
		t.Fatalf("events = %v, want %v (an allowed rate-limit event and an empty thought are not activity)", kinds, want)
	}
	for i := range want {
		if kinds[i] != want[i] {
			t.Fatalf("events = %v, want %v", kinds, want)
		}
	}
	first, inner := act.Events[0], act.Events[2]
	if first.Tool != "Bash" || first.Text != "echo one" || !first.Done || first.Failed || first.End.Sub(first.At) != 500*time.Millisecond {
		t.Errorf("first tool call = %+v", first)
	}
	if inner.Agent != "t2" || !inner.Failed {
		t.Errorf("the sub-agent's tool call = %+v; want it attributed to t2 and failed", inner)
	}
	if act.Events[3].Text != "one two" {
		t.Errorf("text = %q, want it on one line", act.Events[3].Text)
	}
	if len(act.Agents) != 1 {
		t.Fatalf("sub-agents = %d, want 1", len(act.Agents))
	}
	a := act.Agents[0]
	if a.Description != "Run echo two" || a.Type != "general-purpose" || a.Status != "completed" || a.Tokens != 21268 ||
		a.ToolUses != 1 || a.Duration != 1709*time.Millisecond || a.Summary != "two" || a.Background {
		t.Errorf("sub-agent = %+v", a)
	}
}

func TestParseActivityOfALogStillBeingWritten(t *testing.T) {
	b, err := os.ReadFile("testdata/agent-stream.ndjson")
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.SplitAfter(string(b), "\n")
	// Up to the sub-agent's first tool call, then half of the next line.
	partial := strings.Join(lines[:10], "") + lines[10][:40]
	act := ParseActivity(strings.NewReader(partial))
	if act.Done || len(act.Agents) != 1 || !act.Agents[0].Running() || act.Agents[0].LastTool != "Bash" {
		t.Fatalf("partial log: done=%v agents=%+v; want one sub-agent still running", act.Done, act.Agents)
	}
	if last := act.Events[len(act.Events)-1]; last.Done || last.Agent != "t2" {
		t.Errorf("last event = %+v, want the sub-agent's unfinished tool call", last)
	}
	out := strings.Join(ActivityLines(act, true, 100, time.Date(2026, 12, 22, 19, 25, 50, 0, time.UTC)), "\n")
	for _, want := range []string{"echo one", "◆", "Run echo two", "│ ", "running 3.3s", "working…"} {
		if !strings.Contains(out, want) {
			t.Errorf("live activity lacks %q:\n%s", want, out)
		}
	}
}

func TestParseActivityReadsTheOlderArrayForm(t *testing.T) {
	b, _ := os.ReadFile("testdata/agent-stream.ndjson")
	array := "[" + strings.Join(strings.Split(strings.TrimSpace(string(b)), "\n"), ",") + "]"
	if act := ParseActivity(strings.NewReader(array)); !act.Done || len(act.Events) != 5 {
		t.Errorf("array form: done=%v events=%d, want the same 5 events", act.Done, len(act.Events))
	}
	if act := ParseActivity(strings.NewReader("host: Mac\ntime: now\n")); act.Done || len(act.Events) != 0 {
		t.Errorf("a shell step's output was read as activity: %+v", act)
	}
	if act := ParseActivity(strings.NewReader("")); len(act.Events) != 0 {
		t.Error("an empty log produced events")
	}
}

func noWiderThan(t *testing.T, name string, lines []string, width int) {
	t.Helper()
	for _, l := range lines {
		if w := lipgloss.Width(l); w > width {
			t.Errorf("%s: a line is %d wide, over %d: %q", name, w, width, l)
		}
	}
}

func TestActivityAndAgentViews(t *testing.T) {
	act := sampleActivity(t)
	now := time.Date(2026, 12, 22, 19, 26, 0, 0, time.UTC)
	for _, w := range []int{40, 70, 120} {
		noWiderThan(t, "activity", ActivityLines(act, false, w, now), w)
		noWiderThan(t, "agents", AgentLines(act, false, w, now), w)
	}
	feed := strings.Join(ActivityLines(act, false, 100, now), "\n")
	for _, want := range []string{"+ Bash", "echo one", "500ms", "x Bash", "error", "» one two", "■ finished · 3 turns · 3 tool calls · $0.0069"} {
		if !strings.Contains(feed, want) {
			t.Errorf("activity lacks %q:\n%s", want, feed)
		}
	}
	agents := strings.Join(AgentLines(act, false, 110, now), "\n")
	for _, want := range []string{"main agent", "+ done", "2 tool calls", "session sess-1", "SUB-AGENTS  1", "└─ + Run echo two", "general-purpose", "completed · 1.7s", "21.3k tok · 1 tool call · foreground · reported: two"} {
		if !strings.Contains(agents, want) {
			t.Errorf("agents view lacks %q:\n%s", want, agents)
		}
	}
}

func timedTree() (*store.RunTree, Activities) {
	at := func(ms int) *time.Time {
		t := time.Date(2026, 12, 22, 19, 25, 40, 0, time.UTC).Add(time.Duration(ms) * time.Millisecond)
		return &t
	}
	tr := &store.RunTree{
		Run: store.Run{ID: 9, Workflow: "demo", State: store.StateSucceeded, StartedAt: *at(0), EndedAt: at(10000)},
		Steps: []store.StepRun{
			{StepID: "gather", State: store.StateSucceeded, StartedAt: at(0), EndedAt: at(1000), Items: []store.StepItem{{ID: 1, Harness: "shell", State: store.StateSucceeded}}},
			{StepID: "fetch", State: store.StateFailed, StartedAt: at(0), EndedAt: at(2000), Items: []store.StepItem{{ID: 2, Harness: "shell", State: store.StateFailed}}},
			{StepID: "summarise", State: store.StateSucceeded, StartedAt: at(2000), EndedAt: at(9000), Items: []store.StepItem{{ID: 3, Harness: "claude", State: store.StateSucceeded}}},
			{StepID: "publish", State: store.StatePending},
		},
	}
	return tr, Activities{3: {Agents: []SubAgent{{ID: "t2", Description: "Run echo two", Status: "completed", Start: *at(5000), End: *at(7000)}}}}
}

func TestTimelinePlacesStepsAndSubAgentsOnOneAxis(t *testing.T) {
	tr, acts := timedTree()
	now := tr.Run.EndedAt.Add(time.Hour)
	for _, w := range []int{50, 80, 130} {
		noWiderThan(t, "timeline", TimelineLines(tr, acts, 2, w, now), w)
	}
	lines := TimelineLines(tr, acts, 2, 28+100, now) // a 100-cell axis: one cell is 100ms
	plain := make([]string, len(lines))
	for i, l := range lines {
		plain[i] = stripStyle(l)
	}
	if len(plain) != 7 {
		t.Fatalf("timeline has %d lines, want an axis, a scale, four steps and one sub-agent:\n%s", len(plain), strings.Join(plain, "\n"))
	}
	bars := func(l, ch string) (from, n int) {
		r := []rune(l)[19:119] // after the 18-cell name and a space
		from = -1
		for i, c := range r {
			if string(c) == ch {
				if from < 0 {
					from = i
				}
				n++
			}
		}
		return from, n
	}
	for _, c := range []struct {
		line     int
		ch       string
		from, n  int
		contains string
	}{
		{2, "█", 0, 10, "gather"}, {3, "█", 0, 20, "x fetch"}, {4, "█", 20, 70, "▸ + summarise"}, {5, "▓", 50, 20, "↳ Run echo two"},
	} {
		from, n := bars(plain[c.line], c.ch)
		if from != c.from || n != c.n || !strings.Contains(plain[c.line], c.contains) {
			t.Errorf("line %d: bar starts at %d and is %d long, want %d and %d, with %q:\n%s", c.line, from, n, c.from, c.n, c.contains, plain[c.line])
		}
	}
	if _, n := bars(plain[6], "█"); n != 0 || !strings.Contains(plain[6], "publish") {
		t.Errorf("a step that has not run has a bar:\n%s", plain[6])
	}
}

func TestFlowDrawsTheGraphByStage(t *testing.T) {
	tr, _ := timedTree()
	def := &Definition{Name: "demo", Steps: []DefinitionStep{
		{ID: "gather"}, {ID: "fetch"}, {ID: "summarise", Needs: []string{"gather", "fetch"}}, {ID: "publish", Needs: []string{"summarise"}},
	}}
	now := *tr.Run.EndedAt
	wide := FlowLines(tr, def, 0, 100, now)
	noWiderThan(t, "flow", wide, 100)
	text := stripStyle(strings.Join(wide, "\n"))
	for _, want := range []string{"4 steps · 3 stages", "│ + gather", "│ x fetch", "──▶ │ + summarise", "──▶ │ . publish", "shell 1.0s", "claude 7.0s", "NEEDS", "summarise ← gather, fetch", "publish ← summarise"} {
		if !strings.Contains(text, want) {
			t.Errorf("flow lacks %q:\n%s", want, text)
		}
	}
	narrow := FlowLines(tr, def, 0, 30, now)
	noWiderThan(t, "narrow flow", narrow, 30)
	if text := stripStyle(strings.Join(narrow, "\n")); !strings.Contains(text, " 1 │ + gather") || !strings.Contains(text, "↓") || !strings.Contains(text, " 3 │ . publish") {
		t.Errorf("narrow flow is not drawn top to bottom:\n%s", text)
	}
	unknown := stripStyle(strings.Join(FlowLines(tr, nil, 0, 200, now), "\n"))
	if !strings.Contains(unknown, "not in the watched directory") || strings.Contains(unknown, "NEEDS") {
		t.Errorf("a run without its workflow file claims a graph:\n%s", unknown)
	}
}

func stripStyle(s string) string {
	var b strings.Builder
	in := false
	for _, r := range s {
		switch {
		case r == 0x1b:
			in = true
		case in:
			if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') {
				in = false
			}
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}

// liveModel is a model whose selected run has an agent step at work, with a
// real log on disk for it.
func liveModel(t *testing.T) Model {
	t.Helper()
	jailDir := filepath.Join(t.TempDir(), "jail")
	meta := jail.MetaDirFor(jailDir)
	if err := os.MkdirAll(meta, 0o750); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile("testdata/agent-stream.ndjson")
	lines := strings.SplitAfter(string(b), "\n")
	if err := os.WriteFile(filepath.Join(meta, "stdout.log"), []byte(strings.Join(lines[:10], "")), 0o600); err != nil {
		t.Fatal(err)
	}
	m := loadedModel()
	started := time.Now().Add(-time.Minute)
	m.tree.Steps[1] = store.StepRun{StepID: "analyse", State: store.StateRunning, StartedAt: &started, Items: []store.StepItem{
		{ID: 77, State: store.StateRunning, Harness: "claude", JailDir: jailDir},
	}}
	m.defs = []Definition{{Name: m.tree.Run.Workflow, Steps: []DefinitionStep{
		{ID: "screen"}, {ID: "analyse", Needs: []string{"screen"}}, {ID: "challenge", Needs: []string{"analyse"}}, {ID: "publish", Needs: []string{"challenge"}},
	}}}
	return m
}

func TestTheLowerPaneFollowsAnAgentAtWorkAndSwitchesOnV(t *testing.T) {
	m := liveModel(t)
	if m.currentPane() != PaneOutput {
		t.Fatalf("pane for a finished shell step = %s, want output", m.currentPane())
	}
	m = press(press(m, "enter"), "down") // into the steps, onto the agent step
	if m.currentPane() != PaneActivity {
		t.Fatalf("pane for an agent step at work = %s, want activity", m.currentPane())
	}
	view := m.View()
	for _, want := range []string{"echo one", "Run echo two", "working…"} {
		if !strings.Contains(view, want) {
			t.Errorf("live activity lacks %q:\n%s", want, view)
		}
	}
	for _, c := range []struct {
		pane Pane
		want string
	}{{PaneAgents, "SUB-AGENTS  1 · 1 running"}, {PaneFiles, "FOLDER"}, {PaneTimeline, "↳ Run echo two"}, {PaneFlow, "analyse ← screen"}, {PaneOutput, " output "}} {
		m = press(m, "v")
		if m.currentPane() != c.pane || !strings.Contains(m.View(), c.want) {
			t.Errorf("after v: pane = %s, want %s showing %q:\n%s", m.currentPane(), c.pane, c.want, m.View())
		}
	}
	if m = press(m, "V"); m.currentPane() != PaneFlow {
		t.Errorf("after V: pane = %s, want flow", m.currentPane())
	}
	// Having chosen, the reader keeps their view on other steps too.
	if m = press(m, "up"); m.currentPane() != PaneFlow {
		t.Errorf("the chosen pane was dropped on another step: %s", m.currentPane())
	}
}

func TestClickingAViewTabShowsIt(t *testing.T) {
	m := liveModel(t)
	g := Layout(m.screen())
	x := g.MainX + 2 + lipgloss.Width(paneLabel(PaneOutput)+paneLabel(PaneActivity)+paneLabel(PaneAgents)+paneLabel(PaneFiles)) + 2
	if hit := HitTest(m.screen(), x, g.OutY-1); hit.Zone != ZonePane || Pane(hit.Index) != PaneTimeline {
		t.Fatalf("hit = %+v, want the timeline tab", hit)
	}
	if m = clickAt(m, x, g.OutY-1); m.currentPane() != PaneTimeline {
		t.Errorf("after the click: pane = %s, want timeline", m.currentPane())
	}
	if hit := HitTest(m.screen(), g.MainX+g.MainW-4, g.OutY-1); hit.Zone != ZoneOutput {
		t.Errorf("right of the tabs: hit = %+v, want the pane itself", hit)
	}
}

func TestEveryViewKeepsTheFrameExact(t *testing.T) {
	for _, size := range [][2]int{{60, 16}, {80, 24}, {100, 30}, {160, 50}} {
		m := liveModel(t)
		m.width, m.height = size[0], size[1]
		m = press(press(m, "enter"), "down")
		for p := PaneOutput; p < paneCount; p++ {
			m.setPane(p)
			lines := strings.Split(m.View(), "\n")
			if len(lines) != size[1] {
				t.Errorf("%dx%d %s: %d lines", size[0], size[1], p, len(lines))
			}
			for _, l := range lines {
				if w := lipgloss.Width(l); w != size[0] {
					t.Errorf("%dx%d %s: a line is %d wide: %q", size[0], size[1], p, w, l)
					break
				}
			}
		}
	}
}

func TestRunsGroupByWhereTheyWereStarted(t *testing.T) {
	now := time.Now()
	runs := []store.Run{
		{ID: 5, Workflow: "a", State: store.StateSucceeded, Trigger: "manual", Origin: store.OriginTerminal, StartedAt: now},
		{ID: 4, Workflow: "a", State: store.StateSucceeded, Trigger: "schedule", Origin: store.OriginDaemonService, StartedAt: now},
		{ID: 3, Workflow: "a", State: store.StateSucceeded, Trigger: "schedule", Origin: store.OriginDaemonTerminal, StartedAt: now},
		{ID: 2, Workflow: "a", State: store.StateSucceeded, Trigger: "manual", Origin: store.OriginBackground, StartedAt: now},
		{ID: 1, Workflow: "a", State: store.StateSucceeded, Trigger: "schedule", StartedAt: now},
	}
	var headers []string
	for _, r := range BuildRows(runs, nil, FilterAll, GroupOrigin, "", now) {
		if r.Run == nil {
			headers = append(headers, r.Header)
		}
	}
	want := "terminal | daemon as a service | daemon in a terminal | background | daemon"
	if got := strings.Join(headers, " | "); got != want {
		t.Errorf("origin sections = %q, want %q", got, want)
	}
}

func TestHeaderSaysWhetherASchedulerIsUp(t *testing.T) {
	s := testScreen(160, 30)
	if out := Render(s); !strings.Contains(out, "○ scheduler off") {
		t.Errorf("header does not say that nothing is scheduling:\n%s", strings.Split(out, "\n")[0])
	}
	s.Daemons = []store.Daemon{{PID: 1, Origin: store.OriginDaemonTerminal, StartedAt: s.Now.Add(-2 * time.Hour)}}
	if out := Render(s); !strings.Contains(out, "● scheduler up · terminal · 2h00m") {
		t.Errorf("header does not show the scheduler:\n%s", strings.Split(out, "\n")[0])
	}
}

func TestFilesViewShowsTheFolderTheChangesAndTheAgentsFileTools(t *testing.T) {
	j, err := jail.Create(t.TempDir(), "report", 0)
	if err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(j.Work, "brief.md"), []byte("brief"), 0o600)
	os.WriteFile(filepath.Join(j.Work, "notes.md"), []byte("old"), 0o600)
	staged, _ := j.RecordStaged()
	os.WriteFile(filepath.Join(j.Out, "report.md"), []byte(strings.Repeat("x", 2048)), 0o600)
	os.WriteFile(filepath.Join(j.Work, "notes.md"), []byte("new and longer"), 0o600)
	if err := j.RecordChanges(staged); err != nil {
		t.Fatal(err)
	}
	stream := strings.Join([]string{
		`{"type":"system","subtype":"init","session_id":"s"}`,
		`{"type":"assistant","message":{"content":[{"type":"tool_use","id":"a","name":"Read","input":{"file_path":"` + filepath.Join(j.Work, "brief.md") + `"}},{"type":"tool_use","id":"b","name":"Read","input":{"file_path":"` + filepath.Join(j.Work, "brief.md") + `"}}]}}`,
		`{"type":"assistant","message":{"content":[{"type":"tool_use","id":"c","name":"Write","input":{"file_path":"` + filepath.Join(j.Out, "report.md") + `","content":"x"}}]}}`,
		`{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"c","content":"File created successfully at: out/report.md"}]}}`,
		`{"type":"assistant","message":{"content":[{"type":"tool_use","id":"d","name":"Edit","input":{"file_path":"/etc/hosts","old_string":"a","new_string":"b"}}]}}`,
		`{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"d","is_error":true,"content":"permission denied"}]}}`,
		`{"type":"assistant","parent_tool_use_id":"z","message":{"content":[{"type":"tool_use","id":"e","name":"Grep","input":{"pattern":"TODO"}},{"type":"tool_use","id":"f","name":"Bash","input":{"command":"cat brief.md"}}]}}`,
	}, "\n")
	act := ParseActivity(strings.NewReader(stream))
	calls := FileCalls(act)
	var got []string
	for _, c := range calls {
		got = append(got, fmt.Sprintf("%s %s x%d sub=%v", c.Op, filepath.Base(c.Path), c.Count, c.ByAgent))
	}
	want := "read brief.md x2 sub=false | created report.md x1 sub=false | failed hosts x1 sub=false | searched TODO x1 sub=true"
	if strings.Join(got, " | ") != want {
		t.Errorf("file calls = %q\nwant %q (a shell command is not a file call)", strings.Join(got, " | "), want)
	}

	step := store.StepRun{StepID: "report", State: store.StateSucceeded, Items: []store.StepItem{{ID: 5, State: store.StateSucceeded, Harness: "claude", JailDir: j.Out}}}
	def := &DefinitionStep{ID: "report", Kind: "claude", Allow: []string{"~/reports"}}
	for _, w := range []int{40, 90, 140} {
		noWiderThan(t, "files", FileLines(step, def, Activities{5: act}, w), w)
	}
	text := stripStyle(strings.Join(FileLines(step, def, Activities{5: act}, 300), "\n"))
	for _, want := range []string{
		"FOLDER    " + j.Work, "results   " + j.Out + "  (what later steps can use)", "may reach ~/reports  (plus the agent CLI's own state)",
		"IN THE FOLDER  1 created · 1 modified · 0 deleted · 2 given to it",
		"+ created  out/report.md", "2.0 KB", "~ modified notes.md", "14 B", "= given    brief.md",
		"THE AGENT'S FILE TOOLS  4 files", "< read     ./brief.md", "×2", "+ created  ./out/report.md", "x failed   /etc/hosts", "? searched TODO", "sub-agent",
		"shell commands the agent ran are not traced",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("files view lacks %q:\n%s", want, text)
		}
	}
	if strings.Contains(text, "= given    notes.md") {
		t.Errorf("a modified file is also listed as left alone:\n%s", text)
	}

	shell := store.StepRun{StepID: "gather", State: store.StateSucceeded, Items: []store.StepItem{{ID: 6, State: store.StateSucceeded, Harness: "shell", JailDir: filepath.Join(t.TempDir(), "work", "out")}}}
	text = stripStyle(strings.Join(FileLines(shell, nil, nil, 100), "\n"))
	if !strings.Contains(text, "Not recorded") || !strings.Contains(text, "only reads") || strings.Contains(text, "FILE TOOLS") {
		t.Errorf("files view of an older shell step:\n%s", text)
	}
}

func schedulerModel(t *testing.T, started, stopped *[]int) Model {
	t.Helper()
	m := loadedModel().WithControl(Control{
		StartScheduler: func() (string, error) { *started = append(*started, 1); return "in a new Terminal window", nil },
		StopScheduler:  func(pid int) error { *stopped = append(*stopped, pid); return nil },
	})
	m.defs = []Definition{{Name: "a", Schedule: "0 0 * * * *"}, {Name: "b"}, {Name: "c", Schedule: "0 0 9 * * *"}}
	return m
}

// act runs the command an update returned, as the program would, and feeds
// its message back. reload needs a store, so it is not followed.
func act(m Model, k string) Model {
	next, cmd := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(k)})
	m = next.(Model)
	if cmd != nil {
		if msg, ok := cmd().(schedulerMsg); ok {
			m.notice = msg.notice
		}
	}
	return m
}

func TestSTurnsTheSchedulerOnAfterAYes(t *testing.T) {
	var started, stopped []int
	m := act(schedulerModel(t, &started, &stopped), "s")
	if !strings.Contains(m.View(), "Start the scheduler? 2 workflows will run on schedule.") || !strings.Contains(m.View(), "y yes") {
		t.Fatalf("no question after s:\n%s", m.View())
	}
	if m = act(m, "n"); len(started) != 0 || m.confirm != "" || strings.Contains(m.View(), "Start the scheduler?") {
		t.Fatalf("a no started the scheduler or left the question up (started=%v)", started)
	}
	// Any key but y is a no, and is not also acted on as a key.
	if m = act(act(m, "s"), "q"); len(started) != 0 || m.confirm != "" {
		t.Fatalf("q during the question: started=%v confirm=%q", started, m.confirm)
	}
	m = act(act(m, "s"), "y")
	if len(started) != 1 || !strings.Contains(m.View(), "scheduler started in a new Terminal window") {
		t.Errorf("after s, y: started=%v, footer:\n%s", started, m.View())
	}
	if m = act(m, "down"); strings.Contains(m.View(), "scheduler started") {
		t.Error("the notice outlived the next key")
	}
}

func TestSTurnsTheSchedulerOffAndWarnsAboutItsRuns(t *testing.T) {
	var started, stopped []int
	m := schedulerModel(t, &started, &stopped)
	m.daemons = []store.Daemon{{PID: 4321, Origin: store.OriginDaemonTerminal, StartedAt: time.Now()}}
	m.runs[0].State, m.runs[0].Trigger = store.StateRunning, "schedule"
	m = act(m, "s")
	if !strings.Contains(m.View(), "Stop the scheduler (pid 4321)? 1 run it is running will be cancelled.") {
		t.Fatalf("no warning before stopping:\n%s", m.View())
	}
	if m = act(m, "y"); len(stopped) != 1 || stopped[0] != 4321 || len(started) != 0 {
		t.Errorf("stopped=%v started=%v, want pid 4321 stopped", stopped, started)
	}

	m.daemons[0].Origin = store.OriginDaemonService
	if m = act(m, "s"); m.confirm != "" || !strings.Contains(m.View(), "cadence daemon uninstall") || len(stopped) != 1 {
		t.Errorf("a service was offered a stop that would not hold:\n%s", m.View())
	}
	bare := loadedModel()
	if bare = act(bare, "s"); bare.confirm != "" || !strings.Contains(bare.View(), "cannot be controlled from here") {
		t.Errorf("s without a control:\n%s", bare.View())
	}
}

func TestClickingTheSchedulerStatusAsksToo(t *testing.T) {
	var started, stopped []int
	m := schedulerModel(t, &started, &stopped)
	from, to := schedulerSpan(m.screen())
	if to <= from || !strings.Contains(stripStyle(strings.Split(m.View(), "\n")[0])[0:], "scheduler off") {
		t.Fatalf("the status is not in the header (span %d–%d)", from, to)
	}
	if m = clickAt(m, from+2, 0); m.confirm != "start" {
		t.Errorf("after clicking the status: confirm = %q, want start", m.confirm)
	}
	if m = clickAt(m, 3, 5); m.confirm != "" {
		t.Error("a click elsewhere did not dismiss the question")
	}
	for _, size := range [][2]int{{60, 16}, {100, 30}} {
		m.width, m.height, m.confirm = size[0], size[1], "start"
		for _, l := range strings.Split(m.View(), "\n") {
			if w := lipgloss.Width(l); w != size[0] {
				t.Errorf("%dx%d with a question up: a line is %d wide", size[0], size[1], w)
				break
			}
		}
	}
}

func blockedModel(approved, rejected *[]int64) Model {
	m := loadedModel().WithControl(Control{
		Approve: func(id int64) (string, error) { *approved = append(*approved, id); return "/tmp/approve.log", nil },
		Reject:  func(id int64) error { *rejected = append(*rejected, id); return nil },
	})
	m.runs[0].State = store.StateBlocked
	m.rebuild()
	m.tree.Run = m.runs[0]
	m.tree.Steps[1] = store.StepRun{StepID: "analyse", State: store.StateBlocked, Note: "needs your approval: Post it?"}
	return m
}

func TestARunThatNeedsYouIsShownAndApprovedWithA(t *testing.T) {
	var approved, rejected []int64
	m := blockedModel(&approved, &rejected)
	view := m.View()
	for _, want := range []string{"! 1 need you", "BLOCKED", "this run waits for you: a approve", "▸ ! #30"} {
		if !strings.Contains(view, want) {
			t.Errorf("a blocked run's frame lacks %q:\n%s", want, view)
		}
	}
	m = act(m, "a")
	if !strings.Contains(m.View(), "Approve run 30 and continue it? (step analyse — needs your approval: Post it?)") {
		t.Fatalf("no question after a:\n%s", m.View())
	}
	if m = act(m, "n"); len(approved) != 0 {
		t.Fatal("a no approved the run")
	}
	if m = act(act(m, "a"), "y"); len(approved) != 1 || approved[0] != 30 || !strings.Contains(m.View(), "run 30 approved") {
		t.Errorf("approved = %v, footer:\n%s", approved, m.View())
	}
	m = act(act(m, "x"), "y")
	if len(rejected) != 1 || rejected[0] != 30 || !strings.Contains(m.View(), "run 30 rejected") {
		t.Errorf("rejected = %v", rejected)
	}
	if rows := BuildRows(m.runs, m.sums, FilterActive, GroupNone, "", time.Now()); len(rows) == 0 || rows[0].Run.ID != 30 {
		t.Error("a run waiting for approval is not listed under active")
	}

	other := loadedModel().WithControl(Control{Approve: func(int64) (string, error) { return "", nil }, Reject: func(int64) error { return nil }})
	if other = act(other, "a"); other.confirm != "" || !strings.Contains(other.View(), "not waiting for approval") {
		t.Errorf("a on a run that is not blocked:\n%s", other.View())
	}
}

func TestActivityReadsAnOpenCodeLog(t *testing.T) {
	f, err := os.Open("../runner/testdata/fake-opencode.sh")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	b, _ := io.ReadAll(f)
	log := string(b[strings.Index(string(b), `{"type":"step_start"`):])
	log = log[:strings.LastIndex(log, "JSON")]
	act := ParseActivity(strings.NewReader(log))
	if !act.Done || act.Failed || act.Tools != 1 || act.Turns != 2 || act.Session != "ses_1" {
		t.Fatalf("activity = done %v failed %v tools %d turns %d session %q", act.Done, act.Failed, act.Tools, act.Turns, act.Session)
	}
	var tool *Event
	for i := range act.Events {
		if act.Events[i].Kind == EventTool {
			tool = &act.Events[i]
		}
	}
	if tool == nil || tool.Tool != "shell" || tool.Text != "echo tool-check" || !tool.Done || tool.Result != "tool-check" {
		t.Errorf("tool event = %+v", tool)
	}
}

func TestFileCallsReadOpenCodeToolNames(t *testing.T) {
	act := Activity{Events: []Event{
		{Kind: EventTool, Tool: "write", Text: toolSummary("write", []byte(`{"content":"long text","filePath":"out/report.md"}`))},
		{Kind: EventTool, Tool: "read", Text: "notes.md"},
	}}
	calls := FileCalls(act)
	if len(calls) != 2 || calls[0].Path != "out/report.md" || calls[0].Op != "modified" || calls[1].Op != "read" {
		t.Errorf("calls = %+v", calls)
	}
}
