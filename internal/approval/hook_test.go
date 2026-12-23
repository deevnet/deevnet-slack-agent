package approval

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
)

func runHook(t *testing.T, input string) map[string]map[string]string {
	t.Helper()
	var out bytes.Buffer
	if err := Hook(strings.NewReader(input), &out, nil); err != nil {
		t.Fatal(err)
	}
	if out.Len() == 0 {
		return nil
	}
	var got map[string]map[string]string
	if err := json.Unmarshal(out.Bytes(), &got); err != nil {
		t.Fatalf("hook wrote %q: %v", out.String(), err)
	}
	return got
}

func TestTheHookRefuses(t *testing.T) {
	for name, in := range map[string]string{
		"a merge":        `{"hook_event_name":"PreToolUse","tool_name":"Bash","tool_input":{"command":"gh pr merge 5"}}`,
		"a vault read":   `{"tool_name":"Read","tool_input":{"file_path":"/srv/dvnt/inv/group_vars/all/vault.yml"}}`,
		"a shares file":  `{"tool_name":"Bash","tool_input":{"command":"cat .openbao/x-shares.json"}}`,
		"unreadable":     `{not json`,
		"no tool at all": `{}`,
	} {
		t.Run(name, func(t *testing.T) {
			got := runHook(t, in)
			if got["hookSpecificOutput"]["permissionDecision"] != "deny" {
				t.Fatalf("hook answered %v", got)
			}
		})
	}
}

func TestTheHookLetsTheModeDecide(t *testing.T) {
	if got := runHook(t, `{"tool_name":"Bash","tool_input":{"command":"make test"}}`); got != nil {
		t.Fatalf("hook answered %v", got)
	}
}

func TestAllowThenAutoSetsTheMode(t *testing.T) {
	b, _ := json.Marshal(AllowThenAuto())
	if string(b) != `{"behavior":"allow","updatedPermissions":[{"type":"setMode","mode":"auto","destination":"session"}]}` {
		t.Fatalf("decision = %s", b)
	}
}

func TestTheGuardIsAskedAfterTheRefusals(t *testing.T) {
	var out bytes.Buffer
	asked := ""
	guard := func(tool string, _ json.RawMessage, cwd string) (string, bool) {
		asked = tool + " in " + cwd
		return "the guard says no", true
	}
	if err := Hook(strings.NewReader(`{"tool_name":"Edit","tool_input":{"file_path":"/r/a"},"cwd":"/r"}`), &out, guard); err != nil {
		t.Fatal(err)
	}
	if asked != "Edit in /r" || !strings.Contains(out.String(), "the guard says no") {
		t.Fatalf("asked %q, wrote %s", asked, out.String())
	}
	out.Reset()
	asked = ""
	Hook(strings.NewReader(`{"tool_name":"Bash","tool_input":{"command":"gh pr merge 1"}}`), &out, guard)
	if asked != "" || !strings.Contains(out.String(), "never allowed from Slack") {
		t.Fatalf("a refusal went to the guard: asked %q", asked)
	}
}

func TestTheHookPutsSudoToTheOperator(t *testing.T) {
	got := runHook(t, `{"tool_name":"Bash","tool_input":{"command":"sudo systemctl restart nginx"}}`)
	if got["hookSpecificOutput"]["permissionDecision"] != "ask" {
		t.Fatalf("hook answered %v", got)
	}
	// A refusal wins over asking.
	got = runHook(t, `{"tool_name":"Bash","tool_input":{"command":"sudo systemd-creds decrypt x -"}}`)
	if got["hookSpecificOutput"]["permissionDecision"] != "deny" {
		t.Fatalf("hook answered %v", got)
	}
}
