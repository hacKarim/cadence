package runner

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// UsageLimit reports that an agent call was refused because the account's
// subscription usage window is spent. It is not a failure of the step: the
// same call will succeed once the window resets, so the engine waits rather
// than spending a retry on it.
type UsageLimit struct {
	// Kind is the window that was exhausted, as the CLI names it
	// ("five_hour", "seven_day", ...). Empty when only the message was
	// available to go on.
	Kind string
	// ResetAt is when the window reopens. Zero when the CLI did not say.
	ResetAt time.Time
	// Message is the CLI's own wording, kept for the run record.
	Message string
}

func (u *UsageLimit) String() string {
	kind := u.Kind
	if kind == "" {
		kind = "usage"
	}
	if u.ResetAt.IsZero() {
		return fmt.Sprintf("%s limit reached, reset time unknown", kind)
	}
	return fmt.Sprintf("%s limit reached, resets %s", kind, u.ResetAt.Local().Format("Mon 15:04 MST"))
}

// rateLimitInfo is the payload of the CLI's rate_limit_event message.
type rateLimitInfo struct {
	Status         string `json:"status"`
	ResetsAt       int64  `json:"resetsAt"`
	RateLimitType  string `json:"rateLimitType"`
	IsUsingOverage bool   `json:"isUsingOverage"`
	UnifiedWindows map[string]struct {
		Status   string `json:"status"`
		ResetsAt int64  `json:"resetsAt"`
	} `json:"unifiedWindows"`
}

// cliMessage is one message of the CLI's output. Only the fields cadence
// reads are declared; the rest of each message is skipped by the decoder.
type cliMessage struct {
	Type string `json:"type"`
	envelope
	RateLimitInfo *rateLimitInfo `json:"rate_limit_info"`
}

// agentOutput is what cadence keeps from a whole CLI invocation.
type agentOutput struct {
	env    envelope
	hasEnv bool
	limit  *rateLimitInfo
}

// parseAgentOutput reads the CLI's output in any of the shapes it comes in: a
// single result object, a JSON array of messages (--output-format json with
// --verbose), or one message per line (stream-json). It reads from a stream
// because a long agent run's message log is far larger than the in-memory
// capture cap.
func parseAgentOutput(r io.Reader) (*agentOutput, error) {
	br := bufio.NewReader(r)
	dec := json.NewDecoder(br)
	out := &agentOutput{}

	take := func(m *cliMessage) {
		switch m.Type {
		case "rate_limit_event":
			if m.RateLimitInfo != nil {
				// A rejection is the fact that matters; a later "allowed" for
				// another window must not hide it.
				if out.limit == nil || out.limit.Status != "rejected" || m.RateLimitInfo.Status == "rejected" {
					out.limit = m.RateLimitInfo
				}
			}
		case "result", "":
			// The bare envelope of older CLIs carries type "result" too, but
			// a test double may omit it.
			if m.Type == "result" || m.Result != "" || m.Subtype != "" {
				out.env, out.hasEnv = m.envelope, true
			}
		}
	}

	first, err := peekNonSpace(br)
	if err != nil {
		return nil, errors.New("empty output")
	}
	if first == '[' {
		if _, err := dec.Token(); err != nil {
			return nil, err
		}
		for dec.More() {
			var m cliMessage
			if err := dec.Decode(&m); err != nil {
				return nil, err
			}
			take(&m)
		}
	} else {
		for {
			var m cliMessage
			if err := dec.Decode(&m); err != nil {
				if errors.Is(err, io.EOF) {
					break
				}
				return nil, err
			}
			take(&m)
		}
	}
	if !out.hasEnv {
		return nil, errors.New("no result message")
	}
	return out, nil
}

func peekNonSpace(br *bufio.Reader) (byte, error) {
	for {
		b, err := br.ReadByte()
		if err != nil {
			return 0, err
		}
		if b == ' ' || b == '\n' || b == '\r' || b == '\t' {
			continue
		}
		return b, br.UnreadByte()
	}
}

// detectLimit decides whether a failed call was stopped by a usage limit. The
// structured event is preferred because it carries the reset as a timestamp;
// the message is the fallback for CLIs that do not emit the event.
func detectLimit(out *agentOutput, now time.Time) *UsageLimit {
	if !out.env.IsError {
		return nil
	}
	if li := out.limit; li != nil && li.Status == "rejected" && !li.IsUsingOverage {
		u := &UsageLimit{Kind: li.RateLimitType, Message: out.env.Result}
		ts := li.ResetsAt
		if w, ok := li.UnifiedWindows[li.RateLimitType]; ok && w.ResetsAt > 0 {
			ts = w.ResetsAt
		}
		if ts > 0 {
			u.ResetAt = time.Unix(ts, 0)
		}
		return u
	}
	return limitFromText(out.env.Result, now)
}

var (
	legacyLimitRe = regexp.MustCompile(`Claude AI usage limit reached\|(\d{9,})`)
	limitTextRe   = regexp.MustCompile(`(?i)(usage limit reached|\d+-hour limit reached|hit your (?:[a-z0-9-]+ )?limit)`)
	// "resets 3am", "resets 4:20am (Europe/Warsaw)", "resets Oct 9, 10am".
	resetRe = regexp.MustCompile(`(?i)resets\s+(?:at\s+)?(?:([a-z]{3})[a-z]*\s+(\d{1,2}),?\s+(?:at\s+)?)?(\d{1,2})(?::(\d{2}))?\s*(am|pm)(?:\s*\(([^)]+)\))?`)
)

// limitFromText recognises the usage-limit banners the CLI has printed over
// time and reads the reset out of them.
func limitFromText(msg string, now time.Time) *UsageLimit {
	if m := legacyLimitRe.FindStringSubmatch(msg); m != nil {
		ts, _ := strconv.ParseInt(m[1], 10, 64)
		return &UsageLimit{ResetAt: time.Unix(ts, 0), Message: msg}
	}
	if !limitTextRe.MatchString(msg) || strings.Contains(strings.ToLower(msg), "context limit") {
		return nil
	}
	u := &UsageLimit{Message: msg}
	lower := strings.ToLower(msg)
	switch {
	case strings.Contains(lower, "weekly"), strings.Contains(lower, "7-day"):
		u.Kind = "seven_day"
	case strings.Contains(lower, "5-hour"), strings.Contains(lower, "session limit"):
		u.Kind = "five_hour"
	}
	if m := resetRe.FindStringSubmatch(msg); m != nil {
		u.ResetAt = resetTime(m, now)
	}
	return u
}

var monthsByAbbrev = map[string]time.Month{
	"jan": time.January, "feb": time.February, "mar": time.March, "apr": time.April,
	"may": time.May, "jun": time.June, "jul": time.July, "aug": time.August,
	"sep": time.September, "oct": time.October, "nov": time.November, "dec": time.December,
}

// resetTime turns a matched "resets ..." clause into the next instant it can
// mean. A zero time means the clause could not be trusted.
func resetTime(m []string, now time.Time) time.Time {
	loc := now.Location()
	if m[6] != "" {
		l, err := time.LoadLocation(strings.TrimSpace(m[6]))
		if err != nil {
			return time.Time{}
		}
		loc = l
	}
	hour, _ := strconv.Atoi(m[3])
	minute := 0
	if m[4] != "" {
		minute, _ = strconv.Atoi(m[4])
	}
	if hour < 1 || hour > 12 || minute > 59 {
		return time.Time{}
	}
	hour %= 12
	if strings.EqualFold(m[5], "pm") {
		hour += 12
	}
	local := now.In(loc)

	if m[1] != "" {
		month, ok := monthsByAbbrev[strings.ToLower(m[1])]
		day, _ := strconv.Atoi(m[2])
		if !ok || day < 1 || day > 31 {
			return time.Time{}
		}
		t := time.Date(local.Year(), month, day, hour, minute, 0, 0, loc)
		if t.Before(local.Add(-24 * time.Hour)) {
			t = t.AddDate(1, 0, 0)
		}
		return t
	}
	t := time.Date(local.Year(), local.Month(), local.Day(), hour, minute, 0, 0, loc)
	if !t.After(local) {
		t = t.AddDate(0, 0, 1)
	}
	return t
}
