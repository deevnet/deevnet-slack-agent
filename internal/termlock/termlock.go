// Package termlock keeps the terminal first (the Slack Agent plan): a terminal
// Claude Code session holds a lock while it runs, written and removed by
// user-scope SessionStart and SessionEnd hooks, and no Slack turn starts while
// one is held. A Slack turn holds a mark of its own, so a terminal session
// that starts meanwhile is warned in its first lines.
//
// A lock names the claude process and its start time, so a lock whose process
// has gone, or whose process ID was reused, is stale and ignored.
//
// Work is handed over by the operator's word. "take over" in Slack carries the
// latest terminal session on there and sets its lock aside, though the
// terminal is still open; the next prompt typed at the terminal takes the work
// back, and that session is told what happened meanwhile.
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
	"slices"
	"strconv"
	"strings"
	"time"
)

// SlackEnv is set in the environment of every claude the agent starts, so
// the hooks can tell a Slack turn from a terminal session.
const SlackEnv = "DEEVNET_SLACK_TURN"

const (
	slackMark = "slack-turn.json"
	lastMark  = "last-session.json" // the last terminal session to end
)

const freshFor = 7 * 24 * time.Hour // an ended session older than this is not taken over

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

	Transcript string `json:"transcript,omitempty"`
	// Busy is set from a prompt until its turn ends. A turn the operator
	// interrupts leaves it set, so it is a reason to ask, not to refuse.
	Busy bool `json:"busy,omitempty"`
	// Taken is set once Slack has carried the session on: the lock no longer
	// holds Slack off, until the next prompt at the terminal.
	Taken *Taken `json:"taken,omitempty"`
}

// Taken is where a session went: the Slack thread that carried it on.
type Taken struct {
	Thread string    `json:"thread"`
	At     time.Time `json:"at"`
}

// alive reports whether the process the lock names is still the one running.
func (l Lock) alive() bool {
	st, err := startTime(l.PID)
	return err == nil && st == l.Start
}

var safeID = regexp.MustCompile(`^[A-Za-z0-9-]{1,100}$`)

type hookInput struct {
	Session    string `json:"session_id"`
	Dir        string `json:"cwd"`
	Transcript string `json:"transcript_path"`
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
	// SessionStart also runs when a session is compacted, mid-turn: what is
	// known of a session still running is kept.
	l, ok := read(dir, h.Session+".json")
	if !ok || l.PID != pid || l.Start != st {
		l = Lock{PID: pid, Start: st, Session: h.Session, Dir: h.Dir, Since: time.Now()}
		// Opened again after Slack carried it on: its first prompt is told so.
		if last, ok := read(dir, lastMark); ok && last.Session == h.Session {
			l.Taken = last.Taken
		}
	}
	l.Transcript = h.Transcript
	if err := write(dir, h.Session+".json", l); err != nil {
		return err
	}
	if l, ok := read(dir, slackMark); ok && l.alive() {
		msg := "A Slack session of the Deevnet Agent is running a turn on this checkout (since " +
			l.Since.Format("15:04") + "). It will finish its turn; no new Slack turn starts while this " +
			"terminal session is open. Leave the repositories it is working in alone until it has finished."
		return tell(out, "SessionStart", msg)
	}
	return nil
}

// tell shows msg to the operator and gives it to Claude.
func tell(out io.Writer, event, msg string) error {
	return json.NewEncoder(out).Encode(map[string]any{
		"systemMessage": "⚠ " + msg,
		"hookSpecificOutput": map[string]string{
			"hookEventName":     event,
			"additionalContext": msg,
		},
	})
}

// HookPrompt is the UserPromptSubmit hook: a prompt at the terminal marks the
// session busy, and takes back work that Slack had carried on. slackSession
// gives a thread's session, so the operator can open it here instead.
func HookPrompt(dir string, in io.Reader, out io.Writer, slackSession func(thread string) string) error {
	return update(dir, in, func(l *Lock) error {
		l.Busy = true
		if l.Taken == nil {
			return nil
		}
		msg := "Slack carried this work on from " + l.Taken.At.Format("2006-01-02 15:04") + ", and this terminal " +
			"session has not seen what was done there. Check each repository's branch, status and recent commits, and " +
			"any open pull requests, before relying on what this session remembers. This prompt takes the work back: " +
			"Slack starts no new turn until it is told `take over` again."
		if id := slackSession(l.Taken.Thread); safeID.MatchString(id) {
			msg += " To carry on with everything said in Slack instead, leave this session and run: claude --resume " + id
		}
		if m, ok := read(dir, slackMark); ok && m.alive() {
			msg += " A Slack turn is still running: leave the repositories it is working in alone until it has finished."
		}
		l.Taken = nil
		return tell(out, "UserPromptSubmit", msg)
	})
}

// HookStop is the Stop hook: the turn is over, and the session waits.
func HookStop(dir string, in io.Reader) error {
	return update(dir, in, func(l *Lock) error { l.Busy = false; return nil })
}

// update changes the lock of the terminal session a hook ran in. A session
// with no lock (started before the hooks were installed) is left alone.
func update(dir string, in io.Reader, change func(*Lock) error) error {
	if os.Getenv(SlackEnv) != "" {
		return nil
	}
	h, err := readHook(in)
	if err != nil {
		return err
	}
	l, ok := read(dir, h.Session+".json")
	if !ok {
		return nil
	}
	if err := change(&l); err != nil {
		return err
	}
	return write(dir, h.Session+".json", l)
}

// HookEnd is the SessionEnd hook: it removes a terminal session's lock, and
// remembers the session, so it can still be taken over from Slack.
func HookEnd(dir string, in io.Reader) error {
	if os.Getenv(SlackEnv) != "" {
		return nil
	}
	h, err := readHook(in)
	if err != nil {
		return err
	}
	if l, ok := read(dir, h.Session+".json"); ok {
		l.Busy, l.Since = false, time.Now()
		if err := write(dir, lastMark, l); err != nil {
			return err
		}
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

// Held returns a live terminal lock that Slack has not taken over, if any.
// Stale locks are removed.
func Held(dir string) (Lock, bool) {
	for _, l := range live(dir) {
		if l.Taken == nil {
			return l, true
		}
	}
	return Lock{}, false
}

// live returns the locks of the terminal sessions now running, the one worked
// in last first. Stale locks are removed.
func live(dir string) []Lock {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	var out []Lock
	for _, e := range entries {
		name := e.Name()
		if name == slackMark || name == lastMark || !strings.HasSuffix(name, ".json") {
			continue
		}
		l, ok := read(dir, name)
		if !ok {
			continue
		}
		if !l.alive() {
			_ = os.Remove(filepath.Join(dir, name))
			continue
		}
		out = append(out, l)
	}
	slices.SortStableFunc(out, func(a, b Lock) int { return b.worked().Compare(a.worked()) })
	return out
}

// worked is when the session last did something: its transcript's time.
func (l Lock) worked() time.Time {
	if fi, err := os.Stat(l.Transcript); err == nil {
		return fi.ModTime()
	}
	return l.Since
}

// Latest is the terminal session to take over: the open one worked in last,
// or, with none open, the last to end. busy says an open session is in the
// middle of a turn.
func Latest(dir string) (l Lock, busy, ok bool) {
	open := live(dir)
	for _, o := range open {
		busy = busy || (o.Busy && o.Taken == nil)
	}
	for _, o := range open {
		if o.Taken == nil {
			return o, busy, true
		}
	}
	if l, ok := read(dir, lastMark); ok && l.Taken == nil && time.Since(l.Since) < freshFor {
		return l, false, true
	}
	return Lock{}, false, false
}

// Take sets every open terminal session's lock aside for a Slack thread, and
// marks the last ended one as carried on there.
func Take(dir, thread string) error {
	t := &Taken{Thread: thread, At: time.Now()}
	for _, l := range live(dir) {
		if l.Taken != nil {
			continue
		}
		l.Taken = t
		if err := write(dir, l.Session+".json", l); err != nil {
			return err
		}
	}
	if l, ok := read(dir, lastMark); ok && l.Taken == nil {
		l.Taken = t
		return write(dir, lastMark, l)
	}
	return nil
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
