package slackagent

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/slack-go/slack"

	"github.com/deevnet/deevnet-slack-agent/internal/approval"
	"github.com/deevnet/deevnet-slack-agent/internal/broker"
)

func (f *fakeAsking) PostWork(_ context.Context, _, _, id, text string) (string, error) {
	f.mu.Lock()
	f.asks[id] = text
	f.mu.Unlock()
	f.asked <- id
	return "work-ts", nil
}

func (f *fakeAsking) PostEnd(_ context.Context, _, _, _, text string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.posts = append(f.posts, "END: "+text)
	return "end-ts", nil
}

func (f *fakeAsking) OpenCodeForm(_ context.Context, _, id string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.forms = append(f.forms, "code:"+id)
	return nil
}

// The codes here are made up; the fake broker accepts goodCode once.
const goodCode = "123456"

type fakeBroker struct {
	mu     sync.Mutex
	st     broker.Status
	codes  []string
	closed []string
}

func (b *fakeBroker) Open(_ context.Context, code, thread string) (broker.Status, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.codes = append(b.codes, code)
	if b.st.Locked {
		return b.st, broker.ErrLocked
	}
	if code != goodCode {
		return b.st, broker.ErrBadCode
	}
	b.st = broker.Status{Open: true, Thread: thread, Until: time.Date(2026, 12, 23, 20, 30, 0, 0, time.Local)}
	return b.st, nil
}

func (b *fakeBroker) Close(_ context.Context, thread string) (broker.Status, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.st.Open {
		return b.st, broker.ErrSealed
	}
	if b.st.Thread != thread {
		return b.st, broker.ErrOtherThread
	}
	b.closed = append(b.closed, thread)
	b.st = broker.Status{}
	return b.st, nil
}

func (b *fakeBroker) Status(context.Context) (broker.Status, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.st, nil
}

func codeSubmit(user, id, code string) slack.InteractionCallback {
	var cb slack.InteractionCallback
	cb.Type = slack.InteractionTypeViewSubmission
	cb.User.ID = user
	cb.View.CallbackID = workForm
	cb.View.PrivateMetadata = id
	cb.View.State = &slack.ViewState{Values: map[string]map[string]slack.BlockAction{
		codeBlock: {codeBlock: {Value: code}},
	}}
	return cb
}

func work(a *Approvals, ctx context.Context, kind string) chan string {
	out := make(chan string, 1)
	go func() { out <- a.Work(ctx, approval.Request{Turn: "t-1", Kind: kind}) }()
	return out
}

func waitText(t *testing.T, ch chan string) string {
	t.Helper()
	select {
	case s := <-ch:
		return s
	case <-time.After(5 * time.Second):
		t.Fatal("no answer")
		return ""
	}
}

func TestACodeFromTheFormOpensTheSession(t *testing.T) {
	a, sl, _ := setup(t)
	b := &fakeBroker{}
	a.Broker = b
	got := work(a, context.Background(), approval.WorkOpen)
	id := <-sl.asked

	a.Interact(context.Background(), press(operator, actionWorkCode, id))
	if _, _, forms := sl.snapshot(); len(forms) != 1 || forms[0] != "code:"+id {
		t.Fatalf("forms = %v", forms)
	}
	// Someone else's code is ignored, and a wrong one asks again.
	a.Interact(context.Background(), codeSubmit("U0SOMEONE", id, goodCode))
	a.Interact(context.Background(), codeSubmit(operator, id, "000000"))
	if again := <-sl.asked; again != id {
		t.Fatalf("asked again with %q", again)
	}
	a.Interact(context.Background(), codeSubmit(operator, id, " "+goodCode+" "))

	text := waitText(t, got)
	if !strings.HasPrefix(text, "open until 20:30") {
		t.Fatalf("Claude was told %q", text)
	}
	if len(b.codes) != 2 || b.codes[1] != goodCode {
		t.Fatalf("broker got %v", b.codes)
	}
	posts, settled, _ := sl.snapshot()
	all := strings.Join(append(posts, settled...), "\n")
	if strings.Contains(all, goodCode) || strings.Contains(text, goodCode) {
		t.Fatal("a code reached Slack or Claude")
	}
	if !strings.Contains(all, "Work session open until 20:30") || !strings.Contains(all, "END: ") {
		t.Fatalf("thread shows:\n%s", all)
	}

	// Open again from the same thread: no new ask.
	if s := waitText(t, work(a, context.Background(), approval.WorkOpen)); !strings.HasPrefix(s, "open until") {
		t.Fatalf("second open: %q", s)
	}
	if s := waitText(t, work(a, context.Background(), approval.WorkStatus)); !strings.HasPrefix(s, "open until") {
		t.Fatalf("status: %q", s)
	}
	if s := waitText(t, work(a, context.Background(), approval.WorkClose)); s != "sealed" || len(b.closed) != 1 {
		t.Fatalf("close: %q, %v", s, b.closed)
	}
}

func TestNotNowAndATurnEndingAnswerSealed(t *testing.T) {
	a, sl, _ := setup(t)
	a.Broker = &fakeBroker{}
	got := work(a, context.Background(), approval.WorkOpen)
	id := <-sl.asked
	a.Interact(context.Background(), press(operator, actionWorkNo, id))
	if s := waitText(t, got); !strings.Contains(s, "declined") {
		t.Fatalf("not now: %q", s)
	}
	a.Interact(context.Background(), press(operator, actionWorkNo, id)) // a second press is stale

	ctx, cancel := context.WithCancel(context.Background())
	got = work(a, ctx, approval.WorkOpen)
	<-sl.asked
	cancel()
	if s := waitText(t, got); s != "sealed: the turn ended" {
		t.Fatalf("turn end: %q", s)
	}
}

func TestLockedOrOtherThreadNeverAsks(t *testing.T) {
	a, sl, _ := setup(t)
	b := &fakeBroker{st: broker.Status{Locked: true}}
	a.Broker = b
	if s := waitText(t, work(a, context.Background(), approval.WorkOpen)); !strings.Contains(s, "locked") {
		t.Fatalf("locked: %q", s)
	}
	b.st = broker.Status{Open: true, Thread: "999.9"}
	if s := waitText(t, work(a, context.Background(), approval.WorkOpen)); !strings.Contains(s, "another thread") {
		t.Fatalf("other thread: %q", s)
	}
	if s := waitText(t, work(a, context.Background(), approval.WorkClose)); !strings.Contains(s, "another thread") {
		t.Fatalf("close other: %q", s)
	}
	select {
	case id := <-sl.asked:
		t.Fatalf("asked %s", id)
	default:
	}
	a.Broker = nil
	if s := waitText(t, work(a, context.Background(), approval.WorkOpen)); !strings.Contains(s, "not set up") {
		t.Fatalf("no broker: %q", s)
	}
}

func TestEndSessionButton(t *testing.T) {
	a, sl, _ := setup(t)
	b := &fakeBroker{st: broker.Status{Open: true, Thread: "100.1"}}
	a.Broker = b
	a.Interact(context.Background(), press("U0SOMEONE", actionWorkEnd, "100.1"))
	if len(b.closed) != 0 {
		t.Fatal("someone else ended the session")
	}
	a.Interact(context.Background(), press(operator, actionWorkEnd, "100.1"))
	a.Interact(context.Background(), press(operator, actionWorkEnd, "100.1"))
	_, settled, _ := sl.snapshot()
	if len(b.closed) != 1 || len(settled) != 2 || !strings.Contains(settled[0], "closed") || !strings.Contains(settled[1], "already") {
		t.Fatalf("closed %v, settled %v", b.closed, settled)
	}
}

func (b *fakeBroker) Check(_ context.Context, text []byte) (broker.Found, error) {
	if strings.Contains(string(text), "share-not-real") {
		return broker.Found{broker.CredUnsealShare: strings.Count(string(text), "share-not-real")}, nil
	}
	return broker.Found{}, nil
}
