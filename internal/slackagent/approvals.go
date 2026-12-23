package slackagent

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"log"
	"strings"
	"sync"

	"github.com/slack-go/slack"

	"github.com/deevnet/deevnet-slack-agent/internal/approval"
	"github.com/deevnet/deevnet-slack-agent/internal/claude"
)

// Asking is what approvals need from Slack.
type Asking interface {
	Post(ctx context.Context, channel, thread, text string) (ts string, err error)
	// PostAsk posts a question with Approve and Deny buttons carrying id.
	PostAsk(ctx context.Context, channel, thread, id, text string) (ts string, err error)
	// Settle replaces a question with its outcome, buttons gone.
	Settle(ctx context.Context, channel, ts, text string) error
	// OpenDenyForm opens the form that takes an optional reason for a deny.
	OpenDenyForm(ctx context.Context, triggerID, id string) error
	// PostWork asks for a work session, with Enter code and Not now buttons.
	PostWork(ctx context.Context, channel, thread, id, text string) (ts string, err error)
	// PostEnd posts the End session button for a thread's open session.
	PostEnd(ctx context.Context, channel, thread, value, text string) (ts string, err error)
	// OpenCodeForm opens the form that takes an authenticator code.
	OpenCodeForm(ctx context.Context, triggerID, id string) error
}

// Approvals puts each step Claude needs permission for to the operator, in
// the thread of the turn that asks, and waits until it is answered. Only the
// operator's answer counts. It implements approval.Asker for the socket and
// Interactor for Slack's button presses and form submissions.
type Approvals struct {
	Slack    Asking
	Operator string
	Channel  string
	Broker   Broker // nil: work sessions are not set up
	// Threads gives a thread's session, for the transcript check after End.
	Threads interface {
		Get(thread string) (string, bool)
	}
	ClaudeDir string // where transcripts are; ClaudeDir() if empty

	mu      sync.Mutex
	turns   map[string]*turnPlace
	waiting map[string]chan approval.Decision
	work    map[string]*workWait
	// workUsed are the threads whose turns used the session tools, checked
	// until a check finds them clean with no session open.
	workUsed map[string]bool
}

type turnPlace struct {
	channel, thread string
	asked           func() // tells the turn's output to start a new message
	auto            func() // puts the turn's thread in auto mode
	denied          bool   // the operator denied a step: nothing more is asked
}

// Begin tells Approvals where a turn is, so its requests go to its thread.
func (a *Approvals) Begin(turn, channel, thread string, asked, auto func()) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.turns == nil {
		a.turns = map[string]*turnPlace{}
	}
	a.turns[turn] = &turnPlace{channel: channel, thread: thread, asked: asked, auto: auto}
}

// End forgets a turn; a request that arrives for it afterwards is denied.
func (a *Approvals) End(turn string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	delete(a.turns, turn)
}

const (
	actionApprove = "approve"
	actionAuto    = "approve-auto"
	actionDeny    = "deny"
	denyForm      = "deny-form"
	reasonBlock   = "reason"
	reasonMax     = 500
	detailMax     = 2500
)

// Ask puts r to the operator and waits for the answer, or for ctx to end
// (the turn is over). A refused step is never put to the operator.
func (a *Approvals) Ask(ctx context.Context, r approval.Request) approval.Decision {
	a.mu.Lock()
	place, ok := a.turns[r.Turn]
	denied := ok && place.denied
	a.mu.Unlock()
	if !ok {
		log.Printf("approval: a request for turn %q, which is not running", r.Turn)
		return approval.Unavailable("no turn in Slack is waiting for it")
	}
	if denied {
		return approval.AfterDeny()
	}
	summary := esc(claude.Summarize(r.Tool, r.Input))

	if why, refused := approval.Refuse(r.Tool, r.Input); refused {
		place.asked()
		if _, err := a.Slack.Post(ctx, place.channel, place.thread,
			"⛔ Refused: "+summary+". "+capital(why)+" is never allowed from Slack."); err != nil {
			log.Printf("slack: posting a refusal in thread %s: %v", place.thread, err)
		}
		return approval.RefusedMessage(why)
	}

	id := newID()
	answer := make(chan approval.Decision, 1)
	a.mu.Lock()
	if a.waiting == nil {
		a.waiting = map[string]chan approval.Decision{}
	}
	a.waiting[id] = answer
	a.mu.Unlock()
	defer func() {
		a.mu.Lock()
		delete(a.waiting, id)
		a.mu.Unlock()
	}()

	place.asked()
	ts, err := a.Slack.PostAsk(ctx, place.channel, place.thread, id, askText(r))
	if err != nil {
		log.Printf("slack: posting a request in thread %s: %v", place.thread, err)
		return approval.Unavailable("the question could not be posted in Slack")
	}
	log.Printf("approval: %s asked in thread %s", id, place.thread)

	select {
	case d := <-answer:
		outcome := "✅ Approved: " + summary
		if len(d.UpdatedPermissions) > 0 {
			place.auto()
			outcome = "✅ Approved: " + summary + "\n🤖 Auto mode for the rest of this thread: Claude asks only " +
				"about what its classifier flags. Post `manual` to go back."
		}
		if d.Behavior != "allow" {
			outcome = "🛑 Denied: " + summary // the reason, if any, stays out of the channel
			a.mu.Lock()
			place.denied = true
			a.mu.Unlock()
		}
		if err := a.Slack.Settle(context.WithoutCancel(ctx), place.channel, ts, outcome); err != nil {
			log.Printf("slack: settling %s: %v", id, err)
		}
		log.Printf("approval: %s answered %s", id, d.Behavior)
		return d
	case <-ctx.Done():
		if err := a.Slack.Settle(context.WithoutCancel(ctx), place.channel, ts, "⌛ Withdrawn, the turn ended first: "+summary); err != nil {
			log.Printf("slack: withdrawing %s: %v", id, err)
		}
		return approval.Unavailable("the turn ended")
	}
}

// Interact takes the operator's button presses and form submissions. Anyone
// else's are ignored.
func (a *Approvals) Interact(ctx context.Context, cb slack.InteractionCallback) {
	if cb.User.ID != a.Operator {
		log.Printf("approval: ignoring an answer from a user who is not the operator")
		return
	}
	switch cb.Type {
	case slack.InteractionTypeBlockActions:
		if cb.Channel.ID != a.Channel {
			return
		}
		if a.interactWork(ctx, cb) {
			return
		}
		for _, act := range cb.ActionCallback.BlockActions {
			switch act.ActionID {
			case actionApprove:
				if !a.answer(act.Value, approval.Allow()) {
					a.stale(ctx, cb)
				}
			case actionAuto:
				if !a.answer(act.Value, approval.AllowThenAuto()) {
					a.stale(ctx, cb)
				}
			case actionDeny:
				if !a.isWaiting(act.Value) {
					a.stale(ctx, cb)
					continue
				}
				if err := a.Slack.OpenDenyForm(ctx, cb.TriggerID, act.Value); err != nil {
					// The form is only for the reason: deny without one.
					log.Printf("slack: opening the deny form: %v", err)
					a.answer(act.Value, approval.DeniedByOperator(""))
				}
			}
		}
	case slack.InteractionTypeViewSubmission:
		if a.interactWork(ctx, cb) {
			return
		}
		if cb.View.CallbackID != denyForm {
			return
		}
		reason := ""
		if v, ok := cb.View.State.Values[reasonBlock][reasonBlock]; ok {
			reason = clip(strings.TrimSpace(v.Value), reasonMax)
		}
		a.answer(cb.View.PrivateMetadata, approval.DeniedByOperator(reason))
	}
}

func (a *Approvals) answer(id string, d approval.Decision) bool {
	a.mu.Lock()
	ch, ok := a.waiting[id]
	delete(a.waiting, id) // a second press finds nothing
	a.mu.Unlock()
	if ok {
		ch <- d
	}
	return ok
}

func (a *Approvals) isWaiting(id string) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	_, ok := a.waiting[id]
	return ok
}

// stale settles a question nothing is waiting on any more, such as one left
// from before the agent restarted.
func (a *Approvals) stale(ctx context.Context, cb slack.InteractionCallback) {
	if cb.Message.Timestamp == "" {
		return
	}
	if err := a.Slack.Settle(ctx, cb.Channel.ID, cb.Message.Timestamp, "⌛ No longer waiting: the turn that asked has ended."); err != nil {
		log.Printf("slack: settling a stale request: %v", err)
	}
}

// askText says what Claude wants to do, in full enough to judge it.
func askText(r approval.Request) string {
	var in map[string]any
	_ = json.Unmarshal(r.Input, &in)
	detail := ""
	switch {
	case r.Tool == "Bash":
		detail, _ = in["command"].(string)
	case in["file_path"] != nil:
		detail, _ = in["file_path"].(string)
	default:
		b, _ := json.MarshalIndent(in, "", "  ")
		detail = string(b)
	}
	head := "*Claude wants to use " + esc(r.Tool) + "*"
	if d, ok := in["description"].(string); ok && d != "" {
		head += ": " + esc(clip(d, 200))
	}
	return head + "\n```" + strings.ReplaceAll(esc(clip(detail, detailMax)), "```", "` ` `") + "```"
}

// esc makes text safe for Slack's markup: no mentions, pings or links.
func esc(s string) string {
	return strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;").Replace(s)
}

func capital(s string) string {
	if s == "" {
		return s
	}
	return strings.ToUpper(s[:1]) + s[1:]
}

func newID() string {
	b := make([]byte, 8)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// PostAsk, Settle and OpenDenyForm make SlackAPI an Asking.

func (a SlackAPI) PostAsk(ctx context.Context, channel, thread, id, text string) (string, error) {
	approve := slack.NewButtonBlockElement(actionApprove, id, slack.NewTextBlockObject(slack.PlainTextType, "Approve", false, false)).WithStyle(slack.StylePrimary)
	auto := slack.NewButtonBlockElement(actionAuto, id, slack.NewTextBlockObject(slack.PlainTextType, "Approve, then auto", false, false))
	deny := slack.NewButtonBlockElement(actionDeny, id, slack.NewTextBlockObject(slack.PlainTextType, "Deny", false, false)).WithStyle(slack.StyleDanger)
	_, ts, err := a.API.PostMessageContext(ctx, channel,
		slack.MsgOptionTS(thread),
		slack.MsgOptionText("Claude is asking to run a step", false),
		slack.MsgOptionBlocks(
			slack.NewSectionBlock(slack.NewTextBlockObject(slack.MarkdownType, text, false, true), nil, nil),
			slack.NewActionBlock("ask", approve, auto, deny),
		))
	return ts, err
}

func (a SlackAPI) Settle(ctx context.Context, channel, ts, text string) error {
	_, _, _, err := a.API.UpdateMessageContext(ctx, channel, ts,
		slack.MsgOptionText(text, false),
		slack.MsgOptionBlocks(slack.NewSectionBlock(slack.NewTextBlockObject(slack.MarkdownType, text, false, true), nil, nil)))
	return err
}

func (a SlackAPI) OpenDenyForm(ctx context.Context, triggerID, id string) error {
	input := slack.NewInputBlock(reasonBlock,
		slack.NewTextBlockObject(slack.PlainTextType, "Reason (optional, Claude sees it)", false, false), nil,
		slack.NewPlainTextInputBlockElement(slack.NewTextBlockObject(slack.PlainTextType, "Why not, or what to do instead", false, false), reasonBlock))
	input.Optional = true
	_, err := a.API.OpenViewContext(ctx, triggerID, slack.ModalViewRequest{
		Type:            slack.VTModal,
		CallbackID:      denyForm,
		PrivateMetadata: id,
		Title:           slack.NewTextBlockObject(slack.PlainTextType, "Deny this step", false, false),
		Submit:          slack.NewTextBlockObject(slack.PlainTextType, "Deny", false, false),
		Close:           slack.NewTextBlockObject(slack.PlainTextType, "Cancel", false, false),
		Blocks:          slack.Blocks{BlockSet: []slack.Block{input}},
	})
	return err
}
