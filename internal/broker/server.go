package broker

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// Request is one line of JSON on the broker's socket.
type Request struct {
	Op     string `json:"op"` // open, close, status, vault-password, share, reset, check
	Code   string `json:"code,omitempty"`
	Thread string `json:"thread,omitempty"`
	// Size is, for check, how many bytes of text follow the request line.
	Size int64 `json:"size,omitempty"`
}

// Reply is the broker's answer. Secret carries the vault password or the
// share, only to the callers allowed them.
type Reply struct {
	Status Status `json:"status"`
	Error  string `json:"error,omitempty"`
	Secret string `json:"secret,omitempty"`
	// Found is, for check, which parts of the kit the text holds.
	Found Found `json:"found,omitempty"`
}

// Listen makes a socket at path that only uid (and root) may open.
func Listen(path string, uid int) (net.Listener, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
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
	if os.Geteuid() == 0 {
		if err := os.Chown(path, uid, -1); err != nil {
			l.Close()
			return nil, err
		}
	}
	return l, nil
}

// Server answers the broker's socket.
type Server struct {
	Broker   *Broker
	Operator int // the operator's uid; root is also answered
	// OpenTimeout bounds opening OpenBao.
	OpenTimeout time.Duration

	mu     sync.Mutex
	checks []time.Time // recent transcript checks, for the rate limit
}

// checksPerMinute bounds the transcript check, so it cannot be used to test
// many guesses at a secret.
const checksPerMinute = 6

// Serve answers connections on l until it closes.
func (s *Server) Serve(l net.Listener) {
	for {
		c, err := l.Accept()
		if err != nil {
			return
		}
		go s.serve(c)
	}
}

func (s *Server) serve(c net.Conn) {
	defer c.Close()
	p, err := peerOf(c)
	if err != nil || (p.uid != s.Operator && p.uid != 0) {
		log.Printf("broker: refused a connection from uid %d", p.uid)
		return
	}
	_ = c.SetReadDeadline(time.Now().Add(10 * time.Second))
	br := bufio.NewReader(c)
	line, err := br.ReadBytes('\n')
	if err != nil {
		return
	}
	var r Request
	if err := json.Unmarshal(line, &r); err != nil {
		return
	}
	_ = c.SetReadDeadline(time.Time{})
	var rep Reply
	if r.Op == "check" {
		_ = c.SetReadDeadline(time.Now().Add(2 * time.Minute))
		rep = s.check(r, p, br)
	} else {
		rep = s.handle(r, p)
	}
	_ = json.NewEncoder(c).Encode(rep)
}

func (s *Server) handle(r Request, p peer) Reply {
	var (
		st  Status
		err error
	)
	switch r.Op {
	case "status":
		st = s.Broker.Status()
	case "open":
		t := s.OpenTimeout
		if t == 0 {
			t = 10 * time.Minute
		}
		ctx, cancel := context.WithTimeout(context.Background(), t)
		defer cancel()
		st, err = s.Broker.Open(ctx, r.Code, r.Thread)
		log.Printf("broker: open from pid %d: %v", p.pid, errText(err))
	case "close":
		st, err = s.Broker.Close(context.Background(), r.Thread)
		log.Printf("broker: close from pid %d: %v", p.pid, errText(err))
	case "vault-password":
		if !underPlaybook(p.pid) {
			log.Printf("broker: vault password refused to pid %d, not ansible-playbook", p.pid)
			return Reply{Error: "the vault password is given only to ansible-playbook"}
		}
		pass, err := s.Broker.VaultPassword(under(p.pid, os.Getpid()))
		if err != nil {
			return Reply{Error: err.Error()}
		}
		defer clear(pass)
		return Reply{Status: s.Broker.Status(), Secret: string(pass)}
	case "share":
		if !underPlaybook(p.pid) || !under(p.pid, os.Getpid()) {
			log.Printf("broker: share refused to pid %d, not the broker's own play", p.pid)
			return Reply{Error: "the share is given only to the broker's own session play"}
		}
		share, err := s.Broker.Share()
		if err != nil {
			return Reply{Error: err.Error()}
		}
		defer clear(share)
		return Reply{Secret: string(share)}
	case "reset":
		if p.uid != 0 {
			return Reply{Error: "only root resets the broker, at the terminal"}
		}
		err = s.Broker.Reset()
		st = s.Broker.Status()
		log.Printf("broker: reset by root: %v", errText(err))
	default:
		return Reply{Error: fmt.Sprintf("unknown op %q", r.Op)}
	}
	rep := Reply{Status: st}
	if err != nil {
		rep.Error = err.Error()
	}
	return rep
}

// check runs the transcript check on the text that follows the request.
func (s *Server) check(r Request, p peer, body io.Reader) Reply {
	if underClaude(p.pid) {
		log.Printf("broker: transcript check refused to pid %d, under Claude", p.pid)
		return Reply{Error: "the transcript check is not offered to Claude"}
	}
	if r.Size < 0 || r.Size > MaxCheck {
		return Reply{Error: fmt.Sprintf("a transcript over %d MiB is not checked", MaxCheck>>20)}
	}
	s.mu.Lock()
	now := time.Now()
	kept := s.checks[:0]
	for _, t := range s.checks {
		if now.Sub(t) < time.Minute {
			kept = append(kept, t)
		}
	}
	s.checks = kept
	if len(s.checks) >= checksPerMinute {
		s.mu.Unlock()
		log.Printf("broker: transcript check refused to pid %d, too many this minute", p.pid)
		return Reply{Error: "too many transcript checks this minute; try again shortly"}
	}
	s.checks = append(s.checks, now)
	s.mu.Unlock()

	found, err := s.Broker.Check(io.LimitReader(body, r.Size))
	if err != nil {
		log.Printf("broker: transcript check from pid %d: %v", p.pid, err)
		return Reply{Error: err.Error()}
	}
	log.Printf("broker: transcript check from pid %d, %d bytes: %s", p.pid, r.Size, found)
	return Reply{Status: s.Broker.Status(), Found: found}
}

// String names what was found, never a value.
func (f Found) String() string {
	if len(f) == 0 {
		return "nothing from the kit"
	}
	var parts []string
	for _, n := range []string{CredVaultPassword, CredUnsealShare, CredSessionKey, CredTOTP} {
		if c := f[n]; c > 0 {
			parts = append(parts, fmt.Sprintf("%s ×%d", n, c))
		}
	}
	return strings.Join(parts, ", ")
}

// AskCheck sends text to the broker's transcript check.
func AskCheck(ctx context.Context, socket string, text []byte) (Found, error) {
	var d net.Dialer
	c, err := d.DialContext(ctx, "unix", socket)
	if err != nil {
		return nil, fmt.Errorf("reaching the session broker: %w", err)
	}
	defer c.Close()
	if dl, ok := ctx.Deadline(); ok {
		_ = c.SetDeadline(dl)
	}
	if err := json.NewEncoder(c).Encode(Request{Op: "check", Size: int64(len(text))}); err != nil {
		return nil, err
	}
	if _, err := c.Write(text); err != nil {
		return nil, err
	}
	var rep Reply
	if err := json.NewDecoder(c).Decode(&rep); err != nil {
		return nil, fmt.Errorf("reading the session broker's answer: %w", err)
	}
	if rep.Error != "" {
		return nil, errors.New(rep.Error)
	}
	if rep.Found == nil {
		rep.Found = Found{}
	}
	return rep.Found, nil
}

func errText(err error) string {
	if err == nil {
		return "ok"
	}
	return err.Error()
}

// Ask sends a request to the broker at socket and returns its reply.
func Ask(ctx context.Context, socket string, r Request) (Reply, error) {
	var d net.Dialer
	c, err := d.DialContext(ctx, "unix", socket)
	if err != nil {
		return Reply{}, fmt.Errorf("reaching the session broker: %w", err)
	}
	defer c.Close()
	if dl, ok := ctx.Deadline(); ok {
		_ = c.SetDeadline(dl)
	}
	if err := json.NewEncoder(c).Encode(r); err != nil {
		return Reply{}, err
	}
	var rep Reply
	if err := json.NewDecoder(c).Decode(&rep); err != nil {
		return Reply{}, fmt.Errorf("reading the session broker's answer: %w", err)
	}
	return rep, nil
}
