package slackagent

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/deevnet/deevnet-slack-agent/internal/claude"
)

type fakeSlack struct {
	mu        sync.Mutex
	reactions []string
	posts     []string // text of each new message
	updates   []string
	n         int
}

func (f *fakeSlack) React(_ context.Context, _, _, name string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.reactions = append(f.reactions, name)
	return nil
}

func (f *fakeSlack) Post(_ context.Context, _, _, text string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.n++
	f.posts = append(f.posts, text)
	return "ts-" + string(rune('0'+f.n)), nil
}

func (f *fakeSlack) Update(_ context.Context, _, _, text string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.updates = append(f.updates, text)
	return nil
}

// last is what the thread shows at the end: every message's final text.
func (f *fakeSlack) all() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return strings.Join(append(append([]string{}, f.posts...), f.updates...), "\n")
}

type fakeTurn struct {
	events []claude.Event
	result *claude.Result
	err    error
	in     claude.TurnInput
	resume string
	auto   bool
	called bool
	wait   chan struct{}
}

func (f *fakeTurn) Turn(_ context.Context, in claude.TurnInput, on func(claude.Event)) (*claude.Result, error) {
	f.in, f.resume, f.auto, f.called = in, in.Resume, in.Auto, true
	if f.wait != nil {
		<-f.wait
	}
	for _, e := range f.events {
		on(e)
	}
	return f.result, f.err
}

type mapStore map[string]string

func (m mapStore) Get(t string) (string, bool) { v, ok := m[t]; return v, ok }
func (m mapStore) Set(t, s string) error       { m[t] = s; return nil }
func (m mapStore) Auto(t string) bool          { return m["auto:"+t] == "yes" }
func (m mapStore) SetAuto(t string, on bool) error {
	if on {
		m["auto:"+t] = "yes"
	} else {
		delete(m, "auto:"+t)
	}
	return nil
}

var msg = Message{Channel: "C0TESTCHAN", TS: "100.1", Thread: "100.1", Text: "hi"}

func ok(text string) *claude.Result {
	return &claude.Result{SessionID: "s-1", Subtype: "success", Text: text}
}

func TestANewThreadStartsASessionAndRecordsIt(t *testing.T) {
	sl, st := &fakeSlack{}, mapStore{}
	tu := &fakeTurn{
		events: []claude.Event{{Kind: claude.KindInit, SessionID: "s-1"}, {Kind: claude.KindText, Text: "pong"}},
		result: ok("pong"),
	}
	(&Sessions{Slack: sl, Claude: tu, Store: st}).Handle(context.Background(), msg)
	if tu.resume != "" {
		t.Fatalf("a new thread resumed %q", tu.resume)
	}
	if st["100.1"] != "s-1" {
		t.Fatalf("store = %v", st)
	}
	if !strings.Contains(sl.all(), "pong") {
		t.Fatalf("thread shows %q", sl.all())
	}
	if strings.Join(sl.reactions, ",") != "eyes,white_check_mark" {
		t.Fatalf("reactions = %v", sl.reactions)
	}
}

func TestAReplyCarriesTheSessionOn(t *testing.T) {
	st := mapStore{"100.1": "s-1"}
	tu := &fakeTurn{result: ok("again")}
	reply := msg
	reply.TS = "100.2"
	(&Sessions{Slack: &fakeSlack{}, Claude: tu, Store: st}).Handle(context.Background(), reply)
	if tu.resume != "s-1" {
		t.Fatalf("resumed %q, want s-1", tu.resume)
	}
}

func TestToolCallsAndDenialsAreShown(t *testing.T) {
	sl := &fakeSlack{}
	res := ok("done")
	res.Denials = []string{"Bash: make deploy"}
	tu := &fakeTurn{events: []claude.Event{{Kind: claude.KindTool, Text: "Read: /srv/dvnt/x"}}, result: res}
	(&Sessions{Slack: sl, Claude: tu, Store: mapStore{}}).Handle(context.Background(), msg)
	all := sl.all()
	for _, want := range []string{"› Read: /srv/dvnt/x", "Not done in this turn", "• Bash: make deploy"} {
		if !strings.Contains(all, want) {
			t.Errorf("thread lacks %q: %q", want, all)
		}
	}
}

func TestAFailureIsMarkedAndSaid(t *testing.T) {
	sl := &fakeSlack{}
	tu := &fakeTurn{err: errors.New("starting claude: not found")}
	(&Sessions{Slack: sl, Claude: tu, Store: mapStore{}}).Handle(context.Background(), msg)
	if !strings.Contains(sl.all(), "Couldn't run Claude: starting claude: not found") {
		t.Fatalf("thread shows %q", sl.all())
	}
	if sl.reactions[len(sl.reactions)-1] != "warning" {
		t.Fatalf("reactions = %v", sl.reactions)
	}
}

func TestASecondMessageDuringATurnIsTurnedAway(t *testing.T) {
	sl := &fakeSlack{}
	tu := &fakeTurn{result: ok("x"), wait: make(chan struct{})}
	s := &Sessions{Slack: sl, Claude: tu, Store: mapStore{}}
	done := make(chan struct{})
	go func() { s.Handle(context.Background(), msg); close(done) }()
	for { // wait until the first turn holds the lock
		if !s.busy.TryLock() {
			break
		}
		s.busy.Unlock()
		time.Sleep(time.Millisecond)
	}
	s.Handle(context.Background(), Message{Channel: "C0TESTCHAN", TS: "200.1", Thread: "200.1", Text: "too"})
	close(tu.wait)
	<-done
	if !strings.Contains(sl.all(), busyText) {
		t.Fatalf("thread shows %q", sl.all())
	}
}

func TestLongOutputIsSplitIntoMessages(t *testing.T) {
	sl := &fakeSlack{}
	var evs []claude.Event
	for i := 0; i < 20; i++ {
		evs = append(evs, claude.Event{Kind: claude.KindText, Text: strings.Repeat("word ", 100)})
	}
	tu := &fakeTurn{events: evs, result: ok("")}
	(&Sessions{Slack: sl, Claude: tu, Store: mapStore{}}).Handle(context.Background(), msg)
	if len(sl.posts) < 3 {
		t.Fatalf("%d messages for ~10 KB of output", len(sl.posts))
	}
	for _, p := range append(sl.posts, sl.updates...) {
		if len(p) > messageMax {
			t.Fatalf("a message is %d bytes", len(p))
		}
	}
}

func TestAnAutoThreadRunsInAutoMode(t *testing.T) {
	sl, st := &fakeSlack{}, mapStore{"auto:100.1": "yes"}
	tu := &fakeTurn{result: ok("x")}
	(&Sessions{Slack: sl, Claude: tu, Store: st}).Handle(context.Background(), msg)
	if !tu.auto {
		t.Fatal("the turn did not run in auto mode")
	}
	if strings.Join(sl.reactions, ",") != "eyes,robot_face,white_check_mark" {
		t.Fatalf("reactions = %v", sl.reactions)
	}
}

func TestManualTakesTheThreadBack(t *testing.T) {
	sl, st := &fakeSlack{}, mapStore{"auto:100.1": "yes"}
	tu := &fakeTurn{result: ok("x")}
	m := msg
	m.Text = " Manual "
	(&Sessions{Slack: sl, Claude: tu, Store: st}).Handle(context.Background(), m)
	if st.Auto("100.1") {
		t.Fatal("still in auto mode")
	}
	if tu.resume != "" || tu.auto || len(sl.posts) != 1 || sl.posts[0] != manualText {
		t.Fatalf("Claude ran, or no reply: posts = %v", sl.posts)
	}
}

type fakeTerm struct {
	held     bool
	marked   int
	released int
	session  string // what Latest offers
	busy     bool
	taken    string
}

func (f *fakeTerm) Latest() (string, bool, bool) { return f.session, f.busy, f.session != "" }

func (f *fakeTerm) Take(thread string) error {
	f.taken, f.held = thread, false
	return nil
}

func (f *fakeTerm) Held() (time.Time, string, bool) {
	return time.Date(2026, 12, 23, 14, 5, 0, 0, time.UTC), "/srv/dvnt", f.held
}

func (f *fakeTerm) SlackTurn() (func(), error) {
	f.marked++
	return func() { f.released++ }, nil
}

func TestATerminalSessionComesFirst(t *testing.T) {
	sl, tm := &fakeSlack{}, &fakeTerm{held: true}
	tu := &fakeTurn{result: ok("x")}
	(&Sessions{Slack: sl, Claude: tu, Store: mapStore{}, Term: tm}).Handle(context.Background(), msg)
	if tu.called {
		t.Fatal("Claude ran while the terminal held its lock")
	}
	if !strings.Contains(sl.all(), "since 14:05, in /srv/dvnt") || sl.reactions[0] != "no_entry" {
		t.Fatalf("thread shows %q, reactions %v", sl.all(), sl.reactions)
	}
}

func TestASlackTurnIsMarkedWhileItRuns(t *testing.T) {
	tm := &fakeTerm{}
	tu := &fakeTurn{result: ok("x")}
	(&Sessions{Slack: &fakeSlack{}, Claude: tu, Store: mapStore{}, Term: tm}).Handle(context.Background(), msg)
	if !tu.called || tm.marked != 1 || tm.released != 1 {
		t.Fatalf("called %v, marked %d, released %d", tu.called, tm.marked, tm.released)
	}
}

func takeOverWith(text string, tm *fakeTerm) (*fakeSlack, *fakeTurn) {
	sl, tu := &fakeSlack{}, &fakeTurn{result: ok("x")}
	m := msg
	m.Text = text
	(&Sessions{Slack: sl, Claude: tu, Store: mapStore{}, Term: tm, Adopt: func(string) ([]string, error) {
		return []string{"deevnet-docs on fix-x (2 uncommitted)"}, nil
	}}).Handle(context.Background(), m)
	return sl, tu
}

func TestTakeOverCarriesTheTerminalSessionOn(t *testing.T) {
	tm := &fakeTerm{held: true, session: "s-term"}
	sl, tu := takeOverWith("Take over: finish the PR", tm)
	if !tu.called || tu.in.Resume != "s-term" || !tu.in.Fork || tm.taken != msg.Thread {
		t.Fatalf("called %v with %+v, taken by %q", tu.called, tu.in, tm.taken)
	}
	if !strings.HasSuffix(tu.in.Prompt, "finish the PR") || !strings.Contains(tu.in.Prompt, "deevnet-docs on fix-x") {
		t.Fatalf("prompt = %q", tu.in.Prompt)
	}
	if !strings.Contains(sl.all(), "deevnet-docs on fix-x (2 uncommitted)") {
		t.Fatalf("thread shows %q", sl.all())
	}
}

func TestTakeOverOfABusyTerminalWantsAnyway(t *testing.T) {
	tm := &fakeTerm{held: true, session: "s-term", busy: true}
	sl, tu := takeOverWith("take over", tm)
	if tu.called || tm.taken != "" || !strings.Contains(sl.all(), "take over anyway") {
		t.Fatalf("called %v, taken by %q, thread shows %q", tu.called, tm.taken, sl.all())
	}
	if _, tu = takeOverWith("take over anyway", tm); !tu.called || tu.in.Resume != "s-term" {
		t.Fatalf("anyway: called %v with %+v", tu.called, tu.in)
	}
}

func TestTakeOverWithNoTerminalSession(t *testing.T) {
	_, tu := takeOverWith("take over", &fakeTerm{})
	if !tu.called || tu.in.Resume != "" || tu.in.Fork {
		t.Fatalf("called %v with %+v", tu.called, tu.in)
	}
}
