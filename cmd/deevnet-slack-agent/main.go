// Command deevnet-slack-agent joins a private Slack channel to Claude Code
// sessions on the Deevnet build server: a thread is a session, a step the
// permission settings do not allow is put to the operator with Approve and
// Deny, and a work session is opened through the session broker on an
// authenticator code (ADR-0060).
//
// Built so far: the Slack connection, answering only the operator in the
// agent's channel; threads as sessions; and approvals. The session broker is
// not built yet.
//
// `deevnet-slack-agent mcp-approve` is the permission-prompt tool the claude
// CLI starts for each turn; it forwards each request to the running agent.
// `deevnet-slack-agent hook-refuse` is the PreToolUse hook every turn runs
// with, which refuses what is never allowed from Slack, in every mode.
// `deevnet-slack-agent terminal-lock start|end` are the user-scope
// SessionStart and SessionEnd hooks that keep the terminal first.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/slack-go/slack"
	"github.com/slack-go/slack/socketmode"

	"github.com/deevnet/deevnet-slack-agent/internal/approval"
	"github.com/deevnet/deevnet-slack-agent/internal/claude"
	"github.com/deevnet/deevnet-slack-agent/internal/guard"
	"github.com/deevnet/deevnet-slack-agent/internal/secret"
	"github.com/deevnet/deevnet-slack-agent/internal/sessions"
	"github.com/deevnet/deevnet-slack-agent/internal/slackagent"
	"github.com/deevnet/deevnet-slack-agent/internal/termlock"
	"github.com/deevnet/deevnet-slack-agent/internal/version"
)

func main() {
	if len(os.Args) > 1 && os.Args[1] == "mcp-approve" {
		os.Exit(mcpApprove(os.Args[2:], os.Stderr))
	}
	if len(os.Args) > 1 && os.Args[1] == "deny-rules" {
		// The deny list as a settings file, for the Builder role to merge
		// into the operator's user scope.
		os.Stdout.Write(claude.UserSettings())
		os.Exit(0)
	}
	if len(os.Args) > 1 && os.Args[1] == "terminal-lock" {
		os.Exit(terminalLock(os.Args[2:], os.Stdin, os.Stdout, os.Stderr))
	}
	if len(os.Args) > 1 && os.Args[1] == "hook-refuse" {
		if err := approval.Hook(os.Stdin, os.Stdout, repoGuard(os.Args[2:])); err != nil {
			fmt.Fprintln(os.Stderr, "hook-refuse:", err)
			os.Exit(2) // exit 2 blocks the step: fail closed
		}
		os.Exit(0)
	}
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

// repoGuard is the hook's repository guard, for the turn's thread; with no
// thread (a turn the agent did not start) there is none.
func repoGuard(args []string) func(string, json.RawMessage, string) (string, bool) {
	fs := flag.NewFlagSet("hook-refuse", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	dir := fs.String("guard-dir", "", "where the repository guard keeps what each thread owns")
	_ = fs.Parse(args)
	thread := os.Getenv(guard.ThreadEnv)
	if *dir == "" || thread == "" {
		return nil
	}
	g := &guard.Guard{Dir: *dir, Thread: thread}
	return func(tool string, input json.RawMessage, cwd string) (string, bool) {
		why, deny := g.Check(tool, input, cwd)
		if !deny {
			return "", false
		}
		return guard.Message(why), true
	}
}

// terminalLock runs as a session hook. It never fails the session: a problem
// is reported on standard error and the hook exits 0, so a broken lock never
// stops the operator working at the terminal.
func terminalLock(args []string, in io.Reader, out, stderr io.Writer) int {
	fs := flag.NewFlagSet("terminal-lock", flag.ContinueOnError)
	fs.SetOutput(stderr)
	dir := fs.String("dir", termlock.DefaultDir(), "where locks are kept")
	if len(args) == 0 {
		fmt.Fprintln(stderr, "terminal-lock: start, prompt, stop or end")
		return 0
	}
	if err := fs.Parse(args[1:]); err != nil {
		return 0
	}
	var err error
	switch args[0] {
	case "start":
		err = termlock.HookStart(*dir, in, out)
	case "prompt":
		err = termlock.HookPrompt(*dir, in, out, func(thread string) string {
			store, err := sessions.Open(filepath.Join(filepath.Dir(*dir), "sessions.json"))
			if err != nil {
				return ""
			}
			id, _ := store.Get(thread)
			return id
		})
	case "stop":
		err = termlock.HookStop(*dir, in)
	case "end":
		err = termlock.HookEnd(*dir, in)
	default:
		err = fmt.Errorf("unknown action %q", args[0])
	}
	if err != nil {
		fmt.Fprintln(stderr, "deevnet-slack-agent terminal-lock:", err)
	}
	return 0
}

// terminal adapts the lock directory to slackagent.Terminal.
type terminal struct{ dir string }

func (t terminal) Held() (time.Time, string, bool) {
	l, ok := termlock.Held(t.dir)
	return l.Since, l.Dir, ok
}

func (t terminal) SlackTurn() (func(), error) { return termlock.SlackTurn(t.dir) }

func (t terminal) Latest() (string, bool, bool) {
	l, busy, ok := termlock.Latest(t.dir)
	return l.Session, busy, ok
}

func (t terminal) Take(thread string) error { return termlock.Take(t.dir, thread) }

// mcpApprove serves the prompt tool on standard input and output, which
// carry MCP: nothing else may be written to standard output.
func mcpApprove(args []string, stderr io.Writer) int {
	log.SetOutput(stderr)
	log.SetFlags(0)
	fs := flag.NewFlagSet("mcp-approve", flag.ContinueOnError)
	fs.SetOutput(stderr)
	socket := fs.String("socket", "", "the agent's approvals socket")
	turn := fs.String("turn", "", "the turn this tool serves")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if *socket == "" || *turn == "" {
		fmt.Fprintln(stderr, "mcp-approve: -socket and -turn are required")
		return 2
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	if err := approval.ServeStdio(ctx, *socket, *turn); err != nil && ctx.Err() == nil {
		log.Printf("mcp-approve: %v", err)
		return 1
	}
	return 0
}

// config is what run needs to connect. Tokens are named by file, never given.
type config struct {
	appTokenFile    string
	botTokenFile    string
	claudeTokenFile string // optional: empty uses the operator's stored login
	claudeBinary    string
	workDir         string
	stateFile       string
	socket          string
	lockDir         string
	guardDir        string
	brokerSocket    string // empty: work sessions are not set up
	agentSocket     string
	vaultPass       string
	allowed         slackagent.Allowed
}

func run(args []string, stdout, stderr io.Writer) int {
	cfg, showVersion, err := parse(args, stderr)
	if err != nil {
		if !errors.Is(err, flag.ErrHelp) {
			fmt.Fprintln(stderr, "deevnet-slack-agent:", err)
		}
		return 2
	}
	if showVersion {
		fmt.Fprintln(stdout, versionLine())
		return 0
	}
	log.SetOutput(stderr)
	log.SetFlags(0) // the journal stamps the time
	log.Print(versionLine())

	appToken, err := secret.ReadToken(cfg.appTokenFile, "xapp-")
	if err != nil {
		log.Print(err)
		return 1
	}
	botToken, err := secret.ReadToken(cfg.botTokenFile, "xoxb-")
	if err != nil {
		log.Print(err)
		return 1
	}

	store, err := sessions.Open(cfg.stateFile)
	if err != nil {
		log.Print(err)
		return 1
	}

	self, err := os.Executable()
	if err != nil {
		log.Printf("finding this program: %v", err)
		return 1
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	api := slack.New(botToken, slack.OptionAppLevelToken(appToken))
	sm := socketmode.New(api)
	slackAPI := slackagent.SlackAPI{API: api}
	approvals := &slackagent.Approvals{Slack: slackAPI, Operator: cfg.allowed.Operator, Channel: cfg.allowed.Channel}
	var turnEnv []string
	if cfg.brokerSocket != "" {
		approvals.Broker = slackagent.BrokerClient{Socket: cfg.brokerSocket}
		turnEnv = []string{
			"ANSIBLE_VAULT_PASSWORD_FILE=" + cfg.vaultPass,
			// Only Ansible's SSH uses the broker's agent: git and gh keep
			// the operator's own.
			"ANSIBLE_SSH_EXTRA_ARGS=-o IdentityAgent=" + cfg.agentSocket,
			"DEEVNET_BROKER_SOCKET=" + cfg.brokerSocket, // for deevnet-vault-pass
		}
	}

	l, err := approval.Listen(cfg.socket)
	if err != nil {
		log.Printf("approvals socket: %v", err)
		return 1
	}
	defer os.Remove(cfg.socket)
	go approval.Serve(ctx, l, approvals, approvals)

	handler := &slackagent.Sessions{
		Slack: slackAPI,
		Claude: claude.Runner{
			Binary: cfg.claudeBinary, Dir: cfg.workDir, TokenFile: cfg.claudeTokenFile,
			Approve: []string{self, "mcp-approve", "-socket", cfg.socket},
			Hook:    []string{self, "hook-refuse", "-guard-dir", cfg.guardDir},
			Env:     turnEnv,
		},
		Store: store,
		Turns: approvals,
		Term:  terminal{cfg.lockDir},
		Adopt: func(thread string) ([]string, error) {
			return (&guard.Guard{Dir: cfg.guardDir, Thread: thread}).Adopt(cfg.workDir)
		},
	}
	// After every turn: the agent's own tokens, which the CLI's environment
	// holds; and, with the broker, the work-session kit.
	own := slackagent.OwnCheck{Tokens: map[string]string{"Slack app token": appToken, "Slack bot token": botToken}}
	if cfg.claudeTokenFile != "" {
		t, err := secret.ReadToken(cfg.claudeTokenFile, "sk-ant-")
		if err != nil {
			log.Print(err)
			return 1
		}
		own.Tokens["Claude token"] = t
	}
	if approvals.Broker != nil {
		approvals.Threads = store
	}
	handler.Check = func(ctx context.Context, thread, session string) string {
		var lines []string
		if line := own.Check(session); line != "" {
			lines = append(lines, line)
		}
		if approvals.Broker != nil {
			if line := approvals.CheckTranscript(ctx, thread, session); line != "" {
				lines = append(lines, line)
			}
		}
		return strings.Join(lines, "\n")
	}
	err = slackagent.Run(ctx, sm, cfg.allowed, handler, approvals)
	if err != nil && ctx.Err() == nil {
		log.Printf("slack: %v", err)
		return 1
	}
	log.Print("stopped")
	return 0
}

func parse(args []string, stderr io.Writer) (config, bool, error) {
	credDir := os.Getenv("CREDENTIALS_DIRECTORY") // set by systemd's LoadCredential=
	stateDir := os.Getenv("STATE_DIRECTORY")      // set by systemd's StateDirectory=
	runDir := os.Getenv("RUNTIME_DIRECTORY")      // set by systemd's RuntimeDirectory=
	if runDir == "" {
		if xdg := os.Getenv("XDG_RUNTIME_DIR"); xdg != "" {
			runDir = filepath.Join(xdg, "deevnet-slack-agent")
		} else {
			runDir = filepath.Join(stateDir, "run") // made 0700 by approval.Listen
		}
	}
	if stateDir == "" {
		if home, err := os.UserHomeDir(); err == nil {
			stateDir = filepath.Join(home, ".local", "state", "deevnet-slack-agent")
		}
	}
	def := func(name string) string {
		if credDir == "" {
			return ""
		}
		return filepath.Join(credDir, name)
	}

	var cfg config
	fs := flag.NewFlagSet("deevnet-slack-agent", flag.ContinueOnError)
	fs.SetOutput(stderr)
	showVersion := fs.Bool("version", false, "print the version and exit")
	fs.StringVar(&cfg.appTokenFile, "app-token-file", def("slack-app-token"), "file holding the app-level token (xapp-…)")
	fs.StringVar(&cfg.botTokenFile, "bot-token-file", def("slack-bot-token"), "file holding the bot token (xoxb-…)")
	fs.StringVar(&cfg.claudeTokenFile, "claude-token-file", "", "file holding a `claude setup-token` token; empty uses the operator's stored login")
	fs.StringVar(&cfg.claudeBinary, "claude", "claude", "the Claude Code CLI")
	fs.StringVar(&cfg.workDir, "workdir", "/srv/dvnt", "where sessions run")
	fs.StringVar(&cfg.stateFile, "state-file", filepath.Join(stateDir, "sessions.json"), "which thread is which session")
	fs.StringVar(&cfg.guardDir, "guard-dir", filepath.Join(stateDir, "guard"), "where the repository guard keeps what each thread owns")
	fs.StringVar(&cfg.brokerSocket, "broker-socket", "", "the session broker's socket; empty leaves work sessions off")
	fs.StringVar(&cfg.agentSocket, "broker-agent-socket", "/run/deevnet-session-broker/ssh-agent.sock", "the session broker's SSH agent, for the turns' playbooks")
	fs.StringVar(&cfg.vaultPass, "vault-pass", "/usr/local/bin/deevnet-vault-pass", "the broker's vault password script, for the turns' playbooks")
	fs.StringVar(&cfg.lockDir, "lock-dir", termlock.DefaultDir(), "where terminal sessions' locks are kept")
	fs.StringVar(&cfg.socket, "socket", filepath.Join(runDir, "approvals.sock"), "where the prompt tool reaches the agent")
	fs.StringVar(&cfg.allowed.Channel, "channel", "", "the private channel's ID (C…)")
	fs.StringVar(&cfg.allowed.Operator, "operator", "", "the operator's Slack user ID (U…)")
	if err := fs.Parse(args); err != nil {
		return cfg, false, err
	}
	if *showVersion {
		return cfg, true, nil
	}
	if fs.NArg() > 0 {
		return cfg, false, fmt.Errorf("unexpected arguments: %v", fs.Args())
	}
	for name, v := range map[string]string{
		"-app-token-file": cfg.appTokenFile, "-bot-token-file": cfg.botTokenFile,
		"-channel": cfg.allowed.Channel, "-operator": cfg.allowed.Operator,
	} {
		if v == "" {
			return cfg, false, fmt.Errorf("%s is required", name)
		}
	}
	return cfg, false, nil
}

func versionLine() string {
	return fmt.Sprintf("deevnet-slack-agent %s (%s, built %s)", version.Version, version.Commit, version.Built)
}
