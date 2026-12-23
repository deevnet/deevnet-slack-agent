package broker

import (
	"errors"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
)

// peer is who is on the other end of a Unix socket.
type peer struct {
	pid int
	uid int
}

func peerOf(c net.Conn) (peer, error) {
	uc, ok := c.(*net.UnixConn)
	if !ok {
		return peer{}, errors.New("not a Unix socket")
	}
	raw, err := uc.SyscallConn()
	if err != nil {
		return peer{}, err
	}
	var cred *syscall.Ucred
	var credErr error
	if err := raw.Control(func(fd uintptr) {
		cred, credErr = syscall.GetsockoptUcred(int(fd), syscall.SOL_SOCKET, syscall.SO_PEERCRED)
	}); err != nil {
		return peer{}, err
	}
	if credErr != nil {
		return peer{}, credErr
	}
	return peer{pid: int(cred.Pid), uid: int(cred.Uid)}, nil
}

// procRoot is /proc; a variable for tests.
var procRoot = "/proc"

// ancestry is pid and the processes above it, nearest first.
func ancestry(pid int) []int {
	var out []int
	for i := 0; i < 16 && pid > 1; i++ {
		out = append(out, pid)
		b, err := os.ReadFile(filepath.Join(procRoot, strconv.Itoa(pid), "stat"))
		if err != nil {
			break
		}
		s := string(b)
		j := strings.LastIndexByte(s, ')')
		if j < 0 {
			break
		}
		f := strings.Fields(s[j+1:])
		if len(f) < 2 {
			break
		}
		if pid, err = strconv.Atoi(f[1]); err != nil {
			break
		}
	}
	return out
}

// isPlaybook reports whether a process is ansible-playbook: its program, or
// the script its interpreter runs, is named so. Only a playbook is given the
// vault password: not ansible-vault, ansible-inventory or ad hoc ansible,
// which print what they decrypt.
func isPlaybook(pid int) bool {
	b, err := os.ReadFile(filepath.Join(procRoot, strconv.Itoa(pid), "cmdline"))
	if err != nil {
		return false
	}
	args := strings.Split(strings.TrimRight(string(b), "\x00"), "\x00")
	for i, a := range args {
		if i > 1 {
			break
		}
		if filepath.Base(a) == "ansible-playbook" {
			return true
		}
	}
	return false
}

// underPlaybook reports whether pid is, or runs under, ansible-playbook.
func underPlaybook(pid int) bool {
	for _, p := range ancestry(pid) {
		if isPlaybook(p) {
			return true
		}
	}
	return false
}

// under reports whether pid runs under ancestor.
func under(pid, ancestor int) bool {
	for _, p := range ancestry(pid) {
		if p == ancestor {
			return true
		}
	}
	return false
}
