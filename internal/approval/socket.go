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
func Serve(ctx context.Context, l net.Listener, a Asker) {
	go func() { <-ctx.Done(); l.Close() }()
	for {
		c, err := l.Accept()
		if err != nil {
			if ctx.Err() == nil {
				log.Printf("approval: accepting: %v", err)
			}
			return
		}
		go serveConn(ctx, c, a)
	}
}

func serveConn(ctx context.Context, c net.Conn, a Asker) {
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
	d := a.Ask(ctx, r)
	if err := json.NewEncoder(c).Encode(d); err != nil && ctx.Err() == nil {
		log.Printf("approval: answering %s: %v", r.ToolUseID, err)
	}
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
