package slackagent

import (
	"testing"

	"github.com/slack-go/slack/slackevents"
)

var allowed = Allowed{Channel: "C0TESTCHAN", Operator: "U0OPERATOR"}

func plain() *slackevents.MessageEvent {
	return &slackevents.MessageEvent{
		Type: "message", Channel: "C0TESTCHAN", ChannelType: "group",
		User: "U0OPERATOR", Text: "what needs patching?", TimeStamp: "1766500000.000100",
	}
}

func TestAcceptsTheOperatorsNewMessage(t *testing.T) {
	m, ok := Accept(plain(), allowed)
	if !ok {
		t.Fatal("rejected the operator's plain message")
	}
	if m.Thread != m.TS {
		t.Fatalf("a new message should start its own thread: Thread=%q TS=%q", m.Thread, m.TS)
	}
}

func TestAThreadReplyKeepsItsThread(t *testing.T) {
	ev := plain()
	ev.ThreadTimeStamp = "1766400000.000100"
	m, ok := Accept(ev, allowed)
	if !ok || m.Thread != "1766400000.000100" {
		t.Fatalf("Accept = %+v, %v; want the parent's thread", m, ok)
	}
}

func TestRejects(t *testing.T) {
	cases := map[string]func(*slackevents.MessageEvent){
		"another user":     func(e *slackevents.MessageEvent) { e.User = "U0SOMEONE" },
		"another channel":  func(e *slackevents.MessageEvent) { e.Channel = "C0ELSEWHERE" },
		"a public channel": func(e *slackevents.MessageEvent) { e.ChannelType = "channel" },
		"a direct message": func(e *slackevents.MessageEvent) { e.ChannelType = "im" },
		"a bot's post":     func(e *slackevents.MessageEvent) { e.BotID = "B0AGENT" },
		"an edit":          func(e *slackevents.MessageEvent) { e.SubType = "message_changed" },
		"a deletion":       func(e *slackevents.MessageEvent) { e.SubType = "message_deleted" },
		"a join":           func(e *slackevents.MessageEvent) { e.SubType = "channel_join" },
		"no text":          func(e *slackevents.MessageEvent) { e.Text = "" },
	}
	for name, change := range cases {
		t.Run(name, func(t *testing.T) {
			ev := plain()
			change(ev)
			if _, ok := Accept(ev, allowed); ok {
				t.Fatal("accepted")
			}
		})
	}
}

func TestRejectsWhenUnconfigured(t *testing.T) {
	if _, ok := Accept(plain(), Allowed{}); ok {
		t.Fatal("accepted with no channel or operator configured")
	}
	if _, ok := Accept(nil, allowed); ok {
		t.Fatal("accepted a nil event")
	}
}
