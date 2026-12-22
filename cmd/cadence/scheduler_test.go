package main

import "testing"

func TestTerminalScriptQuotesThePathForBothShellAndAppleScript(t *testing.T) {
	got := terminalScript(`/Users/a b/it's "c"/cadence`, "/w f")
	want := `tell application "Terminal" to do script "'/Users/a b/it'\\''s \"c\"/cadence' daemon --dir '/w f'"`
	if got != want {
		t.Errorf("script =\n%s\nwant\n%s", got, want)
	}
}
