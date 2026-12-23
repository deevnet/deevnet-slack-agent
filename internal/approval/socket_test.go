package approval

import (
	"context"
	"encoding/json"
	"path/filepath"
	"testing"
	"time"
)

type fixedAsker struct {
	got  chan Request
	give Decision
	wait time.Duration
}

func (f *fixedAsker) Ask(ctx context.Context, r Request) Decision {
	f.got <- r
	select {
	case <-time.After(f.wait):
	case <-ctx.Done():
		return Deny("gone")
	}
	return f.give
}

func TestARequestReachesTheAgentAndIsAnswered(t *testing.T) {
	sock := filepath.Join(t.TempDir(), "run", "approvals.sock")
	l, err := Listen(sock)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	a := &fixedAsker{got: make(chan Request, 1), give: Allow(), wait: 50 * time.Millisecond}
	go Serve(ctx, l, a)

	d, err := Ask(ctx, sock, Request{Turn: "t1", Tool: "Bash", ToolUseID: "toolu_1", Input: json.RawMessage(`{"command":"make x"}`)})
	if err != nil {
		t.Fatal(err)
	}
	if d.Behavior != "allow" {
		t.Fatalf("decision = %+v", d)
	}
	r := <-a.got
	if r.Turn != "t1" || r.Tool != "Bash" || r.ToolUseID != "toolu_1" {
		t.Fatalf("agent got %+v", r)
	}
}

func TestNoAgentMeansDenied(t *testing.T) {
	old := asker
	defer func() { asker = old }()
	_, err := Ask(context.Background(), filepath.Join(t.TempDir(), "absent.sock"), Request{Tool: "Bash"})
	if err == nil {
		t.Fatal("asking with no agent succeeded")
	}
}

func TestResultIsOneTextBlock(t *testing.T) {
	r := result(DeniedByOperator(""))
	if len(r.Content) != 1 || r.StructuredContent != nil {
		t.Fatalf("result = %+v", r)
	}
}
