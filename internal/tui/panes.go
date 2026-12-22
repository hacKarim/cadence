package tui

import (
	"fmt"
	"strings"
	"time"

	"github.com/charmbracelet/lipgloss"
	"github.com/hacKarim/cadence/internal/store"
)

// Pane is what the lower half of a run's detail shows.
type Pane int

// The panes, in the order the v key cycles them. Output, activity, agents and
// files are about the selected step; timeline and flow are about the whole run.
const (
	PaneOutput Pane = iota
	PaneActivity
	PaneAgents
	PaneFiles
	PaneTimeline
	PaneFlow
	paneCount
)

func (p Pane) String() string {
	return [...]string{"output", "activity", "agents", "files", "timeline", "flow"}[p]
}

// paneLabel is a pane's tab as plain text; its width places the click target.
func paneLabel(p Pane) string { return " " + p.String() + " " }

// paneTabs draws the pane switcher with the current pane marked.
func paneTabs(cur Pane, focused bool) string {
	var b strings.Builder
	for p := PaneOutput; p < paneCount; p++ {
		switch {
		case p == cur && focused:
			b.WriteString(styleBrand.Render(paneLabel(p)))
		case p == cur:
			b.WriteString(styleTabOn.Render(paneLabel(p)))
		default:
			b.WriteString(styleTabOff.Render(paneLabel(p)))
		}
	}
	return b.String()
}

// paneAt is the pane whose tab covers column x of the switcher, or -1.
func paneAt(x int) int {
	at := 0
	for p := PaneOutput; p < paneCount; p++ {
		w := lipgloss.Width(paneLabel(p))
		if x >= at && x < at+w {
			return int(p)
		}
		at += w
	}
	return -1
}

// stepKind names what executes a step: "shell", or the agent backend.
func stepKind(st store.StepRun) string {
	agent := false
	for _, it := range st.Items {
		if it.Harness != "" {
			return it.Harness
		}
		if it.CostUSD > 0 || it.InputTokens+it.OutputTokens > 0 {
			agent = true
		}
	}
	switch {
	case agent:
		return "claude"
	case len(st.Items) == 0:
		return ""
	}
	return "shell"
}

// stepShown is the state a step is shown in: waiting, if any of its items is
// parked on a usage limit.
func stepShown(st store.StepRun) store.State {
	for _, it := range st.Items {
		if it.State == store.StateWaiting {
			return store.StateWaiting
		}
	}
	return st.State
}

// AutoPane picks the pane for a step when the reader has not chosen one: the
// live activity while an agent is working, and the output otherwise.
func AutoPane(st store.StepRun) Pane {
	if !st.State.Terminal() && st.StartedAt != nil && stepKind(st) != "shell" && stepKind(st) != "" {
		return PaneActivity
	}
	return PaneOutput
}

// Activities reads what the agent items of a run did, keyed by item id.
type Activities map[int64]Activity

// stepActivityLines renders one of the two per-step agent panes for every
// item of a step.
func stepActivityLines(st store.StepRun, acts Activities, pane Pane, width int, now time.Time) []string {
	if st.StartedAt == nil && len(st.Items) == 0 {
		return []string{styleDim.Render("(this step has not run)")}
	}
	var out []string
	found := false
	for _, it := range st.Items {
		act, ok := acts[it.ID]
		if !ok {
			continue
		}
		found = true
		if len(out) > 0 {
			out = append(out, "")
		}
		if len(st.Items) > 1 {
			out = append(out, stateStyle(it.State).Render(fmt.Sprintf("item %d · %s", it.Index, it.State)))
		}
		running := !it.State.Terminal()
		if pane == PaneAgents {
			out = append(out, AgentLines(act, running, width, now)...)
		} else {
			out = append(out, ActivityLines(act, running, width, now)...)
		}
	}
	if !found {
		if k := stepKind(st); k == "shell" {
			return []string{styleDim.Render("This step is a shell command. It has no agent to follow; see the output pane.")}
		}
		return []string{styleDim.Render("No agent activity was recorded for this step."),
			styleDim.Render("Runs made before live activity was added kept only the final answer.")}
	}
	return out
}

// TimelineLines draws the run on one time axis: a bar per step from when it
// started to when it ended, and under an agent step a bar per sub-agent.
func TimelineLines(tree *store.RunTree, acts Activities, sel, width int, now time.Time) (out []string) {
	start, end := tree.Run.StartedAt, now
	if tree.Run.EndedAt != nil {
		end = *tree.Run.EndedAt
	}
	for _, st := range tree.Steps {
		if st.EndedAt != nil && st.EndedAt.After(end) {
			end = *st.EndedAt
		}
	}
	total := end.Sub(start)
	if total <= 0 {
		total = time.Millisecond
	}
	const nameW, durW = 18, 8
	barW := width - nameW - durW - 2
	if barW < 8 {
		barW = 8
	}
	bar := func(from, to time.Time, ch string, st lipgloss.Style) string {
		a := int(float64(from.Sub(start))/float64(total)*float64(barW) + 0.5)
		b := int(float64(to.Sub(start))/float64(total)*float64(barW) + 0.5)
		a = clamp(a, 0, barW-1)
		b = clamp(b, a+1, barW)
		return styleDim.Render(strings.Repeat("·", a)) + st.Render(strings.Repeat(ch, b-a)) + styleDim.Render(strings.Repeat("·", barW-b))
	}
	empty := styleDim.Render(strings.Repeat("·", barW))

	ruler := []rune(strings.Repeat("─", barW))
	for _, q := range []int{0, barW / 4, barW / 2, barW * 3 / 4, barW - 1} {
		ruler[q] = '┬'
	}
	axis := fmt.Sprintf("%-*s ", nameW, start.Local().Format("15:04:05")) + styleDim.Render(string(ruler)) + " " + styleDim.Render(end.Local().Format("15:04:05"))
	scale := fmt.Sprintf("%-*s ", nameW, "") + styleDim.Render(spread("0", "+"+span(total), barW))
	out = []string{axis, scale}
	defer func() { clipAll(out, width) }()

	for i, st := range tree.Steps {
		mark := "  "
		if i == sel {
			mark = "▸ "
		}
		state := stepShown(st)
		name := mark + stateStyle(state).Render(glyph(state)) + " " + fmt.Sprintf("%-*s", nameW-4, truncate(st.StepID, nameW-4))
		if i == sel {
			name = mark + stateStyle(state).Render(glyph(state)) + " " + styleTitle.Render(fmt.Sprintf("%-*s", nameW-4, truncate(st.StepID, nameW-4)))
		}
		if st.StartedAt == nil {
			out = append(out, name+" "+empty)
			continue
		}
		to := now
		if st.EndedAt != nil {
			to = *st.EndedAt
		}
		out = append(out, name+" "+bar(*st.StartedAt, to, "█", stateStyle(state))+" "+styleDim.Render(fmt.Sprintf("%*s", durW, span(to.Sub(*st.StartedAt)))))
		for _, it := range st.Items {
			for _, a := range acts[it.ID].Agents {
				if a.Start.IsZero() {
					continue
				}
				ato := a.End
				if ato.IsZero() {
					ato = to
				}
				label := "    ↳ " + truncate(orElse(a.Description, "sub-agent"), nameW-6)
				out = append(out, styleHarness.Render(fmt.Sprintf("%-*s", nameW, label))+" "+
					bar(a.Start, ato, "▓", styleHarness)+" "+styleDim.Render(fmt.Sprintf("%*s", durW, span(ato.Sub(a.Start)))))
			}
		}
	}
	return out
}

func orElse(s, fallback string) string {
	if s == "" {
		return fallback
	}
	return s
}

// stages sorts a run's steps into the stages of its graph: a step sits one
// stage after the latest step it needs. Without the workflow file the needs
// are unknown, and known is false.
func stages(tree *store.RunTree, def *Definition) (levels [][]int, needs map[string][]string, known bool) {
	needs = map[string][]string{}
	if def != nil {
		have := map[string]bool{}
		for _, d := range def.Steps {
			needs[d.ID] = d.Needs
			have[d.ID] = true
		}
		known = true
		for _, st := range tree.Steps {
			if !have[st.StepID] {
				known = false
			}
		}
	}
	if !known {
		for i := range tree.Steps {
			levels = append(levels, []int{i})
		}
		return levels, nil, false
	}
	level := map[string]int{}
	var depth func(id string, seen int) int
	depth = func(id string, seen int) int {
		if l, ok := level[id]; ok {
			return l
		}
		l := 0
		if seen < len(tree.Steps) { // a guard, though a validated file has no cycle
			for _, n := range needs[id] {
				if d := depth(n, seen+1) + 1; d > l {
					l = d
				}
			}
		}
		level[id] = l
		return l
	}
	for i, st := range tree.Steps {
		l := depth(st.StepID, 0)
		for len(levels) <= l {
			levels = append(levels, nil)
		}
		levels[l] = append(levels[l], i)
	}
	return levels, needs, true
}

// FlowLines draws the run as its graph: the stages left to right, the steps
// of a stage stacked, each in a box coloured by its state. When the graph is
// wider than the pane it is drawn top to bottom instead.
func FlowLines(tree *store.RunTree, def *Definition, sel, width int, now time.Time) (out []string) {
	if len(tree.Steps) == 0 {
		return []string{styleDim.Render("(this run has no steps)")}
	}
	levels, needs, known := stages(tree, def)
	facts := fmt.Sprintf("%s · %s", plural(len(tree.Steps), "step"), plural(len(levels), "stage"))
	if !known {
		facts = plural(len(tree.Steps), "step") + " · the workflow file is not in the watched directory, so the steps are shown in the order they ran"
	}
	out = []string{styleDim.Render(truncate(facts, width)), ""}

	sub := func(st store.StepRun) string {
		s := orElse(stepKind(st), "–")
		if st.StartedAt != nil {
			s += " " + span(stepTook(st, now))
		}
		if n := len(st.Items); n > 1 {
			s += fmt.Sprintf(" ×%d", n)
		}
		return s
	}

	// Left to right.
	const arrow = " ──▶ "
	total := 0
	colW := make([]int, len(levels))
	for c, lv := range levels {
		for _, i := range lv {
			st := tree.Steps[i]
			if w := len([]rune(st.StepID)) + 2; w > colW[c] {
				colW[c] = w
			}
			if w := len([]rune(sub(st))); w > colW[c] {
				colW[c] = w
			}
		}
		total += colW[c] + 4
	}
	total += (len(levels) - 1) * len([]rune(arrow))
	if total <= width {
		height := 0
		cols := make([][]string, len(levels))
		for c, lv := range levels {
			for _, i := range lv {
				st := tree.Steps[i]
				state := stepShown(st)
				border := stateStyle(state)
				w := colW[c]
				name := fmt.Sprintf("%-*s", w-2, st.StepID)
				if i == sel {
					name = styleTitle.Underline(true).Render(name)
				}
				cols[c] = append(cols[c],
					border.Render("╭"+strings.Repeat("─", w+2)+"╮"),
					border.Render("│ ")+stateStyle(state).Render(glyph(state))+" "+name+border.Render(" │"),
					border.Render("│ ")+styleDim.Render(fmt.Sprintf("%-*s", w, sub(st)))+border.Render(" │"),
					border.Render("╰"+strings.Repeat("─", w+2)+"╯"))
			}
			if len(cols[c]) > height {
				height = len(cols[c])
			}
		}
		for row := 0; row < height; row++ {
			var b strings.Builder
			for c := range levels {
				if c > 0 {
					if row == 1 {
						b.WriteString(styleDim.Render(arrow))
					} else {
						b.WriteString(strings.Repeat(" ", len([]rune(arrow))))
					}
				}
				if row < len(cols[c]) {
					b.WriteString(cols[c][row])
				} else {
					b.WriteString(strings.Repeat(" ", colW[c]+4))
				}
			}
			out = append(out, b.String())
		}
	} else {
		// Top to bottom.
		for c, lv := range levels {
			if c > 0 {
				out = append(out, styleDim.Render("     ↓"))
			}
			for k, i := range lv {
				st := tree.Steps[i]
				state := stepShown(st)
				num := "  "
				if k == 0 {
					num = fmt.Sprintf("%2d", c+1)
				}
				name := fmt.Sprintf("%-16s", truncate(st.StepID, 16))
				if i == sel {
					name = styleTitle.Underline(true).Render(name)
				}
				out = append(out, styleDim.Render(num+" │ ")+stateStyle(state).Render(glyph(state))+" "+name+" "+styleDim.Render(sub(st)))
			}
		}
	}

	defer func() { clipAll(out, width) }()
	if known {
		var edges []string
		for _, st := range tree.Steps {
			if n := needs[st.StepID]; len(n) > 0 {
				edges = append(edges, st.StepID+" ← "+strings.Join(n, ", "))
			}
		}
		if len(edges) > 0 {
			out = append(out, "", styleSubtle.Render("NEEDS"))
			for _, e := range edges {
				out = append(out, styleDim.Render("  "+truncate(e, width-2)))
			}
		}
	}
	return out
}

// originLabel says where a run was started from, in words.
func originLabel(r store.Run) string {
	switch r.Origin {
	case store.OriginTerminal:
		return "terminal"
	case store.OriginBackground:
		return "background"
	case store.OriginDaemonTerminal:
		return "daemon in a terminal"
	case store.OriginDaemonService:
		return "daemon as a service"
	case store.OriginDaemonBackground:
		return "daemon in the background"
	case store.OriginDaemonResume:
		return "daemon, continuing a run"
	}
	// Recorded before origins were: the trigger is all there is to go on.
	if r.Trigger == "schedule" {
		return "daemon"
	}
	return "not recorded"
}

// daemonStatus says whether a scheduler is serving the schedules.
func daemonStatus(ds []store.Daemon, now time.Time) string {
	if len(ds) == 0 {
		return styleWarn.Render("○ scheduler off")
	}
	d := ds[0]
	where := "terminal"
	switch d.Origin {
	case store.OriginDaemonService:
		where = "service"
	case store.OriginDaemonBackground:
		where = "background"
	}
	text := fmt.Sprintf("● scheduler up · %s · %s", where, span(now.Sub(d.StartedAt).Truncate(time.Second)))
	if len(ds) > 1 {
		text += fmt.Sprintf(" (+%d more)", len(ds)-1)
	}
	return styleGood.Render(text)
}
