package slackagent

import (
	"context"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/deevnet/deevnet-slack-agent/internal/broker"
)

var sessionID = regexp.MustCompile(`^[0-9a-fA-F-]{8,64}$`)

// ClaudeDir is where the CLI keeps its transcripts: $CLAUDE_CONFIG_DIR, or
// ~/.claude.
func ClaudeDir() string {
	if d := os.Getenv("CLAUDE_CONFIG_DIR"); d != "" {
		return d
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".claude")
}

// transcripts reads a session's transcript files: projects/*/<id>.jsonl and
// everything under projects/*/<id>/ (its subagents), one after the other.
func transcripts(claudeDir, id string) ([]byte, int, error) {
	if !sessionID.MatchString(id) {
		return nil, 0, nil
	}
	var text []byte
	n := 0
	add := func(path string) error {
		b, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		text = append(append(text, b...), '\n')
		n++
		return nil
	}
	files, _ := filepath.Glob(filepath.Join(claudeDir, "projects", "*", id+".jsonl"))
	for _, f := range files {
		if err := add(f); err != nil {
			return nil, 0, err
		}
	}
	dirs, _ := filepath.Glob(filepath.Join(claudeDir, "projects", "*", id))
	for _, d := range dirs {
		err := filepath.WalkDir(d, func(p string, e fs.DirEntry, err error) error {
			if err != nil || e.IsDir() || !strings.HasSuffix(p, ".jsonl") {
				return err
			}
			return add(p)
		})
		if err != nil {
			return nil, 0, err
		}
	}
	return text, n, nil
}

// CheckTranscript is the plan's transcript check, after a turn: when the
// thread's work session is open, or the turn used the session tools, the
// session's transcript is sent to the broker, which says only which parts
// of the kit it holds. It returns the line to post, or "".
func (a *Approvals) CheckTranscript(ctx context.Context, thread, session string) string {
	if a.Broker == nil || session == "" {
		return ""
	}
	st, err := a.Broker.Status(ctx)
	if err != nil {
		return ""
	}
	a.mu.Lock()
	used := a.workUsed[thread]
	a.mu.Unlock()
	if !used && !(st.Open && st.Thread == thread) {
		return ""
	}
	dir := a.ClaudeDir
	if dir == "" {
		dir = ClaudeDir()
	}
	text, files, err := transcripts(dir, session)
	switch {
	case err != nil:
		log.Printf("transcript check: reading session %s: %v", session, err)
		return "⚠ Transcript check couldn't read this session's transcript: " + clip(err.Error(), 300)
	case files == 0:
		return "⚠ Transcript check: this session's transcript wasn't found, so it wasn't checked."
	}
	found, err := a.Broker.Check(ctx, text)
	clear(text)
	if err != nil {
		log.Printf("transcript check: session %s: %v", session, err)
		return "⚠ Transcript check couldn't run: " + clip(err.Error(), 300)
	}
	log.Printf("transcript check: session %s, %d files: %s", session, files, found)
	if len(found) > 0 {
		return "🚨 *Transcript check: this session's transcript holds " + found.String() + ".* " +
			"Treat it as exposed: rotate it at the terminal (the OpenBao keys runbook), and delete this session's transcript."
	}
	if !st.Open || st.Thread != thread {
		a.mu.Lock()
		delete(a.workUsed, thread)
		a.mu.Unlock()
	}
	return "🔎 Transcript check: nothing from the work-session kit in this session's transcript."
}

func (c BrokerClient) Check(ctx context.Context, text []byte) (broker.Found, error) {
	return broker.AskCheck(ctx, c.Socket, text)
}
