// Package tui renders cadence's terminal interface. The rendering functions
// are pure and take a width, so layout is tested without a terminal and the
// Bubble Tea model stays a thin shell over them.
package tui

import (
	"fmt"
	"strings"
	"time"

	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
)

func truncate(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	if n <= 0 {
		return ""
	}
	if n == 1 {
		return string(r[:1])
	}
	return string(r[:n-1]) + "~"
}

func min(a, b int) int {
	if a < b {
		return a
	}
	return b
}

// fit makes a line exactly width cells wide, cutting or padding as needed
// and counting what a reader sees rather than the escape sequences.
func fit(s string, width int) string {
	if width <= 0 {
		return ""
	}
	if lipgloss.Width(s) > width {
		s = ansi.Truncate(s, width, "…")
	}
	if pad := width - lipgloss.Width(s); pad > 0 {
		s += strings.Repeat(" ", pad)
	}
	return s
}

// spread puts left at the start of a line and right at its end.
func spread(left, right string, width int) string {
	gap := width - lipgloss.Width(left) - lipgloss.Width(right)
	if gap < 1 {
		return fit(left, width)
	}
	return left + strings.Repeat(" ", gap) + right
}

func plural(n int, word string) string {
	if n == 1 {
		return fmt.Sprintf("1 %s", word)
	}
	return fmt.Sprintf("%d %ss", n, word)
}

func percent(part, whole int) string {
	if whole == 0 {
		return "–"
	}
	return fmt.Sprintf("%d%%", (part*100+whole/2)/whole)
}

// tokens formats a token count the way a reader scans it: 842, 12.3k, 1.2M.
func tokens(n int) string {
	switch {
	case n < 1000:
		return fmt.Sprintf("%d", n)
	case n < 100_000:
		return fmt.Sprintf("%.1fk", float64(n)/1000)
	case n < 1_000_000:
		return fmt.Sprintf("%dk", n/1000)
	}
	return fmt.Sprintf("%.1fM", float64(n)/1_000_000)
}

// tokensOrDash is tokens, with a dash where there were none.
func tokensOrDash(n int) string {
	if n == 0 {
		return "–"
	}
	return tokens(n)
}

// money formats a cost, keeping the small amounts a single agent call costs
// visible instead of rounding them to nothing.
func money(usd float64) string {
	switch {
	case usd == 0:
		return "–"
	case usd < 1:
		return fmt.Sprintf("$%.4f", usd)
	}
	return fmt.Sprintf("$%.2f", usd)
}

// span formats a duration in the shortest unit that reads well.
func span(d time.Duration) string {
	switch {
	case d < 0:
		return "0s"
	case d < time.Second:
		return fmt.Sprintf("%dms", d.Milliseconds())
	case d < time.Minute:
		return fmt.Sprintf("%.1fs", d.Seconds())
	case d < time.Hour:
		return fmt.Sprintf("%dm%02ds", int(d.Minutes()), int(d.Seconds())%60)
	case d < 24*time.Hour:
		return fmt.Sprintf("%dh%02dm", int(d.Hours()), int(d.Minutes())%60)
	}
	return fmt.Sprintf("%dd%02dh", int(d.Hours())/24, int(d.Hours())%24)
}

// took formats how long something ran, up to now if it has not ended.
func took(start time.Time, end *time.Time, now time.Time) string {
	stop := now
	if end != nil {
		stop = *end
	}
	return span(stop.Sub(start))
}

// ago formats how long ago something started, in the shortest readable unit.
func ago(t, now time.Time) string {
	d := now.Sub(t)
	switch {
	case d < time.Minute:
		return "now"
	case d < time.Hour:
		return fmt.Sprintf("%dm", int(d.Minutes()))
	case d < 24*time.Hour:
		return fmt.Sprintf("%dh", int(d.Hours()))
	}
	return fmt.Sprintf("%dd", int(d.Hours()/24))
}

// agoWords is ago as a phrase: "4m ago", or "just now".
func agoWords(t, now time.Time) string {
	if a := ago(t, now); a != "now" {
		return a + " ago"
	}
	return "just now"
}

// until formats how far off a future instant is.
func until(t, now time.Time) string {
	d := t.Sub(now)
	if d <= 0 {
		return "due"
	}
	if d < time.Minute {
		return fmt.Sprintf("in %ds", int(d.Seconds()))
	}
	return "in " + span(d.Round(time.Second))
}

// dayLabel names the calendar day something started on, in local time, with
// the two days a reader thinks of by name called by name.
func dayLabel(t, now time.Time) string {
	t, now = t.Local(), now.Local()
	day := time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, t.Location())
	today := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location())
	date := t.Format("Mon Jan 2")
	if t.Year() != now.Year() {
		date = t.Format("Mon Jan 2 2006")
	}
	switch {
	case day.Equal(today):
		return "today · " + date
	case day.Equal(today.AddDate(0, 0, -1)):
		return "yesterday · " + date
	}
	return date
}

// startLabel is when a run started, for a list row. Under a day heading the
// time is enough; anywhere else the row has to carry its own date.
func startLabel(t time.Time, underDay bool) string {
	if underDay {
		return t.Local().Format("15:04")
	}
	return t.Local().Format("Jan _2 15:04")
}

// clipAll cuts every line that is wider than width, in place, counting what
// a reader sees. Lines that fit are left as they are.
func clipAll(lines []string, width int) []string {
	for i, l := range lines {
		if lipgloss.Width(l) > width {
			lines[i] = ansi.Truncate(l, width, "…")
		}
	}
	return lines
}

// dueAt formats an instant the reader is waiting for: the time, the day if it
// is not today, and how far off it is.
func dueAt(at, now time.Time) string {
	at = at.Local()
	out := at.Format("15:04")
	if y, m, d := now.Local().Date(); !(at.Year() == y && at.Month() == m && at.Day() == d) {
		out = at.Format("Mon 15:04")
	}
	if left := at.Sub(now); left > 0 {
		return out + " (in " + span(left.Round(time.Second)) + ")"
	}
	return out + " (due)"
}

// continuesLine says what becomes of a run that stopped while it waited for a
// usage limit.
func continuesLine(at time.Time, schedulerUp bool, now time.Time) string {
	if !schedulerUp {
		return "stopped while waiting on a usage limit that resets " + dueAt(at, now) + ". The scheduler is off: press s to turn it on and it continues this run, or resume it by hand"
	}
	if !at.After(now) {
		return "stopped while waiting on a usage limit; the limit has reset and the scheduler is continuing it (if its workflow file is unchanged)"
	}
	return "stopped while waiting on a usage limit; the scheduler continues it after " + dueAt(at, now) + " (if its workflow file is unchanged)"
}
