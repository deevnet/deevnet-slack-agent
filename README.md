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

**Approvals are not built yet.** Each turn runs in the CLI's `default` permission mode, so anything
your settings don't already allow is refused, and the thread lists what was. Reading a vault or
shares file is refused always. Not built yet either: the lock that keeps a Slack session from
starting while a terminal session runs, and the repository guard.

```bash
deevnet-slack-agent -channel C… -operator U… \
  -app-token-file /path/to/xapp-token -bot-token-file /path/to/xoxb-token
# optional: -claude-token-file (a `claude setup-token` token; default: your stored login),
#           -workdir (default /srv/dvnt), -state-file (default ~/.local/state/deevnet-slack-agent/sessions.json)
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
