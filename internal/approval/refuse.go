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
)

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
		}
	}
	for _, f := range pathFields {
		if p, ok := in[f].(string); ok && secretFile.MatchString(p) {
			return "touching a vault or shares file", true
		}
	}
	return "", false
}

// RefusedMessage is what Claude is told about a refused step.
func RefusedMessage(reason string) Decision {
	return Deny("Refused by the Slack agent: " + reason + " is never allowed from Slack, even with the " +
		"operator's approval. Do not try another way. Tell the operator it needs the terminal, and end your turn.")
}
