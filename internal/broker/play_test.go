package broker

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/pem"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
)

// The stand-in for ansible-playbook, run as Fedora runs the real one. It asks
// the broker for the vault password over its socket and uses the broker's SSH
// agent, and fails without either, as the real session play does.
const fakePlaybook = `import json, os, socket, subprocess, sys
def ask(op):
    c = socket.socket(socket.AF_UNIX); c.connect(os.environ["DEEVNET_BROKER_SOCKET"])
    c.sendall((json.dumps({"op": op}) + "\n").encode())
    return json.loads(c.makefile().readline()).get("secret")
action = sys.argv[1]
if ask("vault-password") != "vault-pass-not-real": sys.exit("no vault password")
if subprocess.run(["ssh-add", "-l"], stdout=subprocess.DEVNULL).returncode: sys.exit("no session key")
if action == "bao-open" and ask("share") != "share-not-real": sys.exit("no share")
open(os.path.join(os.path.dirname(__file__), "ran"), "a").write(action + "\n")
`

// TestARealPlayOpensAndCloses runs the whole path with real processes, the
// real sockets and the real SSH agent; only the kit and the play are fake.
func TestARealPlayOpensAndCloses(t *testing.T) {
	for _, p := range []string{"python3", "ssh-add"} {
		if _, err := exec.LookPath(p); err != nil {
			t.Skip(p + " is not installed")
		}
	}
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "ansible-playbook"), []byte(fakePlaybook), 0o644)
	mk := filepath.Join(dir, "make")
	// $4: the target, after --no-print-directory -C <dir>.
	os.WriteFile(mk, []byte("#!/bin/sh\npython3 -P "+dir+"/ansible-playbook \"$4\"\n"), 0o755)

	_, priv, _ := ed25519.GenerateKey(rand.Reader)
	block, err := ssh.MarshalPrivateKey(priv, "")
	if err != nil {
		t.Fatal(err)
	}
	b, _, _, now := setup(t)
	b.Kit.(mapKit)[CredSessionKey] = string(pem.EncodeToMemory(block))
	keys := NewAgent()
	b.Keys = keys
	sock, asock := filepath.Join(dir, "b.sock"), filepath.Join(dir, "a.sock")
	b.Opener = PlayOpener{Dir: dir, UID: os.Getuid(), GID: os.Getgid(), Home: dir, AgentSocket: asock, Socket: sock, Make: mk}
	l, err := Listen(sock, os.Getuid())
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	al, err := Listen(asock, os.Getuid())
	if err != nil {
		t.Fatal(err)
	}
	defer al.Close()
	go (&Server{Broker: b, Operator: os.Getuid()}).Serve(l)
	go keys.Serve(al, os.Getuid())

	if _, err := b.Open(context.Background(), goodCode(*now), "100.1"); err != nil {
		t.Fatal(err)
	}
	keys.Clear() // as at the time limit, when the key has just expired
	if st, err := b.Close(context.Background(), "100.1"); err != nil || st.Open || st.Closing {
		t.Fatalf("%v, status %+v", err, st)
	}

	// And a session left from before a restart.
	*now = now.Add(time.Minute)
	if _, err := b.Open(context.Background(), goodCode(*now), "100.1"); err != nil {
		t.Fatal(err)
	}
	b.timer.Stop()
	keys.Clear()
	clear(b.vaultPass)
	b.vaultPass = nil
	if err := b.Recover(context.Background()); err != nil {
		t.Fatal(err)
	}
	ran, _ := os.ReadFile(filepath.Join(dir, "ran"))
	if got := strings.Fields(string(ran)); strings.Join(got, " ") != "bao-status bao-open bao-close bao-status bao-open bao-close" {
		t.Fatalf("ran %v", got)
	}
}
