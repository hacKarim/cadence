package tui

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/hacKarim/cadence/internal/jail"
	"github.com/hacKarim/cadence/internal/store"
)

// FileCall is a file an agent's tools were asked to touch, and how.
type FileCall struct {
	Op      string // "read", "created", "modified", "searched", or "failed"
	Path    string
	Count   int
	ByAgent bool // a sub-agent did it, not the main agent
}

// FileCalls lists the files an agent's tools touched, each once per kind of
// use, in the order they were first touched. It knows only what the file
// tools were asked to do: a file a shell command reads or writes is not seen.
func FileCalls(act Activity) []FileCall {
	var out []FileCall
	at := map[string]int{}
	for _, ev := range act.Events {
		if ev.Kind != EventTool || ev.Text == "" {
			continue
		}
		op := ""
		// opencode names the same tools in lower case.
		switch tool := strings.ToLower(ev.Tool); tool {
		case "read":
			op = "read"
		case "write":
			op = "modified"
			if strings.Contains(strings.ToLower(ev.Result), "created") {
				op = "created"
			}
		case "edit", "multiedit", "notebookedit", "patch":
			op = "modified"
		case "glob", "grep", "list":
			op = "searched"
		default:
			continue
		}
		if ev.Done && ev.Failed {
			op = "failed"
		}
		key := op + "\x00" + ev.Text
		if i, ok := at[key]; ok {
			out[i].Count++
			continue
		}
		at[key] = len(out)
		out = append(out, FileCall{Op: op, Path: ev.Text, Count: 1, ByAgent: ev.Agent != ""})
	}
	return out
}

// bytesText formats a file size.
func bytesText(n int64) string {
	switch {
	case n < 1024:
		return fmt.Sprintf("%d B", n)
	case n < 1024*1024:
		return fmt.Sprintf("%.1f KB", float64(n)/1024)
	case n < 1024*1024*1024:
		return fmt.Sprintf("%.1f MB", float64(n)/(1024*1024))
	}
	return fmt.Sprintf("%.1f GB", float64(n)/(1024*1024*1024))
}

// shortPath shows a path the way a reader recognises it: relative to the
// step's folder when it is inside it, and with ~ for the home directory.
func shortPath(p, work string) string {
	if work != "" {
		if rel, err := filepath.Rel(work, p); err == nil && !strings.HasPrefix(rel, "..") && filepath.IsAbs(p) {
			return "./" + filepath.ToSlash(rel)
		}
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" && strings.HasPrefix(p, home+string(filepath.Separator)) {
		return "~" + p[len(home):]
	}
	return p
}

// midTruncate shortens a path from the middle, keeping the file name.
func midTruncate(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	if n < 8 {
		return truncate(s, n)
	}
	head := (n - 1) / 3
	return string(r[:head]) + "…" + string(r[len(r)-(n-1-head):])
}

const maxFilesShown = 200

// FileLines renders where a step ran and what it did to files: its folder,
// what it may reach outside it, what it created, modified and deleted there,
// and, for an agent, the files its tools read, wrote and searched.
func FileLines(st store.StepRun, def *DefinitionStep, acts Activities, width int) []string {
	if len(st.Items) == 0 {
		return []string{styleDim.Render("(this step has not run)")}
	}
	// A labelled value, with a dim remark after it when there is room.
	label := func(k, v, remark string) string {
		line := styleSubtle.Render(fmt.Sprintf("%-10s", k)) + midTruncate(v, width-10)
		if remark != "" && 10+len([]rune(v))+2+len([]rune(remark)) <= width {
			line += "  " + styleDim.Render(remark)
		}
		return line
	}
	var out []string
	for n, it := range st.Items {
		if n > 0 {
			out = append(out, "")
		}
		if len(st.Items) > 1 {
			out = append(out, stateStyle(it.State).Render(fmt.Sprintf("item %d · %s", it.Index, it.State)))
		}
		work := jail.WorkDirFor(it.JailDir)
		if work == "" {
			out = append(out, styleDim.Render("This item did not get a folder: it was skipped, cached or failed before it started."))
			continue
		}
		out = append(out, label("FOLDER", shortPath(work, ""), ""))
		out = append(out, label("results", shortPath(it.JailDir, ""), "(what later steps can use)"))
		if def != nil {
			if def.Workdir != "" {
				out = append(out, label("project", shortPath(def.Workdir, ""), "(copied in, read-only)"))
			}
			reach, remark := "nothing outside its folder", ""
			if len(def.Allow) > 0 {
				reach = strings.Join(def.Allow, ", ")
			}
			if def.Kind != "shell" {
				remark = "(plus the agent CLI's own state)"
			}
			if def.NoSandbox {
				if def.Cwd != "" {
					out = append(out, label("runs in", def.Cwd, "(not its own folder)"))
				}
				out = append(out, styleWarn.Render(fmt.Sprintf("%-10s", "may reach"))+styleWarn.Render("everything you can: this step is not sandboxed"))
			} else {
				out = append(out, label("may reach", reach, remark))
			}
		}

		out = append(out, "")
		c, ok := jail.ReadChanges(it.JailDir)
		if !ok {
			out = append(out, styleSubtle.Render("IN THE FOLDER"),
				styleDim.Render("  Not recorded: this ran before cadence kept track of file changes."))
		} else {
			head := fmt.Sprintf("IN THE FOLDER  %d created · %d modified · %d deleted · %d given to it",
				len(c.Created), len(c.Modified), len(c.Deleted), len(c.Staged))
			if !c.Done {
				head += " · so far"
			}
			out = append(out, styleSubtle.Render(head))
			shown := 0
			row := func(mark, word string, f jail.File, style func(...string) string, size bool) {
				if shown >= maxFilesShown {
					return
				}
				shown++
				right := ""
				if size {
					right = bytesText(f.Size)
				}
				left := "  " + style(mark+" "+fmt.Sprintf("%-9s", word)) + midTruncate(f.Path, width-14-len(right)-1)
				out = append(out, spread(left, styleDim.Render(right), width))
			}
			for _, f := range c.Created {
				row("+", "created", f, styleGood.Render, true)
			}
			for _, f := range c.Modified {
				row("~", "modified", f, styleBusy.Render, true)
			}
			for _, f := range c.Deleted {
				row("-", "deleted", f, styleBad.Render, false)
			}
			changed := map[string]bool{}
			for _, f := range append(append([]jail.File{}, c.Modified...), c.Deleted...) {
				changed[f.Path] = true
			}
			for _, f := range c.Staged {
				if !changed[f.Path] {
					row("=", "given", f, styleDim.Render, true)
				}
			}
			if total := len(c.Created) + len(c.Modified) + len(c.Deleted) + len(c.Staged); total == 0 {
				out = append(out, styleDim.Render("  The folder was empty and the step left it empty."))
			} else if shown >= maxFilesShown {
				out = append(out, styleDim.Render("  … and more; the folder has them all"))
			}
		}

		act, isAgent := acts[it.ID]
		if !isAgent {
			if stepKind(st) == "shell" {
				out = append(out, "", styleDim.Render("Files a command only reads, or writes outside its folder, are not traced."))
			}
			continue
		}
		calls := FileCalls(act)
		out = append(out, "", styleSubtle.Render(fmt.Sprintf("THE AGENT'S FILE TOOLS  %s", plural(len(calls), "file"))))
		if len(calls) == 0 {
			out = append(out, styleDim.Render("  Its file tools were not used."))
		}
		for _, fc := range calls {
			mark, style := "·", styleDim.Render
			switch fc.Op {
			case "read":
				mark, style = "<", styleTokens.Render
			case "created":
				mark, style = "+", styleGood.Render
			case "modified":
				mark, style = "~", styleBusy.Render
			case "searched":
				mark, style = "?", styleAccent.Render
			case "failed":
				mark, style = "x", styleBad.Render
			}
			right := ""
			if fc.Count > 1 {
				right = fmt.Sprintf("×%d", fc.Count)
			}
			if fc.ByAgent {
				right = strings.TrimSpace("sub-agent " + right)
			}
			left := "  " + style(mark+" "+fmt.Sprintf("%-9s", fc.Op)) + midTruncate(shortPath(fc.Path, work), width-14-len([]rune(right))-1)
			out = append(out, spread(left, styleDim.Render(right), width))
		}
		out = append(out, styleDim.Render("  Files touched by shell commands the agent ran are not traced."))
	}
	return clipAll(out, width)
}
