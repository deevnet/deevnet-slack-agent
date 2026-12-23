// Command deevnet-slack-agent joins a private Slack channel to Claude Code
// sessions on the Deevnet build server: a thread is a session, a step the
// permission settings do not allow is put to the operator with Approve and
// Deny, and a work session is opened through the session broker on an
// authenticator code (ADR-0060).
//
// Built so far: the Slack connection. It answers only the operator, only in
// the agent's channel, and for now only says that Claude is not connected.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"

	"github.com/slack-go/slack"
	"github.com/slack-go/slack/socketmode"

	"github.com/deevnet/deevnet-slack-agent/internal/secret"
	"github.com/deevnet/deevnet-slack-agent/internal/slackagent"
	"github.com/deevnet/deevnet-slack-agent/internal/version"
)

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

// config is what run needs to connect. Tokens are named by file, never given.
type config struct {
	appTokenFile string
	botTokenFile string
	allowed      slackagent.Allowed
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

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	api := slack.New(botToken, slack.OptionAppLevelToken(appToken))
	sm := socketmode.New(api)
	err = slackagent.Run(ctx, sm, cfg.allowed, slackagent.Placeholder{API: api})
	if err != nil && ctx.Err() == nil {
		log.Printf("slack: %v", err)
		return 1
	}
	log.Print("stopped")
	return 0
}

func parse(args []string, stderr io.Writer) (config, bool, error) {
	credDir := os.Getenv("CREDENTIALS_DIRECTORY") // set by systemd's LoadCredential=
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
