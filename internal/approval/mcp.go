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

// asker is how the tool reaches the agent; a variable for tests.
var asker = Ask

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
	return s
}

func decide(ctx context.Context, req *mcp.CallToolRequest, socket, turn string) Decision {
	var r Request
	if err := json.Unmarshal(req.Params.Arguments, &r); err != nil || r.Tool == "" {
		return Unavailable("the request could not be read")
	}
	r.Turn = turn

	// Keep the call alive while the operator decides: a request waits until
	// it is answered, and the CLI drops a stdio call that is silent too long.
	stop := make(chan struct{})
	defer close(stop)
	if tok := req.Params.GetProgressToken(); tok != nil && req.Session != nil {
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
					_ = req.Session.NotifyProgress(ctx, &mcp.ProgressNotificationParams{
						ProgressToken: tok, Progress: n, Message: "waiting for the operator",
					})
				}
			}
		}()
	}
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
