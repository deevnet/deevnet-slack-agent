package approval

import (
	"encoding/json"
	"regexp"
)

// These steps are refused even if the operator would approve them, before
// anything is posted (the plan's refusals; ADR-0060 §3). The file-reading
// tools are already denied these files by the CLI's own rules
// (claude.Refused); this catches the shell and the editing tools.
var (
	secretFile = regexp.MustCompile(`(?i)vault[^\s/'"]*\.ya?ml|\.openbao/|shares[^\s/'"]*\.json|[^\s/'"]*-init\.json|ansible-vault\s+(view|decrypt|edit|rekey)`)
	prMerge    = regexp.MustCompile(`(?i)\bgh\s+pr\s+merge\b|\bgh\s+api\b[^|;&]*pulls/[0-9]+/merge|\bgh\s+api\b[^|;&]*graphql[^|;&]*mergePullRequest`)
	mergeTool  = regexp.MustCompile(`(?i)merge_?pull_?request|pull_?request_?merge`)
	// The work-session kit (ADR-0060 §3): the broker's sealed credentials
	// and state, systemd-creds, and the commands that hand out a secret.
	// Claude asks for a session with its tools and never touches these.
	// The agent's own tokens are sealed the same way, as user-scoped
	// credentials, and decrypted into its unit's directory under
	// /run/user/<uid>/credentials: a unit of Claude's own that loads one
	// would decrypt it too.
	kit = regexp.MustCompile(`\bsystemd-creds\b|/etc/credstore|/run/credentials/|/run/user/[0-9]+/credentials/|\b(Load|Set|Import)Credential(Encrypted)?\b|/var/lib/deevnet-session-broker|deevnet-vault-pass|deevnet-session-broker\s+(share|vault-pass|reset|serve|totp-new)\b`)
	// Printing the environment: a turn's holds the Claude token, which the
	// CLI reads only from there. Not a wall (OwnCheck is the backstop), but
	// the plain ways are refused.
	envDump     = regexp.MustCompile("(^|[;&|(`])\\s*(env|export\\s+-p|declare\\s+-[a-zA-Z]*x[a-zA-Z]*|set)\\s*($|[|;&>)`])|(^|[\\s;&|(`])printenv(\\s|$)|CLAUDE_CODE_OAUTH_TOKEN")
	procEnviron = regexp.MustCompile(`/proc/[^\s]*/environ\b`)
	// Becoming root: always put to the operator from Slack, auto mode too.
	becomeRoot = regexp.MustCompile("(^|[\\s;&|(`])(sudo|pkexec|doas|run0|su)(\\s|$)")
)

// AskAlways reports whether a step is always put to the operator, whatever
// the permission mode would do, and why.
func AskAlways(tool string, input json.RawMessage) (string, bool) {
	if tool != "Bash" {
		return "", false
	}
	var in map[string]any
	_ = json.Unmarshal(input, &in)
	if cmd, _ := in["command"].(string); becomeRoot.MatchString(cmd) {
		return "a command run as root is always put to the operator", true
	}
	return "", false
}

// pathFields are the input fields that name a file a tool would change.
var pathFields = []string{"file_path", "notebook_path", "path"}

// Refuse reports whether a step is never allowed from Slack, and why.
func Refuse(tool string, input json.RawMessage) (string, bool) {
	if mergeTool.MatchString(tool) {
		return "merging a pull request", true
	}
	var in map[string]any
	_ = json.Unmarshal(input, &in)
	if tool == "Bash" {
		cmd, _ := in["command"].(string)
		switch {
		case prMerge.MatchString(cmd):
			return "merging a pull request", true
		case secretFile.MatchString(cmd):
			return "a shell command that names a vault or shares file", true
		case kit.MatchString(cmd):
			return "a shell command that touches the work-session kit", true
		case envDump.MatchString(cmd), procEnviron.MatchString(cmd):
			return "printing the environment, which holds the agent's Claude token", true
		}
	}
	for _, f := range pathFields {
		if p, ok := in[f].(string); ok && secretFile.MatchString(p) {
			return "touching a vault or shares file", true
		}
		if p, ok := in[f].(string); ok && kit.MatchString(p) {
			return "touching the work-session kit", true
		}
		if p, ok := in[f].(string); ok && procEnviron.MatchString(p) {
			return "reading a process's environment, which holds the agent's Claude token", true
		}
	}
	return "", false
}

// RefusedMessage is what Claude is told about a refused step.
func RefusedMessage(reason string) Decision {
	return Deny("Refused by the Slack agent: " + reason + " is never allowed from Slack, even with the " +
		"operator's approval. Do not try another way. Tell the operator it needs the terminal, and end your turn.")
}
