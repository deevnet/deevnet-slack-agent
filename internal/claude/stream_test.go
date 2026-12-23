package claude

import (
	"strings"
	"testing"
)

func one(t *testing.T, raw string) []Event {
	t.Helper()
	evs, err := Parse([]byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	return evs
}

func TestInitGivesTheSessionID(t *testing.T) {
	evs := one(t, `{"type":"system","subtype":"init","session_id":"s-1","permissionMode":"default"}`)
	if len(evs) != 1 || evs[0].Kind != KindInit || evs[0].SessionID != "s-1" {
		t.Fatalf("got %+v", evs)
	}
}

func TestAssistantTextAndTools(t *testing.T) {
	evs := one(t, `{"type":"assistant","session_id":"s-1","parent_tool_use_id":null,"message":{"content":[
		{"type":"text","text":"Checking."},
		{"type":"tool_use","name":"Bash","input":{"command":"git   status\n--short"}},
		{"type":"tool_use","name":"mcp__deevnet-patch__patch_status","input":{}}]}}`)
	if len(evs) != 3 {
		t.Fatalf("got %d events: %+v", len(evs), evs)
	}
	if evs[0].Kind != KindText || evs[0].Text != "Checking." {
		t.Errorf("text event = %+v", evs[0])
	}
	if evs[1].Text != "Bash: git status --short" {
		t.Errorf("tool summary = %q", evs[1].Text)
	}
	if evs[2].Text != "mcp__deevnet-patch__patch_status" {
		t.Errorf("MCP tool summary = %q", evs[2].Text)
	}
}

func TestASubagentsMessagesAreSkipped(t *testing.T) {
	evs := one(t, `{"type":"assistant","parent_tool_use_id":"toolu_1","message":{"content":[{"type":"text","text":"inner"}]}}`)
	if len(evs) != 0 {
		t.Fatalf("got %+v", evs)
	}
}

func TestResultWithDenials(t *testing.T) {
	evs := one(t, `{"type":"result","subtype":"success","is_error":false,"result":"Done.","session_id":"s-1",
		"permission_denials":[{"tool_name":"Bash","tool_input":{"command":"make deploy"}}]}`)
	r := evs[0].Result
	if r == nil || r.Text != "Done." || r.SessionID != "s-1" || len(r.Denials) != 1 || r.Denials[0] != "Bash: make deploy" {
		t.Fatalf("got %+v", r)
	}
}

func TestOtherLinesAreQuiet(t *testing.T) {
	for _, raw := range []string{
		`{"type":"rate_limit_event","session_id":"s-1"}`,
		`{"type":"user","message":{"content":[{"type":"tool_result"}]}}`,
		`{"type":"system","subtype":"status"}`,
	} {
		if evs := one(t, raw); len(evs) != 0 {
			t.Errorf("%s gave %+v", raw, evs)
		}
	}
}

func TestBadJSON(t *testing.T) {
	if _, err := Parse([]byte("not json")); err == nil {
		t.Fatal("no error")
	}
}

func TestSummaryIsShortAndOneLine(t *testing.T) {
	s := Summarize("Bash", []byte(`{"command":"`+strings.Repeat("x", 500)+`"}`))
	if n := len([]rune(s)); n > len("Bash: ")+summaryMax {
		t.Fatalf("summary is %d runes", n)
	}
	if strings.Contains(Summarize("Bash", []byte(`{"command":"a\nb"}`)), "\n") {
		t.Fatal("summary has a newline")
	}
}
