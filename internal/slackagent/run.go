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

// Interactor acts on a button press or form submission. It checks who sent
// it itself.
type Interactor interface {
	Interact(ctx context.Context, cb slack.InteractionCallback)
}

// Run connects to Slack and serves until ctx ends. Every request Slack sends
// is acknowledged at once, whatever it is, so Slack never resends it; only
// accepted messages reach h. Events are never logged whole: they can carry a
// verification token and the operator's text.
func Run(ctx context.Context, sm *socketmode.Client, a Allowed, h Handler, i Interactor) error {
	go func() {
		for {
			select {
			case <-ctx.Done():
				return
			case evt, ok := <-sm.Events:
				if !ok {
					return
				}
				dispatch(ctx, sm, a, h, i, evt)
			}
		}
	}()
	return sm.RunContext(ctx)
}

func dispatch(ctx context.Context, sm *socketmode.Client, a Allowed, h Handler, i Interactor, evt socketmode.Event) {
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
	case socketmode.EventTypeInteractive:
		cb, ok := evt.Data.(slack.InteractionCallback)
		if !ok || i == nil {
			return
		}
		go i.Interact(ctx, cb) // opening a form must not wait behind other events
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
		// A turn can run for minutes: the event loop must keep reading and
		// acknowledging, or Slack resends what it has not heard back about.
		go h.Handle(ctx, m)
	}
}

// SlackAPI adapts the Slack client to Poster. Text is escaped, so nothing
// Claude writes can become a mention, a channel ping or a disguised link.
type SlackAPI struct {
	API *slack.Client
}

func (a SlackAPI) React(ctx context.Context, channel, ts, name string) error {
	return a.API.AddReactionContext(ctx, name, slack.NewRefToMessage(channel, ts))
}

func (a SlackAPI) Post(ctx context.Context, channel, thread, text string) (string, error) {
	_, ts, err := a.API.PostMessageContext(ctx, channel, slack.MsgOptionTS(thread), slack.MsgOptionText(text, true))
	return ts, err
}

func (a SlackAPI) Update(ctx context.Context, channel, ts, text string) error {
	_, _, _, err := a.API.UpdateMessageContext(ctx, channel, ts, slack.MsgOptionText(text, true))
	return err
}
