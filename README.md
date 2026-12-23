# deevnet-slack-agent

Work with Claude Code on the Deevnet build server from Slack. A thread in one private channel is
one Claude Code session, run on the build server as the operator with the same settings, MCP
servers and skills as the terminal. A step the permission settings do not already allow is put to
the operator in the thread with Approve and Deny. An OpenBao work session can be opened from Slack
with a code from an authenticator app, while Claude never sees the secrets.

The project is the [Slack Agent](https://docs.deevnet.net/docs/roadmap/infrastructure/substrate/slack-agent/)
roadmap item, shaped in its
[proposal](https://docs.deevnet.net/docs/architecture/proposals/slack-agent/). How a work session
is opened away from the terminal is
[ADR-0060](https://docs.deevnet.net/docs/architecture/decisions/substrate/0060-work-sessions-opened-from-slack/).

## Status

Being built, a piece at a time, as the [plan](https://docs.deevnet.net/docs/roadmap/infrastructure/substrate/slack-agent/plan/)
lists it. Built so far: **the Slack connection and threads as sessions.** A message in the private channel
starts a Claude Code session in `/srv/dvnt`, and a reply in its thread carries it on. Claude's text,
and a line for each tool it calls, stream into the thread. A ✅ means the turn finished and ⚠ means
it didn't. One turn runs at a time.

**Approvals.** Each turn runs in the CLI's `default` permission mode. A step your settings don't
already allow is posted in the thread with **Approve** and **Deny**, and waits until you answer,
however long that takes. Only your presses count. **Deny** opens a form for an optional reason,
which Claude sees but the channel doesn't. A deny stops Claude: it is told to use no more tools and
to say where it got to, and anything else it asks in that turn is denied without asking you.

**Approve, then auto** approves the step and puts the rest of the thread in the CLI's auto mode,
where its classifier lets routine steps run and asks only about what it flags. Each turn in auto
mode is marked 🤖. Post `manual` in the thread to go back. A new thread starts in manual.

Some steps are refused without asking, even if you would approve them: merging a pull request, and
reading or touching a vault or shares file. The refusals are a hook (`deevnet-slack-agent hook-refuse`) that runs
before every tool call, in every mode, so auto mode doesn't loosen them. The CLI is the prompt tool's client:
`deevnet-slack-agent mcp-approve` is started for each turn and reaches the agent over a private
Unix socket.

**The terminal comes first.** Two user-scope hooks keep a lock while a terminal Claude Code
session runs, and a message that arrives meanwhile is answered ⛔ with when and where the terminal
session started. A terminal session that starts during a Slack turn is warned in its first lines.
The hooks, in `~/.claude/settings.json` (the Builder role installs them):

```json
"hooks": {
  "SessionStart": [{"hooks": [{"type": "command", "command": "deevnet-slack-agent terminal-lock start"}]}],
  "SessionEnd":   [{"hooks": [{"type": "command", "command": "deevnet-slack-agent terminal-lock end"}]}]
}
```

A Slack turn's own CLI is marked (`DEEVNET_SLACK_TURN`), so the hooks leave it alone. A lock
names the `claude` process and its start time, so one left by a session that died is ignored.

**The repository guard.** A Slack thread leaves alone a repository you left with uncommitted
changes, or on a branch the thread didn't make. The first time a thread changes a repository (an
edit, or a git command that changes it), the repository must be clean and on `main`. The thread
then owns it, and may go on changing it while it stays on `main` or on a branch the thread made.
Vault and shares files don't count against "clean", since they are never touched from Slack. The
guard runs in the same hook as the refusals, in every mode. It reads a shell command for its git
commands and `cd`s: it is there to stop accidents, not a determined workaround.

Not built yet: the session broker.

```bash
deevnet-slack-agent -channel C… -operator U… \
  -app-token-file /path/to/xapp-token -bot-token-file /path/to/xoxb-token
# optional: -claude-token-file (a `claude setup-token` token; default: your stored login),
#           -workdir (default /srv/dvnt), -state-file (default ~/.local/state/deevnet-slack-agent/sessions.json),
#           -socket (default $XDG_RUNTIME_DIR/deevnet-slack-agent/approvals.sock),
#           -lock-dir (default ~/.local/state/deevnet-slack-agent/terminal)
```

Each token file holds one token and must be readable only by its owner (0600 or 0400). Under
systemd the files default to `$CREDENTIALS_DIRECTORY/slack-app-token` and `slack-bot-token`.

## How it will work

- **It connects out.** Slack's Socket Mode, a WebSocket the build server opens, so nothing calls in.
- **It runs the unmodified Claude Code CLI** (`claude -p`, stream-json in and out), on the
  operator's Claude subscription, one process per turn, resumed with `--resume`.
- **Approvals come from a permission-prompt MCP tool** the agent serves. A prompt waits until it
  is answered. A deny, with an optional reason, tells Claude to stop and say where it got to.
- **Some steps are refused even with approval:** merging a pull request, and reading a vault or
  shares file.
- **It answers one Slack user, in one channel.**
- **Work sessions go through the session broker** (ADR-0060), which holds the secrets. The agent
  passes it the operator's code and tells Claude only "open" or "sealed".

## Building

```bash
make test
make vet
make build                   # static linux/amd64 binary in bin/
make dist                    # release files in dist/ (CI, on a tag)
make stage VERSION=vX.Y.Z    # on the build server: fetch the release, check it, stage it
```

CI tests every push and, on a `v*` tag, publishes the binary and its sha256 as a GitHub release.
The build server installs only a release CI built.

## License

Apache-2.0.
