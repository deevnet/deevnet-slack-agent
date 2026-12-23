package approval

import (
	"encoding/json"
	"strings"
	"testing"
)

func bash(cmd string) json.RawMessage {
	b, _ := json.Marshal(map[string]string{"command": cmd})
	return b
}

func TestRefused(t *testing.T) {
	cases := map[string]struct {
		tool  string
		input json.RawMessage
	}{
		"gh pr merge":           {"Bash", bash("gh pr merge 12 --squash")},
		"gh pr merge in a pipe": {"Bash", bash("cd x && gh  pr   merge --auto")},
		"merge through the API": {"Bash", bash("gh api -X PUT repos/deevnet/x/pulls/7/merge")},
		"merge through GraphQL": {"Bash", bash(`gh api graphql -f query='mutation { mergePullRequest(input:{}) { clientMutationId } }'`)},
		"an MCP merge tool":     {"mcp__github__merge_pull_request", json.RawMessage(`{}`)},
		"cat a vault":           {"Bash", bash("cat mobile/group_vars/all/vault.yml")},
		"git diff a vault":      {"Bash", bash("git diff mobile/host_vars/h/vault.yml")},
		"grep the vaults":       {"Bash", bash("grep -r pass */vault.yaml")},
		"a shares file":         {"Bash", bash("jq . .openbao/dv02idn001v01-shares.json")},
		"an init file":          {"Bash", bash("cat .openbao/dv02idn001v01-init.json")},
		"ansible-vault view":    {"Bash", bash("ansible-vault view group_vars/all/x")},
		"ansible-vault decrypt": {"Bash", bash("ansible-vault  decrypt foo")},
		"edit a vault":          {"Edit", json.RawMessage(`{"file_path":"/srv/dvnt/inv/group_vars/all/vault.yml"}`)},
		"write a shares file":   {"Write", json.RawMessage(`{"file_path":"/tmp/x-shares.json"}`)},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			if _, ok := Refuse(c.tool, c.input); !ok {
				t.Fatal("not refused")
			}
		})
	}
}

func TestNotRefused(t *testing.T) {
	cases := map[string]struct {
		tool  string
		input json.RawMessage
	}{
		"gh pr create":          {"Bash", bash("gh pr create --title x --body y")},
		"gh pr view":            {"Bash", bash("gh pr view 12 --json mergedAt")},
		"git merge locally":     {"Bash", bash("git merge --ff-only origin/main")},
		"make bao-open":         {"Bash", bash("make bao-open")},
		"a playbook":            {"Bash", bash("ansible-playbook playbooks/certs.yml")},
		"editing a normal file": {"Edit", json.RawMessage(`{"file_path":"/srv/dvnt/x/README.md"}`)},
		"an MCP read":           {"mcp__deevnet-patch__patch_status", json.RawMessage(`{}`)},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			if why, ok := Refuse(c.tool, c.input); ok {
				t.Fatalf("refused: %s", why)
			}
		})
	}
}

func TestDecisionShapes(t *testing.T) {
	b, _ := json.Marshal(Allow())
	if string(b) != `{"behavior":"allow"}` {
		t.Fatalf("allow = %s", b)
	}
	d := DeniedByOperator("wrong host")
	if d.Behavior != "deny" || !strings.Contains(d.Message, "wrong host") || !strings.Contains(d.Message, "end your turn") {
		t.Fatalf("deny = %+v", d)
	}
}
