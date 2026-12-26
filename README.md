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

**The terminal comes first, until you hand over.** User-scope hooks keep a lock while a terminal
Claude Code session runs, and a message that arrives meanwhile is answered ⛔ with when and where
the terminal session started. A terminal session that starts during a Slack turn is warned in its
first lines.

**Post `take over` to carry the terminal's work on in a thread.** Nothing has to be saved, closed or
checked out first:

- The thread goes on from a copy of the terminal's conversation: the session worked in last, open or
  closed in the past week. Add what to do if you like: `take over: finish the pull request`.
- The repositories in `/srv/dvnt` are the thread's as they stand, branches and uncommitted changes
  included, and the thread says which are not clean and on `main`.
- The open terminal session no longer holds Slack off. If it is in the middle of a turn, or waiting
  there for an approval, the thread says so and wants `take over anyway`.
- The next prompt you type at the terminal takes the work back. That session is told that Slack
  carried on, to check the repositories first, and how to open the Slack conversation there instead
  (`claude --resume <id>`).

The hooks, in `~/.claude/settings.json` (the Builder role installs them):

```json
"hooks": {
  "SessionStart":     [{"hooks": [{"type": "command", "command": "deevnet-slack-agent terminal-lock start"}]}],
  "UserPromptSubmit": [{"hooks": [{"type": "command", "command": "deevnet-slack-agent terminal-lock prompt"}]}],
  "Stop":             [{"hooks": [{"type": "command", "command": "deevnet-slack-agent terminal-lock stop"}]}],
  "SessionEnd":       [{"hooks": [{"type": "command", "command": "deevnet-slack-agent terminal-lock end"}]}]
}
```

A Slack turn's own CLI is marked (`DEEVNET_SLACK_TURN`), so the hooks leave it alone. A lock
names the `claude` process and its start time, so one left by a session that died is ignored.

**The repository guard.** Without a `take over`, a Slack thread leaves alone a repository you left with uncommitted
changes, or on a branch the thread didn't make. The first time a thread changes a repository (an
edit, or a git command that changes it), the repository must be clean and on `main`. The thread
then owns it, and may go on changing it while it stays on `main` or on a branch the thread made.
A clean repository on another branch, such as one merged and left there, may be moved to `main` or to
a new branch, and is the thread's from there. Vault and shares files don't count against "clean", since they are never touched from Slack. The
guard runs in the same hook as the refusals, in every mode. It reads a shell command for its `cd`s,
its git commands, and the files it plainly writes: a redirection, `tee`, `sed -i` or `perl -i`, and
`cp`, `mv`, `rm`, `touch`, `mkdir` and the like. It is there to stop accidents, not a determined
workaround.

## The session broker

`deevnet-session-broker` ([ADR-0060](https://github.com/deevnet/deevnet-docs/blob/main/content/docs/architecture/decisions/substrate/0060-work-sessions-opened-from-slack.md)
§1–§2) is a second program in the same release: a root system service on the Builder that holds
the work-session kit and opens a work session on an authenticator code.

- **The kit** is four systemd credentials, sealed to the Builder's TPM (`LoadCredentialEncrypted=`):
  `vault-password`, `unseal-share` (a copy of share 2), `session-key` (an SSH key for
  `a_autoprov` used for nothing else) and `totp-secret`. Each is read only when needed.
- **A code opens a session** for one Slack thread. Each code works once, and five wrong codes in a
  row lock the broker until `deevnet-session-broker reset` is run as root. A fresh code from the
  same thread extends the session.
- **Opening** runs the session play as the operator, the same `make bao-open` as at the terminal,
  with the broker's SSH agent and `deevnet-vault-pass` (this program under that name) as
  `ANSIBLE_VAULT_PASSWORD_FILE`. The play gets share 2 from `deevnet-session-broker share`. If
  OpenBao was open already, nothing is opened, and nothing is sealed later.
- **What it gives out:** the vault password only to `ansible-playbook` and what runs under it, and
  share 2 only once, to the play the broker is running. Its sockets answer only the operator's user
  and root. Its SSH agent holds the session key with a lifetime no longer than the session, and
  clients can't add, remove or lock keys.
- **The session closes** after four hours, on a close request from its thread, or when the broker
  stops. The broker removes the key, forgets the vault password, and runs `make bao-close` if it
  opened OpenBao. A session left open by a restart is closed when the broker starts.

```bash
deevnet-session-broker status   # open or sealed
# Enrolling the authenticator, at the terminal (never in an agent's session):
deevnet-session-broker totp-new 2>/dev/tty | sudo systemd-creds encrypt --with-key=tpm2 \
    --name=totp-secret - /etc/credstore.encrypted/totp-secret
```

### Work sessions from Slack

Claude has three tools, served beside the approval tool and allowed without a prompt:
`work_session_open`, `work_session_close` and `work_session_status`. Each tells Claude only
"open until HH:MM" or "sealed" (with a plain reason), never anything that opens a session.

- **Opening asks in the thread,** with *Enter code* and *Not now*. *Enter code* opens a form for
  the authenticator code; the agent passes it to the broker and nowhere else, and asks again after
  a wrong code. The tool waits until the operator answers or the turn ends.
- **Once open,** the thread says until when, and posts an *End session* button.
- **Every turn's playbooks** get `ANSIBLE_VAULT_PASSWORD_FILE` (the broker's `deevnet-vault-pass`)
  and `ANSIBLE_SSH_EXTRA_ARGS=-o IdentityAgent=` its agent, so they use an open session and fail
  while it is sealed. Only Ansible's SSH uses that agent: `git push` keeps the operator's own.
- **Off unless set up:** `-broker-socket /run/deevnet-session-broker/broker.sock` turns it on.

### The transcript check

After a turn in a thread whose work session is open, or that used the session tools, the agent
sends the session's transcript (the main file and its subagents') to the broker. The broker looks
for each part of the kit, as it is, JSON-escaped, and the session key by pieces of its body. It
answers only names and counts. The thread gets one line: clean, or a warning naming what to rotate.
*End session* runs it too. At the terminal: `deevnet-session-broker check FILE...` (exit 1 if
anything is found).

The check is not offered to a process running under Claude, and allows six a minute, so it
can't be used to test guesses at a secret.

**The agent's own tokens are checked after every turn**, work session or not. The CLI reads its
Claude token only from its environment, where a shell command in the turn could see it, so the
agent searches each turn's transcript for that token and the two Slack tokens. A find is posted as
🚨 naming the token, never its value. A clean turn says nothing.

### The deny rules

Every turn passes `claude.Refused` as `--disallowedTools`: the vault and shares files, and the
work-session kit (the credstores, `/run/credentials`, the broker's state, `systemd-creds`, and the
broker commands that hand out a secret), the agent's own credentials under
`/run/user/<uid>/credentials`, and any process's `/proc/<pid>/environ`. The `hook-refuse` hook
refuses the same in any shell command or edit, and a unit that would load a credential. It also
refuses printing the environment (`env` or `set` alone, `printenv`, `export -p`, `declare -x`, or
naming `CLAUDE_CODE_OAUTH_TOKEN`). It puts every command run as root to the operator, in auto mode
too.

`deevnet-slack-agent deny-rules` prints the same list as a Claude Code settings file, for the
Builder role to merge into the operator's user scope, so terminal sessions hold to it too.

Not built yet: the broker's unit and kit enrollment in the Builder role.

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
