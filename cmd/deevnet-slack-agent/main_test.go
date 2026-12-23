package main

import (
	"bytes"
	"strings"
	"testing"
)

func TestVersionFlag(t *testing.T) {
	var out, errOut bytes.Buffer
	if code := run([]string{"-version"}, &out, &errOut); code != 0 {
		t.Fatalf("run -version = %d, want 0 (stderr %q)", code, errOut.String())
	}
	if !strings.HasPrefix(out.String(), "deevnet-slack-agent ") {
		t.Fatalf("version line %q does not name the program", out.String())
	}
}

func TestRequiresChannelAndOperator(t *testing.T) {
	t.Setenv("CREDENTIALS_DIRECTORY", t.TempDir())
	for _, args := range [][]string{
		nil,
		{"-channel", "C0TESTCHAN"},
		{"-operator", "U0OPERATOR"},
	} {
		var out, errOut bytes.Buffer
		if code := run(args, &out, &errOut); code != 2 {
			t.Errorf("run %v = %d, want 2", args, code)
		}
	}
}

func TestTokensDefaultToSystemdCredentials(t *testing.T) {
	t.Setenv("CREDENTIALS_DIRECTORY", "/run/credentials/test")
	cfg, _, err := parse([]string{"-channel", "C0TESTCHAN", "-operator", "U0OPERATOR"}, &bytes.Buffer{})
	if err != nil {
		t.Fatal(err)
	}
	if cfg.appTokenFile != "/run/credentials/test/slack-app-token" || cfg.botTokenFile != "/run/credentials/test/slack-bot-token" {
		t.Fatalf("token files = %q, %q", cfg.appTokenFile, cfg.botTokenFile)
	}
}

func TestAMissingTokenFileStopsIt(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("CREDENTIALS_DIRECTORY", dir)
	var out, errOut bytes.Buffer
	code := run([]string{"-channel", "C0TESTCHAN", "-operator", "U0OPERATOR"}, &out, &errOut)
	if code != 1 || !strings.Contains(errOut.String(), "slack-app-token") {
		t.Fatalf("run = %d, stderr %q; want 1 naming the missing file", code, errOut.String())
	}
}
