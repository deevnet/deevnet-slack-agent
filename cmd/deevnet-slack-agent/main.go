// Command deevnet-slack-agent joins a private Slack channel to Claude Code
// sessions on the Deevnet build server: a thread is a session, a step the
// permission settings do not allow is put to the operator with Approve and
// Deny, and a work session is opened through the session broker on an
// authenticator code (ADR-0060). Nothing is built yet beyond the version.
package main

import (
	"flag"
	"fmt"
	"io"
	"os"

	"github.com/deevnet/deevnet-slack-agent/internal/version"
)

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

func run(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("deevnet-slack-agent", flag.ContinueOnError)
	fs.SetOutput(stderr)
	showVersion := fs.Bool("version", false, "print the version and exit")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if *showVersion {
		fmt.Fprintln(stdout, versionLine())
		return 0
	}
	fmt.Fprintln(stderr, "deevnet-slack-agent: not built yet; only -version works")
	return 1
}

func versionLine() string {
	return fmt.Sprintf("deevnet-slack-agent %s (%s, built %s)", version.Version, version.Commit, version.Built)
}
