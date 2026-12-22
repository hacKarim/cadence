package main

import (
	"encoding/xml"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"time"
)

// serviceLabel names the daemon to the operating system's service manager.
const serviceLabel = "com.github.hackarim.cadence"

// serviceSpec is what a service definition is rendered from.
type serviceSpec struct {
	Exe      string
	Dir      string
	Interval time.Duration
	LogPath  string
	Env      map[string]string
}

func (s serviceSpec) args() []string {
	return []string{s.Exe, "daemon", "--dir", s.Dir, "--interval", s.Interval.String()}
}

// serviceEnv is the environment the service is given. A service manager
// starts processes with almost nothing set, so the PATH that finds the agent
// CLI today is written down, along with cadence's own overrides.
func serviceEnv() map[string]string {
	env := map[string]string{}
	for _, k := range []string{"PATH", "CADENCE_DATA", "CADENCE_CLAUDE_BIN", "CADENCE_OPENCODE_BIN"} {
		if v := os.Getenv(k); v != "" {
			env[k] = v
		}
	}
	return env
}

func sortedKeys(m map[string]string) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func xmlEscape(s string) string {
	var b strings.Builder
	_ = xml.EscapeText(&b, []byte(s))
	return b.String()
}

// launchdPlist renders a per-user launchd agent that starts the daemon at
// login and restarts it if it exits.
func launchdPlist(s serviceSpec) string {
	var b strings.Builder
	b.WriteString(`<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
	<key>Label</key>
	<string>` + serviceLabel + `</string>
	<key>ProgramArguments</key>
	<array>
`)
	for _, a := range s.args() {
		fmt.Fprintf(&b, "\t\t<string>%s</string>\n", xmlEscape(a))
	}
	b.WriteString("\t</array>\n\t<key>EnvironmentVariables</key>\n\t<dict>\n")
	for _, k := range sortedKeys(s.Env) {
		fmt.Fprintf(&b, "\t\t<key>%s</key>\n\t\t<string>%s</string>\n", xmlEscape(k), xmlEscape(s.Env[k]))
	}
	fmt.Fprintf(&b, `	</dict>
	<key>RunAtLoad</key>
	<true/>
	<key>KeepAlive</key>
	<true/>
	<key>ProcessType</key>
	<string>Background</string>
	<key>StandardOutPath</key>
	<string>%[1]s</string>
	<key>StandardErrorPath</key>
	<string>%[1]s</string>
</dict>
</plist>
`, xmlEscape(s.LogPath))
	return b.String()
}

// systemdQuote quotes one word of a unit file's ExecStart or Environment.
func systemdQuote(s string) string {
	r := strings.NewReplacer(`\`, `\\`, `"`, `\"`, `%`, `%%`, `$`, `$$`)
	return `"` + r.Replace(s) + `"`
}

// systemdUnit renders a per-user systemd service for the daemon.
func systemdUnit(s serviceSpec) string {
	var b strings.Builder
	b.WriteString("[Unit]\nDescription=cadence workflow scheduler\n\n[Service]\n")
	quoted := make([]string, 0, len(s.args()))
	for _, a := range s.args() {
		quoted = append(quoted, systemdQuote(a))
	}
	fmt.Fprintf(&b, "ExecStart=%s\n", strings.Join(quoted, " "))
	for _, k := range sortedKeys(s.Env) {
		fmt.Fprintf(&b, "Environment=%s\n", systemdQuote(k+"="+s.Env[k]))
	}
	// KillMode=process: stopping or restarting the scheduler must not kill
	// the runs it started to continue; they are meant to outlive it.
	fmt.Fprintf(&b, "KillMode=process\nRestart=always\nRestartSec=5\nStandardOutput=append:%[1]s\nStandardError=append:%[1]s\n", s.LogPath)
	b.WriteString("\n[Install]\nWantedBy=default.target\n")
	return b.String()
}

// servicePath is where this platform keeps a per-user service definition.
func servicePath(goos, home string) (string, error) {
	switch goos {
	case "darwin":
		return filepath.Join(home, "Library", "LaunchAgents", serviceLabel+".plist"), nil
	case "linux":
		return filepath.Join(home, ".config", "systemd", "user", "cadence.service"), nil
	}
	return "", fmt.Errorf("installing the daemon as a service is supported on macOS and Linux, not %s", goos)
}

func renderService(goos string, s serviceSpec) string {
	if goos == "darwin" {
		return launchdPlist(s)
	}
	return systemdUnit(s)
}

// serviceCommands are the service-manager calls that start or stop the
// daemon. A step marked optional may fail without failing the command: it
// clears a previous install that may not exist.
type serviceCommand struct {
	argv     []string
	optional bool
	// retry is for a call that can be refused while the service manager is
	// still finishing the one before it.
	retry bool
}

func startCommands(goos, path string) []serviceCommand {
	if goos == "darwin" {
		domain := "gui/" + strconv.Itoa(os.Getuid())
		return []serviceCommand{
			{argv: []string{"launchctl", "bootout", domain, path}, optional: true},
			{argv: []string{"launchctl", "bootstrap", domain, path}, retry: true},
		}
	}
	return []serviceCommand{
		{argv: []string{"systemctl", "--user", "daemon-reload"}},
		{argv: []string{"systemctl", "--user", "enable", "cadence.service"}},
		// restart, not start: an install over a running service must put the
		// new settings into effect.
		{argv: []string{"systemctl", "--user", "restart", "cadence.service"}},
	}
}

func stopCommands(goos, path string) []serviceCommand {
	if goos == "darwin" {
		return []serviceCommand{{argv: []string{"launchctl", "bootout", "gui/" + strconv.Itoa(os.Getuid()), path}, optional: true}}
	}
	return []serviceCommand{{argv: []string{"systemctl", "--user", "disable", "--now", "cadence.service"}, optional: true}}
}

func runServiceCommands(cmds []serviceCommand, stderr io.Writer) error {
	for _, c := range cmds {
		out, err := exec.Command(c.argv[0], c.argv[1:]...).CombinedOutput()
		// launchctl bootout returns before the old job is gone, and a
		// bootstrap that arrives too early is refused.
		for try := 0; err != nil && c.retry && try < 5; try++ {
			time.Sleep(time.Second)
			out, err = exec.Command(c.argv[0], c.argv[1:]...).CombinedOutput()
		}
		if err != nil && !c.optional {
			return fmt.Errorf("%s: %v\n%s", strings.Join(c.argv, " "), err, strings.TrimSpace(string(out)))
		}
	}
	return nil
}

// cmdDaemonInstall registers the daemon with the service manager, so the
// schedules survive a logout, a crash and a reboot.
func cmdDaemonInstall(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("daemon install", flag.ContinueOnError)
	fs.SetOutput(stderr)
	dir := fs.String("dir", filepath.Join(dataDir(), "workflows"), "directory of workflow files to watch")
	interval := fs.Duration("interval", 10*time.Second, "how often to check for due workflows")
	dry := fs.Bool("dry-run", false, "print the service definition and where it would go, and change nothing")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	home, err := os.UserHomeDir()
	if err != nil {
		fmt.Fprintf(stderr, "%v\n", err)
		return 1
	}
	path, err := servicePath(runtime.GOOS, home)
	if err != nil {
		fmt.Fprintf(stderr, "%v\n", err)
		return 1
	}
	exe, err := os.Executable()
	if err == nil {
		exe, err = filepath.EvalSymlinks(exe)
	}
	if err != nil {
		fmt.Fprintf(stderr, "locate the cadence binary: %v\n", err)
		return 1
	}
	absDir, err := filepath.Abs(*dir)
	if err != nil {
		fmt.Fprintf(stderr, "%v\n", err)
		return 1
	}
	spec := serviceSpec{
		Exe: exe, Dir: absDir, Interval: *interval,
		LogPath: filepath.Join(dataDir(), "daemon.log"),
		Env:     serviceEnv(),
	}
	body := renderService(runtime.GOOS, spec)

	if *dry {
		fmt.Fprintf(stdout, "# %s\n%s", path, body)
		return 0
	}
	tmp := os.TempDir()
	if real, err := filepath.EvalSymlinks(tmp); err == nil {
		tmp = real
	}
	if strings.HasPrefix(exe, tmp) || strings.HasPrefix(exe, os.TempDir()) {
		fmt.Fprintf(stderr, "cadence: this binary lives in a temporary directory (%s); install cadence somewhere permanent first, or the service will stop working when it is cleaned up\n", exe)
		return 1
	}
	for _, d := range []string{absDir, filepath.Dir(path), dataDir()} {
		if err := os.MkdirAll(d, 0o750); err != nil {
			fmt.Fprintf(stderr, "%v\n", err)
			return 1
		}
	}
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		fmt.Fprintf(stderr, "write the service definition: %v\n", err)
		return 1
	}
	if err := runServiceCommands(startCommands(runtime.GOOS, path), stderr); err != nil {
		fmt.Fprintf(stderr, "the service definition was written to %s but could not be started:\n%v\n", path, err)
		return 1
	}
	fmt.Fprintf(stdout, "cadence daemon installed and started\n  service:   %s\n  workflows: %s\n  log:       %s\n", path, absDir, spec.LogPath)
	if runtime.GOOS == "linux" {
		fmt.Fprintln(stdout, "  to keep it running while you are logged out: loginctl enable-linger")
	}
	return 0
}

// cmdDaemonUninstall stops the service and removes its definition.
func cmdDaemonUninstall(args []string, stdout, stderr io.Writer) int {
	home, err := os.UserHomeDir()
	if err != nil {
		fmt.Fprintf(stderr, "%v\n", err)
		return 1
	}
	path, err := servicePath(runtime.GOOS, home)
	if err != nil {
		fmt.Fprintf(stderr, "%v\n", err)
		return 1
	}
	if _, err := os.Stat(path); err != nil {
		fmt.Fprintln(stdout, "cadence daemon is not installed as a service")
		return 0
	}
	_ = runServiceCommands(stopCommands(runtime.GOOS, path), stderr)
	if err := os.Remove(path); err != nil {
		fmt.Fprintf(stderr, "remove %s: %v\n", path, err)
		return 1
	}
	fmt.Fprintf(stdout, "cadence daemon stopped and removed (%s)\n", path)
	return 0
}
