package slackagent

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/slack-go/slack"

	"github.com/deevnet/deevnet-slack-agent/internal/approval"
)

type fakeAsking struct {
	mu      sync.Mutex
	posts   []string
	asks    map[string]string // id → text
	settled []string
	forms   []string
	formErr error
	asked   chan string
}

func newFakeAsking() *fakeAsking {
	return &fakeAsking{asks: map[string]string{}, asked: make(chan string, 4)}
}

func (f *fakeAsking) Post(_ context.Context, _, _, text string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.posts = append(f.posts, text)
	return "p", nil
}

func (f *fakeAsking) PostAsk(_ context.Context, _, _, id, text string) (string, error) {
	f.mu.Lock()
	f.asks[id] = text
	f.mu.Unlock()
	f.asked <- id
	return "ask-ts", nil
}

func (f *fakeAsking) Settle(_ context.Context, _, _, text string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.settled = append(f.settled, text)
	return nil
}

func (f *fakeAsking) OpenDenyForm(_ context.Context, _, id string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.forms = append(f.forms, id)
	return f.formErr
}

func (f *fakeAsking) snapshot() (posts, settled, forms []string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string{}, f.posts...), append([]string{}, f.settled...), append([]string{}, f.forms...)
}

const (
	operator = "U0OPERATOR"
	channel  = "C0TESTCHAN"
)

var autoOn bool

func setup(t *testing.T) (*Approvals, *fakeAsking, *bool) {
	t.Helper()
	sl := newFakeAsking()
	a := &Approvals{Slack: sl, Operator: operator, Channel: channel}
	asked := false
	a.Begin("t-1", channel, "100.1", func() { asked = true }, func() { autoOn = true })
	return a, sl, &asked
}

func bashReq(cmd string) approval.Request {
	in, _ := json.Marshal(map[string]string{"command": cmd, "description": "Deploy the thing"})
	return approval.Request{Turn: "t-1", Tool: "Bash", ToolUseID: "toolu_1", Input: in}
}

func press(user, action, id string) slack.InteractionCallback {
	var cb slack.InteractionCallback
	cb.Type = slack.InteractionTypeBlockActions
	cb.User.ID = user
	cb.Channel.ID = channel
	cb.TriggerID = "trigger"
	cb.Message.Timestamp = "ask-ts"
	cb.ActionCallback.BlockActions = []*slack.BlockAction{{ActionID: action, Value: id}}
	return cb
}

func submit(user, id, reason string) slack.InteractionCallback {
	var cb slack.InteractionCallback
	cb.Type = slack.InteractionTypeViewSubmission
	cb.User.ID = user
	cb.View.CallbackID = denyForm
	cb.View.PrivateMetadata = id
	cb.View.State = &slack.ViewState{Values: map[string]map[string]slack.BlockAction{
		reasonBlock: {reasonBlock: {Value: reason}},
	}}
	return cb
}

// ask runs Ask in the background and returns the request's id once posted.
func ask(t *testing.T, a *Approvals, sl *fakeAsking, ctx context.Context, r approval.Request) (string, chan approval.Decision) {
	t.Helper()
	out := make(chan approval.Decision, 1)
	go func() { out <- a.Ask(ctx, r) }()
	select {
	case id := <-sl.asked:
		return id, out
	case <-time.After(5 * time.Second):
		t.Fatal("no question posted")
		return "", nil
	}
}

func TestTheOperatorApproves(t *testing.T) {
	a, sl, asked := setup(t)
	id, out := ask(t, a, sl, context.Background(), bashReq("make deploy"))
	if text := sl.asks[id]; !strings.Contains(text, "make deploy") || !strings.Contains(text, "Deploy the thing") {
		t.Fatalf("question = %q", text)
	}
	a.Interact(context.Background(), press(operator, actionApprove, id))
	if d := <-out; d.Behavior != "allow" {
		t.Fatalf("decision = %+v", d)
	}
	if _, settled, _ := sl.snapshot(); len(settled) != 1 || !strings.HasPrefix(settled[0], "✅ Approved") {
		t.Fatalf("settled = %v", settled)
	}
	if !*asked {
		t.Fatal("the turn's output was not told a question was posted")
	}
}

func TestADenyTakesItsReasonFromTheForm(t *testing.T) {
	a, sl, _ := setup(t)
	id, out := ask(t, a, sl, context.Background(), bashReq("make deploy"))
	a.Interact(context.Background(), press(operator, actionDeny, id))
	if _, _, forms := sl.snapshot(); len(forms) != 1 || forms[0] != id {
		t.Fatalf("forms = %v", forms)
	}
	a.Interact(context.Background(), submit(operator, id, "  wrong host  "))
	d := <-out
	if d.Behavior != "deny" || !strings.Contains(d.Message, "saying: wrong host.") || !strings.Contains(d.Message, "end your turn") {
		t.Fatalf("decision = %+v", d)
	}
	_, settled, _ := sl.snapshot()
	if len(settled) != 1 || !strings.HasPrefix(settled[0], "🛑 Denied") || strings.Contains(settled[0], "wrong host") {
		t.Fatalf("settled = %v (the reason must stay out of the channel)", settled)
	}
}

func TestADenyWithoutTheFormStillDenies(t *testing.T) {
	a, sl, _ := setup(t)
	sl.formErr = context.DeadlineExceeded
	id, out := ask(t, a, sl, context.Background(), bashReq("make deploy"))
	a.Interact(context.Background(), press(operator, actionDeny, id))
	if d := <-out; d.Behavior != "deny" {
		t.Fatalf("decision = %+v", d)
	}
}

func TestOnlyTheOperatorCanAnswer(t *testing.T) {
	a, sl, _ := setup(t)
	id, out := ask(t, a, sl, context.Background(), bashReq("make deploy"))
	a.Interact(context.Background(), press("U0SOMEONE", actionApprove, id))
	a.Interact(context.Background(), submit("U0SOMEONE", id, ""))
	select {
	case d := <-out:
		t.Fatalf("answered by someone else: %+v", d)
	case <-time.After(50 * time.Millisecond):
	}
	other := press(operator, actionApprove, id)
	other.Channel.ID = "C0ELSEWHERE"
	a.Interact(context.Background(), other)
	select {
	case d := <-out:
		t.Fatalf("answered from another channel: %+v", d)
	case <-time.After(50 * time.Millisecond):
	}
	a.Interact(context.Background(), press(operator, actionApprove, id))
	if d := <-out; d.Behavior != "allow" {
		t.Fatalf("decision = %+v", d)
	}
}

func TestARefusedStepIsNeverPutToTheOperator(t *testing.T) {
	a, sl, _ := setup(t)
	d := a.Ask(context.Background(), bashReq("gh pr merge 12 --squash"))
	if d.Behavior != "deny" || !strings.Contains(d.Message, "never allowed from Slack") {
		t.Fatalf("decision = %+v", d)
	}
	posts, _, _ := sl.snapshot()
	if len(sl.asks) != 0 || len(posts) != 1 || !strings.HasPrefix(posts[0], "⛔ Refused") {
		t.Fatalf("asks = %v, posts = %v", sl.asks, posts)
	}
}

func TestARequestWaitsUntilTheTurnEnds(t *testing.T) {
	a, sl, _ := setup(t)
	ctx, cancel := context.WithCancel(context.Background())
	id, out := ask(t, a, sl, ctx, bashReq("make deploy"))
	cancel()
	if d := <-out; d.Behavior != "deny" {
		t.Fatalf("decision = %+v", d)
	}
	if _, settled, _ := sl.snapshot(); len(settled) != 1 || !strings.HasPrefix(settled[0], "⌛ Withdrawn") {
		t.Fatalf("settled = %v", settled)
	}
	// A press after that finds nothing waiting, and says so.
	a.Interact(context.Background(), press(operator, actionApprove, id))
	if _, settled, _ := sl.snapshot(); len(settled) != 2 || !strings.HasPrefix(settled[1], "⌛ No longer waiting") {
		t.Fatalf("settled = %v", settled)
	}
}

func TestARequestForNoTurnIsDenied(t *testing.T) {
	a, sl, _ := setup(t)
	r := bashReq("make deploy")
	r.Turn = "t-gone"
	if d := a.Ask(context.Background(), r); d.Behavior != "deny" {
		t.Fatalf("decision = %+v", d)
	}
	if len(sl.asks) != 0 {
		t.Fatal("a question was posted for a turn that is not running")
	}
}

func TestTheQuestionIsEscaped(t *testing.T) {
	in, _ := json.Marshal(map[string]string{"command": "echo <!channel> <@U123> ```x```"})
	text := askText(approval.Request{Tool: "Bash", Input: in})
	if strings.Contains(text, "<!channel>") || strings.Contains(text, "<@U123>") || strings.Count(text, "```") != 2 {
		t.Fatalf("question = %q", text)
	}
}

func TestNothingMoreIsAskedAfterADeny(t *testing.T) {
	a, sl, _ := setup(t)
	id, out := ask(t, a, sl, context.Background(), bashReq("make deploy"))
	a.Interact(context.Background(), submit(operator, id, ""))
	<-out
	d := a.Ask(context.Background(), bashReq("make other"))
	if d.Behavior != "deny" || !strings.Contains(d.Message, "already denied") {
		t.Fatalf("decision = %+v", d)
	}
	if len(sl.asks) != 1 {
		t.Fatalf("%d questions posted, want 1", len(sl.asks))
	}
	// A new turn in the same thread is asked again.
	a.Begin("t-2", channel, "100.1", func() {}, func() {})
	r := bashReq("make other")
	r.Turn = "t-2"
	if _, out := ask(t, a, sl, context.Background(), r); out == nil {
		t.Fatal("no question for the next turn")
	}
}

func TestApproveThenAuto(t *testing.T) {
	autoOn = false
	a, sl, _ := setup(t)
	id, out := ask(t, a, sl, context.Background(), bashReq("make deploy"))
	a.Interact(context.Background(), press(operator, actionAuto, id))
	d := <-out
	if d.Behavior != "allow" || len(d.UpdatedPermissions) != 1 || d.UpdatedPermissions[0].Mode != "auto" {
		t.Fatalf("decision = %+v", d)
	}
	if !autoOn {
		t.Fatal("the thread was not put in auto mode")
	}
	if _, settled, _ := sl.snapshot(); len(settled) != 1 || !strings.Contains(settled[0], "Auto mode") || !strings.Contains(settled[0], "`manual`") {
		t.Fatalf("settled = %v", settled)
	}
}

func TestAutoStillRefuses(t *testing.T) {
	autoOn = false
	a, sl, _ := setup(t)
	if d := a.Ask(context.Background(), bashReq("gh pr merge 5")); d.Behavior != "deny" || autoOn {
		t.Fatalf("decision = %+v", d)
	}
	if len(sl.asks) != 0 {
		t.Fatal("a refused step was put to the operator")
	}
}
