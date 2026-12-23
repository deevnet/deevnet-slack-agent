// Package slackagent connects to Slack over Socket Mode and hands the
// operator's messages in the agent's channel to a handler. Everything else is
// ignored without a reply.
package slackagent

import "github.com/slack-go/slack/slackevents"

// Allowed is who and where the agent answers: one Slack user in one private
// channel.
type Allowed struct {
	Channel  string // the private channel's ID, such as C0123456789
	Operator string // the operator's Slack user ID, such as U0123456789
}

// Message is a message the agent accepted.
type Message struct {
	Channel string
	TS      string // the message's own timestamp
	Thread  string // the thread it belongs to: its parent's timestamp, or TS for a new thread
	Text    string
}

// Accept decides whether a message event is one the agent acts on. Only a
// plain, new message, written by the operator in the agent's channel, is.
// Edits, deletions, joins, bot posts (the agent's own included) and anything
// with a subtype are not.
func Accept(ev *slackevents.MessageEvent, a Allowed) (Message, bool) {
	switch {
	case ev == nil, a.Channel == "", a.Operator == "":
		return Message{}, false
	case ev.Channel != a.Channel:
		return Message{}, false
	case ev.User != a.Operator:
		return Message{}, false
	case ev.BotID != "", ev.SubType != "":
		return Message{}, false
	case ev.ChannelType != "" && ev.ChannelType != "group":
		// "group" is a private channel; never a public channel or a DM.
		return Message{}, false
	case ev.Text == "", ev.TimeStamp == "":
		return Message{}, false
	}
	thread := ev.ThreadTimeStamp
	if thread == "" {
		thread = ev.TimeStamp
	}
	return Message{Channel: ev.Channel, TS: ev.TimeStamp, Thread: thread, Text: ev.Text}, true
}
