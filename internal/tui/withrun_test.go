package tui

import "testing"

func TestWithRunOpensOnThatRun(t *testing.T) {
	m := New(nil, "", false, "").WithRun(13)
	if m.selID != 13 || m.follow {
		t.Fatalf("WithRun(13): selID=%d follow=%v, want 13 false", m.selID, m.follow)
	}
	if d := New(nil, "", false, "").WithRun(0); d.selID != 0 || !d.follow {
		t.Fatalf("WithRun(0) must keep following the newest run")
	}
}
