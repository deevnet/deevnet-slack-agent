package broker

import (
	"bytes"
	"context"
	"fmt"
	"os/exec"
	"strings"
	"syscall"
)

// PlayOpener opens and seals OpenBao with the session play, as the operator
// does at the terminal (make bao-open, bao-close, bao-status in
// ansible-collection-deevnet.mgmt), run as the operator. The play gets the
// vault password from Ansible's vault-password script and share 2 from the
// share command, both of which ask the broker; it reaches the host through
// the broker's SSH agent.
type PlayOpener struct {
	Dir          string // the mgmt collection's checkout
	User         string // the operator's name, for the environment
	UID, GID     int
	Groups       []uint32 // the operator's supplementary groups
	Home         string
	AgentSocket  string // the broker's SSH agent
	Socket       string // the broker's own socket, for the play's scripts
	VaultPass    string // the vault-password script (deevnet-vault-pass)
	ShareCommand string // prints share 2, asking the broker
	Make         string // "make" if empty
}

// Open runs make bao-status, then make bao-open. It reports OpenBao already
// open when the status says so, and then opens nothing.
func (o PlayOpener) Open(ctx context.Context) (bool, error) {
	out, err := o.run(ctx, "bao-status")
	if err != nil {
		return false, err
	}
	if strings.Contains(out, " is OPEN ") {
		return true, nil
	}
	_, err = o.run(ctx, "bao-open", "SHARE_COMMAND="+o.ShareCommand)
	return false, err
}

// Close runs make bao-close: a restart, which starts sealed.
func (o PlayOpener) Close(ctx context.Context) error {
	_, err := o.run(ctx, "bao-close")
	return err
}

func (o PlayOpener) run(ctx context.Context, args ...string) (string, error) {
	mk := o.Make
	if mk == "" {
		mk = "make"
	}
	cmd := exec.CommandContext(ctx, mk, append([]string{"--no-print-directory", "-C", o.Dir}, args...)...)
	cmd.Env = []string{
		"HOME=" + o.Home, "USER=" + o.User, "LOGNAME=" + o.User,
		"PATH=" + o.Home + "/.local/bin:/usr/local/bin:/usr/bin:/bin",
		"LANG=C.UTF-8",
		"SSH_AUTH_SOCK=" + o.AgentSocket,
		"DEEVNET_BROKER_SOCKET=" + o.Socket,
		"ANSIBLE_VAULT_PASSWORD_FILE=" + o.VaultPass,
		"ANSIBLE_NOCOLOR=1",
	}
	if syscall.Geteuid() == 0 {
		cmd.SysProcAttr = &syscall.SysProcAttr{Credential: &syscall.Credential{Uid: uint32(o.UID), Gid: uint32(o.GID), Groups: o.Groups}}
	}
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	if err := cmd.Run(); err != nil {
		return out.String(), fmt.Errorf("make %s: %w: %s", args[0], err, lastLines(out.String(), 6))
	}
	return out.String(), nil
}

// lastLines is the end of the play's output, for an error. The play's
// secret steps are no_log, so it carries no secret.
func lastLines(s string, n int) string {
	l := strings.Split(strings.TrimSpace(s), "\n")
	if len(l) > n {
		l = l[len(l)-n:]
	}
	return strings.Join(l, " / ")
}
