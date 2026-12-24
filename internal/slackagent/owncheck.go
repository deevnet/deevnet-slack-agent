package slackagent

import (
	"bytes"
	"log"
	"sort"
	"strings"
)

// OwnCheck looks for the agent's own tokens in a session's transcript after
// every turn. The CLI needs its token in the environment, where a shell
// command in the turn can see it, so this is the backstop the refusals
// (printing the environment) leave. Like the broker's check it answers names
// only, never a value.
type OwnCheck struct {
	// Tokens are the secrets to look for, by the name the thread is told.
	Tokens map[string]string
	// ClaudeDir is where the transcripts are; empty is ClaudeDir().
	ClaudeDir string
}

// Check returns the line to post when the session's transcript holds one of
// the tokens, or "" when it holds none or cannot be read (logged).
func (o OwnCheck) Check(session string) string {
	if len(o.Tokens) == 0 || session == "" {
		return ""
	}
	dir := o.ClaudeDir
	if dir == "" {
		dir = ClaudeDir()
	}
	text, files, err := transcripts(dir, session)
	if err != nil {
		log.Printf("token check: reading session %s: %v", session, err)
		return ""
	}
	defer clear(text)
	if files == 0 {
		return ""
	}
	var found []string
	for name, tok := range o.Tokens {
		if t := strings.TrimSpace(tok); len(t) >= 16 && bytes.Contains(text, []byte(t)) {
			found = append(found, name)
		}
	}
	sort.Strings(found)
	log.Printf("token check: session %s, %d files: %d found %v", session, files, len(found), found)
	if len(found) == 0 {
		return ""
	}
	return "🚨 *Token check: this session's transcript holds the " + strings.Join(found, " and the ") + ".* " +
		"Treat it as exposed: replace it at the terminal (the Slack Agent runbook page), and delete this session's transcript."
}
