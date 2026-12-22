package tui

import (
	"github.com/charmbracelet/lipgloss"
	"github.com/hacKarim/cadence/internal/store"
)

// The palette. Colour only repeats what a glyph or a word already says, so
// the interface reads the same on a terminal that shows none.
var (
	colorAccent  = lipgloss.Color("39")  // focus, headings, what is next
	colorDim     = lipgloss.Color("240") // borders
	colorGood    = lipgloss.Color("42")  // succeeded
	colorBad     = lipgloss.Color("203") // failed
	colorBusy    = lipgloss.Color("214") // running
	colorWait    = lipgloss.Color("141") // parked on a usage limit
	colorTokens  = lipgloss.Color("75")  // token counts
	colorCost    = lipgloss.Color("179") // money
	colorHarness = lipgloss.Color("170") // the agent backend
	colorGroup   = lipgloss.Color("110") // section headers
	colorNeeds   = lipgloss.Color("205") // waiting for the reader's approval
)

var (
	styleTitle       = lipgloss.NewStyle().Bold(true)
	styleDim         = lipgloss.NewStyle().Faint(true)
	styleSubtle      = lipgloss.NewStyle().Bold(true).Faint(true)
	styleWarn        = lipgloss.NewStyle().Bold(true).Foreground(colorBusy)
	styleSelected    = lipgloss.NewStyle().Bold(true).Reverse(true)
	styleSelectedDim = lipgloss.NewStyle().Bold(true).Underline(true)
	styleHeading     = lipgloss.NewStyle().Bold(true).Foreground(colorAccent)
	styleAccent      = lipgloss.NewStyle().Foreground(colorAccent)
	styleBrand       = lipgloss.NewStyle().Bold(true).Reverse(true).Foreground(colorAccent)
	styleTabOn       = lipgloss.NewStyle().Bold(true).Reverse(true)
	styleTabOff      = lipgloss.NewStyle().Faint(true)
	styleChipOn      = lipgloss.NewStyle().Bold(true).Underline(true).Foreground(colorAccent)
	styleKey         = lipgloss.NewStyle().Foreground(colorAccent)
	styleGroup       = lipgloss.NewStyle().Bold(true).Foreground(colorGroup)
	styleGood        = lipgloss.NewStyle().Foreground(colorGood)
	styleBad         = lipgloss.NewStyle().Foreground(colorBad)
	styleBusy        = lipgloss.NewStyle().Foreground(colorBusy)
	styleWait        = lipgloss.NewStyle().Foreground(colorWait)
	styleTokens      = lipgloss.NewStyle().Foreground(colorTokens)
	styleCost        = lipgloss.NewStyle().Foreground(colorCost)
	styleHarness     = lipgloss.NewStyle().Foreground(colorHarness)
	styleNeeds       = lipgloss.NewStyle().Bold(true).Foreground(colorNeeds)
)

// stateStyle colours a state: green for what worked, red for what did not,
// amber for what is in motion, violet for what is waiting on a usage limit.
func stateStyle(s store.State) lipgloss.Style {
	switch s {
	case store.StateSucceeded, store.StateCached:
		return styleGood
	case store.StateFailed:
		return styleBad
	case store.StateRunning:
		return styleBusy
	case store.StateWaiting:
		return styleWait
	case store.StateBlocked:
		return styleNeeds
	case store.StateApproved:
		return styleGood.Faint(true)
	}
	return styleDim
}

// glyph is the one-character marker shown beside a step or item state.
func glyph(s store.State) string {
	switch s {
	case store.StateSucceeded:
		return "+"
	case store.StateCached:
		return "="
	case store.StateRunning:
		return ">"
	case store.StateWaiting:
		return "~"
	case store.StateFailed:
		return "x"
	case store.StateSkipped:
		return "-"
	case store.StateCancelled:
		return "/"
	case store.StateBlocked:
		return "!"
	case store.StateApproved:
		return "^"
	default:
		return "."
	}
}
