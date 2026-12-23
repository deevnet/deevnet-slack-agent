package approval

import (
	"encoding/json"
	"io"
)

// Hook is the PreToolUse hook every turn runs with, in every permission
// mode: it refuses the same steps the prompt tool refuses, so they stay
// refused when auto mode lets a step run without asking. Checked against the
// CLI 2026-12-23: a hook's deny held in auto mode.
//
// It reads the hook's input from in and writes its answer to out. Input it
// cannot read is refused, never let through.
func Hook(in io.Reader, out io.Writer) error {
	var h struct {
		Tool  string          `json:"tool_name"`
		Input json.RawMessage `json:"tool_input"`
	}
	why, refused := "", false
	if err := json.NewDecoder(io.LimitReader(in, 8<<20)).Decode(&h); err != nil || h.Tool == "" {
		why, refused = "a step the Slack agent could not read", true
	} else {
		why, refused = Refuse(h.Tool, h.Input)
	}
	if !refused {
		return nil // no answer: the permission mode decides
	}
	return json.NewEncoder(out).Encode(map[string]any{
		"hookSpecificOutput": map[string]string{
			"hookEventName":            "PreToolUse",
			"permissionDecision":       "deny",
			"permissionDecisionReason": RefusedMessage(why).Message,
		},
	})
}
