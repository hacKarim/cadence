package runner

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hacKarim/cadence/internal/sandbox"
	"github.com/hacKarim/cadence/internal/spec"
)

func parseOut(t *testing.T, s string) *agentOutput {
	t.Helper()
	out, err := parseAgentOutput(strings.NewReader(s))
	if err != nil {
		t.Fatalf("parseAgentOutput: %v", err)
	}
	return out
}

// The three shapes the CLI's output comes in must all yield the same result.
func TestParseAgentOutputShapes(t *testing.T) {
	result := `{"type":"result","subtype":"success","is_error":false,"result":"done","session_id":"s1","total_cost_usd":0.5}`
	event := `{"type":"rate_limit_event","rate_limit_info":{"status":"allowed","resetsAt":100,"rateLimitType":"seven_day"}}`
	for name, doc := range map[string]string{
		"single object": result,
		"message array": `[{"type":"system","subtype":"init"},` + event + `,` + result + `]`,
		"one per line":  `{"type":"system","subtype":"init"}` + "\n" + event + "\n" + result + "\n",
	} {
		out := parseOut(t, doc)
		if out.env.Result != "done" || out.env.Session != "s1" || out.env.CostUSD != 0.5 {
			t.Errorf("%s: envelope = %+v", name, out.env)
		}
	}
}

func TestParseAgentOutputRejectsOutputWithoutAResult(t *testing.T) {
	for _, doc := range []string{"", "not json", `[{"type":"system","subtype":"init"}]`} {
		if _, err := parseAgentOutput(strings.NewReader(doc)); err == nil {
			t.Errorf("%q parsed, want an error", doc)
		}
	}
}

// A system init message has a subtype too. It must not be mistaken for the
// result just because it arrived first.
func TestParseAgentOutputIgnoresNonResultMessages(t *testing.T) {
	out := parseOut(t, `[{"type":"system","subtype":"init","session_id":"x"},{"type":"result","result":"r","session_id":"y"}]`)
	if out.env.Session != "y" {
		t.Errorf("session = %q, want the result message's", out.env.Session)
	}
}

func TestDetectLimitFromStructuredEvent(t *testing.T) {
	out := parseOut(t, `[
	 {"type":"rate_limit_event","rate_limit_info":{"status":"rejected","resetsAt":1798149600,"rateLimitType":"five_hour"}},
	 {"type":"rate_limit_event","rate_limit_info":{"status":"allowed","resetsAt":5,"rateLimitType":"seven_day"}},
	 {"type":"result","is_error":true,"result":"limit"}]`)
	l := detectLimit(out, time.Now())
	if l == nil {
		t.Fatal("no limit detected")
	}
	if l.Kind != "five_hour" || l.ResetAt.Unix() != 1798149600 {
		t.Errorf("limit = %+v, want five_hour at 1798149600 (a later allowed event must not hide the rejection)", l)
	}
}

// A rejected window while overage credits are paying for the call is not a
// stop, and neither is a rejection on a call that went on to succeed.
func TestDetectLimitIgnoresRejectionsThatDidNotStopTheCall(t *testing.T) {
	overage := parseOut(t, `[{"type":"rate_limit_event","rate_limit_info":{"status":"rejected","resetsAt":9,"rateLimitType":"five_hour","isUsingOverage":true}},
	 {"type":"result","is_error":true,"result":"some other error"}]`)
	if l := detectLimit(overage, time.Now()); l != nil {
		t.Errorf("overage rejection reported as a limit: %+v", l)
	}
	succeeded := parseOut(t, `[{"type":"rate_limit_event","rate_limit_info":{"status":"rejected","resetsAt":9,"rateLimitType":"five_hour"}},
	 {"type":"result","is_error":false,"result":"fine"}]`)
	if l := detectLimit(succeeded, time.Now()); l != nil {
		t.Errorf("successful call reported as a limit: %+v", l)
	}
}

func TestLimitFromTextFormats(t *testing.T) {
	warsaw, err := time.LoadLocation("Europe/Warsaw")
	if err != nil {
		t.Skip("no timezone database")
	}
	now := time.Date(2026, 10, 5, 23, 0, 0, 0, warsaw)
	cases := []struct {
		msg  string
		want time.Time
		kind string
	}{
		{"Claude AI usage limit reached|1798149600", time.Unix(1798149600, 0), ""},
		{"5-hour limit reached ∙ resets 3am", time.Date(2026, 10, 6, 3, 0, 0, 0, warsaw), "five_hour"},
		{"You've hit your limit · resets 2am (Europe/Paris)", time.Date(2026, 10, 6, 2, 0, 0, 0, warsaw), ""},
		{"You've hit your session limit · resets 4:20am (Europe/Warsaw)", time.Date(2026, 10, 6, 4, 20, 0, 0, warsaw), "five_hour"},
		{"You've hit your 5-hour limit · resets 12:10pm (America/Denver)", time.Date(2026, 10, 6, 20, 10, 0, 0, warsaw), "five_hour"},
		{"You've hit your weekly limit · resets Oct 9, 10am (Europe/Warsaw)", time.Date(2026, 10, 9, 10, 0, 0, 0, warsaw), "seven_day"},
		{"Usage limit reached · limit resets 11:30pm", time.Date(2026, 10, 5, 23, 30, 0, 0, warsaw), ""},
	}
	for _, c := range cases {
		l := limitFromText(c.msg, now)
		if l == nil {
			t.Errorf("%q: not recognised as a limit", c.msg)
			continue
		}
		if !l.ResetAt.Equal(c.want) {
			t.Errorf("%q: reset = %v, want %v", c.msg, l.ResetAt.In(warsaw), c.want)
		}
		if l.Kind != c.kind {
			t.Errorf("%q: kind = %q, want %q", c.msg, l.Kind, c.kind)
		}
	}
}

func TestLimitFromTextLeavesOtherFailuresAlone(t *testing.T) {
	for _, msg := range []string{
		"Not logged in · Please run /login",
		"Prompt is too long: context limit reached",
		"API Error: 529 overloaded",
		"",
	} {
		if l := limitFromText(msg, time.Now()); l != nil {
			t.Errorf("%q treated as a usage limit: %+v", msg, l)
		}
	}
}

// A banner that says a limit was hit but whose reset cannot be read is still
// a limit; the engine falls back to probing.
func TestLimitFromTextWithUnreadableReset(t *testing.T) {
	for _, msg := range []string{
		"You've hit your limit",
		"You've hit your limit · resets 4am (Not/AZone)",
	} {
		l := limitFromText(msg, time.Now())
		if l == nil || !l.ResetAt.IsZero() {
			t.Errorf("%q: got %+v, want a limit with no reset time", msg, l)
		}
	}
}

func limitBin(t *testing.T) string {
	t.Helper()
	p, err := filepath.Abs("testdata/fake-claude-limit.sh")
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func TestAgentReportsUsageLimit(t *testing.T) {
	r, _ := agentReq(t, spec.Step{ID: "a", Agent: &spec.AgentSpec{Prompt: "p"}}, "x")
	r.Env = append(r.Env, "CLAUDE_TEST_RESET=1798149600")
	res, err := NewAgent(sandbox.Confined{}, limitBin(t)).Run(context.Background(), r)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if res.Limit == nil {
		t.Fatal("Limit = nil, want the usage limit")
	}
	if res.Limit.ResetAt.Unix() != 1798149600 || res.Limit.Kind != "five_hour" {
		t.Errorf("Limit = %+v", res.Limit)
	}
	if res.SessionID != "sess-123" {
		t.Errorf("SessionID = %q, want sess-123", res.SessionID)
	}
	if res.ExitCode == 0 {
		t.Error("ExitCode = 0, want a failure")
	}
}

func TestAgentOrdinaryErrorIsNotALimit(t *testing.T) {
	bin, _ := filepath.Abs("testdata/fake-claude-error.sh")
	r, _ := agentReq(t, spec.Step{ID: "a", Agent: &spec.AgentSpec{Prompt: "p"}}, "x")
	res, err := NewAgent(sandbox.Confined{}, bin).Run(context.Background(), r)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if res.Limit != nil {
		t.Errorf("Limit = %+v, want nil for a login error", res.Limit)
	}
}

func TestAgentContinuesASession(t *testing.T) {
	r, cap := agentReq(t, spec.Step{ID: "a", Agent: &spec.AgentSpec{Prompt: "p"}}, "analyse AAPL")
	r.ResumeSession = "sess-123"
	if _, err := NewAgent(sandbox.Confined{}, fakeBin(t)).Run(context.Background(), r); err != nil {
		t.Fatalf("Run: %v", err)
	}
	args, _ := os.ReadFile(cap + ".args")
	if !strings.Contains(string(args), "--resume sess-123") {
		t.Errorf("args = %q, want --resume sess-123", args)
	}
	stdin, _ := os.ReadFile(cap + ".stdin")
	if !strings.Contains(string(stdin), "interrupted") || !strings.Contains(string(stdin), "analyse AAPL") {
		t.Errorf("stdin = %q, want the continue instruction followed by the task", stdin)
	}
}

func TestAgentDoesNotResumeByDefault(t *testing.T) {
	r, cap := agentReq(t, spec.Step{ID: "a", Agent: &spec.AgentSpec{Prompt: "p"}}, "x")
	if _, err := NewAgent(sandbox.Confined{}, fakeBin(t)).Run(context.Background(), r); err != nil {
		t.Fatalf("Run: %v", err)
	}
	args, _ := os.ReadFile(cap + ".args")
	if strings.Contains(string(args), "--resume") {
		t.Errorf("args = %q, want no --resume", args)
	}
}

// The message list of a long run is larger than the in-memory capture cap.
// The result must still be found.
func TestAgentParsesOutputLargerThanTheCaptureCap(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "big-claude.sh")
	script := `#!/bin/sh
cat > /dev/null
printf '[{"type":"assistant","message":"'
head -c 1500000 /dev/zero | tr '\0' 'a'
printf '"},{"type":"result","subtype":"success","is_error":false,"result":"the end","session_id":"s"}]'
`
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	r, _ := agentReq(t, spec.Step{ID: "a", Agent: &spec.AgentSpec{Prompt: "p"}}, "x")
	res, err := NewAgent(sandbox.Confined{}, bin).Run(context.Background(), r)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if res.Stdout != "the end" {
		t.Errorf("Stdout = %.40q, want the result text", res.Stdout)
	}
}
