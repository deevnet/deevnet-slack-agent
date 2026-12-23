package slackagent

import (
	"context"
	"log"

	"github.com/slack-go/slack"
	"github.com/slack-go/slack/slackevents"
	"github.com/slack-go/slack/socketmode"
)

// Handler acts on a message the agent accepted.
type Handler interface {
	Handle(ctx context.Context, m Message)
}

// Run connects to Slack and serves until ctx ends. Every request Slack sends
// is acknowledged at once, whatever it is, so Slack never resends it; only
// accepted messages reach h. Events are never logged whole: they can carry a
// verification token and the operator's text.
func Run(ctx context.Context, sm *socketmode.Client, a Allowed, h Handler) error {
	go func() {
		for {
			select {
			case <-ctx.Done():
				return
			case evt, ok := <-sm.Events:
				if !ok {
					return
				}
				dispatch(ctx, sm, a, h, evt)
			}
		}
	}()
	return sm.RunContext(ctx)
}

func dispatch(ctx context.Context, sm *socketmode.Client, a Allowed, h Handler, evt socketmode.Event) {
	if evt.Request != nil {
		if err := sm.Ack(*evt.Request); err != nil {
			log.Printf("slack: acknowledging a %s request: %v", evt.Type, err)
		}
	}
	switch evt.Type {
	case socketmode.EventTypeConnecting:
		log.Print("slack: connecting")
	case socketmode.EventTypeConnected:
		log.Print("slack: connected")
	case socketmode.EventTypeConnectionError:
		log.Print("slack: connection failed; retrying")
	case socketmode.EventTypeInvalidAuth:
		log.Print("slack: a token was refused; check the token files")
	case socketmode.EventTypeEventsAPI:
		outer, ok := evt.Data.(slackevents.EventsAPIEvent)
		if !ok || outer.Type != slackevents.CallbackEvent {
			return
		}
		ev, ok := outer.InnerEvent.Data.(*slackevents.MessageEvent)
		if !ok {
			return
		}
		m, ok := Accept(ev, a)
		if !ok {
			return
		}
		log.Printf("slack: message %s in thread %s", m.TS, m.Thread)
		h.Handle(ctx, m)
	}
}

// Placeholder is the handler until sessions are built: it marks the message
// as seen and says, in its thread, that Claude is not connected yet. It is
// enough to prove the path from Slack to the build server and back.
type Placeholder struct {
	API *slack.Client
}

func (p Placeholder) Handle(ctx context.Context, m Message) {
	if err := p.API.AddReactionContext(ctx, "eyes", slack.NewRefToMessage(m.Channel, m.TS)); err != nil {
		log.Printf("slack: marking message %s: %v", m.TS, err)
	}
	_, _, err := p.API.PostMessageContext(ctx, m.Channel,
		slack.MsgOptionTS(m.Thread),
		slack.MsgOptionText("Received. Claude isn't connected yet: this is the Slack path only.", false))
	if err != nil {
		log.Printf("slack: replying in thread %s: %v", m.Thread, err)
	}
}
