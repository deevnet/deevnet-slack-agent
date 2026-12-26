package claude

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func fake(t *testing.T) (Runner, string) {
	t.Helper()
	bin, err := filepath.Abs("testdata/fake-claude")
	if err != nil {
		t.Fatal(err)
	}
	rec := filepath.Join(t.TempDir(), "rec")
	t.Setenv("FAKE_CLAUDE_RECORD", rec)
	return Runner{Binary: bin, Dir: t.TempDir()}, rec
}

func read(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestTurnRunsAndReports(t *testing.T) {
	r, rec := fake(t)
	var kinds []Kind
	res, err := r.Turn(context.Background(), TurnInput{Prompt: "say pong", Resume: "", ID: "t-1"}, func(e Event) { kinds = append(kinds, e.Kind) })
	if err != nil {
		t.Fatal(err)
	}
	if res.SessionID != "s-new" || res.Text != "pong" || res.IsError {
		t.Fatalf("result = %+v", res)
	}
	if !slices.Equal(kinds, []Kind{KindInit, KindText, KindResult}) {
		t.Fatalf("events = %v", kinds)
	}
	if got := read(t, rec+".stdin"); got != "say pong" {
		t.Fatalf("prompt on stdin = %q", got)
	}
	if got := strings.TrimSpace(read(t, rec+".pwd")); got != r.Dir {
		t.Fatalf("ran in %q, want %q", got, r.Dir)
	}
}

func TestArgsAreFixed(t *testing.T) {
	r, rec := fake(t)
	if _, err := r.Turn(context.Background(), TurnInput{Prompt: "x", Resume: "s-old", ID: "t-1"}, func(Event) {}); err != nil {
		t.Fatal(err)
	}
	args := strings.Split(strings.TrimSpace(read(t, rec+".args")), "\n")
	want := append([]string{"-p", "--output-format", "stream-json", "--verbose", "--permission-mode", "default", "--resume", "s-old", "--disallowedTools"}, Refused...)
	if !slices.Equal(args, want) {
		t.Fatalf("args = %v, want %v", args, want)
	}
	if slices.Contains(args, "--bare") {
		t.Fatal("--bare passed: it ignores the subscription token")
	}
}

func TestNoAPIKeyReachesTheCLI(t *testing.T) {
	r, rec := fake(t)
	t.Setenv("ANTHROPIC_API_KEY", "sk-ant-api-test-not-a-key")
	if _, err := r.Turn(context.Background(), TurnInput{Prompt: "x", Resume: "", ID: "t-1"}, func(Event) {}); err != nil {
		t.Fatal(err)
	}
	got := read(t, rec+".env")
	if !strings.Contains(got, "API_KEY=unset") || !strings.Contains(got, "OAUTH=unset") {
		t.Fatalf("env = %q", got)
	}
}

func TestTheTokenFileIsPassedAsTheOAuthToken(t *testing.T) {
	r, rec := fake(t)
	tok := filepath.Join(t.TempDir(), "claude-token")
	if err := os.WriteFile(tok, []byte("sk-ant-oat01-test-not-a-token\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	r.TokenFile = tok
	if _, err := r.Turn(context.Background(), TurnInput{Prompt: "x", Resume: "", ID: "t-1"}, func(Event) {}); err != nil {
		t.Fatal(err)
	}
	if got := read(t, rec+".env"); !strings.Contains(got, "OAUTH=sk-ant-oat01-test-not-a-token") {
		t.Fatalf("env = %q", got)
	}
}

func TestAFailedRunIsAnError(t *testing.T) {
	r, _ := fake(t)
	t.Setenv("FAKE_CLAUDE_FAIL", "1")
	_, err := r.Turn(context.Background(), TurnInput{Prompt: "x", Resume: "", ID: "t-1"}, func(Event) {})
	if err == nil || !strings.Contains(err.Error(), "boom") {
		t.Fatalf("err = %v, want one carrying stderr", err)
	}
}

func TestTheRefusalsCoverVaultAndShares(t *testing.T) {
	for _, path := range []string{"vault*.yml", ".openbao/**", "*shares*.json"} {
		rel, abs := "Read(**/"+path+")", "Read(//**/"+path+")"
		if !slices.Contains(Refused, rel) || !slices.Contains(Refused, abs) {
			t.Errorf("Refused lacks %s or %s", rel, abs)
		}
	}
	if args := Args("", false); !slices.Contains(args, "--disallowedTools") || !slices.Contains(args, "Read(//**/vault*.yml)") {
		t.Fatalf("a new session's args lack the refusals: %v", args)
	}
}

func TestTheApprovalToolIsNamedForTheTurn(t *testing.T) {
	r, rec := fake(t)
	r.Approve = []string{"/usr/local/bin/deevnet-slack-agent", "mcp-approve", "-socket", "/run/x/approvals.sock"}
	if _, err := r.Turn(context.Background(), TurnInput{Prompt: "x", Resume: "", ID: "t-42"}, func(Event) {}); err != nil {
		t.Fatal(err)
	}
	args := strings.Split(strings.TrimSpace(read(t, rec+".args")), "\n")
	tool := slices.Index(args, "--permission-prompt-tool")
	if tool < 0 || args[tool+1] != "mcp__deevnet-approve__approve" {
		t.Fatalf("no prompt tool: %v", args)
	}
	if slices.Index(args, "--disallowedTools") < tool {
		t.Errorf("the refusals must come last: %v", args)
	}
	cfg := args[slices.Index(args, "--mcp-config")+1]
	for _, want := range []string{
		`"command":"/usr/local/bin/deevnet-slack-agent"`,
		`"args":["mcp-approve","-socket","/run/x/approvals.sock","-turn","t-42"]`,
	} {
		if !strings.Contains(cfg, want) {
			t.Errorf("--mcp-config lacks %s: %s", want, cfg)
		}
	}
}

func TestAutoModeAndTheHook(t *testing.T) {
	r, rec := fake(t)
	r.Hook = []string{"/opt/it's here/deevnet-slack-agent", "hook-refuse"}
	if _, err := r.Turn(context.Background(), TurnInput{Prompt: "x", ID: "t-1", Auto: true}, func(Event) {}); err != nil {
		t.Fatal(err)
	}
	args := strings.Split(strings.TrimSpace(read(t, rec+".args")), "\n")
	mode := slices.Index(args, "--permission-mode")
	if args[mode+1] != "auto" {
		t.Fatalf("mode = %s", args[mode+1])
	}
	settings := args[slices.Index(args, "--settings")+1]
	want := `"command":"'/opt/it'\\''s here/deevnet-slack-agent' 'hook-refuse'"`
	if !strings.Contains(settings, want) || !strings.Contains(settings, `"PreToolUse"`) || !strings.Contains(settings, `"matcher":"*"`) {
		t.Fatalf("settings = %s, want %s", settings, want)
	}
	if slices.Index(args, "--disallowedTools") < slices.Index(args, "--settings") {
		t.Fatal("the refusals must come last")
	}
}

func TestATurnIsInDefaultModeUnlessAuto(t *testing.T) {
	if a := Args("", false); a[slices.Index(a, "--permission-mode")+1] != "default" {
		t.Fatalf("args = %v", a)
	}
}

func TestTheCLIIsMarkedAsASlackTurn(t *testing.T) {
	r, rec := fake(t)
	t.Setenv(SlackEnv, "t-forged")
	t.Setenv(ThreadEnv, "999.1")
	if _, err := r.Turn(context.Background(), TurnInput{Prompt: "x", ID: "t-9", Thread: "100.1"}, func(Event) {}); err != nil {
		t.Fatal(err)
	}
	if got := read(t, rec+".env"); !strings.Contains(got, "TURN=t-9\n") || !strings.Contains(got, "THREAD=100.1\n") {
		t.Fatalf("env = %q", got)
	}
}

func TestATakenOverSessionIsForked(t *testing.T) {
	r, rec := fake(t)
	if _, err := r.Turn(context.Background(), TurnInput{Prompt: "x", Resume: "s-old", Fork: true, ID: "t-1"}, func(Event) {}); err != nil {
		t.Fatal(err)
	}
	if got := read(t, rec+".args"); !strings.Contains(got, "--resume\ns-old\n--fork-session\n") {
		t.Fatalf("args = %q", got)
	}
}
