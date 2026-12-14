package agentrun

import (
	"encoding/json"
	"strings"
	"time"
)

// Event is one entry in a chat, as the panel shows it.
type Event struct {
	Seq  int       `json:"seq"`
	Type string    `json:"type"` // user | text | tool | approval | done | error | note | result
	Time time.Time `json:"time"`

	Text   string   `json:"text,omitempty"`   // user message, agent text, error text
	Attach []string `json:"attach,omitempty"` // user: what was attached (labels)

	ID      string `json:"id,omitempty"`      // tool-use or approval ID
	Tool    string `json:"tool,omitempty"`    // tool name as the agent calls it
	Kind    string `json:"kind,omitempty"`    // approval: edit | command | tool | codex_mode
	Summary string `json:"summary,omitempty"` // one line: file, command, pattern…
	Detail  string `json:"detail,omitempty"`  // approval: diff or full command
	Status  string `json:"status,omitempty"`  // tool: running | ok | failed; approval: pending | allowed | allowed_chat | denied

	Checks []Check  `json:"checks,omitempty"` // result: what the agent verified
	Files  []string `json:"files,omitempty"`  // result: files the agent changed in this chat
	Before string   `json:"before,omitempty"` // result: screenshot ID before the fix
	After  string   `json:"after,omitempty"`  // result: screenshot ID after the fix

	CostUSD float64 `json:"cost_usd,omitempty"` // done (Claude Code)
	Failed  bool    `json:"failed,omitempty"`   // done: the turn ended with an error

	path  string // tool: file the tool works on, made relative to the project
	brk   bool   // parser: a new text block starts (not stored)
	final bool   // parser: the turn is over
}

// ---- Claude Code: --output-format stream-json ----

type claudeParser struct {
	streamed  bool // text arrived as deltas for the current message
	sessionID string
}

type claudeLine struct {
	Type      string          `json:"type"`
	Subtype   string          `json:"subtype"`
	SessionID string          `json:"session_id"`
	Parent    *string         `json:"parent_tool_use_id"`
	Event     json.RawMessage `json:"event"`
	Message   json.RawMessage `json:"message"`
	Result    string          `json:"result"`
	IsError   bool            `json:"is_error"`
	Cost      float64         `json:"total_cost_usd"`
	Errors    []string        `json:"errors"`
	Error     json.RawMessage `json:"error"`
}

type contentBlock struct {
	Type      string          `json:"type"`
	Text      string          `json:"text"`
	ID        string          `json:"id"`
	Name      string          `json:"name"`
	Input     json.RawMessage `json:"input"`
	ToolUseID string          `json:"tool_use_id"`
	IsError   bool            `json:"is_error"`
}

// parse turns one line of Claude Code's output into events. Work done by
// subagents (parent_tool_use_id set) is left out: the panel shows the
// subagent's own tool line.
func (p *claudeParser) parse(line []byte) []Event {
	var l claudeLine
	if json.Unmarshal(line, &l) != nil {
		return nil
	}
	if l.SessionID != "" {
		p.sessionID = l.SessionID
	}
	if l.Parent != nil && *l.Parent != "" {
		return nil
	}
	switch l.Type {
	case "stream_event":
		var ev struct {
			Type  string `json:"type"`
			Delta struct {
				Type string `json:"type"`
				Text string `json:"text"`
			} `json:"delta"`
		}
		if json.Unmarshal(l.Event, &ev) != nil {
			return nil
		}
		switch {
		case ev.Type == "message_start":
			p.streamed = false
			return []Event{{brk: true}}
		case ev.Type == "content_block_delta" && ev.Delta.Type == "text_delta" && ev.Delta.Text != "":
			p.streamed = true
			return []Event{{Type: "text", Text: ev.Delta.Text}}
		}
	case "assistant":
		var msg struct {
			Content []contentBlock `json:"content"`
		}
		_ = json.Unmarshal(l.Message, &msg)
		var out []Event
		for _, b := range msg.Content {
			switch b.Type {
			case "text":
				if !p.streamed && b.Text != "" {
					out = append(out, Event{Type: "text", Text: b.Text})
				}
			case "tool_use":
				summary, path := toolSummary(b.Name, b.Input)
				out = append(out, Event{Type: "tool", ID: b.ID, Tool: b.Name, Summary: summary, Status: "running", path: path})
			}
		}
		p.streamed = false
		if len(l.Error) > 0 && string(l.Error) != "null" {
			out = append(out, Event{Type: "error", Text: "Claude Code: " + strings.Trim(string(l.Error), `"`)})
		}
		return out
	case "user":
		var msg struct {
			Content json.RawMessage `json:"content"`
		}
		_ = json.Unmarshal(l.Message, &msg)
		var blocks []contentBlock
		if json.Unmarshal(msg.Content, &blocks) != nil {
			return nil // a plain-text user message (replayed): already shown
		}
		var out []Event
		for _, b := range blocks {
			if b.Type == "tool_result" && b.ToolUseID != "" {
				st := "ok"
				if b.IsError {
					st = "failed"
				}
				out = append(out, Event{Type: "tool", ID: b.ToolUseID, Status: st})
			}
		}
		return out
	case "result":
		done := Event{Type: "done", CostUSD: l.Cost, final: true}
		if l.IsError || (l.Subtype != "" && l.Subtype != "success") {
			done.Failed = true
			msg := strings.Join(l.Errors, "; ")
			if msg == "" {
				msg = l.Result
			}
			if msg == "" {
				msg = strings.ReplaceAll(l.Subtype, "_", " ")
			}
			done.Text = clip(msg, 600)
		}
		return []Event{done}
	}
	return nil
}

// ---- Codex: codex exec --json ----

type codexParser struct {
	threadID string
	started  map[string]bool
}

type codexItem struct {
	ID       string `json:"id"`
	Type     string `json:"type"`
	Text     string `json:"text"`
	Command  string `json:"command"`
	ExitCode *int   `json:"exit_code"`
	Status   string `json:"status"`
	Server   string `json:"server"`
	Tool     string `json:"tool"`
	Query    string `json:"query"`
	Message  string `json:"message"`
	Changes  []struct {
		Path string `json:"path"`
		Kind string `json:"kind"`
	} `json:"changes"`
}

func (p *codexParser) parse(line []byte) []Event {
	var l struct {
		Type     string    `json:"type"`
		ThreadID string    `json:"thread_id"`
		Item     codexItem `json:"item"`
		Message  string    `json:"message"`
		Error    struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	if json.Unmarshal(line, &l) != nil {
		return nil
	}
	if p.started == nil {
		p.started = map[string]bool{}
	}
	it := l.Item
	switch l.Type {
	case "thread.started":
		p.threadID = l.ThreadID
	case "item.started":
		if ev, ok := codexTool(it); ok {
			p.started[it.ID] = true
			return []Event{ev}
		}
	case "item.completed":
		switch it.Type {
		case "agent_message":
			if it.Text == "" {
				return nil
			}
			return []Event{{brk: true}, {Type: "text", Text: it.Text}, {brk: true}}
		case "error":
			return []Event{{Type: "error", Text: "Codex: " + it.Message}}
		}
		ev, ok := codexTool(it)
		if !ok {
			return nil
		}
		ev.Status = "ok"
		if it.Status == "failed" || (it.ExitCode != nil && *it.ExitCode != 0) {
			ev.Status = "failed"
		}
		if p.started[it.ID] {
			return []Event{{Type: "tool", ID: it.ID, Status: ev.Status}}
		}
		return []Event{ev}
	case "turn.completed":
		return []Event{{Type: "done", final: true}}
	case "turn.failed":
		return []Event{{Type: "done", Failed: true, Text: clip(l.Error.Message, 600), final: true}}
	case "error":
		return []Event{{Type: "error", Text: "Codex: " + clip(l.Message, 600)}}
	}
	return nil
}

func codexTool(it codexItem) (Event, bool) {
	ev := Event{Type: "tool", ID: it.ID, Status: "running"}
	switch it.Type {
	case "command_execution":
		ev.Tool, ev.Summary = "Shell", firstLine(it.Command, 140)
	case "file_change":
		var parts []string
		for _, c := range it.Changes {
			parts = append(parts, c.Kind+" "+c.Path)
		}
		ev.Tool, ev.Summary = "Edit", clip(strings.Join(parts, ", "), 200)
		if len(it.Changes) == 1 {
			ev.path = it.Changes[0].Path
			ev.Summary = it.Changes[0].Kind
		}
	case "mcp_tool_call":
		ev.Tool, ev.Summary = it.Server+": "+it.Tool, ""
	case "web_search":
		ev.Tool, ev.Summary = "Web search", clip(it.Query, 140)
	default:
		return Event{}, false
	}
	return ev, true
}

// ---- tool summaries ----

// toolSummary describes a Claude Code tool call in one line, and returns
// the file it works on (if any) so it can be shown relative to the project.
func toolSummary(name string, input json.RawMessage) (summary, path string) {
	var in map[string]any
	_ = json.Unmarshal(input, &in)
	str := func(k string) string { s, _ := in[k].(string); return s }
	switch name {
	case "Read", "Edit", "Write", "MultiEdit":
		return "", str("file_path")
	case "NotebookEdit", "NotebookRead":
		return "", str("notebook_path")
	case "Bash", "PowerShell":
		return firstLine(str("command"), 140), ""
	case "Grep":
		s := str("pattern")
		if p := str("path"); p != "" {
			s += " in " + p
		}
		return clip(s, 140), ""
	case "Glob":
		return clip(str("pattern"), 140), ""
	case "WebFetch":
		return clip(str("url"), 140), ""
	case "WebSearch":
		return clip(str("query"), 140), ""
	case "Task", "Agent":
		return clip(str("description"), 140), ""
	case "TodoWrite":
		return "update the to-do list", ""
	}
	if strings.HasPrefix(name, "mcp__") {
		if len(input) > 2 && string(input) != "{}" {
			return clip(string(input), 140), ""
		}
		return "", ""
	}
	if len(input) > 2 {
		return clip(string(input), 140), ""
	}
	return "", ""
}

// ToolLabel turns an agent tool name into a short label for the panel.
func ToolLabel(name string) string {
	if rest, ok := strings.CutPrefix(name, "mcp__"); ok {
		server, tool, _ := strings.Cut(rest, "__")
		return server + ": " + tool
	}
	return name
}

func firstLine(s string, n int) string {
	s = strings.TrimSpace(s)
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = s[:i] + " …"
	}
	return clip(s, n)
}

func clip(s string, n int) string {
	s = strings.TrimSpace(s)
	if r := []rune(s); len(r) > n {
		return string(r[:n-1]) + "…"
	}
	return s
}
