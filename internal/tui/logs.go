package tui

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/charmbracelet/glamour"
	"github.com/hacKarim/cadence/internal/jail"
	"github.com/hacKarim/cadence/internal/store"
)

// ReadItemLog returns the full stdout log an item produced, from the
// engine-owned meta directory beside its jail.
func ReadItemLog(it store.StepItem) string {
	if it.JailDir == "" {
		return ""
	}
	p := filepath.Join(jail.MetaDirFor(it.JailDir), "stdout.log")
	b, err := os.ReadFile(p)
	if err != nil {
		return ""
	}
	return string(b)
}

// maxOutputLines bounds how much of a step's output the interface holds. The
// full text is always in the step's log.
const maxOutputLines = 3000

// OutputLines renders one step's items and what they produced as lines
// wrapped to the given width, ready to be scrolled.
func OutputLines(step store.StepRun, width int) []string {
	if width < 20 {
		width = 20
	}
	var out []string
	for _, note := range []string{step.Error, step.Note} {
		if note != "" {
			for _, l := range wrapPlain(note, width) {
				out = append(out, styleDim.Render(l))
			}
		}
	}
	if len(step.Items) == 0 && len(out) == 0 {
		return []string{styleDim.Render("(this step has not run)")}
	}
	for _, it := range step.Items {
		if len(out) > 0 {
			out = append(out, "")
		}
		if len(step.Items) > 1 || it.CostUSD > 0 || it.State != step.State {
			head := fmt.Sprintf("item %d · %s", it.Index, it.State)
			if it.CostUSD > 0 || it.InputTokens+it.OutputTokens > 0 {
				head += fmt.Sprintf(" · %s · %s in / %s out / %s cached", money(it.CostUSD),
					tokens(it.InputTokens), tokens(it.OutputTokens), tokens(it.CacheReadTokens+it.CacheWriteTokens))
			}
			if it.Turns > 0 {
				head += " · " + plural(it.Turns, "turn")
			}
			if it.Model != "" {
				head += " · " + it.Model
			}
			out = append(out, stateStyle(it.State).Render(head))
		}
		if it.Error != "" {
			for _, l := range wrapPlain(it.Error, width) {
				out = append(out, stateStyle(it.State).Render(l))
			}
		}
		body := it.Result
		if body == "" {
			body = it.Excerpt
		}
		if body == "" && it.State.Terminal() {
			body = ReadItemLog(it)
		}
		// Only an agent's answer is markdown. A command's output is shown as
		// it was printed: rendering it as markdown would run its lines
		// together into a paragraph.
		isAgent := it.CostUSD > 0 || it.InputTokens > 0 || it.OutputTokens > 0
		out = append(out, bodyLines(body, width, isAgent)...)
		if len(out) > maxOutputLines {
			out = append(out[:maxOutputLines], styleDim.Render("… more in cadence logs"))
			break
		}
	}
	return out
}

// bodyLines wraps output to the width: as rendered markdown when asked and
// possible, and as plain text otherwise.
func bodyLines(body string, width int, markdown bool) []string {
	if strings.TrimSpace(body) == "" {
		return []string{styleDim.Render("(no output)")}
	}
	if len(body) > 200_000 {
		body = body[:200_000]
	}
	if !markdown {
		return wrapPlain(strings.ReplaceAll(body, "\t", "    "), width)
	}
	r, err := glamour.NewTermRenderer(glamour.WithStandardStyle("dark"), glamour.WithWordWrap(width-4))
	if err == nil {
		if text, err := r.Render(body); err == nil {
			return strings.Split(strings.Trim(text, "\n"), "\n")
		}
	}
	return wrapPlain(body, width)
}

// wrapPlain breaks text into lines no wider than width, at spaces where it
// can.
func wrapPlain(text string, width int) []string {
	var out []string
	for _, line := range strings.Split(strings.TrimRight(text, "\n"), "\n") {
		r := []rune(line)
		for len(r) > width {
			cut := width
			for i := width; i > width/2; i-- {
				if r[i] == ' ' {
					cut = i
					break
				}
			}
			out = append(out, string(r[:cut]))
			r = []rune(strings.TrimLeft(string(r[cut:]), " "))
		}
		out = append(out, string(r))
	}
	return out
}
