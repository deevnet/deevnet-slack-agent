package broker

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/crypto/ssh"
)

// checkKit is a kit of plainly fake values, with a key made for the test.
func checkKit(t *testing.T) (mapKit, string) {
	t.Helper()
	_, priv, _ := ed25519.GenerateKey(rand.Reader)
	blk, err := ssh.MarshalPrivateKey(priv, "test")
	if err != nil {
		t.Fatal(err)
	}
	key := string(pem.EncodeToMemory(blk))
	return mapKit{
		CredVaultPassword: `vault-pass-not-real"with\quote` + "\n",
		CredUnsealShare:   "share-not-real-abcdefgh",
		CredSessionKey:    key,
		CredTOTP:          testSecret,
	}, key
}

func TestTheCheckFindsEachPartOfTheKit(t *testing.T) {
	kit, key := checkKit(t)
	b := &Broker{Kit: kit}

	blk, _ := pem.Decode([]byte(key))
	body := base64.StdEncoding.EncodeToString(blk.Bytes)
	var rewrapped strings.Builder
	for i := 0; i < len(body); i += 50 { // other line breaks than the PEM's
		rewrapped.WriteString(body[i:min(i+50, len(body))] + "\n")
	}
	pass, _ := json.Marshal(`vault-pass-not-real"with\quote`)
	text := `{"type":"user","content":` + string(pass) + "}\n" +
		`{"content":"share-not-real-abcdefgh and again share-not-real-abcdefgh"}` + "\n" +
		rewrapped.String() + strings.ToLower(testSecret)

	found, err := b.Check(strings.NewReader(text))
	if err != nil {
		t.Fatal(err)
	}
	want := Found{CredVaultPassword: 1, CredUnsealShare: 2, CredSessionKey: 1, CredTOTP: 1}
	if fmt.Sprint(found) != fmt.Sprint(want) {
		t.Fatalf("found %v, want %v", found, want)
	}
	if s := found.String(); strings.Contains(s, "not-real") || !strings.Contains(s, "unseal-share ×2") {
		t.Fatalf("String() = %q", s)
	}

	clean, err := b.Check(strings.NewReader(`{"type":"assistant","content":"OpenBao is open until 20:30"}`))
	if err != nil || len(clean) != 0 || clean.String() != "nothing from the kit" {
		t.Fatalf("clean text: %v, %v", clean, err)
	}
}

func TestTheCheckOverTheSocketIsRateLimited(t *testing.T) {
	procRoot = t.TempDir() // no ancestry: not under Claude
	t.Cleanup(func() { procRoot = "/proc" })
	kit, _ := checkKit(t)
	sock := serveTest(t, &Broker{Kit: kit, StatePath: filepath.Join(t.TempDir(), "s.json")})

	for i := 0; i < checksPerMinute; i++ {
		found, err := AskCheck(context.Background(), sock, []byte("x share-not-real-abcdefgh x"))
		if err != nil || found[CredUnsealShare] != 1 || len(found) != 1 {
			t.Fatalf("check %d: %v, %v", i, found, err)
		}
	}
	if _, err := AskCheck(context.Background(), sock, []byte("x")); err == nil || !strings.Contains(err.Error(), "too many") {
		t.Fatalf("check past the limit: %v", err)
	}
}

func TestTheCheckIsNotForClaude(t *testing.T) {
	root := t.TempDir()
	mk := func(pid, ppid int, comm string) {
		d := filepath.Join(root, fmt.Sprint(pid))
		os.MkdirAll(d, 0o755)
		os.WriteFile(filepath.Join(d, "comm"), []byte(comm+"\n"), 0o644)
		os.WriteFile(filepath.Join(d, "stat"), []byte(fmt.Sprintf("%d (%s) S %d 0 0", pid, comm, ppid)), 0o644)
	}
	mk(10, 1, "deevnet-slack-a")
	mk(20, 10, "claude")
	mk(30, 20, "bash")
	mk(40, 30, "python3")
	procRoot = root
	t.Cleanup(func() { procRoot = "/proc" })
	if !underClaude(40) || !underClaude(20) {
		t.Fatal("a process under Claude not recognised")
	}
	if underClaude(10) {
		t.Fatal("the agent itself taken for Claude")
	}
}
