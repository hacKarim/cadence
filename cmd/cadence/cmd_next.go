package main

import (
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/hacKarim/cadence/internal/schedule"
)

// cmdNext lists when each scheduled workflow in the daemon's directory fires
// next, computed by the same parser the daemon uses. One line per workflow,
// soonest first, tab-separated: RFC 3339 time, name, description. A workflow
// whose schedule cannot be computed prints "error" and the reason instead of
// a time, so a front end never has to reimplement cron.
func cmdNext(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("next", flag.ContinueOnError)
	fs.SetOutput(stderr)
	dir := fs.String("dir", filepath.Join(dataDir(), "workflows"), "directory of workflow files")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	entries, err := os.ReadDir(*dir)
	if err != nil {
		fmt.Fprintf(stderr, "%v\n", err)
		return 1
	}
	type line struct {
		at                time.Time
		name, desc, issue string
	}
	var lines []line
	now := time.Now()
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		if ext := filepath.Ext(e.Name()); ext != ".yaml" && ext != ".yml" {
			continue
		}
		path := filepath.Join(*dir, e.Name())
		wf, _, err := loadWorkflow(path)
		if err != nil {
			lines = append(lines, line{name: e.Name(), issue: oneLine(err.Error())})
			continue
		}
		if wf.Schedule == "" {
			continue
		}
		loc := time.Local
		if wf.Timezone != "" {
			l, err := time.LoadLocation(wf.Timezone)
			if err != nil {
				lines = append(lines, line{name: wf.Name, desc: wf.Description, issue: "timezone " + wf.Timezone + ": " + oneLine(err.Error())})
				continue
			}
			loc = l
		}
		at, err := schedule.Next(wf.Schedule, loc, now)
		if err != nil {
			lines = append(lines, line{name: wf.Name, desc: wf.Description, issue: oneLine(err.Error())})
			continue
		}
		lines = append(lines, line{at: at, name: wf.Name, desc: wf.Description})
	}
	sort.SliceStable(lines, func(i, j int) bool {
		a, b := lines[i], lines[j]
		if (a.issue == "") != (b.issue == "") {
			return a.issue == ""
		}
		if !a.at.Equal(b.at) {
			return a.at.Before(b.at)
		}
		return a.name < b.name
	})
	for _, l := range lines {
		if l.issue != "" {
			fmt.Fprintf(stdout, "error\t%s\t%s\n", l.name, l.issue)
			continue
		}
		fmt.Fprintf(stdout, "%s\t%s\t%s\n", l.at.Format(time.RFC3339), l.name, oneLine(l.desc))
	}
	return 0
}

func oneLine(s string) string {
	return strings.Join(strings.Fields(s), " ")
}
