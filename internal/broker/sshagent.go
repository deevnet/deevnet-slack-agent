package broker

import (
	"errors"
	"log"
	"net"
	"time"

	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/agent"
)

// Agent is the broker's own SSH agent: it holds the session key while a
// session is open, with a lifetime no longer than the session, and answers
// only the operator. Clients can list and sign; they cannot add, remove or
// lock keys.
type Agent struct {
	ring agent.Agent
}

// NewAgent makes an empty agent.
func NewAgent() *Agent { return &Agent{ring: agent.NewKeyring()} }

// Load replaces the agent's key with pemKey, for lifetime.
func (a *Agent) Load(pemKey []byte, lifetime time.Duration) error {
	k, err := ssh.ParseRawPrivateKey(pemKey)
	if err != nil {
		return errors.New("the session key is not an unencrypted private key")
	}
	_ = a.ring.RemoveAll()
	secs := uint32(lifetime / time.Second)
	if secs == 0 {
		secs = 1
	}
	return a.ring.Add(agent.AddedKey{PrivateKey: k, LifetimeSecs: secs, Comment: "deevnet work session"})
}

// Clear removes the key.
func (a *Agent) Clear() { _ = a.ring.RemoveAll() }

// Serve answers agent connections on l from uid (the operator) or root.
func (a *Agent) Serve(l net.Listener, uid int) {
	for {
		c, err := l.Accept()
		if err != nil {
			return
		}
		go func() {
			defer c.Close()
			p, err := peerOf(c)
			if err != nil || (p.uid != uid && p.uid != 0) {
				log.Printf("broker: SSH agent refused a connection from uid %d", p.uid)
				return
			}
			_ = agent.ServeAgent(readOnly{a.ring}, c)
		}()
	}
}

// readOnly lets clients use keys, not change them.
type readOnly struct{ agent.Agent }

var errNotHere = errors.New("not allowed on the work-session agent")

func (readOnly) Add(agent.AddedKey) error     { return errNotHere }
func (readOnly) Remove(ssh.PublicKey) error   { return errNotHere }
func (readOnly) RemoveAll() error             { return errNotHere }
func (readOnly) Lock(passphrase []byte) error { return errNotHere }
func (readOnly) Unlock([]byte) error          { return errNotHere }
