package main

import (
	"bytes"
	"encoding/xml"
	"io"
	"runtime"
	"strings"
	"testing"
	"time"
)

func testServiceSpec() serviceSpec {
	return serviceSpec{
		Exe: "/opt/bin/cadence", Dir: "/Users/a b/work & flows", Interval: 30 * time.Second,
		LogPath: "/Users/a b/.cadence/daemon.log",
		Env:     map[string]string{"PATH": "/usr/bin:/opt/<odd>", "CADENCE_DATA": "/data"},
	}
}

func TestLaunchdPlistIsWellFormedAndComplete(t *testing.T) {
	body := launchdPlist(testServiceSpec())
	dec := xml.NewDecoder(strings.NewReader(body))
	for {
		if _, err := dec.Token(); err == io.EOF {
			break
		} else if err != nil {
			t.Fatalf("plist is not well-formed XML: %v\n%s", err, body)
		}
	}
	for _, want := range []string{
		"<string>/opt/bin/cadence</string>", "<string>daemon</string>",
		"<string>/Users/a b/work &amp; flows</string>", "<string>30s</string>",
		"<key>RunAtLoad</key>", "<key>KeepAlive</key>",
		"<key>PATH</key>", "/opt/&lt;odd&gt;", "<key>CADENCE_DATA</key>",
		"<string>/Users/a b/.cadence/daemon.log</string>", serviceLabel,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("plist lacks %q", want)
		}
	}
}

func TestSystemdUnitQuotesItsWords(t *testing.T) {
	body := systemdUnit(testServiceSpec())
	for _, want := range []string{
		`ExecStart="/opt/bin/cadence" "daemon" "--dir" "/Users/a b/work & flows" "--interval" "30s"`,
		`Environment="PATH=/usr/bin:/opt/<odd>"`,
		"KillMode=process", "Restart=always", "WantedBy=default.target",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("unit lacks %q\n%s", want, body)
		}
	}
	if q := systemdQuote(`a"b%c$d`); q != `"a\"b%%c$$d"` {
		t.Errorf("systemdQuote = %s", q)
	}
}

func TestServicePathPerPlatform(t *testing.T) {
	if p, err := servicePath("darwin", "/h"); err != nil || p != "/h/Library/LaunchAgents/"+serviceLabel+".plist" {
		t.Errorf("darwin: %q, %v", p, err)
	}
	if p, err := servicePath("linux", "/h"); err != nil || p != "/h/.config/systemd/user/cadence.service" {
		t.Errorf("linux: %q, %v", p, err)
	}
	if _, err := servicePath("windows", "/h"); err == nil {
		t.Error("windows: want an error")
	}
}

// --dry-run shows what would be installed and touches nothing.
func TestDaemonInstallDryRun(t *testing.T) {
	if runtime.GOOS != "darwin" && runtime.GOOS != "linux" {
		t.Skip("no service manager on this platform")
	}
	t.Setenv("CADENCE_DATA", t.TempDir())
	var out, errb bytes.Buffer
	code := run([]string{"daemon", "install", "--dry-run", "--dir", "/tmp/wf"}, &out, &errb)
	if code != 0 {
		t.Fatalf("exit %d: %s", code, errb.String())
	}
	if !strings.Contains(out.String(), "daemon") || !strings.Contains(out.String(), "/tmp/wf") {
		t.Errorf("dry run output lacks the daemon command:\n%s", out.String())
	}
}
