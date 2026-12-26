package slackagent

import (
	"context"
	"errors"
	"log"
	"strings"
	"time"

	"github.com/slack-go/slack"

	"github.com/deevnet/deevnet-slack-agent/internal/approval"
	"github.com/deevnet/deevnet-slack-agent/internal/broker"
)

// Broker is the session broker, as the agent uses it.
type Broker interface {
	Open(ctx context.Context, code, thread string) (broker.Status, error)
	Close(ctx context.Context, thread string) (broker.Status, error)
	Status(ctx context.Context) (broker.Status, error)
	Check(ctx context.Context, text []byte) (broker.Found, error)
}

// BrokerClient reaches the session broker over its socket.
type BrokerClient struct{ Socket string }

var brokerErrors = []error{broker.ErrLocked, broker.ErrBadCode, broker.ErrOtherThread, broker.ErrSealed, broker.ErrOpening, broker.ErrClosing}

func (c BrokerClient) do(ctx context.Context, r broker.Request) (broker.Status, error) {
	rep, err := broker.Ask(ctx, c.Socket, r)
	if err != nil {
		return broker.Status{}, err
	}
	if rep.Error != "" {
		for _, e := range brokerErrors {
			if rep.Error == e.Error() {
				return rep.Status, e
			}
		}
		return rep.Status, errors.New(rep.Error)
	}
	return rep.Status, nil
}

func (c BrokerClient) Open(ctx context.Context, code, thread string) (broker.Status, error) {
	return c.do(ctx, broker.Request{Op: "open", Code: code, Thread: thread})
}

func (c BrokerClient) Close(ctx context.Context, thread string) (broker.Status, error) {
	return c.do(ctx, broker.Request{Op: "close", Thread: thread})
}

func (c BrokerClient) Status(ctx context.Context) (broker.Status, error) {
	return c.do(ctx, broker.Request{Op: "status"})
}

const (
	actionWorkCode = "work-code"
	actionWorkNo   = "work-no"
	actionWorkEnd  = "work-end"
	workForm       = "work-code-form"
	codeBlock      = "code"
	openTimeout    = 10 * time.Minute
)

// workWait is an open request waiting for the operator's code.
type workWait struct {
	answer chan string
	place  *turnPlace
	ts     string
}

// Work answers Claude's work-session tools (approval.Worker). Claude is told
// only whether a session is open, and until when; the code goes from the
// operator's form to the broker and nowhere else.
func (a *Approvals) Work(ctx context.Context, r approval.Request) string {
	a.mu.Lock()
	place, ok := a.turns[r.Turn]
	a.mu.Unlock()
	if !ok {
		return "sealed: no turn in Slack is waiting for it"
	}
	if a.Broker == nil {
		return "sealed: work sessions are not set up on this agent"
	}
	a.mu.Lock()
	if a.workUsed == nil {
		a.workUsed = map[string]bool{}
	}
	a.workUsed[place.thread] = true
	a.mu.Unlock()
	st, err := a.Broker.Status(ctx)
	if err != nil {
		log.Printf("work: broker status: %v", err)
		return "sealed: the session broker could not be reached"
	}
	switch r.Kind {
	case approval.WorkStatus:
		return describe(st, place.thread)
	case approval.WorkClose:
		return a.closeFor(ctx, place)
	case approval.WorkOpen:
	default:
		return "sealed: unknown request"
	}

	switch {
	case st.Open && st.Thread == place.thread:
		return describe(st, place.thread)
	case st.Open:
		return "sealed for this thread: a work session is open in another thread"
	case st.Locked:
		a.post(ctx, place, "🔒 A work session can't be opened: the broker is locked after too many wrong codes. Reset it at the terminal (`sudo deevnet-session-broker reset`).")
		return "sealed: the broker is locked after too many wrong codes; the operator must reset it at the terminal"
	}

	id := newID()
	w := &workWait{answer: make(chan string, 1), place: place}
	a.mu.Lock()
	if a.work == nil {
		a.work = map[string]*workWait{}
	}
	a.work[id] = w
	a.mu.Unlock()
	defer func() {
		a.mu.Lock()
		delete(a.work, id)
		a.mu.Unlock()
	}()

	place.asked()
	ts, err := a.Slack.PostWork(ctx, place.channel, place.thread, id,
		"🔐 *Claude asks to open a work session:* OpenBao unsealed, the vault and the hosts reachable, for four hours.")
	if err != nil {
		log.Printf("slack: posting a work-session request: %v", err)
		return "sealed: the request could not be posted in Slack"
	}
	a.mu.Lock()
	w.ts = ts
	a.mu.Unlock()

	select {
	case text := <-w.answer:
		return text
	case <-ctx.Done():
		a.mu.Lock()
		ts := w.ts
		a.mu.Unlock()
		_ = a.Slack.Settle(context.WithoutCancel(ctx), place.channel, ts, "⌛ Withdrawn, the turn ended first: the work-session request.")
		return "sealed: the turn ended"
	}
}

func (a *Approvals) closeFor(ctx context.Context, place *turnPlace) string {
	_, err := a.Broker.Close(ctx, place.thread)
	switch {
	case errors.Is(err, broker.ErrSealed):
		return "sealed (no work session was open)"
	case errors.Is(err, broker.ErrOtherThread):
		return "not closed: the open work session belongs to another thread"
	case err != nil:
		a.post(ctx, place, "⚠ The work session didn't close cleanly: "+clip(err.Error(), 400))
		return "the work session's close failed; the thread has the details"
	}
	a.post(ctx, place, "🔒 Work session closed: OpenBao is sealed.")
	return "sealed"
}

func (a *Approvals) post(ctx context.Context, place *turnPlace, text string) {
	place.asked()
	if _, err := a.Slack.Post(ctx, place.channel, place.thread, text); err != nil {
		log.Printf("slack: posting in thread %s: %v", place.thread, err)
	}
}

func describe(st broker.Status, thread string) string {
	switch {
	case st.Open && st.Thread == thread:
		return "open until " + st.Until.Local().Format("15:04 MST")
	case st.Open:
		return "sealed for this thread: a work session is open in another thread"
	case st.Closing:
		return "closed, but OpenBao is not sealed yet: the broker is still trying"
	default:
		return "sealed"
	}
}

// interactWork handles the work-session buttons and the code form. It
// reports whether cb was one of them.
func (a *Approvals) interactWork(ctx context.Context, cb slack.InteractionCallback) bool {
	switch cb.Type {
	case slack.InteractionTypeBlockActions:
		handled := false
		for _, act := range cb.ActionCallback.BlockActions {
			switch act.ActionID {
			case actionWorkCode:
				handled = true
				if w := a.waiting4(act.Value); w == nil {
					a.stale(ctx, cb)
				} else if err := a.Slack.OpenCodeForm(ctx, cb.TriggerID, act.Value); err != nil {
					log.Printf("slack: opening the code form: %v", err)
				}
			case actionWorkNo:
				handled = true
				if w := a.take(act.Value); w == nil {
					a.stale(ctx, cb)
				} else {
					_ = a.Slack.Settle(ctx, cb.Channel.ID, w.ts, "Not now: no work session opened.")
					w.answer <- "sealed: the operator declined to open a work session"
				}
			case actionWorkEnd:
				handled = true
				if a.Broker == nil {
					continue
				}
				_, err := a.Broker.Close(ctx, act.Value)
				text := "🔒 Work session closed: OpenBao is sealed."
				switch {
				case errors.Is(err, broker.ErrSealed):
					text = "🔒 The work session had already closed."
				case err != nil:
					text = "⚠ The work session didn't close cleanly: " + clip(err.Error(), 400)
				}
				_ = a.Slack.Settle(ctx, cb.Channel.ID, cb.Message.Timestamp, text)
				if a.Threads != nil {
					if session, ok := a.Threads.Get(act.Value); ok {
						if line := a.CheckTranscript(ctx, act.Value, session); line != "" {
							_, _ = a.Slack.Post(ctx, cb.Channel.ID, act.Value, line)
						}
					}
				}
			}
		}
		return handled
	case slack.InteractionTypeViewSubmission:
		if cb.View.CallbackID != workForm {
			return false
		}
		code := ""
		if cb.View.State == nil {
			return true
		}
		if v, ok := cb.View.State.Values[codeBlock][codeBlock]; ok {
			code = strings.TrimSpace(v.Value)
		}
		a.useCode(ctx, cb.View.PrivateMetadata, code)
		return true
	}
	return false
}

// useCode passes the operator's code to the broker. The code is never logged
// or posted.
func (a *Approvals) useCode(ctx context.Context, id, code string) {
	a.mu.Lock()
	w := a.work[id]
	a.mu.Unlock()
	if w == nil {
		return
	}
	ch := w.place.channel
	_ = a.Slack.Settle(ctx, ch, w.ts, "⏳ Opening the work session…")

	octx, cancel := context.WithTimeout(context.WithoutCancel(ctx), openTimeout)
	defer cancel()
	st, err := a.Broker.Open(octx, code, w.place.thread)
	switch {
	case errors.Is(err, broker.ErrBadCode):
		_ = a.Slack.Settle(ctx, ch, w.ts, "That code was wrong, or was used already.")
		ts, perr := a.Slack.PostWork(ctx, ch, w.place.thread, id, "🔐 Enter a new code to open the work session.")
		if perr == nil {
			a.mu.Lock()
			w.ts = ts
			a.mu.Unlock()
		}
		return // still waiting
	case errors.Is(err, broker.ErrLocked):
		_ = a.Slack.Settle(ctx, ch, w.ts, "🔒 Too many wrong codes: the broker is locked until it is reset at the terminal (`sudo deevnet-session-broker reset`).")
		a.deliver(id, "sealed: the broker is locked after too many wrong codes; the operator must reset it at the terminal")
	case err != nil:
		log.Printf("work: opening: %v", err)
		_ = a.Slack.Settle(ctx, ch, w.ts, "⚠ The work session didn't open: "+clip(err.Error(), 600))
		a.deliver(id, "sealed: the work session failed to open; the thread has the details")
	default:
		until := st.Until.Local().Format("15:04 MST")
		_ = a.Slack.Settle(ctx, ch, w.ts, "🔓 Work session open until "+until+".")
		if _, err := a.Slack.PostEnd(ctx, ch, w.place.thread, w.place.thread, "End the work session when the work is done:"); err != nil {
			log.Printf("slack: posting the End button: %v", err)
		}
		a.deliver(id, "open until "+until)
	}
}

func (a *Approvals) waiting4(id string) *workWait {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.work[id]
}

// take removes a waiting request, so it is answered once.
func (a *Approvals) take(id string) *workWait {
	a.mu.Lock()
	defer a.mu.Unlock()
	w := a.work[id]
	delete(a.work, id)
	return w
}

func (a *Approvals) deliver(id, text string) {
	if w := a.take(id); w != nil {
		w.answer <- text
	}
}

// PostWork, PostEnd and OpenCodeForm make SlackAPI an Asking.

func (a SlackAPI) PostWork(ctx context.Context, channel, thread, id, text string) (string, error) {
	enter := slack.NewButtonBlockElement(actionWorkCode, id, slack.NewTextBlockObject(slack.PlainTextType, "Enter code", false, false)).WithStyle(slack.StylePrimary)
	no := slack.NewButtonBlockElement(actionWorkNo, id, slack.NewTextBlockObject(slack.PlainTextType, "Not now", false, false))
	_, ts, err := a.API.PostMessageContext(ctx, channel,
		slack.MsgOptionTS(thread),
		slack.MsgOptionText("Claude asks to open a work session", false),
		slack.MsgOptionBlocks(
			slack.NewSectionBlock(slack.NewTextBlockObject(slack.MarkdownType, text, false, true), nil, nil),
			slack.NewActionBlock("work", enter, no),
		))
	return ts, err
}

func (a SlackAPI) PostEnd(ctx context.Context, channel, thread, value, text string) (string, error) {
	end := slack.NewButtonBlockElement(actionWorkEnd, value, slack.NewTextBlockObject(slack.PlainTextType, "End session", false, false)).WithStyle(slack.StyleDanger)
	_, ts, err := a.API.PostMessageContext(ctx, channel,
		slack.MsgOptionTS(thread),
		slack.MsgOptionText(text, false),
		slack.MsgOptionBlocks(
			slack.NewSectionBlock(slack.NewTextBlockObject(slack.MarkdownType, text, false, true), nil, nil),
			slack.NewActionBlock("work-end", end),
		))
	return ts, err
}

func (a SlackAPI) OpenCodeForm(ctx context.Context, triggerID, id string) error {
	input := slack.NewInputBlock(codeBlock,
		slack.NewTextBlockObject(slack.PlainTextType, "Code from your authenticator app", false, false), nil,
		slack.NewPlainTextInputBlockElement(slack.NewTextBlockObject(slack.PlainTextType, "6 digits", false, false), codeBlock))
	_, err := a.API.OpenViewContext(ctx, triggerID, slack.ModalViewRequest{
		Type:            slack.VTModal,
		CallbackID:      workForm,
		PrivateMetadata: id,
		Title:           slack.NewTextBlockObject(slack.PlainTextType, "Open a work session", false, false),
		Submit:          slack.NewTextBlockObject(slack.PlainTextType, "Open", false, false),
		Close:           slack.NewTextBlockObject(slack.PlainTextType, "Cancel", false, false),
		Blocks:          slack.Blocks{BlockSet: []slack.Block{input}},
	})
	return err
}
