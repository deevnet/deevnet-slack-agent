// Package approval is how a step the permission settings do not allow is put
// to the operator. The claude CLI calls a permission-prompt MCP tool, served by
// this binary run as `deevnet-slack-agent mcp-approve`; that process forwards
// each request over a Unix socket to the running agent, which asks the
// operator in Slack and answers. A request waits until it is answered.
package approval

import "encoding/json"

// Request is one step Claude wants to take, as the CLI gives it to the
// prompt tool, with the turn it belongs to.
type Request struct {
	Turn      string          `json:"turn"`
	Kind      string          `json:"kind,omitempty"` // empty: a permission; else a work-session op
	Tool      string          `json:"tool_name"`
	ToolUseID string          `json:"tool_use_id"`
	Input     json.RawMessage `json:"input"`
}

// Decision is the prompt tool's answer, in the shape the CLI wants back:
// {"behavior":"allow"} or {"behavior":"deny","message":"…"}.
type Decision struct {
	Behavior           string          `json:"behavior"`
	Message            string          `json:"message,omitempty"`
	UpdatedInput       json.RawMessage `json:"updatedInput,omitempty"`
	UpdatedPermissions []Permission    `json:"updatedPermissions,omitempty"`
}

// Permission is a change to the turn's permissions that comes with an allow.
type Permission struct {
	Type        string `json:"type"`
	Mode        string `json:"mode,omitempty"`
	Destination string `json:"destination,omitempty"`
}

// Allow lets the step run as Claude asked.
func Allow() Decision { return Decision{Behavior: "allow"} }

// AllowThenAuto lets the step run and puts the rest of the turn in the CLI's
// auto mode, where its classifier decides what needs asking. The refusals
// still hold: they are a hook, which runs in every mode. Checked against the
// CLI 2026-12-23: after this answer, later steps in the turn were not asked.
func AllowThenAuto() Decision {
	d := Allow()
	d.UpdatedPermissions = []Permission{{Type: "setMode", Mode: "auto", Destination: "session"}}
	return d
}

// Deny stops the step and tells Claude why.
func Deny(message string) Decision { return Decision{Behavior: "deny", Message: message} }

// DeniedByOperator is what Claude is told when the operator presses Deny. A
// deny stops Claude, not only the one step (the plan, 2026-12-23).
func DeniedByOperator(reason string) Decision {
	m := "The operator denied this step"
	if reason != "" {
		m += ", saying: " + reason
	}
	return Deny(m + ". Stop now: use no more tools, do not retry it and do not try another way. " +
		"Say briefly where you got to and end your turn; the operator will reply in the thread.")
}

// AfterDeny is the answer to every later request in a turn the operator has
// already denied a step in: a deny stops Claude, so nothing more is asked.
func AfterDeny() Decision {
	return Deny("The operator already denied a step in this turn, so this one is denied too. " +
		"Use no more tools. Say where you got to and end your turn.")
}

// Unavailable is the answer when the agent cannot be asked at all.
func Unavailable(why string) Decision {
	return Deny("The Slack agent could not put this step to the operator (" + why + "), so it is denied. " +
		"Do not retry it. Say where you got to and end your turn.")
}
