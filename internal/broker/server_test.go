package broker

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/pem"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/agent"
)

func serveTest(t *testing.T, b *Broker) string {
	t.Helper()
	sock := filepath.Join(t.TempDir(), "broker.sock")
	l, err := Listen(sock, os.Getuid())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	go (&Server{Broker: b, Operator: os.Getuid()}).Serve(l)
	return sock
}

func TestTheSocketOpensAndCloses(t *testing.T) {
	b, _, _, now := setup(t)
	sock := serveTest(t, b)
	info, _ := os.Stat(sock)
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("socket mode %04o", info.Mode().Perm())
	}
	ctx := context.Background()
	rep, err := Ask(ctx, sock, Request{Op: "open", Code: goodCode(*now), Thread: "100.1"})
	if err != nil || rep.Error != "" || !rep.Status.Open || rep.Secret != "" {
		t.Fatalf("open: %+v, %v", rep, err)
	}
	rep, _ = Ask(ctx, sock, Request{Op: "status"})
	if !rep.Status.Open {
		t.Fatalf("status: %+v", rep)
	}
	rep, _ = Ask(ctx, sock, Request{Op: "close", Thread: "100.1"})
	if rep.Error != "" || rep.Status.Open {
		t.Fatalf("close: %+v", rep)
	}
}

func TestSecretsGoOnlyToAPlaybook(t *testing.T) {
	b, _, _, now := setup(t)
	sock := serveTest(t, b)
	ctx := context.Background()
	Ask(ctx, sock, Request{Op: "open", Code: goodCode(*now), Thread: "100.1"})
	for _, op := range []string{"vault-password", "share"} {
		rep, err := Ask(ctx, sock, Request{Op: op})
		if err != nil || rep.Secret != "" || !strings.Contains(rep.Error, "only to") {
			t.Fatalf("%s to a test process: %+v, %v", op, rep, err)
		}
	}
}

// fakeTree makes a /proc where 30 is ansible-playbook (run by python), 40 a
// shell under it, 50 a script under that; 60 is a lone ansible-vault.
func fakeTree(t *testing.T) {
	t.Helper()
	root := t.TempDir()
	mk := func(pid, ppid int, args ...string) {
		d := filepath.Join(root, fmt.Sprint(pid))
		os.MkdirAll(d, 0o755)
		os.WriteFile(filepath.Join(d, "cmdline"), []byte(strings.Join(args, "\x00")+"\x00"), 0o644)
		os.WriteFile(filepath.Join(d, "stat"), []byte(fmt.Sprintf("%d (x) S %d 0 0", pid, ppid)), 0o644)
	}
	mk(20, 1, "/usr/bin/make", "bao-open")
	mk(30, 20, "/usr/bin/python3", "/home/op/.local/bin/ansible-playbook", "site.yml")
	mk(40, 30, "/bin/sh", "-c", "deevnet-vault-pass")
	mk(50, 40, "/usr/local/bin/deevnet-vault-pass")
	mk(60, 1, "/usr/bin/python3", "/usr/bin/ansible-vault", "view", "x")
	procRoot = root
	t.Cleanup(func() { procRoot = "/proc" })
}

func TestOnlyAPlaybookAndWhatRunsUnderIt(t *testing.T) {
	fakeTree(t)
	if !underPlaybook(50) || !underPlaybook(30) {
		t.Fatal("a script under a playbook not recognised")
	}
	if underPlaybook(60) || underPlaybook(20) {
		t.Fatal("ansible-vault, or make above the play, recognised as a playbook")
	}
	if !under(50, 20) || under(60, 20) {
		t.Fatal("ancestry wrong")
	}
}

func TestWhichCommandLinesAreAPlaybook(t *testing.T) {
	root := t.TempDir()
	procRoot = root
	t.Cleanup(func() { procRoot = "/proc" })
	for i, c := range []struct {
		args string
		want bool
	}{
		{"/usr/bin/python3 -P /usr/bin/ansible-playbook site.yml", true}, // Fedora's own shebang
		{"/usr/bin/python3 -sP /usr/bin/ansible-playbook site.yml", true},
		{"/usr/bin/python3.14 /home/op/.local/bin/ansible-playbook site.yml", true},
		{"/usr/bin/ansible-playbook site.yml", true},
		{"/usr/bin/python3 -P /usr/bin/ansible-vault view ansible-playbook", false},
		{"/usr/bin/python3 -P /usr/bin/ansible-inventory --list", false},
		{"/usr/bin/python3 -P /usr/bin/ansible all -m debug", false},
		{"/usr/bin/python3 -c ansible-playbook", false},
		{"/usr/bin/python3 -P -c ansible-playbook", false},
		{"/usr/bin/python3 -Pc ansible-playbook", false},
		{"/usr/bin/python3 -m ansible-playbook", false},
		{"/usr/bin/python3 -X ansible-playbook other.py", false},
		{"/usr/bin/python3 -P", false},
		{"/usr/bin/cat ansible-playbook", false},
		{"", false},
	} {
		d := filepath.Join(root, fmt.Sprint(i+100))
		os.MkdirAll(d, 0o755)
		os.WriteFile(filepath.Join(d, "cmdline"), []byte(strings.ReplaceAll(c.args, " ", "\x00")+"\x00"), 0o644)
		if got := isPlaybook(i + 100); got != c.want {
			t.Errorf("%q: got %v, want %v", c.args, got, c.want)
		}
	}
}

func TestTheAgentHoldsTheKeyReadOnly(t *testing.T) {
	_, priv, _ := ed25519.GenerateKey(rand.Reader)
	block, err := ssh.MarshalPrivateKey(priv, "")
	if err != nil {
		t.Fatal(err)
	}
	a := NewAgent()
	if err := a.Load(pem.EncodeToMemory(block), time.Hour); err != nil {
		t.Fatal(err)
	}
	sock := filepath.Join(t.TempDir(), "agent.sock")
	l, err := Listen(sock, os.Getuid())
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	go a.Serve(l, os.Getuid())

	c, err := net.Dial("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	cl := agent.NewClient(c)
	keys, err := cl.List()
	if err != nil || len(keys) != 1 {
		t.Fatalf("keys = %v, %v", keys, err)
	}
	if err := cl.RemoveAll(); err == nil {
		t.Fatal("a client removed the key")
	}
	if err := cl.Add(agent.AddedKey{PrivateKey: priv}); err == nil {
		t.Fatal("a client added a key")
	}
	a.Clear()
	if keys, _ := cl.List(); len(keys) != 0 {
		t.Fatal("the key outlived Clear")
	}
	if err := a.Load([]byte("not a key"), time.Hour); err == nil {
		t.Fatal("garbage loaded as a key")
	}
}
