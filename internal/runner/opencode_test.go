package runner

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hacKarim/cadence/internal/sandbox"
	"github.com/hacKarim/cadence/internal/spec"
)

func openCodeReq(t *testing.T, st spec.Step, mode string) (Request, string) {
	t.Helper()
	r, _ := agentReq(t, st, "do the task")
	capture := filepath.Join(t.TempDir(), "cap")
	r.Env = append(r.Env, "OPENCODE_TEST_CAPTURE="+capture, "OPENCODE_TEST_MODE="+mode)
	return r, capture
}

func fakeOpenCode(t *testing.T) Runner {
	t.Helper()
	p, err := filepath.Abs("testdata/fake-opencode.sh")
	if err != nil {
		t.Fatal(err)
	}
	return NewOpenCode(sandbox.Confined{}, p)
}

// The answer is what the agent said last, and the usage is the sum of every
// step it took to get there.
func TestOpenCodeReadsTheAnswerAndTheUsage(t *testing.T) {
	st := spec.Step{ID: "a", Agent: &spec.AgentSpec{Prompt: "p", Backend: spec.BackendOpenCode, Model: "opencode/some-model", ElevatedPermissions: true}}
	r, capture := openCodeReq(t, st, "")
	r.ResumeSession = "ses_0"
	res, err := fakeOpenCode(t).Run(context.Background(), r)
	if err != nil {
		t.Fatal(err)
	}
	if res.ExitCode != 0 || res.Stdout != "the answer" {
		t.Errorf("exit %d, answer %q; want the text of the last message only", res.ExitCode, res.Stdout)
	}
	if res.InputTokens != 120 || res.OutputTokens != 15 || res.CacheReadTokens != 1512 || res.CacheWriteTokens != 3 || res.Turns != 2 {
		t.Errorf("usage = %d in, %d out, %d/%d cache, %d turns", res.InputTokens, res.OutputTokens, res.CacheReadTokens, res.CacheWriteTokens, res.Turns)
	}
	if res.CostUSD < 0.0029 || res.CostUSD > 0.0031 || res.SessionID != "ses_1" || res.Model != "opencode/some-model" {
		t.Errorf("cost %v, session %q, model %q", res.CostUSD, res.SessionID, res.Model)
	}
	args, _ := os.ReadFile(capture + ".args")
	for _, want := range []string{"run --standalone --format json", "--session ses_0", "--model opencode/some-model", "--auto"} {
		if !strings.Contains(string(args), want) {
			t.Errorf("argv %q lacks %q", args, want)
		}
	}
	in, _ := os.ReadFile(capture + ".stdin")
	if !strings.Contains(string(in), "do the task") || !strings.Contains(string(in), "interrupted") {
		t.Errorf("stdin = %q; want the prompt, opened by the note that it continues", in)
	}
}

func TestOpenCodeWithoutElevatedPermissionsDoesNotAutoApprove(t *testing.T) {
	r, capture := openCodeReq(t, spec.Step{ID: "a", Agent: &spec.AgentSpec{Prompt: "p"}}, "")
	if _, err := fakeOpenCode(t).Run(context.Background(), r); err != nil {
		t.Fatal(err)
	}
	if args, _ := os.ReadFile(capture + ".args"); strings.Contains(string(args), "--auto") {
		t.Errorf("argv %q grants permissions nobody asked for", args)
	}
}

// opencode exits 0 after an error event, so the event is what fails the step.
func TestOpenCodeErrorEventFailsTheStep(t *testing.T) {
	r, _ := openCodeReq(t, spec.Step{ID: "a", Agent: &spec.AgentSpec{Prompt: "p"}}, "error")
	res, err := fakeOpenCode(t).Run(context.Background(), r)
	if err != nil {
		t.Fatal(err)
	}
	if res.ExitCode == 0 || !strings.Contains(res.Stderr, "Model unavailable") || res.Limit != nil {
		t.Errorf("exit %d, stderr %q, limit %v; want a plain failure with the reason", res.ExitCode, res.Stderr, res.Limit)
	}
}

func TestOpenCodeRateRefusalIsAUsageLimit(t *testing.T) {
	r, _ := openCodeReq(t, spec.Step{ID: "a", Agent: &spec.AgentSpec{Prompt: "p"}}, "limit")
	res, err := fakeOpenCode(t).Run(context.Background(), r)
	if err != nil {
		t.Fatal(err)
	}
	if res.Limit == nil || !res.Limit.ResetAt.IsZero() {
		t.Errorf("limit = %+v; want a usage limit with no known reset", res.Limit)
	}
}

// The digits of a status code inside some other number, or a mention of a
// quota that was not exceeded, is an ordinary failure, not a reason to wait.
func TestOpenCodeLimitIsNotGuessedFromLooseText(t *testing.T) {
	for _, msg := range []string{"request req_14290ab failed: invalid model", "port 14290 refused", "quota check passed, then the model failed"} {
		if l := openCodeLimit("provider.error", msg); l != nil {
			t.Errorf("%q was read as a usage limit", msg)
		}
	}
	for _, msg := range []string{"HTTP 429", "429: slow down", "status=429", "Rate limit reached", "insufficient_quota", "You exceeded your current quota"} {
		if l := openCodeLimit("provider.error", msg); l == nil {
			t.Errorf("%q was not read as a usage limit", msg)
		}
	}
}
