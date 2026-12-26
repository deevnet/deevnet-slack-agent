# CLAUDE.md

This file provides guidance to Claude Code (claude.ai/code) when working with code in this repository.

## Overview

`deevnet-slack-agent` joins a private Slack channel to Claude Code sessions on the Deevnet build
server (the Slack Agent roadmap item in deevnet-docs, and ADR-0060). A thread is a session; a step
the permission settings do not allow is put to the operator with Approve and Deny; a work session
is opened through the session broker on an authenticator code. One static linux/amd64 binary,
installed on the build server by a role in `ansible-collection-deevnet.builder` from a release CI
built.

The plan in deevnet-docs (`content/docs/roadmap/infrastructure/substrate/slack-agent/plan.md`) is
the list of what v1 is. Its definition of done is frozen: a new idea goes to v2 or Later there, not
into this code.

## Commands

```bash
make test       # go test ./...
make vet        # go vet ./...
make build      # static linux/amd64 binary in bin/
make dist       # release files in dist/ (CI, on a tag)
make stage VERSION=vX.Y.Z   # on the build server: fetch the release, check it, stage it
```

## Rules that are easy to get wrong

- **No secret is ever logged, printed, posted or kept in a test.** Not the Slack tokens, the
  Claude token, an authenticator code, a share or the vault password. Fixtures use values that are
  plainly fake (`xoxb-test-not-a-token`). The repository is public.
- **Claude never handles the kit.** The agent passes the operator's code to the session broker and
  tells Claude only "open" or "sealed". It never reads, decrypts or passes on the vault password,
  a share or the session key itself (ADR-0060 §3).
- **Never read a vault file or a shares file, in this repository's work either.** Not with a glob,
  not with `head`, not to check whether it is encrypted. Pass explicit paths to git.
- **The unmodified `claude` CLI, never the Agent SDK, never `--bare`.** Anthropic's terms allow the
  Agent SDK only with an API key, and the agent runs on the operator's subscription through a
  `claude setup-token` token, which `--bare` ignores.
- **Tokens come from files, never flags or the environment** (`internal/secret`), so they never
  show in a process listing. Never log a Slack event whole: it can carry a verification token.
- **One user, one channel.** A message from anyone but the configured Slack user ID, or outside the
  configured channel, is ignored without a reply.
- **Every turn gives `--permission-mode` explicitly:** `default`, or `auto` only for a thread the
  operator put in auto mode with *Approve, then auto* (until they post `manual`). Never any other
  mode. Every turn also passes `claude.Refused` as `--disallowedTools` and the `hook-refuse`
  PreToolUse hook. Never drop either, and never pass an API key to the CLI (`env` strips them).
- **The refusals are in code, in the hook and in the prompt tool, before any prompt is posted.**
  Merging a pull request (`gh pr merge`, the merge API) and reading a vault or shares file are
  denied even if the operator would approve, and in auto mode too. So is touching the work-session
  kit: `systemd-creds`, the credstores, the broker's state, and the commands that hand out a secret.
  Each refusal has a test. A command run as root (`sudo` and the like) is always put to the
  operator: the hook answers "ask", which reaches the prompt tool in auto mode too.
- **The deny list is also the operator's user-scope settings** (`deevnet-slack-agent deny-rules`,
  merged into `~/.claude/settings.json` by the Builder role), so it holds at the terminal as well.
- **An approval waits until it is answered.** It has no timeout. The prompt tool sends MCP
  progress while it waits, so the CLI does not drop it as idle.
- **A deny stops Claude.** Its message tells Claude to use no more tools, not to retry the step
  or work around it, to post where it got to and to end its turn. The operator's optional reason
  goes with it. Every later request in that turn is denied without asking (`approval.AfterDeny`).
- **Only the operator's press counts,** in the agent's channel. The approvals socket's directory
  is 0700: it is what keeps anyone else on the Builder from answering.
- **Codes and deny reasons go in forms, never in channel messages,** so they are not kept in the
  channel's history.
- **The terminal comes first.** No Slack turn starts while a terminal Claude Code session holds
  its lock (`internal/termlock`; the hooks never fail a terminal session, they only report), and a
  thread leaves alone any repository that is dirty or on a branch it did not make
  (`internal/guard`, run in the `hook-refuse` hook after the refusals).
- **Only the operator's `take over` hands the work to Slack,** as a message, never something Claude
  can do. It forks the terminal's session (never resumes it in place: the terminal may still have it
  open), adopts the repositories as they stand, and loosens none of the refusals or approvals. A
  prompt at the terminal takes the work back.
- **Never call it "Claude Code".** Anthropic's branding rules for agents built on Claude do not
  allow the name. It is the Deevnet Agent in Slack.
- **The broker gives secrets to as few as it can.** The vault password goes only to
  `ansible-playbook` and what runs under it (never `ansible-vault`, `ansible-inventory` or ad hoc
  `ansible`, which print what they decrypt). Share 2 goes once, only to the play the broker runs.
  Closing a session is a play too: it gets the password and the session key afresh, and nothing else
  does by then. "Sealed" is said only once that play has succeeded. Test a change here through
  `play_test.go`, which runs real processes: fakes hid two faults.
  Its sockets answer only the operator and root, and its SSH agent is read-only to clients. A test
  or log never holds a real kit: fixtures say `not-real`.
- **The transcript check answers names and counts, never a value,** and is refused to anything
  running under a `claude` process and rate-limited: otherwise it would be a way to test guesses.
- **The turn's environment holds the Claude token,** because the CLI reads it only from there.
  The hook refuses the plain ways of printing the environment, and `OwnCheck` searches every
  turn's transcript for the agent's own tokens. Both answer names only.
- **Standard library first.** Expected dependencies are a Slack client with Socket Mode, an MCP
  server library, and `golang.org/x/crypto` for the broker's SSH agent. Don't add a framework, a
  logging library or a database.
