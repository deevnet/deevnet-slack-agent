// Package termlock keeps the terminal first (the Slack Agent plan): a terminal
// Claude Code session holds a lock while it runs, written and removed by
// user-scope SessionStart and SessionEnd hooks, and no Slack turn starts while
// one is held. A Slack turn holds a mark of its own, so a terminal session
// that starts meanwhile is warned in its first lines.
//
// A lock names the claude process and its start time, so a lock whose process
// has gone, or whose process ID was reused, is stale and ignored.
package termlock

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// SlackEnv is set in the environment of every claude the agent starts, so
// the hooks can tell a Slack turn from a terminal session.
const SlackEnv = "DEEVNET_SLACK_TURN"

const slackMark = "slack-turn.json"

// DefaultDir is where locks are kept: beside the agent's state.
func DefaultDir() string {
	if d := os.Getenv("STATE_DIRECTORY"); d != "" {
		return filepath.Join(d, "terminal")
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return filepath.Join(home, ".local", "state", "deevnet-slack-agent", "terminal")
}

// Lock is one terminal session, or the running Slack turn.
type Lock struct {
	PID     int       `json:"pid"`
	Start   uint64    `json:"start"` // the process's start time, in clock ticks since boot
	Session string    `json:"session,omitempty"`
	Dir     string    `json:"cwd,omitempty"`
	Since   time.Time `json:"since"`
}

// alive reports whether the process the lock names is still the one running.
func (l Lock) alive() bool {
	st, err := startTime(l.PID)
	return err == nil && st == l.Start
}

var safeID = regexp.MustCompile(`^[A-Za-z0-9-]{1,100}$`)

type hookInput struct {
	Session string `json:"session_id"`
	Dir     string `json:"cwd"`
}

// HookStart is the SessionStart hook. In a terminal session it writes the
// session's lock and, if a Slack turn is running, warns the session. In a
// Slack turn it does nothing. A failure is reported, never fatal to the
// session.
func HookStart(dir string, in io.Reader, out io.Writer) error {
	if os.Getenv(SlackEnv) != "" {
		return nil
	}
	h, err := readHook(in)
	if err != nil {
		return err
	}
	pid, err := claudeAncestor(os.Getppid())
	if err != nil {
		return err
	}
	st, err := startTime(pid)
	if err != nil {
		return err
	}
	if err := write(dir, h.Session+".json", Lock{PID: pid, Start: st, Session: h.Session, Dir: h.Dir, Since: time.Now()}); err != nil {
		return err
	}
	if l, ok := read(dir, slackMark); ok && l.alive() {
		msg := "A Slack session of the Deevnet Agent is running a turn on this checkout (since " +
			l.Since.Format("15:04") + "). It will finish its turn; no new Slack turn starts while this " +
			"terminal session is open. Leave the repositories it is working in alone until it has finished."
		return json.NewEncoder(out).Encode(map[string]any{
			"systemMessage": "⚠ " + msg,
			"hookSpecificOutput": map[string]string{
				"hookEventName":     "SessionStart",
				"additionalContext": msg,
			},
		})
	}
	return nil
}

// HookEnd is the SessionEnd hook: it removes a terminal session's lock.
func HookEnd(dir string, in io.Reader) error {
	if os.Getenv(SlackEnv) != "" {
		return nil
	}
	h, err := readHook(in)
	if err != nil {
		return err
	}
	if err := os.Remove(filepath.Join(dir, h.Session+".json")); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}

func readHook(in io.Reader) (hookInput, error) {
	var h hookInput
	if err := json.NewDecoder(io.LimitReader(in, 1<<20)).Decode(&h); err != nil {
		return h, fmt.Errorf("reading the hook's input: %w", err)
	}
	if !safeID.MatchString(h.Session) {
		return h, errors.New("the hook's input has no usable session_id")
	}
	return h, nil
}

// Held returns a live terminal lock, if any. Stale locks are removed.
func Held(dir string) (Lock, bool) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return Lock{}, false
	}
	for _, e := range entries {
		name := e.Name()
		if name == slackMark || !strings.HasSuffix(name, ".json") {
			continue
		}
		l, ok := read(dir, name)
		if !ok {
			continue
		}
		if l.alive() {
			return l, true
		}
		_ = os.Remove(filepath.Join(dir, name))
	}
	return Lock{}, false
}

// SlackTurn marks a Slack turn as running until the returned func is called.
func SlackTurn(dir string) (func(), error) {
	pid := os.Getpid()
	st, err := startTime(pid)
	if err != nil {
		return func() {}, err
	}
	if err := write(dir, slackMark, Lock{PID: pid, Start: st, Since: time.Now()}); err != nil {
		return func() {}, err
	}
	return func() { _ = os.Remove(filepath.Join(dir, slackMark)) }, nil
}

func read(dir, name string) (Lock, bool) {
	b, err := os.ReadFile(filepath.Join(dir, name))
	if err != nil {
		return Lock{}, false
	}
	var l Lock
	if json.Unmarshal(b, &l) != nil || l.PID <= 0 {
		return Lock{}, false
	}
	return l, true
}

func write(dir, name string, l Lock) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	b, _ := json.Marshal(l)
	tmp, err := os.CreateTemp(dir, ".lock-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(b); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), filepath.Join(dir, name))
}

// procRoot is /proc; a variable for tests.
var procRoot = "/proc"

// claudeAncestor walks up from pid to the claude process that ran the hook
// (the hook runs under a shell it starts).
func claudeAncestor(pid int) (int, error) {
	for i := 0; i < 8 && pid > 1; i++ {
		comm, err := os.ReadFile(filepath.Join(procRoot, strconv.Itoa(pid), "comm"))
		if err != nil {
			return 0, err
		}
		if strings.TrimSpace(string(comm)) == "claude" {
			return pid, nil
		}
		stat, err := stat(pid)
		if err != nil {
			return 0, err
		}
		pid, err = strconv.Atoi(stat[1]) // ppid
		if err != nil {
			return 0, err
		}
	}
	return 0, errors.New("no claude process above this hook")
}

// startTime is field 22 of /proc/<pid>/stat.
func startTime(pid int) (uint64, error) {
	f, err := stat(pid)
	if err != nil {
		return 0, err
	}
	return strconv.ParseUint(f[19], 10, 64)
}

// stat returns /proc/<pid>/stat's fields after the command name, so f[0] is
// the state (field 3), f[1] the parent (field 4) and f[19] the start time
// (field 22).
func stat(pid int) ([]string, error) {
	b, err := os.ReadFile(filepath.Join(procRoot, strconv.Itoa(pid), "stat"))
	if err != nil {
		return nil, err
	}
	s := string(b)
	i := strings.LastIndexByte(s, ')')
	if i < 0 {
		return nil, errors.New("unreadable stat")
	}
	f := strings.Fields(s[i+1:])
	if len(f) < 20 {
		return nil, errors.New("short stat")
	}
	return f, nil
}
