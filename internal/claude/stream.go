// Package claude runs one turn of a Claude Code session with the unmodified
// CLI (`claude -p`) and reads its stream-json output. It never uses the Agent
// SDK and never passes --bare: the agent runs on the operator's subscription,
// which --bare ignores.
package claude

import (
	"encoding/json"
	"fmt"
	"strings"
)

// Kind is what an Event carries.
type Kind int

const (
	KindInit   Kind = iota + 1 // the session started or resumed; SessionID is set
	KindText                   // Claude wrote text; Text is set
	KindTool                   // Claude called a tool; Text is a one-line summary
	KindResult                 // the turn ended; Result is set
)

// Event is one thing worth showing from the stream.
type Event struct {
	Kind      Kind
	SessionID string
	Text      string
	Result    *Result
}

// Result is how a turn ended.
type Result struct {
	SessionID string
	IsError   bool
	Subtype   string   // "success", or the kind of error
	Text      string   // the final answer, as the CLI reports it
	Denials   []string // one-line summaries of steps the permission settings refused
}

type line struct {
	Type      string `json:"type"`
	Subtype   string `json:"subtype"`
	SessionID string `json:"session_id"`
	Message   *struct {
		Content []block `json:"content"`
	} `json:"message"`
	IsError           bool     `json:"is_error"`
	Result            string   `json:"result"`
	PermissionDenials []denial `json:"permission_denials"`
	ParentToolUseID   *string  `json:"parent_tool_use_id"`
}

type block struct {
	Type  string          `json:"type"`
	Text  string          `json:"text"`
	Name  string          `json:"name"`
	Input json.RawMessage `json:"input"`
}

type denial struct {
	ToolName  string          `json:"tool_name"`
	ToolInput json.RawMessage `json:"tool_input"`
}

// Parse reads one line of stream-json. Lines it has no use for (rate-limit
// notices, tool results, a subagent's own messages) give no events.
func Parse(raw []byte) ([]Event, error) {
	var l line
	if err := json.Unmarshal(raw, &l); err != nil {
		return nil, fmt.Errorf("stream-json: %w", err)
	}
	switch l.Type {
	case "system":
		if l.Subtype == "init" && l.SessionID != "" {
			return []Event{{Kind: KindInit, SessionID: l.SessionID}}, nil
		}
	case "assistant":
		if l.Message == nil || l.ParentToolUseID != nil {
			return nil, nil // a subagent's messages are its own business
		}
		var evs []Event
		for _, b := range l.Message.Content {
			switch b.Type {
			case "text":
				if strings.TrimSpace(b.Text) != "" {
					evs = append(evs, Event{Kind: KindText, SessionID: l.SessionID, Text: b.Text})
				}
			case "tool_use":
				evs = append(evs, Event{Kind: KindTool, SessionID: l.SessionID, Text: Summarize(b.Name, b.Input)})
			}
		}
		return evs, nil
	case "result":
		r := &Result{SessionID: l.SessionID, IsError: l.IsError, Subtype: l.Subtype, Text: l.Result}
		for _, d := range l.PermissionDenials {
			r.Denials = append(r.Denials, Summarize(d.ToolName, d.ToolInput))
		}
		return []Event{{Kind: KindResult, SessionID: l.SessionID, Result: r}}, nil
	}
	return nil, nil
}

// summaryFields is the one input field that says what a tool call does.
var summaryFields = map[string]string{
	"Bash": "command", "Read": "file_path", "Edit": "file_path", "Write": "file_path",
	"NotebookEdit": "notebook_path", "Grep": "pattern", "Glob": "pattern",
	"WebFetch": "url", "WebSearch": "query", "Agent": "description", "Skill": "skill",
}

const summaryMax = 120

// Summarize puts a tool call on one short line: its name and, where there is
// one, the field that says what it does.
func Summarize(name string, input json.RawMessage) string {
	field, ok := summaryFields[name]
	if !ok || len(input) == 0 {
		return name
	}
	var in map[string]any
	if json.Unmarshal(input, &in) != nil {
		return name
	}
	v, _ := in[field].(string)
	v = strings.Join(strings.Fields(v), " ")
	if v == "" {
		return name
	}
	if r := []rune(v); len(r) > summaryMax {
		v = string(r[:summaryMax-1]) + "…"
	}
	return name + ": " + v
}
