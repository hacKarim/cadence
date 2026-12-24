package tui

import (
	"strings"
	"testing"
	"time"

	"github.com/hacKarim/cadence/internal/store"
)

func TestBuildWeekPlansFoldsAndRuns(t *testing.T) {
	now := time.Date(2026, 12, 24, 13, 0, 0, 0, time.Local) // a Thursday
	from := weekStart(now, 0)
	if from.Weekday() != time.Monday || from.Day() != 21 {
		t.Fatalf("week starts %v, want Mon 21", from)
	}
	defs := []Definition{
		{Name: "daily", Schedule: "0 30 8 * * *"},
		{Name: "often", Schedule: "0 */15 * * * *"},
		{Name: "fri", Schedule: "0 0 10 * * 5"},
	}
	ran := now.Add(-5 * time.Hour) // 08:00 today
	runs := []store.Run{
		{ID: 2, Workflow: "daily", State: store.StateFailed, StartedAt: ran},
		{ID: 1, Workflow: "often", State: store.StateSucceeded, StartedAt: ran},
	}
	days := BuildWeek(defs, runs, from, now)
	thu, fri := days[3], days[4]
	if len(thu.Entries) != 1 || thu.Entries[0].Planned || thu.Entries[0].State != store.StateFailed {
		t.Errorf("thursday: %+v, want only the failed run (08:30 already passed)", thu.Entries)
	}
	if c := thu.Folded["often"]; c[0] != 1+43 { // one that ran, 43 still planned after 13:00
		t.Errorf("thursday often = %v", c)
	}
	if len(fri.Entries) != 2 || !fri.Entries[0].Planned || fri.Entries[1].Workflow != "fri" {
		t.Errorf("friday: %+v, want daily 08:30 then fri 10:00", fri.Entries)
	}
	if len(days[0].Entries) != 0 {
		t.Errorf("monday has no history and is past: %+v", days[0].Entries)
	}
}

func TestCalendarTabRenders(t *testing.T) {
	now := time.Date(2026, 12, 24, 13, 0, 0, 0, time.Local)
	m := New(nil, "none", true, "")
	m.defs = []Definition{{Name: "ig-dim", Schedule: "0 0 10 * * 6"}}
	m.width, m.height = 140, 30
	m = act(m, "3")
	if m.view != ViewCalendar {
		t.Fatal("3 does not open the calendar")
	}
	sc := m.screen()
	sc.Now = now
	out := Render(sc)
	for _, want := range []string{"3 Calendar", "CALENDAR", "Sat 26 Dec", "ig-dim", "Thu 24 Dec ●"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q:\n%s", want, out)
		}
	}
	if m = act(m, "right"); m.week != 1 {
		t.Errorf("right: week %d", m.week)
	}
	if m = act(m, "t"); m.week != 0 {
		t.Errorf("t: week %d", m.week)
	}
	if m = act(m, "esc"); m.view != ViewRuns {
		t.Error("esc does not leave the calendar")
	}
	sc.Width = 60 // narrow: an agenda
	if out := Render(sc); !strings.Contains(out, "Sat 26 Dec") {
		t.Errorf("narrow calendar:\n%s", out)
	}
}
