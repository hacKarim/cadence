package spec

import (
	"fmt"
	"regexp"
	"strings"
)

var actionRe = regexp.MustCompile(`{{-?\s*(.*?)\s*-?}}`)

// usesSh reports whether a template action passes its value through sh.
var usesSh = regexp.MustCompile(`(^|[|(\s])sh(\s|$|\))`)

// Warnings lists things in a workflow that are valid but likely to hurt. A
// workflow with warnings still runs.
//
// A step that turns the sandbox off is named, so it is never a surprise. The
// other check is for step results pasted into shell commands. A
// result is text from outside the workflow: an agent's answer, a command's
// output, an item of a fetched list. Substituted into a run: command as it
// is, any quote or $( ) in it becomes part of the command.
func (w *Workflow) Warnings() []string {
	var out []string
	for i := range w.Steps {
		st := &w.Steps[i]
		if st.NoSandbox {
			where := "its own folder"
			if st.Cwd != "" {
				where = st.Cwd
			}
			out = append(out, fmt.Sprintf("step %q: sandbox: false. It runs in %s and can read and change anything you can.", st.ID, where))
		}
		if st.Run == "" {
			continue
		}
		for _, loc := range actionRe.FindAllStringSubmatchIndex(st.Run, -1) {
			action := st.Run[loc[2]:loc[3]]
			if !strings.Contains(action, ".steps.") && !strings.Contains(action, ".item") {
				continue
			}
			// A path made by the engine, or a count, is not outside text.
			if strings.HasPrefix(action, "file ") || strings.HasPrefix(action, "len ") {
				continue
			}
			shown := st.Run[loc[0]:loc[1]]
			switch {
			case !usesSh.MatchString(action):
				out = append(out, fmt.Sprintf("step %q: run: puts %s into a shell command as it is, so quotes or $( ) in that text would run as commands. Write {{ sh %s }} instead, without quotes around it.",
					st.ID, shown, action))
			case insideSingleQuotes(st.Run, loc[0]):
				out = append(out, fmt.Sprintf("step %q: run: %s is inside single quotes, which end where sh begins its own, leaving the text unquoted. Remove the quotes: sh already makes it one safe word.",
					st.ID, shown))
			case insideDoubleQuotes(st.Run, loc[0]):
				out = append(out, fmt.Sprintf("step %q: run: %s is inside double quotes, where $( ) in the text would still run. Remove the quotes: sh already makes it one safe word.",
					st.ID, shown))
			}
		}
	}
	return out
}

// insideDoubleQuotes reports whether position at of a shell line falls
// inside a double-quoted string, going by the quotes before it on its line.
func insideDoubleQuotes(script string, at int) bool {
	double, _ := quotesAt(script, at)
	return double
}

// insideSingleQuotes is the same for a single-quoted string.
func insideSingleQuotes(script string, at int) bool {
	_, single := quotesAt(script, at)
	return single
}

func quotesAt(script string, at int) (bool, bool) {
	line := script[strings.LastIndexByte(script[:at], '\n')+1 : at]
	in, single := false, false
	for i := 0; i < len(line); i++ {
		switch c := line[i]; {
		case c == '\\' && !single:
			i++
		case c == '\'' && !in:
			single = !single
		case c == '"' && !single:
			in = !in
		}
	}
	return in, single
}
