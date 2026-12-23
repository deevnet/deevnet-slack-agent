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

func TestRefusesToRunUnbuilt(t *testing.T) {
	var out, errOut bytes.Buffer
	if code := run(nil, &out, &errOut); code == 0 {
		t.Fatal("run with no flags succeeded; it must refuse until the agent is built")
	}
}
