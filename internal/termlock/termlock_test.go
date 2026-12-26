package termlock

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// fakeProc builds a /proc with a claude process (pid 50, started at tick
// 1234) running a shell (60), which runs the hook (70).
func fakeProc(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	for _, p := range []struct {
		pid, ppid int
		comm      string
		start     int
	}{{50, 1, "claude", 1234}, {60, 50, "sh", 1300}, {70, 60, "deevnet-slack-a", 1301}} {
		d := filepath.Join(root, fmt.Sprint(p.pid))
		os.MkdirAll(d, 0o755)
		os.WriteFile(filepath.Join(d, "comm"), []byte(p.comm+"\n"), 0o644)
		fields := make([]string, 20)
		for i := range fields {
			fields[i] = "0"
		}
		fields[0], fields[1], fields[19] = "S", fmt.Sprint(p.ppid), fmt.Sprint(p.start)
		os.WriteFile(filepath.Join(d, "stat"), []byte(fmt.Sprintf("%d (%s) %s\n", p.pid, p.comm, strings.Join(fields, " "))), 0o644)
	}
	return root
}

func TestTheClaudeAboveTheHookIsFound(t *testing.T) {
	procRoot = fakeProc(t)
	defer func() { procRoot = "/proc" }()
	pid, err := claudeAncestor(70)
	if err != nil || pid != 50 {
		t.Fatalf("pid = %d, %v", pid, err)
	}
	if st, _ := startTime(50); st != 1234 {
		t.Fatalf("start = %d", st)
	}
}

func TestAStaleLockIsIgnoredAndRemoved(t *testing.T) {
	procRoot = fakeProc(t)
	defer func() { procRoot = "/proc" }()
	dir := t.TempDir()
	write(dir, "gone.json", Lock{PID: 99999, Start: 1})
	write(dir, "reused.json", Lock{PID: 50, Start: 999}) // the PID now names another process
	if _, held := Held(dir); held {
		t.Fatal("a stale lock is held")
	}
	if left, _ := os.ReadDir(dir); len(left) != 0 {
		t.Fatalf("stale locks left: %v", left)
	}
	write(dir, "live.json", Lock{PID: 50, Start: 1234, Dir: "/srv/dvnt"})
	if l, held := Held(dir); !held || l.Dir != "/srv/dvnt" {
		t.Fatal("a live lock is not held")
	}
}

func TestTheSlackMarkIsNotATerminalLock(t *testing.T) {
	dir := t.TempDir()
	release, err := SlackTurn(dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, held := Held(dir); held {
		t.Fatal("the Slack turn's own mark counts as a terminal lock")
	}
	if l, ok := read(dir, slackMark); !ok || !l.alive() {
		t.Fatal("the Slack mark is not live")
	}
	release()
	if _, ok := read(dir, slackMark); ok {
		t.Fatal("the Slack mark outlived its turn")
	}
}

func TestHooksDoNothingInASlackTurn(t *testing.T) {
	t.Setenv(SlackEnv, "t-1")
	dir := t.TempDir()
	if err := HookStart(dir, strings.NewReader(`{"session_id":"abc"}`), &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
	if left, _ := os.ReadDir(dir); len(left) != 0 {
		t.Fatal("a Slack turn wrote a terminal lock")
	}
}

func TestABadSessionIDIsRefused(t *testing.T) {
	t.Setenv(SlackEnv, "")
	for _, in := range []string{`{"session_id":"../../etc/x"}`, `{}`, `not json`} {
		if err := HookEnd(t.TempDir(), strings.NewReader(in)); err == nil {
			t.Errorf("%s accepted", in)
		}
	}
}

// hook is the input of a hook in session id.
func hook(id string) *strings.Reader {
	return strings.NewReader(`{"session_id":"` + id + `","cwd":"/srv/dvnt"}`)
}

func noSlack(string) string { return "" }

func TestTakeOverAndTheWayBack(t *testing.T) {
	t.Setenv(SlackEnv, "")
	procRoot = fakeProc(t)
	defer func() { procRoot = "/proc" }()
	dir := t.TempDir()
	write(dir, "s-1.json", Lock{PID: 50, Start: 1234, Session: "s-1"})
	out := &bytes.Buffer{}

	if err := HookPrompt(dir, hook("s-1"), out, noSlack); err != nil || out.Len() != 0 {
		t.Fatalf("an ordinary prompt: %v, says %q", err, out)
	}
	if l, busy, ok := Latest(dir); !ok || !busy || l.Session != "s-1" {
		t.Fatalf("mid-turn: %+v, busy %v, %v", l, busy, ok)
	}
	if err := HookStop(dir, hook("s-1")); err != nil {
		t.Fatal(err)
	}
	if _, busy, _ := Latest(dir); busy {
		t.Fatal("busy after its turn ended")
	}

	if err := Take(dir, "100.1"); err != nil {
		t.Fatal(err)
	}
	if _, held := Held(dir); held {
		t.Fatal("the idle terminal still holds Slack off")
	}
	if _, _, ok := Latest(dir); ok {
		t.Fatal("a session already taken over is offered again")
	}

	err := HookPrompt(dir, hook("s-1"), out, func(thread string) string { return "slack-of-" + strings.ReplaceAll(thread, ".", "-") })
	if err != nil || !strings.Contains(out.String(), "UserPromptSubmit") || !strings.Contains(out.String(), "claude --resume slack-of-100-1") {
		t.Fatalf("the terminal was not told: %v, %q", err, out)
	}
	if _, held := Held(dir); !held {
		t.Fatal("a prompt at the terminal did not take the work back")
	}
	out.Reset()
	if err := HookPrompt(dir, hook("s-1"), out, noSlack); err != nil || out.Len() != 0 {
		t.Fatalf("told twice: %v, %q", err, out)
	}
}

func TestAClosedSessionCanBeTakenOver(t *testing.T) {
	t.Setenv(SlackEnv, "")
	procRoot = fakeProc(t)
	defer func() { procRoot = "/proc" }()
	dir := t.TempDir()
	write(dir, "s-1.json", Lock{PID: 50, Start: 1234, Session: "s-1", Busy: true})
	if err := HookEnd(dir, hook("s-1")); err != nil {
		t.Fatal(err)
	}
	if _, held := Held(dir); held {
		t.Fatal("a closed session holds the lock")
	}
	if l, busy, ok := Latest(dir); !ok || busy || l.Session != "s-1" {
		t.Fatalf("got %+v, busy %v, %v", l, busy, ok)
	}
	if err := Take(dir, "100.1"); err != nil {
		t.Fatal(err)
	}
	if _, _, ok := Latest(dir); ok {
		t.Fatal("offered again after it was taken over")
	}
	// An old one is not worth carrying on.
	write(dir, lastMark, Lock{Session: "s-0", Since: time.Now().Add(-freshFor - time.Hour)})
	if _, _, ok := Latest(dir); ok {
		t.Fatal("a session that ended long ago is offered")
	}
}

func TestTheOpenSessionWorkedInLastIsTheOne(t *testing.T) {
	procRoot = fakeProc(t)
	defer func() { procRoot = "/proc" }()
	dir, tr := t.TempDir(), t.TempDir()
	for i, id := range []string{"newer", "older"} {
		f := filepath.Join(tr, id)
		os.WriteFile(f, nil, 0o600)
		at := time.Now().Add(-time.Duration(i) * time.Hour)
		os.Chtimes(f, at, at)
		write(dir, id+".json", Lock{PID: 50, Start: 1234, Session: id, Transcript: f})
	}
	if l, _, ok := Latest(dir); !ok || l.Session != "newer" {
		t.Fatalf("got %+v", l)
	}
	Take(dir, "100.1")
	if _, held := Held(dir); held {
		t.Fatal("one of two open sessions still holds Slack off")
	}
}
