// Package broker is the session broker (ADR-0060 §1–§2): it holds the
// work-session kit, sealed to the Builder's TPM as systemd credentials, and
// releases it only on an authenticator code, for a session that closes
// itself. Claude is told only "open" or "sealed".
//
// The kit is four credentials: the vault password, a copy of unseal share 2,
// an SSH key for a_autoprov used for nothing else, and the authenticator
// secret. Each is read from the credentials directory only when needed, and
// the vault password is kept in memory only while a session is open.
package broker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// The kit's credential names.
const (
	CredVaultPassword = "vault-password"
	CredUnsealShare   = "unseal-share"
	CredSessionKey    = "session-key"
	CredTOTP          = "totp-secret"
)

// MaxWrong is how many wrong codes in a row lock the broker until it is
// reset at the terminal.
const MaxWrong = 5

// Errors the agent shows the operator.
var (
	ErrLocked      = errors.New("the broker is locked after too many wrong codes; reset it at the terminal")
	ErrBadCode     = errors.New("that code is wrong, or was used already")
	ErrOtherThread = errors.New("a work session is open in another thread")
	ErrSealed      = errors.New("no work session is open")
	ErrOpening     = errors.New("a work session is being opened")
	ErrClosing     = errors.New("the last work session is still closing: OpenBao is not sealed yet")
)

// Kit reads one of the kit's credentials.
type Kit interface {
	Read(name string) ([]byte, error)
}

// DirKit reads credentials from a directory, such as systemd's
// $CREDENTIALS_DIRECTORY.
type DirKit string

func (d DirKit) Read(name string) ([]byte, error) {
	b, err := os.ReadFile(filepath.Join(string(d), name))
	if err != nil {
		return nil, fmt.Errorf("the kit's %s: %w", name, errors.Unwrap(err))
	}
	return b, nil
}

// Opener opens and seals OpenBao: in production, the session play run as the
// operator. Open reports whether OpenBao was open already, in which case the
// broker does not seal it when the session closes: it closes only a session
// it opened.
type Opener interface {
	Open(ctx context.Context) (alreadyOpen bool, err error)
	Close(ctx context.Context) error
}

// Keys holds the session key for SSH (the broker's own agent).
type Keys interface {
	Load(pemKey []byte, lifetime time.Duration) error
	Clear()
}

// Status is all that is said about a session.
type Status struct {
	Open   bool      `json:"open"`
	Until  time.Time `json:"until,omitempty"`
	Thread string    `json:"thread,omitempty"`
	Locked bool      `json:"locked,omitempty"`
	// Closing means the session has ended but OpenBao is not sealed yet.
	Closing bool `json:"closing,omitempty"`
}

// Broker holds one work session at a time.
type Broker struct {
	Kit       Kit
	Opener    Opener
	Keys      Keys
	StatePath string
	Length    time.Duration    // 4 hours (ADR-0060 §2)
	Now       func() time.Time // time.Now if nil

	mu        sync.Mutex
	state     state
	loaded    bool
	opening   bool
	sealing   bool // the closing play is running
	shareUsed bool
	vaultPass []byte
	timer     *time.Timer
}

type state struct {
	LastStep uint64        `json:"last_step"`
	Wrong    int           `json:"wrong"`
	Locked   bool          `json:"locked"`
	Session  *sessionState `json:"session,omitempty"`
}

type sessionState struct {
	Thread string    `json:"thread"`
	Until  time.Time `json:"until"`
	Seal   bool      `json:"seal"` // the broker opened OpenBao, so it seals it
	// Closing is set once the session has ended and until OpenBao is sealed.
	Closing bool `json:"closing,omitempty"`
}

func (b *Broker) now() time.Time {
	if b.Now != nil {
		return b.Now()
	}
	return time.Now()
}

func (b *Broker) load() {
	if b.loaded {
		return
	}
	b.loaded = true
	if raw, err := os.ReadFile(b.StatePath); err == nil {
		if err := json.Unmarshal(raw, &b.state); err != nil {
			log.Printf("broker: unreadable state, so locked until reset: %v", err)
			b.state = state{Locked: true}
		}
	}
}

func (b *Broker) save() error {
	raw, _ := json.Marshal(b.state)
	if err := os.MkdirAll(filepath.Dir(b.StatePath), 0o700); err != nil {
		return err
	}
	tmp := b.StatePath + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, b.StatePath)
}

// Recover runs once the broker serves: a session left from before a restart
// is closed, and OpenBao sealed if the broker had opened it.
func (b *Broker) Recover(ctx context.Context) error {
	b.mu.Lock()
	b.load()
	s := b.state.Session
	b.mu.Unlock()
	if s == nil {
		return nil
	}
	log.Printf("broker: closing the session left from before a restart")
	return b.finish(ctx, s)
}

// Open opens a work session for thread on a good code, or extends the one
// that thread has open.
func (b *Broker) Open(ctx context.Context, code, thread string) (Status, error) {
	b.mu.Lock()
	b.load()
	if b.state.Locked {
		b.mu.Unlock()
		return Status{Locked: true}, ErrLocked
	}
	if b.opening {
		b.mu.Unlock()
		return Status{}, ErrOpening
	}
	if s := b.state.Session; s != nil && s.Closing {
		// Opened now, OpenBao would look as if it had been open already, and
		// would not be sealed after.
		b.mu.Unlock()
		return Status{Closing: true}, ErrClosing
	}
	if s := b.state.Session; s != nil && s.Thread != thread {
		b.mu.Unlock()
		return Status{}, ErrOtherThread
	}
	if err := b.checkCode(code); err != nil {
		st := Status{Locked: b.state.Locked}
		b.mu.Unlock()
		return st, err
	}

	until := b.now().Add(b.Length)
	if s := b.state.Session; s != nil { // a fresh code extends the session
		key, err := b.Kit.Read(CredSessionKey)
		if err != nil {
			b.mu.Unlock()
			return Status{}, err
		}
		err = b.Keys.Load(key, b.Length)
		clear(key)
		if err != nil {
			b.mu.Unlock()
			return Status{}, err
		}
		s.Until = until
		b.arm(until)
		err = b.save()
		st := b.status()
		b.mu.Unlock()
		log.Printf("broker: session extended to %s", until.Format(time.RFC3339))
		return st, err
	}

	pass, err := b.Kit.Read(CredVaultPassword)
	if err != nil {
		b.mu.Unlock()
		return Status{}, err
	}
	key, err := b.Kit.Read(CredSessionKey)
	if err != nil {
		clear(pass)
		b.mu.Unlock()
		return Status{}, err
	}
	err = b.Keys.Load(key, b.Length)
	clear(key)
	if err != nil {
		clear(pass)
		b.mu.Unlock()
		return Status{}, err
	}
	b.vaultPass, b.opening, b.shareUsed = pass, true, false
	b.mu.Unlock()

	// The play asks the broker back for the vault password and the share,
	// so the lock is not held while it runs.
	already, err := b.Opener.Open(ctx)

	b.mu.Lock()
	defer b.mu.Unlock()
	b.opening, b.shareUsed = false, true
	if err != nil {
		b.Keys.Clear()
		clear(b.vaultPass)
		b.vaultPass = nil
		return Status{}, fmt.Errorf("opening OpenBao: %w", err)
	}
	b.state.Session = &sessionState{Thread: thread, Until: until, Seal: !already}
	b.arm(until)
	if err := b.save(); err != nil {
		return b.status(), err
	}
	log.Printf("broker: session open until %s (OpenBao was open already: %v)", until.Format(time.RFC3339), already)
	return b.status(), nil
}

// checkCode verifies a code, counting wrong ones. Called with mu held.
func (b *Broker) checkCode(code string) error {
	raw, err := b.Kit.Read(CredTOTP)
	if err != nil {
		return err
	}
	key, err := ParseSecret(string(raw))
	clear(raw)
	if err != nil {
		return err
	}
	step, ok := verify(key, code, b.now(), b.state.LastStep)
	clear(key)
	if !ok {
		b.state.Wrong++
		if b.state.Wrong >= MaxWrong {
			b.state.Locked = true
			log.Printf("broker: locked after %d wrong codes", b.state.Wrong)
		}
		if err := b.save(); err != nil {
			return err
		}
		if b.state.Locked {
			return ErrLocked
		}
		return ErrBadCode
	}
	b.state.LastStep, b.state.Wrong = step, 0
	return b.save()
}

// arm sets the timer that closes the session at until. Called with mu held.
func (b *Broker) arm(until time.Time) {
	if b.timer != nil {
		b.timer.Stop()
	}
	b.timer = time.AfterFunc(until.Sub(b.now()), func() {
		log.Printf("broker: the session's time is up")
		if _, err := b.Close(context.Background(), ""); err != nil && !errors.Is(err, ErrSealed) {
			log.Printf("broker: closing at the time limit: %v", err)
		}
	})
}

// Close closes the session. thread, if given, must be the session's.
func (b *Broker) Close(ctx context.Context, thread string) (Status, error) {
	b.mu.Lock()
	b.load()
	s := b.state.Session
	if s == nil {
		b.mu.Unlock()
		return Status{}, ErrSealed
	}
	if thread != "" && thread != s.Thread {
		b.mu.Unlock()
		return b.status(), ErrOtherThread
	}
	b.mu.Unlock()
	err := b.finish(ctx, s)
	return b.Status(), err
}

// closeLimit bounds one try at sealing, and retryAfter is the wait before the
// next when it fails.
const (
	closeLimit = 5 * time.Minute
	retryAfter = 5 * time.Minute
)

// finish ends the session: nothing more is served to it, OpenBao is sealed if
// the broker opened it, and the kit is taken back. Sealing is a play like any
// other, needing the vault password and the session key, so both are read
// again for it (at the time limit the key has just expired, and after a
// restart neither is held) and the password is given to that play alone.
//
// The session is forgotten only once OpenBao is sealed. Until then it is
// "closing", and sealing is tried again.
func (b *Broker) finish(ctx context.Context, s *sessionState) error {
	b.mu.Lock()
	if b.sealing {
		b.mu.Unlock()
		return ErrClosing
	}
	if b.timer != nil {
		b.timer.Stop()
		b.timer = nil
	}
	b.takeBack()
	if !s.Seal {
		b.state.Session = nil
		defer b.mu.Unlock()
		log.Printf("broker: session closed; OpenBao was open before it, and is left so")
		return b.save()
	}
	s.Closing, b.sealing = true, true
	saveErr := b.save()
	err := b.kitForClosing()
	b.mu.Unlock()

	if err == nil {
		cctx, cancel := context.WithTimeout(ctx, closeLimit)
		err = b.Opener.Close(cctx)
		cancel()
	}

	b.mu.Lock()
	defer b.mu.Unlock()
	b.takeBack()
	b.sealing = false
	if err != nil {
		b.timer = time.AfterFunc(retryAfter, func() {
			log.Printf("broker: trying again to seal OpenBao")
			if err := b.finish(context.Background(), s); err != nil {
				log.Printf("broker: %v", err)
			}
		})
		return fmt.Errorf("OpenBao is NOT sealed; trying again in %s: %w", retryAfter, err)
	}
	b.state.Session = nil
	log.Printf("broker: session closed, OpenBao sealed")
	if err := b.save(); err != nil {
		return err
	}
	return saveErr
}

// takeBack drops the kit from memory. Called with mu held.
func (b *Broker) takeBack() {
	b.Keys.Clear()
	clear(b.vaultPass)
	b.vaultPass = nil
}

// kitForClosing reads what the closing play needs. Called with mu held.
func (b *Broker) kitForClosing() error {
	key, err := b.Kit.Read(CredSessionKey)
	if err != nil {
		return err
	}
	err = b.Keys.Load(key, closeLimit)
	clear(key)
	if err != nil {
		return err
	}
	b.vaultPass, err = b.Kit.Read(CredVaultPassword)
	return err
}

// Status says whether a session is open.
func (b *Broker) Status() Status {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.load()
	return b.status()
}

func (b *Broker) status() Status {
	if s := b.state.Session; s != nil {
		return Status{Open: !s.Closing, Closing: s.Closing, Until: s.Until, Thread: s.Thread}
	}
	return Status{Locked: b.state.Locked}
}

// VaultPassword is for Ansible, while a session is open or being opened. While
// one is closing it is only for the broker's own play (own).
func (b *Broker) VaultPassword(own bool) ([]byte, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.vaultPass == nil || (b.state.Session == nil && !b.opening) || (b.sealing && !own) {
		return nil, ErrSealed
	}
	return append([]byte(nil), b.vaultPass...), nil
}

// Share is for the session play, once, while the broker is opening a session.
func (b *Broker) Share() ([]byte, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.opening || b.shareUsed {
		return nil, errors.New("the share is given only once, while the broker opens a session")
	}
	b.shareUsed = true
	return b.Kit.Read(CredUnsealShare)
}

// Reset clears the lock after too many wrong codes. Run at the terminal.
func (b *Broker) Reset() error {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.load()
	b.state.Locked, b.state.Wrong = false, 0
	return b.save()
}
