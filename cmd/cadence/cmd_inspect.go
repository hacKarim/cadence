package main

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/hacKarim/cadence/internal/jail"
	"github.com/hacKarim/cadence/internal/store"
)

func cmdRuns(args []string, stdout, stderr io.Writer) int {
	st, err := openStore()
	if err != nil {
		fmt.Fprintf(stderr, "open store: %v\n", err)
		return 1
	}
	defer st.Close()

	workflow := ""
	if len(args) > 0 {
		workflow = args[0]
	}
	reportInterrupted(st, stderr)
	runs, err := st.ListRuns(workflow, 30)
	if err != nil {
		fmt.Fprintf(stderr, "%v\n", err)
		return 1
	}
	if len(runs) == 0 {
		fmt.Fprintln(stdout, "no runs yet")
		return 0
	}
	for _, r := range runs {
		took := ""
		if r.EndedAt != nil {
			took = r.EndedAt.Sub(r.StartedAt).Round(100 * 1e6).String()
		}
		fmt.Fprintf(stdout, "%-5d %-20s %-10s %-8s %s\n",
			r.ID, r.Workflow, r.State, took, r.StartedAt.Format("2006-01-02 15:04"))
	}
	return 0
}

func cmdLogs(args []string, stdout, stderr io.Writer) int {
	if len(args) < 1 {
		fmt.Fprintln(stderr, "usage: cadence logs <run-id> [step]")
		return 2
	}
	id, err := strconv.ParseInt(args[0], 10, 64)
	if err != nil {
		fmt.Fprintf(stderr, "run id must be a number, got %q\n", args[0])
		return 2
	}
	st, err := openStore()
	if err != nil {
		fmt.Fprintf(stderr, "open store: %v\n", err)
		return 1
	}
	defer st.Close()

	tree, err := st.RunTree(id)
	if err != nil {
		fmt.Fprintf(stderr, "run %d not found\n", id)
		return 1
	}
	only := ""
	if len(args) > 1 {
		only = args[1]
	}
	for _, s := range tree.Steps {
		if only != "" && s.StepID != only {
			continue
		}
		fmt.Fprintf(stdout, "\n== %s [%s]\n", s.StepID, s.State)
		for _, note := range []string{s.Error, s.Note} {
			if note != "" {
				fmt.Fprintf(stdout, "   %s\n", note)
			}
		}
		for _, it := range s.Items {
			fmt.Fprintf(stdout, "   item %d [%s]\n", it.Index, it.State)
			if it.Error != "" {
				fmt.Fprintf(stdout, "     %s\n", it.Error)
			}
			body := it.Result
			if body == "" {
				body = it.Excerpt
			}
			if body == "" && it.JailDir != "" {
				if b, err := os.ReadFile(filepath.Join(jail.MetaDirFor(it.JailDir), "stdout.log")); err == nil {
					body = string(b)
				}
			}
			if strings.TrimSpace(body) != "" {
				fmt.Fprintf(stdout, "%s\n", indent(body, "     "))
			}
		}
	}
	return 0
}

// printRunTree renders the per-step outcome of a finished run.
func printRunTree(w io.Writer, st *store.Store, id int64) {
	tree, err := st.RunTree(id)
	if err != nil {
		return
	}
	for _, s := range tree.Steps {
		detail := ""
		if n := len(s.Items); n > 1 {
			detail = fmt.Sprintf(" (%d items)", n)
		}
		fmt.Fprintf(w, "  %-20s %s%s\n", s.StepID, s.State, detail)
		for _, note := range []string{s.Error, s.Note} {
			if note != "" {
				fmt.Fprintf(w, "    %s\n", note)
			}
		}
	}
}

func indent(s, pad string) string {
	lines := strings.Split(strings.TrimRight(s, "\n"), "\n")
	for i, l := range lines {
		lines[i] = pad + l
	}
	return strings.Join(lines, "\n")
}

// reportInterrupted closes the runs whose process died without finishing
// them, and says so. Every command that shows or starts runs calls it, so a
// dead run is never left reading as in progress.
func reportInterrupted(st *store.Store, out io.Writer) {
	swept, err := st.SweepInterrupted()
	if err != nil {
		fmt.Fprintf(out, "cadence: checking for interrupted runs: %v\n", err)
	}
	for _, r := range swept {
		fmt.Fprintf(out, "cadence: run %d of %s was interrupted (its process, pid %d, is gone); marked failed. Resume it with: cadence run <workflow.yaml> --resume %d\n",
			r.ID, r.Workflow, r.PID, r.ID)
	}
	expired, err := st.ExpireBlocked(time.Now())
	if err != nil {
		fmt.Fprintf(out, "cadence: checking for expired approvals: %v\n", err)
	}
	for _, r := range expired {
		fmt.Fprintf(out, "cadence: run %d of %s waited for approval past its limit; ended as expired\n", r.ID, r.Workflow)
	}
}
