package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestNextListsScheduledWorkflowsSoonestFirst(t *testing.T) {
	dir := t.TempDir()
	write := func(name, body string) {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("yearly.yaml", "name: yearly\nschedule: \"0 0 9 1 1 *\"\nsteps:\n  - id: a\n    run: \"true\"\n")
	write("weekdays.yaml", "name: weekdays\ndescription: names and ranges\nschedule: \"0 0 9 * * MON-FRI\"\ntimezone: Africa/Tunis\nsteps:\n  - id: a\n    run: \"true\"\n")
	write("manual.yaml", "name: manual\nsteps:\n  - id: a\n    run: \"true\"\n")
	write("notes.txt", "not a workflow")

	code, out, errOut := invoke(t, "next", "--dir", dir)
	if code != 0 {
		t.Fatalf("exit %d, stderr %q", code, errOut)
	}
	lines := strings.Split(strings.TrimSpace(out), "\n")
	if len(lines) != 2 {
		t.Fatalf("want 2 scheduled workflows, got %d:\n%s", len(lines), out)
	}
	first := strings.Split(lines[0], "\t")
	if first[1] != "weekdays" || first[2] != "names and ranges" {
		t.Fatalf("weekdays should fire first, got %q", lines[0])
	}
	at, err := time.Parse(time.RFC3339, first[0])
	if err != nil {
		t.Fatalf("time %q: %v", first[0], err)
	}
	loc, _ := time.LoadLocation("Africa/Tunis")
	if wd := at.In(loc).Weekday(); wd == time.Saturday || wd == time.Sunday || at.In(loc).Hour() != 9 {
		t.Fatalf("MON-FRI 09:00 Tunis fired at %v", at.In(loc))
	}
	if f := strings.Split(lines[1], "\t"); len(f) < 2 || f[1] != "yearly" {
		t.Fatalf("second line should be yearly, got %q", lines[1])
	}
}
