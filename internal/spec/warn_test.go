package spec

import (
	"strings"
	"testing"
)

func TestWarningsFlagOutsideTextPastedIntoShellCommands(t *testing.T) {
	wf := mustParse(t, `
name: w
steps:
  - id: ask
    agent: { prompt: "say hi" }
  - id: bare
    needs: [ask]
    run: echo "{{ .steps.ask.result }}"
  - id: quoted
    needs: [ask]
    run: |
      echo "safe words" && echo "{{ sh .steps.ask.result }}"
  - id: single
    needs: [ask]
    run: echo 'and {{ .steps.ask.outputs.x | sh }}'
  - id: right
    needs: [ask]
    run: |
      echo "to:" {{ sh .steps.ask.result }} 'and' {{ .steps.ask.outputs.x | sh }}
      cp {{ file .steps.ask "a.txt" }} out/
      echo {{ len .steps.ask.items }}
      echo "it's fine" {{ .steps.ask.result | trim | sh }}
  - id: each
    needs: [ask]
    for_each: "{{ .steps.ask.outputs.list }}"
    run: curl {{ .item.url }}
  - id: prompt-only
    needs: [ask]
    agent: { prompt: "Summarise: {{ .steps.ask.result }}" }
`)
	got := wf.Warnings()
	if len(got) != 4 {
		t.Fatalf("%d warnings, want 4 (bare, quoted, single, each):\n%s", len(got), strings.Join(got, "\n"))
	}
	for i, want := range []string{
		`step "bare": run: puts {{ .steps.ask.result }} into a shell command as it is`,
		`step "quoted": run: {{ sh .steps.ask.result }} is inside double quotes`,
		`step "single": run: {{ .steps.ask.outputs.x | sh }} is inside single quotes`,
		`step "each": run: puts {{ .item.url }} into a shell command as it is`,
	} {
		if !strings.HasPrefix(got[i], want) {
			t.Errorf("warning %d = %q\nwant it to start %q", i, got[i], want)
		}
	}
	if !strings.Contains(got[0], "{{ sh .steps.ask.result }}") {
		t.Errorf("the warning does not show the fix: %q", got[0])
	}
}

func TestAResourceListedTwiceIsRefused(t *testing.T) {
	wf, err := Parse([]byte("name: w\nsteps:\n  - id: a\n    resources: [gpu, gpu]\n    run: echo hi\n"))
	if err != nil {
		t.Fatal(err)
	}
	if err := wf.Validate(); err == nil || !strings.Contains(err.Error(), `"gpu" is listed twice`) {
		t.Errorf("Validate = %v, want the repeated resource refused", err)
	}
}
