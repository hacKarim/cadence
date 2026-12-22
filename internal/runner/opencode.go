package runner

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/hacKarim/cadence/internal/sandbox"
)

// OpenCodeSupportPaths are the directories the opencode CLI needs for itself:
// its configuration, its session database, its cache and its state. As with
// the claude CLI this is a documented widening: an opencode step can reach
// its own CLI state, and still cannot reach another step's jail.
func OpenCodeSupportPaths() []string {
	home, err := os.UserHomeDir()
	if err != nil {
		return nil
	}
	return []string{
		filepath.Join(home, ".config", "opencode"),
		filepath.Join(home, ".local", "share", "opencode"),
		filepath.Join(home, ".local", "state", "opencode"),
		filepath.Join(home, ".cache", "opencode"),
	}
}

type openCodeRunner struct {
	sb  sandbox.Sandbox
	bin string
}

// NewOpenCode returns a Runner that invokes the opencode CLI. bin is the path
// to the binary, which tests replace with a stand-in.
func NewOpenCode(sb sandbox.Sandbox, bin string) Runner {
	if bin == "" {
		bin = "opencode"
	}
	return openCodeRunner{sb: sb, bin: bin}
}

func (o openCodeRunner) argv(r Request) []string {
	// --standalone gives the step a server of its own, inside its sandbox,
	// instead of handing the work to a background service outside it.
	args := []string{o.bin, "run", "--standalone", "--format", "json"}
	if r.ResumeSession != "" {
		args = append(args, "--session", r.ResumeSession)
	}
	if ag := r.Step.Agent; ag != nil {
		if ag.Model != "" {
			args = append(args, "--model", ag.Model)
		}
		// The same opt-in as for the claude backend: without it a tool that
		// needs permission is refused, because nobody is there to grant it.
		if ag.ElevatedPermissions {
			args = append(args, "--auto")
		}
	}
	return args
}

func (o openCodeRunner) Run(ctx context.Context, r Request) (*Result, error) {
	ctx, cancel := withTimeout(ctx, r.Timeout)
	defer cancel()

	cmd, err := backendFor(o.sb, r.Step).Wrap(ctx, r.Jail, o.argv(r), policyForBinary(r.Step, o.bin, OpenCodeSupportPaths()))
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
	out, err := readOpenCodeOutput(filepath.Join(r.Jail.Meta, "stdout.log"))
	if err != nil {
		return nil, err
	}
	if !out.any {
		// No event at all: the CLI failed before it began, and said why on
		// stderr or in plain text.
		if res.ExitCode == 0 {
			res.ExitCode = 1
		}
		if strings.TrimSpace(res.Stderr) == "" {
			res.Stderr = "opencode printed no events: " + firstLine(res.Stdout)
		}
		return res, nil
	}
	res.Stdout = out.result
	res.InputTokens, res.OutputTokens = out.input, out.output
	res.CacheReadTokens, res.CacheWriteTokens = out.cacheRead, out.cacheWrite
	res.CostUSD, res.Turns, res.SessionID = out.cost, out.turns, out.session
	if ag := r.Step.Agent; ag != nil {
		res.Model = ag.Model
	}
	if out.errMsg != "" {
		if res.ExitCode == 0 {
			res.ExitCode = 1
		}
		if strings.TrimSpace(res.Stderr) == "" {
			res.Stderr = out.errMsg
		}
		res.Limit = openCodeLimit(out.errType, out.errMsg)
	}
	return res, nil
}

// openCodeOutput is what one opencode run said, gathered from its events.
type openCodeOutput struct {
	any                                  bool
	session                              string
	result                               string
	input, output, cacheRead, cacheWrite int
	cost                                 float64
	turns                                int
	errType, errMsg                      string
}

// openCodeEvent is one line of `opencode run --format json`.
type openCodeEvent struct {
	Type      string `json:"type"`
	SessionID string `json:"sessionID"`
	Part      struct {
		Type      string  `json:"type"`
		MessageID string  `json:"messageID"`
		Text      string  `json:"text"`
		Cost      float64 `json:"cost"`
		Tokens    struct {
			Input  int `json:"input"`
			Output int `json:"output"`
			Cache  struct {
				Read  int `json:"read"`
				Write int `json:"write"`
			} `json:"cache"`
		} `json:"tokens"`
	} `json:"part"`
	Error struct {
		Type    string `json:"type"`
		Message string `json:"message"`
	} `json:"error"`
}

func readOpenCodeOutput(path string) (*openCodeOutput, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	out := &openCodeOutput{}
	// The answer is the text of the last message: what the agent said after
	// its last tool call, not its remarks along the way.
	var lastMsg string
	var text strings.Builder
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64<<10), 16<<20)
	for sc.Scan() {
		var ev openCodeEvent
		if json.Unmarshal(sc.Bytes(), &ev) != nil || ev.Type == "" {
			continue // a log line, or a line cut short
		}
		out.any = true
		if ev.SessionID != "" {
			out.session = ev.SessionID
		}
		switch ev.Type {
		case "text":
			if ev.Part.MessageID != lastMsg {
				lastMsg = ev.Part.MessageID
				text.Reset()
			}
			text.WriteString(ev.Part.Text)
		case "step_finish":
			out.turns++
			out.cost += ev.Part.Cost
			out.input += ev.Part.Tokens.Input
			out.output += ev.Part.Tokens.Output
			out.cacheRead += ev.Part.Tokens.Cache.Read
			out.cacheWrite += ev.Part.Tokens.Cache.Write
		case "error":
			out.errType, out.errMsg = ev.Error.Type, ev.Error.Message
			if out.errMsg == "" {
				out.errMsg = "opencode reported an error (" + ev.Error.Type + ")"
			}
		}
	}
	out.result = text.String()
	return out, sc.Err()
}

// openCodeLimit recognises a refusal for rate or usage reasons. opencode
// routes to many providers and none of them says when the limit lifts in a
// form it passes on, so no reset time is known and the engine probes.
func openCodeLimit(kind, msg string) *UsageLimit {
	text := strings.ToLower(kind + " " + msg)
	hit := status429.MatchString(text)
	for _, mark := range []string{"rate limit", "rate-limit", "rate_limit", "ratelimit", "usage limit", "quota exceeded", "exceeded your quota", "exceeded your current quota", "insufficient_quota", "too many requests"} {
		hit = hit || strings.Contains(text, mark)
	}
	if !hit {
		return nil
	}
	return &UsageLimit{Message: fmt.Sprintf("%s: %s", kind, msg)}
}

// status429 is the HTTP status on its own, not the same digits inside a
// request id or another number.
var status429 = regexp.MustCompile(`(^|[^0-9a-z])429([^0-9a-z]|$)`)

func firstLine(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = s[:i]
	}
	if len(s) > 300 {
		s = s[:300]
	}
	return s
}
