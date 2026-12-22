package runner

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/hacKarim/cadence/internal/spec"

	"github.com/hacKarim/cadence/internal/sandbox"
)

// AgentSupportPaths are the directories the claude CLI needs for itself: its
// configuration and session state, and the per-user temporary directory it
// opens before doing anything. A step confined without them exits immediately.
//
// Granting them is a deliberate, documented widening: an agent step with file
// tools can reach its own CLI state. It still cannot reach another step's
// jail, which is the isolation this project is built around.
func AgentSupportPaths() []string {
	var out []string
	if home, err := os.UserHomeDir(); err == nil {
		out = append(out, filepath.Join(home, ".claude"), filepath.Join(home, ".claude.json"))
		if runtime.GOOS == "darwin" {
			// The CLI stores its credentials in the macOS keychain, so a step
			// without this is told to log in again on every run.
			out = append(out,
				filepath.Join(home, "Library", "Keychains"),
				filepath.Join(home, "Library", "Preferences"),
				filepath.Join(home, "Library", "Caches"),
			)
		}
	}
	// The shared temp directory is deliberately not granted: each item has
	// its own inside the jail, and granting the host's would reopen a channel
	// between the very steps the design separates. The CLI's per-user
	// directory is granted because it opens that exact path itself.
	out = append(out, filepath.Join("/tmp", "claude-"+strconv.Itoa(os.Getuid())))
	return out
}

// policyFor builds the sandbox policy for a step: the paths its own spec
// declares, plus the agent CLI's support paths when it is an agent step.
func policyFor(st spec.Step, isAgent bool) sandbox.Policy {
	return policyForBinary(st, "", nil)
}

// policyForBinary is policyFor plus the directory the agent binary lives in.
// An npm, nvm or ~/.local install sits outside every system path the sandbox
// binds, so without this the agent cannot be executed at all.
func policyForBinary(st spec.Step, bin string, support []string) sandbox.Policy {
	isAgent := st.IsAgent()
	var paths, readOnly []string
	if isAgent {
		paths = append(paths, support...)
		if bin != "" {
			if resolved, err := exec.LookPath(bin); err == nil {
				bin = resolved
			}
			// Read and execute only: the binary usually sits in a directory
			// shared with other programs, and a step that could write there
			// could replace one of them.
			if abs, err := filepath.Abs(bin); err == nil {
				readOnly = append(readOnly, filepath.Dir(abs))
				if real, err := filepath.EvalSymlinks(abs); err == nil && filepath.Dir(real) != filepath.Dir(abs) {
					readOnly = append(readOnly, filepath.Dir(real))
				}
			}
		}
	}
	for _, a := range st.Allow {
		paths = append(paths, expandHome(a))
	}
	return sandbox.Policy{ReadWrite: paths, ReadOnly: readOnly}
}

func expandHome(p string) string {
	if !strings.HasPrefix(p, "~/") {
		return p
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return p
	}
	return filepath.Join(home, p[2:])
}

type agentRunner struct {
	sb  sandbox.Sandbox
	bin string
}

// NewAgent returns a Runner that invokes the claude CLI. bin is the path to
// the binary, which tests replace with a stand-in.
func NewAgent(sb sandbox.Sandbox, bin string) Runner {
	if bin == "" {
		bin = "claude"
	}
	return agentRunner{sb: sb, bin: bin}
}

// envelope is the shape of the result message the claude CLI ends with.
type envelope struct {
	Result   string  `json:"result"`
	IsError  bool    `json:"is_error"`
	CostUSD  float64 `json:"total_cost_usd"`
	Subtype  string  `json:"subtype"`
	Duration int     `json:"duration_ms"`
	Session  string  `json:"session_id"`
	Turns    int     `json:"num_turns"`
	Usage    struct {
		InputTokens      int `json:"input_tokens"`
		OutputTokens     int `json:"output_tokens"`
		CacheReadTokens  int `json:"cache_read_input_tokens"`
		CacheWriteTokens int `json:"cache_creation_input_tokens"`
	} `json:"usage"`
	// ModelUsage is keyed by the model that served the call.
	ModelUsage map[string]json.RawMessage `json:"modelUsage"`
}

// models lists the models the call used, in a stable order.
func (e envelope) models() string {
	names := make([]string, 0, len(e.ModelUsage))
	for n := range e.ModelUsage {
		names = append(names, n)
	}
	sort.Strings(names)
	return strings.Join(names, ",")
}

func (a agentRunner) argv(r Request) []string {
	// The message list is where the CLI reports a usage limit and when it
	// resets. It is asked for as a stream, one message a line as each one
	// happens, so the log of a step that is still running already shows what
	// the agent and its sub-agents are doing.
	args := []string{a.bin, "--print", "--output-format", "stream-json", "--verbose"}
	if r.ResumeSession != "" {
		args = append(args, "--resume", r.ResumeSession)
	}
	ag := r.Step.Agent
	if ag != nil {
		if ag.Model != "" {
			args = append(args, "--model", ag.Model)
		}
		if len(ag.Tools) > 0 {
			args = append(args, "--allowed-tools", strings.Join(ag.Tools, ","))
		}
		// Permission is opt-in per step. A scheduler that silently grants
		// unattended agents full write access is a footgun, so the default
		// stays restrictive even though it means some workflows must say so.
		if ag.ElevatedPermissions {
			args = append(args, "--dangerously-skip-permissions")
		}
	}
	return args
}

func (a agentRunner) Run(ctx context.Context, r Request) (*Result, error) {
	ctx, cancel := withTimeout(ctx, r.Timeout)
	defer cancel()

	cmd, err := backendFor(a.sb, r.Step).Wrap(ctx, r.Jail, a.argv(r), policyForBinary(r.Step, a.bin, AgentSupportPaths()))
	if err != nil {
		return nil, err
	}
	cmd.Env = r.Env
	if err := useCwd(cmd, r.Step); err != nil {
		return nil, err
	}

	prompt := r.Prompt
	if r.ResumeSession != "" {
		prompt = resumePreamble + r.Prompt
	}
	res, err := capture(ctx, cmd, r.Jail, r.Timeout, prompt)
	if err != nil {
		return nil, err
	}
	if res.TimedOut {
		return res, nil
	}

	// The log file is parsed rather than the in-memory copy: the message list
	// of a long run outgrows the capture cap, and a truncated list is not JSON.
	out, err := readAgentOutput(filepath.Join(r.Jail.Meta, "stdout.log"))
	if err != nil {
		return nil, fmt.Errorf("claude did not return a JSON envelope (exit %d, %v): %.200q", res.ExitCode, err, res.Stdout)
	}
	env := out.env
	res.Stdout = env.Result
	res.InputTokens = env.Usage.InputTokens
	res.OutputTokens = env.Usage.OutputTokens
	res.CacheReadTokens = env.Usage.CacheReadTokens
	res.CacheWriteTokens = env.Usage.CacheWriteTokens
	res.Turns = env.Turns
	res.Model = env.models()
	res.CostUSD = env.CostUSD
	res.SessionID = env.Session
	if env.IsError {
		if res.ExitCode == 0 {
			res.ExitCode = 1
		}
		// The CLI reports its failures in the envelope and leaves stderr
		// empty, so without this the user sees only an exit code.
		if strings.TrimSpace(res.Stderr) == "" {
			res.Stderr = env.Result
		}
		res.Limit = detectLimit(out, time.Now())
	}
	return res, nil
}

// resumePreamble opens the prompt of an attempt that continues a session cut
// short by a usage limit. The task is repeated after it so the instruction
// stands on its own even if the session kept little.
const resumePreamble = "The previous attempt at this task was interrupted before it finished. " +
	"Continue from where it stopped and complete the task. The task was:\n\n"

func readAgentOutput(path string) (*agentOutput, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return parseAgentOutput(f)
}
