package main

import "testing"

func TestTerminalScriptQuotesThePathForBothShellAndAppleScript(t *testing.T) {
	for _, k := range []string{"CADENCE_DATA", "CADENCE_CLAUDE_BIN", "CADENCE_OPENCODE_BIN"} {
		t.Setenv(k, "")
	}
	got := terminalScript(`/Users/a b/it's "c"/cadence`, "/w f")
	want := `tell application "Terminal" to do script "'/Users/a b/it'\\''s \"c\"/cadence' daemon --dir '/w f'"`
	if got != want {
		t.Errorf("script =\n%s\nwant\n%s", got, want)
	}
}

// A Terminal window does not inherit the interface's environment, so the
// data directory in use has to travel in the command.
func TestTerminalScriptCarriesCadenceSettings(t *testing.T) {
	t.Setenv("CADENCE_DATA", "/srv/my data")
	t.Setenv("CADENCE_CLAUDE_BIN", "")
	t.Setenv("CADENCE_OPENCODE_BIN", "")
	got := terminalScript("/bin/cadence", "/w")
	want := `tell application "Terminal" to do script "env CADENCE_DATA='/srv/my data' '/bin/cadence' daemon --dir '/w'"`
	if got != want {
		t.Errorf("script =\n%s\nwant\n%s", got, want)
	}
}

func TestStartCommandsRestartARunningSystemdService(t *testing.T) {
	cmds := startCommands("linux", "/x/cadence.service")
	last := cmds[len(cmds)-1].argv
	if len(last) < 3 || last[2] != "restart" {
		t.Errorf("last command = %v; want a restart so new settings take effect", last)
	}
}
