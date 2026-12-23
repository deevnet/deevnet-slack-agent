// Package sessions remembers which Claude Code session each Slack thread is,
// and whether the operator put it in auto mode, in one small JSON file, so a
// thread can be carried on after the agent restarts. It holds IDs and the
// mode only, never anything said in a session.
package sessions

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sync"
)

// Thread is what is kept for one thread.
type Thread struct {
	Session string `json:"session,omitempty"`
	Auto    bool   `json:"auto,omitempty"`
}

// UnmarshalJSON also reads the first format, a bare session ID.
func (t *Thread) UnmarshalJSON(b []byte) error {
	var id string
	if json.Unmarshal(b, &id) == nil {
		*t = Thread{Session: id}
		return nil
	}
	type plain Thread
	return json.Unmarshal(b, (*plain)(t))
}

// Store maps a thread's timestamp to what is kept for it.
type Store struct {
	path string
	mu   sync.Mutex
	m    map[string]Thread
}

// Open reads the store at path, or starts an empty one if there is none.
func Open(path string) (*Store, error) {
	s := &Store{path: path, m: map[string]Thread{}}
	b, err := os.ReadFile(path)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return s, nil
	case err != nil:
		return nil, fmt.Errorf("sessions %s: %w", path, err)
	}
	if err := json.Unmarshal(b, &s.m); err != nil {
		return nil, fmt.Errorf("sessions %s: %w", path, err)
	}
	return s, nil
}

// Get returns the session for a thread, if it has one.
func (s *Store) Get(thread string) (string, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	t, ok := s.m[thread]
	return t.Session, ok && t.Session != ""
}

// Set records a thread's session and writes the store.
func (s *Store) Set(thread, session string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	t := s.m[thread]
	if t.Session == session {
		return nil
	}
	t.Session = session
	s.m[thread] = t
	return s.write()
}

// Auto reports whether a thread is in auto mode.
func (s *Store) Auto(thread string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.m[thread].Auto
}

// SetAuto puts a thread in auto mode, or back to asking, and writes the store.
func (s *Store) SetAuto(thread string, auto bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	t := s.m[thread]
	if t.Auto == auto {
		return nil
	}
	t.Auto = auto
	s.m[thread] = t
	return s.write()
}

// write replaces the file in one step, so a crash leaves the old or the new
// store, never half of one.
func (s *Store) write() error {
	b, err := json.MarshalIndent(s.m, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(s.path), 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(s.path), ".sessions-*.json")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(append(b, '\n')); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), s.path)
}
