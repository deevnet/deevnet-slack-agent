// Command deevnet-session-broker is the session broker (ADR-0060 §1–§2), a
// system service on the Builder that holds the work-session kit sealed to its
// TPM and releases it only on an authenticator code.
//
//	deevnet-session-broker serve      the service (systemd, as root)
//	deevnet-session-broker status     open or sealed
//	deevnet-session-broker reset      clear the lock after wrong codes (root, at the terminal)
//	deevnet-session-broker totp-new   a new authenticator secret, for enrolling at the terminal
//	deevnet-session-broker share      share 2, for the broker's own session play
//	deevnet-vault-pass                the vault password, for ansible-playbook
//	                                  (this program under that name, as ANSIBLE_VAULT_PASSWORD_FILE)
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
	"os/user"
	"path/filepath"
	"strconv"
	"syscall"
	"time"

	"github.com/deevnet/deevnet-slack-agent/internal/broker"
	"github.com/deevnet/deevnet-slack-agent/internal/version"
)

const defaultSocket = "/run/deevnet-session-broker/broker.sock"

func main() {
	if filepath.Base(os.Args[0]) == "deevnet-vault-pass" {
		os.Exit(secret("vault-password", os.Stdout, os.Stderr))
	}
	if len(os.Args) < 2 {
		fmt.Fprintln(os.Stderr, "usage: deevnet-session-broker serve|status|check FILE...|reset|totp-new|share")
		os.Exit(2)
	}
	args := os.Args[2:]
	switch os.Args[1] {
	case "serve":
		os.Exit(serve(args))
	case "status":
		os.Exit(status(os.Stdout, os.Stderr))
	case "reset":
		os.Exit(reset(os.Stderr))
	case "totp-new":
		os.Exit(totpNew(args, os.Stdout, os.Stderr))
	case "share":
		os.Exit(secret("share", os.Stdout, os.Stderr))
	case "vault-pass":
		os.Exit(secret("vault-password", os.Stdout, os.Stderr))
	case "check":
		os.Exit(check(args, os.Stdout, os.Stderr))
	case "-version", "--version", "version":
		fmt.Printf("deevnet-session-broker %s (%s, built %s)\n", version.Version, version.Commit, version.Built)
	default:
		fmt.Fprintf(os.Stderr, "deevnet-session-broker: unknown command %q\n", os.Args[1])
		os.Exit(2)
	}
}

func socket() string {
	if s := os.Getenv("DEEVNET_BROKER_SOCKET"); s != "" {
		return s
	}
	return defaultSocket
}

// secret prints the vault password or the share for the play that asked.
// Nothing but the secret goes to standard output.
func secret(op string, stdout, stderr io.Writer) int {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	rep, err := broker.Ask(ctx, socket(), broker.Request{Op: op})
	if err != nil {
		fmt.Fprintln(stderr, "deevnet-session-broker:", err)
		return 1
	}
	if rep.Error != "" || rep.Secret == "" {
		fmt.Fprintln(stderr, "deevnet-session-broker:", rep.Error)
		return 1
	}
	fmt.Fprintln(stdout, rep.Secret)
	return 0
}

// check runs the transcript check on files, read as the caller: it says
// which parts of the kit they hold, never a value. Exit 1 if any is found.
func check(files []string, stdout, stderr io.Writer) int {
	if len(files) == 0 {
		fmt.Fprintln(stderr, "usage: deevnet-session-broker check FILE...")
		return 2
	}
	var text []byte
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			fmt.Fprintln(stderr, "deevnet-session-broker:", err)
			return 2
		}
		text = append(append(text, b...), '\n')
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	found, err := broker.AskCheck(ctx, socket(), text)
	clear(text)
	if err != nil {
		fmt.Fprintln(stderr, "deevnet-session-broker:", err)
		return 2
	}
	fmt.Fprintln(stdout, found)
	if len(found) > 0 {
		return 1
	}
	return 0
}

func status(stdout, stderr io.Writer) int {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	rep, err := broker.Ask(ctx, socket(), broker.Request{Op: "status"})
	if err != nil {
		fmt.Fprintln(stderr, "deevnet-session-broker:", err)
		return 1
	}
	switch st := rep.Status; {
	case st.Open:
		fmt.Fprintf(stdout, "open until %s\n", st.Until.Local().Format("15:04 MST"))
	case st.Locked:
		fmt.Fprintln(stdout, "sealed, and locked after too many wrong codes: run deevnet-session-broker reset as root")
	case rep.Status.Closing:
		fmt.Fprintln(stdout, "closing: OpenBao is NOT sealed yet. The broker tries again every few minutes; or run make bao-close")
	default:
		fmt.Fprintln(stdout, "sealed")
	}
	return 0
}

func reset(stderr io.Writer) int {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	rep, err := broker.Ask(ctx, socket(), broker.Request{Op: "reset"})
	if err == nil && rep.Error != "" {
		err = errors.New(rep.Error)
	}
	if err != nil {
		fmt.Fprintln(stderr, "deevnet-session-broker:", err)
		return 1
	}
	fmt.Fprintln(stderr, "reset: codes are accepted again")
	return 0
}

// totpNew writes a new secret to standard output, for systemd-creds encrypt,
// and the enrollment link to standard error as its last line, which the
// runbook pipes to qrencode so the link is never typed:
//
//	deevnet-session-broker totp-new 2> >(tail -n1 | qrencode -t ansiutf8 > /dev/tty) \
//	    | sudo systemd-creds encrypt --with-key=tpm2 --name=totp-secret - \
//	    /etc/credstore.encrypted/totp-secret
func totpNew(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("totp-new", flag.ContinueOnError)
	fs.SetOutput(stderr)
	account := fs.String("account", "operator", "the account name the app shows")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if f, ok := stdout.(*os.File); ok {
		if fi, err := f.Stat(); err == nil && fi.Mode()&os.ModeCharDevice != 0 {
			fmt.Fprintln(stderr, "totp-new: standard output is a terminal; pipe it into systemd-creds encrypt (see the runbook)")
			return 2
		}
	}
	s, err := broker.NewSecret()
	if err != nil {
		fmt.Fprintln(stderr, "totp-new:", err)
		return 1
	}
	fmt.Fprintln(stdout, s)
	fmt.Fprintf(stderr, "Enroll this link in the authenticator app. Never type or paste it: the Slack Agent runbook pipes it to qrencode, which draws it as a QR code.\n%s\n", broker.URI(s, *account))
	return 0
}

func serve(args []string) int {
	log.SetFlags(0)
	fs := flag.NewFlagSet("serve", flag.ContinueOnError)
	sock := fs.String("socket", defaultSocket, "the broker's socket")
	agentSock := fs.String("agent-socket", "/run/deevnet-session-broker/ssh-agent.sock", "the work session's SSH agent")
	statePath := fs.String("state", "/var/lib/deevnet-session-broker/state.json", "used codes, the lock and the open session")
	opName := fs.String("operator", "", "the operator's user name")
	mgmt := fs.String("mgmt-dir", "/srv/dvnt/ansible-collection-deevnet.mgmt", "the mgmt collection's checkout, where make bao-open runs")
	length := fs.Duration("length", 4*time.Hour, "how long a session stays open")
	vaultPass := fs.String("vault-pass", "/usr/local/bin/deevnet-vault-pass", "the vault-password script Ansible runs")
	shareCmd := fs.String("share-command", "/usr/local/bin/deevnet-session-broker share", "the command the play runs for share 2")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	log.Printf("deevnet-session-broker %s", version.Version)
	creds := os.Getenv("CREDENTIALS_DIRECTORY")
	if creds == "" || *opName == "" {
		log.Print("serve needs $CREDENTIALS_DIRECTORY (systemd's LoadCredentialEncrypted=) and -operator")
		return 2
	}
	u, err := user.Lookup(*opName)
	if err != nil {
		log.Print(err)
		return 1
	}
	uid, _ := strconv.Atoi(u.Uid)
	gid, _ := strconv.Atoi(u.Gid)
	var groups []uint32
	if ids, err := u.GroupIds(); err == nil {
		for _, g := range ids {
			if n, err := strconv.Atoi(g); err == nil {
				groups = append(groups, uint32(n))
			}
		}
	}

	agent := broker.NewAgent()
	b := &broker.Broker{
		Kit: broker.DirKit(creds),
		Opener: broker.PlayOpener{
			Dir: *mgmt, User: u.Username, UID: uid, GID: gid, Groups: groups, Home: u.HomeDir,
			AgentSocket: *agentSock, Socket: *sock, VaultPass: *vaultPass, ShareCommand: *shareCmd,
		},
		Keys:      agent,
		StatePath: *statePath,
		Length:    *length,
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	al, err := broker.Listen(*agentSock, uid)
	if err != nil {
		log.Print(err)
		return 1
	}
	defer al.Close()
	go agent.Serve(al, uid)
	l, err := broker.Listen(*sock, uid)
	if err != nil {
		log.Print(err)
		return 1
	}
	defer l.Close()
	go (&broker.Server{Broker: b, Operator: uid}).Serve(l)
	if st := b.Status(); st.Open || st.Closing {
		log.Print("serving; a session was left from before, and is being closed")
	} else {
		log.Print("serving; a session is sealed")
	}
	// Only now: the closing play asks this broker for the kit.
	go func() {
		if err := b.Recover(context.Background()); err != nil {
			log.Printf("closing the session left from before: %v", err)
		}
	}()

	<-ctx.Done()
	// Stopping the broker ends the session: the kit goes with the process.
	if st := b.Status(); st.Open || st.Closing {
		cctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		if _, err := b.Close(cctx, ""); err != nil {
			log.Printf("closing the session on stop: %v", err)
		}
	}
	return 0
}
