package approval

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"net"
	"os"
	"path/filepath"
)

// Asker puts a request to the operator and waits for the answer. It returns
// when the operator answers or ctx ends.
type Asker interface {
	Ask(ctx context.Context, r Request) Decision
}

// The work-session ops Claude can ask for (ADR-0060 §3): it is told only
// whether a session is open, never anything that opens one.
const (
	WorkOpen   = "work-open"
	WorkClose  = "work-close"
	WorkStatus = "work-status"
)

// Worker answers a work-session op with the one line Claude is told.
type Worker interface {
	Work(ctx context.Context, r Request) string
}

type workReply struct {
	Text string `json:"text"`
}

// Listen opens the socket the prompt tool reaches the agent on. Its directory
// is made private to the agent's user (0700), which is what keeps anyone else
// from answering for the operator. A stale socket from an earlier run is
// removed.
func Listen(path string) (net.Listener, error) {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		return nil, err
	}
	if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	l, err := net.Listen("unix", path)
	if err != nil {
		return nil, err
	}
	if err := os.Chmod(path, 0o600); err != nil {
		l.Close()
		return nil, err
	}
	return l, nil
}

// Serve answers prompt-tool connections until ctx ends: one request and one
// decision per connection, each as a line of JSON. If the connection closes
// first (Claude's turn ended), the ask is abandoned.
func Serve(ctx context.Context, l net.Listener, a Asker, w Worker) {
	go func() { <-ctx.Done(); l.Close() }()
	for {
		c, err := l.Accept()
		if err != nil {
			if ctx.Err() == nil {
				log.Printf("approval: accepting: %v", err)
			}
			return
		}
		go serveConn(ctx, c, a, w)
	}
}

func serveConn(ctx context.Context, c net.Conn, a Asker, w Worker) {
	defer c.Close()
	var r Request
	if err := json.NewDecoder(bufio.NewReader(c)).Decode(&r); err != nil {
		log.Printf("approval: reading a request: %v", err)
		return
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	go func() { // the asker's wait ends if the prompt tool goes away
		var b [1]byte
		c.Read(b[:])
		cancel()
	}()
	if r.Kind != "" {
		text := "sealed: work sessions are not set up on this agent"
		if w != nil {
			text = w.Work(ctx, r)
		}
		_ = json.NewEncoder(c).Encode(workReply{Text: text})
		return
	}
	d := a.Ask(ctx, r)
	if err := json.NewEncoder(c).Encode(d); err != nil && ctx.Err() == nil {
		log.Printf("approval: answering %s: %v", r.ToolUseID, err)
	}
}

// AskWork sends a work-session op to the agent and waits for its answer.
func AskWork(ctx context.Context, socket string, r Request) (string, error) {
	var d net.Dialer
	c, err := d.DialContext(ctx, "unix", socket)
	if err != nil {
		return "", fmt.Errorf("reaching the agent: %w", err)
	}
	defer c.Close()
	go func() { <-ctx.Done(); c.Close() }()
	if err := json.NewEncoder(c).Encode(r); err != nil {
		return "", err
	}
	var rep workReply
	if err := json.NewDecoder(bufio.NewReader(c)).Decode(&rep); err != nil {
		return "", fmt.Errorf("waiting for the agent: %w", err)
	}
	return rep.Text, nil
}

// Ask sends r to the agent at socket and waits for its decision.
func Ask(ctx context.Context, socket string, r Request) (Decision, error) {
	var d net.Dialer
	c, err := d.DialContext(ctx, "unix", socket)
	if err != nil {
		return Decision{}, fmt.Errorf("reaching the agent: %w", err)
	}
	defer c.Close()
	go func() { <-ctx.Done(); c.Close() }()
	if err := json.NewEncoder(c).Encode(r); err != nil {
		return Decision{}, err
	}
	var dec Decision
	if err := json.NewDecoder(bufio.NewReader(c)).Decode(&dec); err != nil {
		return Decision{}, fmt.Errorf("waiting for the agent: %w", err)
	}
	return dec, nil
}
