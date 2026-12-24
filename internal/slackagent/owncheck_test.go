package slackagent

import (
	"strings"
	"testing"
)

func TestTheTokenCheckNamesALeakedTokenOnly(t *testing.T) {
	dir := t.TempDir()
	o := OwnCheck{ClaudeDir: dir, Tokens: map[string]string{
		"Claude token":    "sk-ant-oat01-test-not-a-token",
		"Slack bot token": "xoxb-test-not-a-token\n",
	}}
	writeTranscript(t, dir, `{"content":"ok"}`, `{"content":"fine"}`)
	if line := o.Check(testSession); line != "" {
		t.Fatalf("clean: %q", line)
	}
	// A token printed by a shell command in a subagent's transcript.
	writeTranscript(t, dir, `{"content":"ok"}`, `{"content":"CLAUDE_CODE_OAUTH_TOKEN=sk-ant-oat01-test-not-a-token"}`)
	line := o.Check(testSession)
	if !strings.Contains(line, "🚨") || !strings.Contains(line, "Claude token") ||
		strings.Contains(line, "Slack bot token") || strings.Contains(line, "not-a-token") {
		t.Fatalf("found: %q", line)
	}
	// Both, named in a fixed order.
	writeTranscript(t, dir, `{"content":"sk-ant-oat01-test-not-a-token xoxb-test-not-a-token"}`, ``)
	if line := o.Check(testSession); !strings.Contains(line, "the Claude token and the Slack bot token") {
		t.Fatalf("both: %q", line)
	}
	// No transcript, or no tokens: nothing said.
	if line := o.Check("0a1b2c3d-0000-0000-0000-000000000000"); line != "" {
		t.Fatalf("missing transcript: %q", line)
	}
	if line := (OwnCheck{ClaudeDir: dir}).Check(testSession); line != "" {
		t.Fatalf("no tokens: %q", line)
	}
}
