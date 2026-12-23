package secret

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const fake = "xoxb-test-not-a-token"

func write(t *testing.T, content string, mode os.FileMode) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(p, []byte(content), mode); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestReadsAndTrims(t *testing.T) {
	got, err := ReadToken(write(t, "  "+fake+"\n", 0o600), "xoxb-")
	if err != nil || got != fake {
		t.Fatalf("ReadToken = %q, %v; want %q", got, err, fake)
	}
}

// Every failure must name the file but never echo what is in it.
func TestErrorsNeverHoldTheContents(t *testing.T) {
	cases := map[string]struct {
		content string
		mode    os.FileMode
		prefix  string
	}{
		"wrong prefix":   {fake, 0o600, "xapp-"},
		"two tokens":     {fake + "\n" + fake, 0o600, "xoxb-"},
		"group-readable": {fake, 0o640, "xoxb-"},
		"empty":          {"\n", 0o600, "xoxb-"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			p := write(t, c.content, c.mode)
			_, err := ReadToken(p, c.prefix)
			if err == nil {
				t.Fatal("ReadToken succeeded; want an error")
			}
			if strings.Contains(err.Error(), "not-a-token") {
				t.Fatalf("error %q contains the file's contents", err)
			}
			if !strings.Contains(err.Error(), p) {
				t.Fatalf("error %q does not name the file", err)
			}
		})
	}
}

func TestMissingFile(t *testing.T) {
	if _, err := ReadToken(filepath.Join(t.TempDir(), "absent"), "xoxb-"); err == nil {
		t.Fatal("ReadToken of a missing file succeeded")
	}
}
