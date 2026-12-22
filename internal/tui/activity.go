package tui

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/hacKarim/cadence/internal/jail"
	"github.com/hacKarim/cadence/internal/store"
)

// EventKind says what one line of an agent's activity is.
type EventKind int

// The kinds of activity.
const (
	EventTool   EventKind = iota // the agent called a tool
	EventSpawn                   // the agent started a sub-agent
	EventText                    // the agent said something
	EventLimit                   // the CLI reported a usage limit
	EventResult                  // the agent finished
)

// Event is one thing an agent did, in the order it happened.
type Event struct {
	Kind  EventKind
	At    time.Time // zero when the log did not say
	Agent string    // the sub-agent that did it, by the id of the call that started it; "" for the main agent
	ID    string    // the tool call's id
	Tool  string
	Text  string
	// Done and Failed describe a tool call: whether its result has arrived,
	// and whether that result was an error. End is when it arrived, and
	// Result is the start of what it said.
	Done, Failed bool
	End          time.Time
	Result       string
}

// SubAgent is an agent that another agent started.
type SubAgent struct {
	ID          string // the id of the tool call that started it
	Description string
	Type        string
	Status      string // "running", "completed", "failed", …
	LastTool    string
	Summary     string
	Tokens      int
	ToolUses    int
	Duration    time.Duration
	Start, End  time.Time
	Depth       int
	Background  bool
}

// Running reports whether the sub-agent has not finished.
func (a SubAgent) Running() bool { return a.Status == "running" }

// Activity is what an agent step did, read from its message log.
type Activity struct {
	Events  []Event
	Agents  []SubAgent
	Model   string
	Session string
	Turns   int
	CostUSD float64
	Tools   int  // tool calls by the main agent and its sub-agents
	Done    bool // the result message has been written
	Failed  bool
}

// actMsg is one message of the CLI's stream, with only the fields read here.
type actMsg struct {
	Type      string          `json:"type"`
	Subtype   string          `json:"subtype"`
	Parent    *string         `json:"parent_tool_use_id"`
	Timestamp json.RawMessage `json:"timestamp"` // a time as text (claude) or milliseconds (opencode)
	WrittenAt string          `json:"written_at"`
	Model     string          `json:"model"`
	Session   string          `json:"session_id"`
	Message   struct {
		Content json.RawMessage `json:"content"`
	} `json:"message"`

	// Sub-agent lifecycle messages.
	ToolUseID    string `json:"tool_use_id"`
	Description  string `json:"description"`
	SubagentType string `json:"subagent_type"`
	Status       string `json:"status"`
	Summary      string `json:"summary"`
	LastToolName string `json:"last_tool_name"`
	Background   bool   `json:"is_backgrounded"`
	Depth        int    `json:"spawn_depth"`
	Usage        struct {
		TotalTokens int `json:"total_tokens"`
		ToolUses    int `json:"tool_uses"`
		DurationMS  int `json:"duration_ms"`
	} `json:"usage"`

	// The result message.
	IsError bool    `json:"is_error"`
	Turns   int     `json:"num_turns"`
	CostUSD float64 `json:"total_cost_usd"`

	RateLimit *struct {
		Status   string `json:"status"`
		ResetsAt int64  `json:"resetsAt"`
		Type     string `json:"rateLimitType"`
	} `json:"rate_limit_info"`

	// The opencode backend's events: one part of a message each.
	OCSession string `json:"sessionID"`
	Part      struct {
		ID     string  `json:"id"`
		Type   string  `json:"type"`
		Text   string  `json:"text"`
		Tool   string  `json:"tool"`
		Reason string  `json:"reason"`
		Cost   float64 `json:"cost"`
		State  struct {
			Status string          `json:"status"`
			Input  json.RawMessage `json:"input"`
			Output string          `json:"output"`
			Time   struct {
				Start int64 `json:"start"`
				End   int64 `json:"end"`
			} `json:"time"`
		} `json:"state"`
	} `json:"part"`
	OCError struct {
		Type    string `json:"type"`
		Message string `json:"message"`
	} `json:"error"`
}

type actBlock struct {
	Type      string          `json:"type"`
	Text      string          `json:"text"`
	Name      string          `json:"name"`
	ID        string          `json:"id"`
	Input     json.RawMessage `json:"input"`
	ToolUseID string          `json:"tool_use_id"`
	IsError   bool            `json:"is_error"`
	Content   json.RawMessage `json:"content"`
}

// resultText is the start of a tool result, which is either a string or a
// list of text blocks.
func resultText(raw json.RawMessage) string {
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return oneLine(s)
	}
	var blocks []actBlock
	if json.Unmarshal(raw, &blocks) == nil {
		for _, b := range blocks {
			if b.Text != "" {
				return oneLine(b.Text)
			}
		}
	}
	return ""
}

func (m actMsg) at() time.Time {
	var stamp string
	if json.Unmarshal(m.Timestamp, &stamp) != nil {
		var ms int64
		if json.Unmarshal(m.Timestamp, &ms) == nil && ms > 0 {
			return time.UnixMilli(ms)
		}
	}
	for _, s := range []string{stamp, m.WrittenAt} {
		if t, err := time.Parse(time.RFC3339Nano, s); err == nil {
			return t
		}
	}
	return time.Time{}
}

// ParseActivity reads an agent's message log: one JSON message a line, as
// the CLI streams it, or the JSON array an older run wrote. It reads what is
// there and stops quietly at a line still being written, so it can be called
// on the log of a step that is running.
func ParseActivity(r io.Reader) Activity {
	var act Activity
	br := bufio.NewReaderSize(r, 64<<10)
	for {
		b, err := br.Peek(1)
		if err != nil {
			return act
		}
		if b[0] != ' ' && b[0] != '\n' && b[0] != '\r' && b[0] != '\t' {
			break
		}
		br.ReadByte()
	}
	dec := json.NewDecoder(br)
	if b, _ := br.Peek(1); len(b) == 1 && b[0] == '[' {
		if _, err := dec.Token(); err != nil {
			return act
		}
	}
	tools := map[string]int{}  // tool call id → index into Events
	agents := map[string]int{} // spawning call id → index into Agents
	agent := func(id string) *SubAgent {
		i, ok := agents[id]
		if !ok {
			i = len(act.Agents)
			agents[id] = i
			act.Agents = append(act.Agents, SubAgent{ID: id, Status: "running"})
		}
		return &act.Agents[i]
	}
	var last time.Time
	for dec.More() {
		var m actMsg
		if err := dec.Decode(&m); err != nil {
			break // a line still being written, or not a message list at all
		}
		at := m.at()
		if at.IsZero() {
			at = last
		} else {
			last = at
		}
		parent := ""
		if m.Parent != nil {
			parent = *m.Parent
		}
		switch m.Type {
		case "system":
			switch m.Subtype {
			case "init":
				act.Model, act.Session = m.Model, m.Session
			case "task_started":
				a := agent(m.ToolUseID)
				a.Description, a.Type, a.Background, a.Depth, a.Start = m.Description, m.SubagentType, m.Background, m.Depth, at
			case "task_progress":
				a := agent(m.ToolUseID)
				a.LastTool, a.Tokens, a.ToolUses = m.LastToolName, m.Usage.TotalTokens, m.Usage.ToolUses
				a.Duration = time.Duration(m.Usage.DurationMS) * time.Millisecond
			case "task_notification":
				a := agent(m.ToolUseID)
				a.Status, a.Summary, a.End = m.Status, oneLine(m.Summary), at
				if m.Usage.TotalTokens > 0 {
					a.Tokens, a.ToolUses = m.Usage.TotalTokens, m.Usage.ToolUses
					a.Duration = time.Duration(m.Usage.DurationMS) * time.Millisecond
				}
			}
		case "assistant", "user":
			var blocks []actBlock
			if json.Unmarshal(m.Message.Content, &blocks) != nil {
				continue // plain text content: a prompt, not activity
			}
			for _, b := range blocks {
				switch b.Type {
				case "text":
					if m.Type == "assistant" && strings.TrimSpace(b.Text) != "" {
						act.Events = append(act.Events, Event{Kind: EventText, At: at, Agent: parent, Text: oneLine(b.Text)})
					}
				case "tool_use":
					ev := Event{Kind: EventTool, At: at, Agent: parent, ID: b.ID, Tool: b.Name, Text: toolSummary(b.Name, b.Input)}
					if b.Name == "Agent" || b.Name == "Task" {
						ev.Kind = EventSpawn
						a := agent(b.ID)
						if a.Description == "" {
							a.Description = ev.Text
						}
						if a.Start.IsZero() {
							a.Start = at
						}
					}
					act.Tools++
					tools[b.ID] = len(act.Events)
					act.Events = append(act.Events, ev)
				case "tool_result":
					if i, ok := tools[b.ToolUseID]; ok {
						act.Events[i].Done, act.Events[i].Failed, act.Events[i].End = true, b.IsError, at
						act.Events[i].Result = resultText(b.Content)
					}
					// A sub-agent whose call has returned is finished, even
					// if no lifecycle message said so.
					if i, ok := agents[b.ToolUseID]; ok && act.Agents[i].Running() {
						a := &act.Agents[i]
						a.Status, a.End = "completed", at
						if b.IsError {
							a.Status = "failed"
						}
					}
				}
			}
		// The opencode backend. It has no closing message: a step that ended
		// for any reason but more tool calls was the last one.
		case "text":
			act.Session = m.OCSession
			if strings.TrimSpace(m.Part.Text) != "" {
				act.Events = append(act.Events, Event{Kind: EventText, At: at, Text: oneLine(m.Part.Text)})
			}
		case "tool_use":
			act.Session = m.OCSession
			ev := Event{Kind: EventTool, At: at, ID: m.Part.ID, Tool: m.Part.Tool, Text: toolSummary(m.Part.Tool, m.Part.State.Input)}
			if s := m.Part.State; s.Status == "completed" || s.Status == "error" {
				ev.Done, ev.Failed, ev.Result = true, s.Status == "error", oneLine(s.Output)
				if s.Time.Start > 0 && s.Time.End > 0 {
					ev.At, ev.End = time.UnixMilli(s.Time.Start), time.UnixMilli(s.Time.End)
				}
			}
			act.Tools++
			act.Events = append(act.Events, ev)
		case "step_finish":
			act.Session = m.OCSession
			act.Turns++
			act.CostUSD += m.Part.Cost
			if m.Part.Reason != "tool-calls" {
				act.Done = true
				act.Events = append(act.Events, Event{Kind: EventResult, At: at})
			}
		case "error":
			act.Done, act.Failed = true, true
			act.Events = append(act.Events, Event{Kind: EventText, At: at, Text: oneLine(m.OCError.Type + ": " + m.OCError.Message)},
				Event{Kind: EventResult, At: at, Failed: true})
		case "rate_limit_event":
			if m.RateLimit != nil && m.RateLimit.Status != "" && m.RateLimit.Status != "allowed" {
				text := strings.ReplaceAll(m.RateLimit.Type, "_", " ") + " limit " + strings.ReplaceAll(m.RateLimit.Status, "_", " ")
				if m.RateLimit.ResetsAt > 0 {
					text += ", resets " + time.Unix(m.RateLimit.ResetsAt, 0).Local().Format("Mon 15:04")
				}
				act.Events = append(act.Events, Event{Kind: EventLimit, At: at, Text: strings.TrimSpace(text)})
			}
		case "result":
			act.Done, act.Failed, act.Turns, act.CostUSD = true, m.IsError, m.Turns, m.CostUSD
			if act.Session == "" {
				act.Session = m.Session
			}
			act.Events = append(act.Events, Event{Kind: EventResult, At: at, Failed: m.IsError})
		}
	}
	for i := range act.Agents {
		a := &act.Agents[i]
		if a.Duration == 0 && !a.Start.IsZero() && !a.End.IsZero() {
			a.Duration = a.End.Sub(a.Start)
		}
		// Nothing can still be running once the agent that started it is done.
		if act.Done && a.Running() {
			a.Status = "ended"
		}
	}
	return act
}

// toolSummary is the one thing worth reading about a tool call: the command,
// the file, the pattern, the address.
func toolSummary(name string, input json.RawMessage) string {
	var in map[string]any
	if json.Unmarshal(input, &in) != nil {
		return ""
	}
	for _, k := range []string{"command", "file_path", "filePath", "pattern", "url", "query", "description", "prompt", "skill", "path"} {
		if v, ok := in[k].(string); ok && v != "" {
			return oneLine(v)
		}
	}
	for _, v := range in {
		if s, ok := v.(string); ok && s != "" {
			return oneLine(s)
		}
	}
	return ""
}

// oneLine collapses text to a single line of at most a few hundred runes.
func oneLine(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	if r := []rune(s); len(r) > 300 {
		s = string(r[:300]) + "…"
	}
	return s
}

// ItemLogPath is where an item's message log is.
func ItemLogPath(it store.StepItem) string {
	if it.JailDir == "" {
		return ""
	}
	return filepath.Join(jail.MetaDirFor(it.JailDir), "stdout.log")
}

// ItemActivity reads what an agent item did. ok is false when the item has
// no log to read: it has not started, or it is not an agent's.
func ItemActivity(it store.StepItem) (act Activity, ok bool) {
	p := ItemLogPath(it)
	if p == "" {
		return act, false
	}
	f, err := os.Open(p)
	if err != nil {
		return act, false
	}
	defer f.Close()
	act = ParseActivity(f)
	return act, act.Session != "" || len(act.Events) > 0 || act.Done
}

// logStamp changes whenever an item's log does, so readers of a running
// step know when to read it again.
func logStamp(it store.StepItem) string {
	if st, err := os.Stat(ItemLogPath(it)); err == nil {
		return fmt.Sprintf("%d", st.Size())
	}
	return "-"
}

// agentNames gives each sub-agent a short label for the activity list.
func agentNames(agents []SubAgent) map[string]string {
	names := map[string]string{}
	for _, a := range agents {
		n := a.Description
		if n == "" {
			n = a.Type
		}
		if n == "" {
			n = "sub-agent"
		}
		names[a.ID] = n
	}
	return names
}

func clock(t time.Time) string {
	if t.IsZero() {
		return "        "
	}
	return t.Local().Format("15:04:05")
}

// ActivityLines renders an agent's activity as a feed: a time, a mark, the
// tool, what it was given, and how it went. A sub-agent's lines are indented
// under a rule naming it.
func ActivityLines(act Activity, running bool, width int, now time.Time) []string {
	if len(act.Events) == 0 {
		if running {
			return []string{styleBusy.Render("> the agent has started; nothing to show yet")}
		}
		return []string{styleDim.Render("(no activity was recorded for this step)")}
	}
	names := agentNames(act.Agents)
	var out []string
	for _, ev := range act.Events {
		indent := ""
		if ev.Agent != "" {
			indent = styleHarness.Render("│ ")
		}
		room := width - 9 - indentWidth(indent)
		var line string
		switch ev.Kind {
		case EventText:
			line = styleAccent.Render("» ") + truncate(ev.Text, room-2)
		case EventLimit:
			line = styleWait.Render("~ " + truncate(ev.Text, room-2))
		case EventResult:
			word, st := "finished", styleGood
			if ev.Failed {
				word, st = "ended with an error", styleBad
			}
			line = st.Render(fmt.Sprintf("■ %s · %s · %s · %s", word, plural(act.Turns, "turn"), plural(act.Tools, "tool call"), money(act.CostUSD)))
		default:
			mark, st, tail := ">", styleBusy, "running "+span(now.Sub(ev.At))
			switch {
			case ev.Done && ev.Failed:
				mark, st, tail = "x", styleBad, "error"
			case ev.Done:
				mark, st, tail = "+", styleGood, ""
				if !ev.End.IsZero() && !ev.At.IsZero() {
					tail = span(ev.End.Sub(ev.At))
				}
			case !running:
				mark, st, tail = ".", styleDim, "no result"
			}
			if ev.At.IsZero() && !ev.Done {
				tail = "running"
			}
			tool := fmt.Sprintf("%-9s", truncate(ev.Tool, 9))
			toolStyle := styleTokens
			text := ev.Text
			if ev.Kind == EventSpawn {
				toolStyle = styleHarness
				mark = "◆"
				if n := names[ev.ID]; n != "" {
					text = n
				}
			}
			textW := room - 2 - 10 - len([]rune(tail)) - 1
			if textW < 4 {
				textW = 4
			}
			line = st.Render(mark) + " " + toolStyle.Render(tool) + " " +
				fmt.Sprintf("%-*s", textW, truncate(text, textW)) + " " + styleDim.Render(tail)
		}
		out = append(out, styleDim.Render(clock(ev.At))+" "+indent+line)
	}
	if running && !act.Done {
		out = append(out, styleBusy.Render("         > working…"))
	}
	return clipAll(out, width)
}

// indentWidth is the printed width of the sub-agent indent, which is either
// absent or two cells wide.
func indentWidth(s string) int {
	if s == "" {
		return 0
	}
	return 2
}

// AgentLines renders the agents of a step as a tree: the main agent, and
// under it the sub-agents it started, each with what it used.
func AgentLines(act Activity, running bool, width int, now time.Time) []string {
	state := styleGood.Render("+ done")
	switch {
	case act.Failed:
		state = styleBad.Render("x failed")
	case running && !act.Done:
		state = styleBusy.Render("> running")
	case !act.Done:
		state = styleDim.Render(". did not finish")
	}
	mainTools := 0
	for _, ev := range act.Events {
		if (ev.Kind == EventTool || ev.Kind == EventSpawn) && ev.Agent == "" {
			mainTools++
		}
	}
	facts := []string{plural(mainTools, "tool call")}
	if act.Turns > 0 {
		facts = append(facts, plural(act.Turns, "turn"))
	}
	if act.CostUSD > 0 {
		facts = append(facts, money(act.CostUSD))
	}
	if act.Model != "" {
		facts = append(facts, act.Model)
	}
	out := []string{
		styleTitle.Render("main agent") + "  " + state + styleDim.Render("  "+strings.Join(facts, " · ")),
	}
	if act.Session != "" {
		out = append(out, styleDim.Render("  session "+act.Session))
	}
	if len(act.Agents) == 0 {
		return clipAll(append(out, "", styleDim.Render("It started no sub-agents.")), width)
	}
	active := 0
	for _, a := range act.Agents {
		if a.Running() {
			active++
		}
	}
	head := fmt.Sprintf("SUB-AGENTS  %d", len(act.Agents))
	if active > 0 {
		head += fmt.Sprintf(" · %d running", active)
	}
	out = append(out, "", styleSubtle.Render(head))
	for i, a := range act.Agents {
		branch := "├─ "
		pad := "│  "
		if i == len(act.Agents)-1 {
			branch, pad = "└─ ", "   "
		}
		mark, st := "+", styleGood
		switch {
		case a.Running():
			mark, st = ">", styleBusy
		case a.Status == "failed" || a.Status == "killed" || a.Status == "stopped":
			mark, st = "x", styleBad
		case a.Status != "completed":
			mark, st = ".", styleDim
		}
		dur := a.Duration
		if a.Running() && !a.Start.IsZero() {
			dur = now.Sub(a.Start)
		}
		where := "foreground"
		if a.Background {
			where = "background"
		}
		name := a.Description
		if name == "" {
			name = "sub-agent"
		}
		kind := a.Type
		if kind == "" {
			kind = "agent"
		}
		// The first line says what it is and how it went; the second what it
		// used and what it came back with.
		left := styleDim.Render(branch) + st.Render(mark) + " " + truncate(name, width-len([]rune(kind))-len([]rune(a.Status))-18) + " " + styleHarness.Render(kind)
		out = append(out, spread(left, st.Render(a.Status)+styleDim.Render(" · "+span(dur)), width))
		used := styleDim.Render(pad+"  ") + styleTokens.Render(tokensOrDash(a.Tokens)+" tok") + styleDim.Render(" · "+plural(a.ToolUses, "tool call")+" · "+where)
		switch {
		case a.Summary != "":
			used += styleDim.Render(" · reported: " + a.Summary)
		case a.LastTool != "":
			used += styleDim.Render(" · last tool: " + a.LastTool)
		}
		out = append(out, used)
	}
	return clipAll(out, width)
}
