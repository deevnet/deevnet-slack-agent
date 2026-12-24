package slackagent

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/deevnet/deevnet-slack-agent/internal/approval"
	"github.com/deevnet/deevnet-slack-agent/internal/broker"
)

const testSession = "0a1b2c3d-1111-2222-3333-444455556666"

func writeTranscript(t *testing.T, dir, main, sub string) {
	t.Helper()
	p := filepath.Join(dir, "projects", "-srv-dvnt")
	os.MkdirAll(filepath.Join(p, testSession, "subagents"), 0o755)
	os.WriteFile(filepath.Join(p, testSession+".jsonl"), []byte(main), 0o600)
	os.WriteFile(filepath.Join(p, testSession, "subagents", "agent-x.jsonl"), []byte(sub), 0o600)
	os.WriteFile(filepath.Join(p, "other-session.jsonl"), []byte("share-not-real"), 0o600)
}

func TestTheTranscriptCheckRunsWhenASessionWasUsed(t *testing.T) {
	a, _, _ := setup(t)
	b := &fakeBroker{}
	a.Broker = b
	a.ClaudeDir = t.TempDir()
	writeTranscript(t, a.ClaudeDir, `{"content":"ok"}`, `{"content":"fine"}`)

	// No session used and none open: no check.
	if line := a.CheckTranscript(context.Background(), "100.1", testSession); line != "" {
		t.Fatalf("checked anyway: %q", line)
	}
	// The thread's session open: checked, clean.
	b.st = broker.Status{Open: true, Thread: "100.1"}
	if line := a.CheckTranscript(context.Background(), "100.1", testSession); !strings.Contains(line, "nothing from the work-session kit") {
		t.Fatalf("clean: %q", line)
	}
	// A secret in a subagent's transcript is found; only its name is said.
	writeTranscript(t, a.ClaudeDir, `{"content":"ok"}`, `{"content":"share-not-real"}`)
	line := a.CheckTranscript(context.Background(), "100.1", testSession)
	if !strings.Contains(line, "unseal-share ×1") || strings.Contains(line, "not-real") {
		t.Fatalf("found: %q", line)
	}
	// The session tools used in a turn, the session sealed since: still checked.
	b.st = broker.Status{}
	a.Work(context.Background(), approval.Request{Turn: "t-1", Kind: approval.WorkStatus})
	if line := a.CheckTranscript(context.Background(), "100.1", testSession); !strings.Contains(line, "🚨") {
		t.Fatalf("after use: %q", line)
	}
	// A session ID that is not one is never globbed.
	if text, n, _ := transcripts(a.ClaudeDir, "*"); n != 0 || text != nil {
		t.Fatal("a glob for a session ID")
	}
}
