package tui

import (
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/hacKarim/cadence/internal/schedule"
	"github.com/hacKarim/cadence/internal/store"
)

// frequentPerDay is how many starts a day make a workflow "frequent": its
// entries fold into one line per day, so an every-15-minutes job does not
// bury the daily ones.
const frequentPerDay = 6

// CalEntry is one start on the calendar: a run that happened, or one the
// schedule will start.
type CalEntry struct {
	At       time.Time
	Workflow string
	State    store.State // the run's state; empty for a planned start
	Planned  bool
}

// CalDay is one day of the calendar.
type CalDay struct {
	Date    time.Time // midnight, local
	Entries []CalEntry
	// Folded counts the starts of frequent workflows that day, by name,
	// with how many of them failed.
	Folded map[string][2]int
}

// weekStart is the Monday at midnight of the week holding t, offset by
// `weeks` weeks.
func weekStart(t time.Time, weeks int) time.Time {
	t = t.In(time.Local)
	d := time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, time.Local)
	wd := (int(d.Weekday()) + 6) % 7 // Monday is 0
	return d.AddDate(0, 0, -wd+7*weeks)
}

// BuildWeek lays the runs and the schedules onto the seven days starting at
// from. Before now a day shows what ran; from now on, what is planned.
func BuildWeek(defs []Definition, runs []store.Run, from, now time.Time) []CalDay {
	to := from.AddDate(0, 0, 7)
	days := make([]CalDay, 7)
	for i := range days {
		days[i] = CalDay{Date: from.AddDate(0, 0, i), Folded: map[string][2]int{}}
	}
	dayOf := func(t time.Time) int {
		t = t.In(time.Local)
		d := time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, time.Local)
		for i := range days {
			if days[i].Date.Equal(d) {
				return i
			}
		}
		return -1
	}

	frequent := map[string]bool{}
	for _, d := range defs {
		if d.Schedule == "" || d.Err != "" {
			continue
		}
		loc := time.Local
		if d.Timezone != "" {
			if l, err := time.LoadLocation(d.Timezone); err == nil {
				loc = l
			}
		}
		// Count a sample day to decide whether it folds.
		n, t := 0, from
		for n <= frequentPerDay {
			nx, err := schedule.Next(d.Schedule, loc, t)
			if err != nil || !nx.Before(from.Add(24*time.Hour)) {
				break
			}
			n, t = n+1, nx
		}
		if n > frequentPerDay {
			frequent[d.Name] = true
		}
		start := from
		if now.After(start) {
			start = now
		}
		for t := start; ; {
			nx, err := schedule.Next(d.Schedule, loc, t)
			if err != nil || !nx.Before(to) {
				break
			}
			t = nx
			i := dayOf(nx)
			if i < 0 {
				continue
			}
			if frequent[d.Name] {
				c := days[i].Folded[d.Name]
				c[0]++
				days[i].Folded[d.Name] = c
				continue
			}
			days[i].Entries = append(days[i].Entries, CalEntry{At: nx, Workflow: d.Name, Planned: true})
		}
	}
	for _, r := range runs {
		if r.State == store.StateSkipped || r.StartedAt.Before(from) || !r.StartedAt.Before(to) {
			continue
		}
		i := dayOf(r.StartedAt)
		if i < 0 {
			continue
		}
		if frequent[r.Workflow] {
			c := days[i].Folded[r.Workflow]
			c[0]++
			if r.State == store.StateFailed || r.State == store.StateCancelled {
				c[1]++
			}
			days[i].Folded[r.Workflow] = c
			continue
		}
		days[i].Entries = append(days[i].Entries, CalEntry{At: r.StartedAt, Workflow: r.Workflow, State: r.State})
	}
	for i := range days {
		sort.SliceStable(days[i].Entries, func(a, b int) bool {
			ea, eb := days[i].Entries[a], days[i].Entries[b]
			if !ea.At.Equal(eb.At) {
				return ea.At.Before(eb.At)
			}
			return ea.Workflow < eb.Workflow
		})
	}
	return days
}

// entryText is one entry as a line: its time, a mark and the workflow.
func entryText(e CalEntry, width int) string {
	at := e.At.In(time.Local).Format("15:04")
	mark, st := "·", styleAccent
	if !e.Planned {
		mark, st = glyph(e.State), stateStyle(e.State)
	}
	name := truncate(e.Workflow, width-8)
	if e.Planned {
		return styleDim.Render(at+" ") + st.Render(mark) + " " + name
	}
	return styleDim.Render(at+" ") + st.Render(mark) + " " + st.Render(name)
}

// foldedLines are the frequent workflows of a day, one line each.
func foldedLines(d CalDay, width int) []string {
	names := make([]string, 0, len(d.Folded))
	for n := range d.Folded {
		names = append(names, n)
	}
	sort.Strings(names)
	var out []string
	for _, n := range names {
		c := d.Folded[n]
		count := fmt.Sprintf("×%d", c[0])
		line := styleDim.Render(count+" ") + styleDim.Render(truncate(n, width-len(count)-1))
		if c[1] > 0 {
			line = styleDim.Render(count+" ") + styleBad.Render(truncate(n, width-len(count)-6)+fmt.Sprintf(" x%d", c[1]))
		}
		out = append(out, line)
	}
	return out
}

func dayTitle(d time.Time, now time.Time) string {
	t := d.Format("Mon 02 Jan")
	today := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.Local)
	if d.Equal(today) {
		return styleHeading.Render(t + " ●")
	}
	if d.Before(today) {
		return styleSubtle.Render(t)
	}
	return styleTitle.Render(t)
}

// CalendarLines draws the week: seven columns when they fit, otherwise the
// days one under the other.
func CalendarLines(s Screen, width, height int) []string {
	from := weekStart(s.Now, s.Week)
	days := BuildWeek(s.Defs, s.Runs, from, s.Now)
	to := from.AddDate(0, 0, 6)
	label := "this week"
	switch {
	case s.Week == -1:
		label = "last week"
	case s.Week == 1:
		label = "next week"
	case s.Week != 0:
		label = fmt.Sprintf("%+d weeks", s.Week)
	}
	title := spread(styleHeading.Render("CALENDAR")+"  "+styleTitle.Render(from.Format("02 Jan")+" – "+to.Format("02 Jan 2006"))+"  "+styleDim.Render(label),
		styleDim.Render("+ ran  x failed  · planned  ×n frequent"), width)
	out := []string{title, ""}
	rows := height - len(out)

	colW := (width - 6) / 7
	if colW >= 14 {
		cols := make([][]string, 7)
		for i, d := range days {
			col := []string{dayTitle(d.Date, s.Now), styleDim.Render(strings.Repeat("─", colW))}
			body := foldedLines(d, colW)
			for _, e := range d.Entries {
				body = append(body, entryText(e, colW))
			}
			if len(body) == 0 {
				body = []string{styleDim.Render("—")}
			}
			if room := rows - len(col); len(body) > room && room > 0 {
				more := len(body) - room + 1
				body = append(body[:room-1], styleDim.Render(fmt.Sprintf("+%d more", more)))
			}
			cols[i] = append(col, body...)
		}
		for r := 0; r < rows; r++ {
			var line []string
			any := false
			for i := range cols {
				cell := ""
				if r < len(cols[i]) {
					cell, any = cols[i][r], true
				}
				line = append(line, fit(cell, colW))
			}
			if !any {
				break
			}
			out = append(out, strings.Join(line, " "))
		}
		return out
	}

	// Narrow: an agenda, day after day.
	for _, d := range days {
		out = append(out, dayTitle(d.Date, s.Now))
		body := foldedLines(d, width-2)
		for _, e := range d.Entries {
			body = append(body, entryText(e, width-2))
		}
		if len(body) == 0 {
			body = []string{styleDim.Render("—")}
		}
		for _, b := range body {
			out = append(out, "  "+b)
		}
	}
	return out
}
