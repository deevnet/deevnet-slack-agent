package approval

import (
	"context"
	"encoding/json"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// ServerName and ToolName make the prompt tool's full name, which the CLI is
// given with --permission-prompt-tool.
const (
	ServerName = "deevnet-approve"
	ToolName   = "approve"
	FullName   = "mcp__" + ServerName + "__" + ToolName
)

// keepAlive is how often a waiting request tells the CLI it is still alive,
// well inside the CLI's 30-minute idle limit for stdio servers.
var keepAlive = 30 * time.Second

// asker and worker are how the tools reach the agent; variables for tests.
var (
	asker  = Ask
	worker = AskWork
)

// The work-session tools, named for --allowedTools: the code form in Slack is
// their confirmation, so they are not put through the approval prompt too.
var WorkTools = []struct{ Name, Kind, Description string }{
	{"work_session_open", WorkOpen, "Asks the operator in Slack to open a work session: OpenBao unsealed, the vault password " +
		"available to ansible-playbook, and the session's SSH key in its agent, for four hours. Waits until the operator " +
		"answers. Returns only whether a session is open, and until when. Use it before a step that needs the vault, " +
		"OpenBao or a host."},
	{"work_session_close", WorkClose, "Closes this thread's work session: OpenBao sealed again and the kit taken back. " +
		"Use it when the work that needed it is done."},
	{"work_session_status", WorkStatus, "Says whether a work session is open, and until when."},
}

// WorkToolNames are the tools' full names.
func WorkToolNames() []string {
	var out []string
	for _, t := range WorkTools {
		out = append(out, "mcp__"+ServerName+"__"+t.Name)
	}
	return out
}

// ServeStdio runs the prompt tool over standard input and output, as the CLI
// starts it for one turn. Every request is forwarded to the agent at socket.
func ServeStdio(ctx context.Context, socket, turn string) error {
	return NewServer(socket, turn).Run(ctx, &mcp.StdioTransport{})
}

// NewServer builds the MCP server with its one tool.
func NewServer(socket, turn string) *mcp.Server {
	s := mcp.NewServer(&mcp.Implementation{Name: ServerName, Version: "1"}, nil)
	s.AddTool(&mcp.Tool{
		Name:        ToolName,
		Description: "Puts a step that needs permission to the operator in Slack and returns their decision.",
		InputSchema: json.RawMessage(`{"type":"object","properties":{"tool_name":{"type":"string"},"input":{"type":"object"},"tool_use_id":{"type":"string"}},"required":["tool_name","input"]}`),
	}, func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		return result(decide(ctx, req, socket, turn)), nil
	})
	for _, t := range WorkTools {
		kind := t.Kind
		s.AddTool(&mcp.Tool{Name: t.Name, Description: t.Description, InputSchema: json.RawMessage(`{"type":"object","properties":{}}`)},
			func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
				stop := keepAliveUntil(ctx, req, "waiting for the operator's code")
				defer stop()
				text, err := worker(ctx, socket, Request{Turn: turn, Kind: kind})
				if err != nil {
					text = "sealed: the Slack agent could not be reached (" + err.Error() + ")"
				}
				return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: text}}}, nil
			})
	}
	return s
}

// keepAliveUntil sends MCP progress while a call waits, so the CLI does not
// drop it as idle; the returned func stops it.
func keepAliveUntil(ctx context.Context, req *mcp.CallToolRequest, msg string) func() {
	stop := make(chan struct{})
	tok := req.Params.GetProgressToken()
	if tok == nil || req.Session == nil {
		return func() { close(stop) }
	}
	go func() {
		t := time.NewTicker(keepAlive)
		defer t.Stop()
		n := 0.0
		for {
			select {
			case <-stop:
				return
			case <-ctx.Done():
				return
			case <-t.C:
				n++
				_ = req.Session.NotifyProgress(ctx, &mcp.ProgressNotificationParams{ProgressToken: tok, Progress: n, Message: msg})
			}
		}
	}()
	return func() { close(stop) }
}

func decide(ctx context.Context, req *mcp.CallToolRequest, socket, turn string) Decision {
	var r Request
	if err := json.Unmarshal(req.Params.Arguments, &r); err != nil || r.Tool == "" {
		return Unavailable("the request could not be read")
	}
	r.Turn = turn

	// Keep the call alive while the operator decides: a request waits until
	// it is answered, and the CLI drops a stdio call that is silent too long.
	stop := keepAliveUntil(ctx, req, "waiting for the operator")
	defer stop()
	d, err := asker(ctx, socket, r)
	if err != nil {
		return Unavailable(err.Error())
	}
	return d
}

// result puts a decision in the one text block the CLI reads, with no
// structured content.
func result(d Decision) *mcp.CallToolResult {
	b, _ := json.Marshal(d)
	return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: string(b)}}}
}
