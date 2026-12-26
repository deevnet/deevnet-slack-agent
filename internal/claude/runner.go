package claude

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"

	"github.com/deevnet/deevnet-slack-agent/internal/approval"
	"github.com/deevnet/deevnet-slack-agent/internal/secret"
)

// Runner starts turns of Claude Code sessions.
type Runner struct {
	Binary    string // the claude CLI; "claude" if empty
	Dir       string // where sessions run: the operator's working tree
	TokenFile string // a `claude setup-token` token; empty uses the operator's stored login

	// Approve is the command that serves the permission-prompt tool, such as
	// this binary with `mcp-approve -socket …`; each turn adds `-turn <id>`.
	// Empty means no prompt tool: a step needing permission is refused.
	Approve []string

	// Hook is the command of the PreToolUse hook that refuses what is never
	// allowed from Slack, such as this binary with `hook-refuse`. It runs on
	// every turn, in every mode.
	Hook []string

	// Env is added to every turn's environment: the session broker's vault
	// password script and SSH agent, so a playbook can use an open work
	// session (ADR-0060 §2).
	Env []string
}

// TurnInput is one turn to run.
type TurnInput struct {
	Prompt string // sent on standard input
	Resume string // the session to carry on; empty starts one
	Fork   bool   // carry on a copy of Resume, leaving that session as it is
	ID     string // names the turn to the prompt tool
	Auto   bool   // run in the CLI's auto mode instead of default
	Thread string // the Slack thread, for the repository guard
}

// Refused are the deny rules every turn runs with: a vault file or a shares
// file is never read, whatever the operator would approve (ADR-0060 §3). Each
// pattern is given relative to the working tree and absolute (//), so a path
// outside the tree is refused too. Checked against the CLI 2026-12-23: Read is
// refused on such files, and shell commands are refused in default mode
// without approval.
var Refused = []string{
	"Read(**/vault*.yml)", "Read(//**/vault*.yml)",
	"Read(**/.openbao/**)", "Read(//**/.openbao/**)",
	"Read(**/*shares*.json)", "Read(//**/*shares*.json)",
	// The work-session kit (ADR-0060 §3). Checked against the CLI
	// 2026-12-23: Bash(systemd-creds:*) refused the command unasked.
	"Read(//etc/credstore/**)", "Read(//etc/credstore.encrypted/**)",
	"Read(//run/credentials/**)", "Read(//var/lib/deevnet-session-broker/**)",
	// The agent's own tokens, as user-scoped credentials, and a process's
	// environment, where the CLI holds its token.
	"Read(//run/user/*/credentials/**)", "Read(//proc/*/environ)",
	"Edit(//etc/credstore/**)", "Edit(//etc/credstore.encrypted/**)", "Edit(//var/lib/deevnet-session-broker/**)",
	"Bash(systemd-creds:*)", "Bash(sudo systemd-creds:*)",
	"Bash(deevnet-vault-pass:*)", "Bash(/usr/local/bin/deevnet-vault-pass:*)",
	"Bash(deevnet-session-broker share:*)", "Bash(deevnet-session-broker vault-pass:*)",
	"Bash(/usr/local/bin/deevnet-session-broker share:*)", "Bash(/usr/local/bin/deevnet-session-broker vault-pass:*)",
}

// UserSettings is the deny list as a Claude Code settings file, for the
// operator's user scope (~/.claude/settings.json), so it holds in every
// session, at the terminal too, and in every mode (ADR-0060 §3). The
// Builder role merges it in at install.
func UserSettings() []byte {
	b, _ := json.MarshalIndent(map[string]any{"permissions": map[string]any{"deny": Refused}}, "", "  ")
	return append(b, '\n')
}

// Args are the CLI arguments for one turn. The permission mode is always
// given, default unless the thread was put in auto mode, so a session never
// inherits a mode from the settings; the refusals are always passed, last,
// since the flag takes a list; --bare never is. extra goes before the
// refusals.
func Args(resume string, auto bool, extra ...string) []string {
	mode := "default"
	if auto {
		mode = "auto"
	}
	a := []string{"-p", "--output-format", "stream-json", "--verbose", "--permission-mode", mode}
	if resume != "" {
		a = append(a, "--resume", resume)
	}
	a = append(a, extra...)
	a = append(a, "--disallowedTools")
	return append(a, Refused...)
}

// forkArgs has the CLI copy the session it resumes: a terminal session taken
// over may still be open, and two processes must not write one transcript.
func forkArgs(t TurnInput) []string {
	if t.Fork && t.Resume != "" {
		return []string{"--fork-session"}
	}
	return nil
}

// approveArgs names the prompt tool for one turn: an MCP server started from
// r.Approve, tagged with the turn so the agent knows which thread asks.
func (r Runner) approveArgs(turn string) []string {
	if len(r.Approve) == 0 {
		return nil
	}
	server := map[string]any{
		"type":    "stdio",
		"command": r.Approve[0],
		"args":    append(append([]string{}, r.Approve[1:]...), "-turn", turn),
	}
	cfg, _ := json.Marshal(map[string]any{"mcpServers": map[string]any{approval.ServerName: server}})
	// The work-session tools need no approval: the code form is their
	// confirmation.
	out := []string{"--mcp-config", string(cfg), "--permission-prompt-tool", approval.FullName, "--allowedTools"}
	return append(out, approval.WorkToolNames()...)
}

// hookArgs adds the refusal hook as a settings layer of its own.
func (r Runner) hookArgs() []string {
	if len(r.Hook) == 0 {
		return nil
	}
	quoted := make([]string, len(r.Hook))
	for i, w := range r.Hook {
		quoted[i] = shellQuote(w)
	}
	settings, _ := json.Marshal(map[string]any{"hooks": map[string]any{
		"PreToolUse": []any{map[string]any{
			"matcher": "*",
			"hooks":   []any{map[string]any{"type": "command", "command": strings.Join(quoted, " ")}},
		}},
	}})
	return []string{"--settings", string(settings)}
}

// shellQuote quotes a word for sh, which runs a hook's command.
func shellQuote(w string) string {
	return "'" + strings.ReplaceAll(w, "'", `'\''`) + "'"
}

// SlackEnv marks the CLI as running a Slack turn, for the user-scope hooks
// (termlock.SlackEnv; repeated here so this package needs no other).
const SlackEnv = "DEEVNET_SLACK_TURN"

// ThreadEnv names the turn's Slack thread, for the repository guard
// (guard.ThreadEnv).
const ThreadEnv = "DEEVNET_SLACK_THREAD"

// env is the child's environment: the agent's own, without any API key, so a
// session can only run on the operator's subscription, with the subscription
// token when one is configured, and marked as a Slack turn.
func env(token, turn, thread string) []string {
	var out []string
	for _, kv := range os.Environ() {
		k, _, _ := strings.Cut(kv, "=")
		switch k {
		case "ANTHROPIC_API_KEY", "ANTHROPIC_AUTH_TOKEN", "CLAUDE_CODE_OAUTH_TOKEN", SlackEnv, ThreadEnv:
			continue
		}
		out = append(out, kv)
	}
	if token != "" {
		out = append(out, "CLAUDE_CODE_OAUTH_TOKEN="+token)
	}
	if turn == "" {
		turn = "unnamed"
	}
	out = append(out, SlackEnv+"="+turn)
	if thread != "" {
		out = append(out, ThreadEnv+"="+thread)
	}
	return out
}

// ErrNoResult means the CLI ended without reporting how the turn went.
var ErrNoResult = errors.New("claude ended without a result")

// Turn runs one turn: the prompt is sent on standard input (not as an
// argument, so it is not in the process listing), and each event is passed to
// onEvent as it arrives.
func (r Runner) Turn(ctx context.Context, t TurnInput, onEvent func(Event)) (*Result, error) {
	token := ""
	if r.TokenFile != "" {
		t, err := secret.ReadToken(r.TokenFile, "sk-ant-")
		if err != nil {
			return nil, err
		}
		token = t
	}
	bin := r.Binary
	if bin == "" {
		bin = "claude"
	}
	cmd := exec.CommandContext(ctx, bin, Args(t.Resume, t.Auto, append(forkArgs(t), append(r.hookArgs(), r.approveArgs(t.ID)...)...)...)...)
	cmd.Dir = r.Dir
	cmd.Env = append(env(token, t.ID, t.Thread), r.Env...)
	cmd.Stdin = strings.NewReader(t.Prompt)
	var stderr tail
	cmd.Stderr = &stderr
	out, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("starting %s: %w", bin, err)
	}

	var result *Result
	sc := bufio.NewScanner(out)
	sc.Buffer(make([]byte, 0, 64*1024), 32*1024*1024)
	for sc.Scan() {
		evs, err := Parse(sc.Bytes())
		if err != nil {
			continue // a line the parser can't read is skipped, not fatal
		}
		for _, ev := range evs {
			if ev.Kind == KindResult {
				result = ev.Result
			}
			onEvent(ev)
		}
	}
	scanErr := sc.Err()
	waitErr := cmd.Wait()
	switch {
	case result != nil:
		return result, nil
	case ctx.Err() != nil:
		return nil, ctx.Err()
	case scanErr != nil:
		return nil, scanErr
	case waitErr != nil:
		return nil, fmt.Errorf("%s: %w: %s", bin, waitErr, stderr.String())
	}
	return nil, ErrNoResult
}

// tail keeps the last few KB written to it, for an error message.
type tail struct{ b []byte }

const tailMax = 2048

func (t *tail) Write(p []byte) (int, error) {
	t.b = append(t.b, p...)
	if len(t.b) > tailMax {
		t.b = t.b[len(t.b)-tailMax:]
	}
	return len(p), nil
}

func (t *tail) String() string { return string(bytes.TrimSpace(t.b)) }

var _ io.Writer = (*tail)(nil)
