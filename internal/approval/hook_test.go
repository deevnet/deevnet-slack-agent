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
	if err := Hook(strings.NewReader(input), &out); err != nil {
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
