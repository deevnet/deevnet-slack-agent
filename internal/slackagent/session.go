package slackagent

import (
	"context"
	"fmt"
	"log"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/deevnet/deevnet-slack-agent/internal/claude"
)

// Poster is what a session needs from Slack.
type Poster interface {
	React(ctx context.Context, channel, ts, name string) error
	Post(ctx context.Context, channel, thread, text string) (ts string, err error)
	Update(ctx context.Context, channel, ts, text string) error
}

// Turner runs one turn of a Claude Code session.
type Turner interface {
	Turn(ctx context.Context, t claude.TurnInput, onEvent func(claude.Event)) (*claude.Result, error)
}

// Turns is told where each turn runs, so its approval requests go to its
// thread. asked is called when a request is posted there; auto when the
// operator puts the thread in auto mode.
type Turns interface {
	Begin(turn, channel, thread string, asked, auto func())
	End(turn string)
}

// Terminal keeps the terminal first: Held reports a terminal session that is
// running and not handed over, and SlackTurn marks a Slack turn as running
// until its release is called. Latest is the terminal session `take over`
// carries on, busy if one is in the middle of a turn, and Take hands the
// terminal's sessions to a thread.
type Terminal interface {
	Held() (since time.Time, dir string, held bool)
	SlackTurn() (release func(), err error)
	Latest() (session string, busy, ok bool)
	Take(thread string) error
}

// Store remembers each thread's session and mode.
type Store interface {
	Get(thread string) (string, bool)
	Set(thread, session string) error
	Auto(thread string) bool
	SetAuto(thread string, auto bool) error
}

// Sessions is the handler that makes a thread a Claude Code session: the first
// message in a thread starts one, and each reply carries it on. One turn runs
// at a time; a message that arrives meanwhile is turned away, not queued.
type Sessions struct {
	Slack  Poster
	Claude Turner
	Store  Store
	Turns  Turns            // nil: no approvals
	Term   Terminal         // nil: no terminal lock
	Now    func() time.Time // for tests; time.Now if nil
	// Adopt hands a thread the repositories as they stand, for `take over`,
	// and names those not clean and on main.
	Adopt func(thread string) ([]string, error)
	// Check is the transcript check after a turn: the line to post, or "".
	Check func(ctx context.Context, thread, session string) string

	busy sync.Mutex
}

const (
	busyText   = "Another turn is still running. Send this again when it has finished."
	manualText = "Back to manual: Claude asks before each step your settings don't allow."
)

// takeOver is the operator's word that the work at the terminal goes on in
// this thread: `take over`, with `anyway` when the terminal is in the middle
// of a turn, and then, if they like, what to do.
var takeOver = regexp.MustCompile(`(?is)^\s*take\s?over\b(\s+anyway\b)?[\s:,.;-]*(.*)$`)

const midTurnText = "The terminal session is in the middle of a turn, or waiting there for an approval. " +
	"Post `take over anyway` to carry it on here regardless; what that turn is doing now may be repeated."

// handOver takes the terminal's work into the message's thread and returns the
// session to carry on (a copy of) and the prompt, or false if it did not.
func (s *Sessions) handOver(ctx context.Context, m Message, anyway bool, ask string) (session, prompt string, ok bool) {
	refuse := func(text string) (string, string, bool) {
		if _, err := s.Slack.Post(ctx, m.Channel, m.Thread, text); err != nil {
			log.Printf("slack: replying in thread %s: %v", m.Thread, err)
		}
		if err := s.Slack.React(ctx, m.Channel, m.TS, "no_entry"); err != nil {
			log.Printf("slack: marking message %s: %v", m.TS, err)
		}
		return "", "", false
	}
	session, busy, found := s.Term.Latest()
	if busy && !anyway {
		return refuse(midTurnText)
	}
	var repos []string
	if s.Adopt != nil {
		var err error
		if repos, err = s.Adopt(m.Thread); err != nil {
			log.Printf("guard: handing the repositories to thread %s: %v", m.Thread, err)
			return refuse("Couldn't hand the repositories over: " + clip(err.Error(), 300))
		}
	}
	if err := s.Term.Take(m.Thread); err != nil {
		log.Printf("termlock: handing the terminal to thread %s: %v", m.Thread, err)
		return refuse("Couldn't take over from the terminal: " + clip(err.Error(), 300))
	}
	state := "every repository is clean and on main"
	if len(repos) > 0 {
		state = strings.Join(repos, "; ")
	}
	said := "Carrying on the terminal's session here."
	if !found {
		session = ""
		said = "There is no terminal session to carry on, but its repositories are this thread's now."
	}
	if _, err := s.Slack.Post(ctx, m.Channel, m.Thread, said+" As they stand: "+state+"."); err != nil {
		log.Printf("slack: replying in thread %s: %v", m.Thread, err)
	}
	prompt = "[The operator has left the terminal and carries this work on from Slack, in this thread. The " +
		"repositories are handed to you as they stand: " + state + ". Steps the settings do not allow are put to " +
		"the operator here, and some, such as merging, are refused from Slack.]\n\n"
	if ask = strings.TrimSpace(ask); ask == "" {
		ask = "Say in a few lines where the work stands, then carry on with the next step already agreed. If none " +
			"is, say what you suggest and end your turn."
	}
	return session, prompt + ask, true
}

func (s *Sessions) Handle(ctx context.Context, m Message) {
	if !s.busy.TryLock() {
		if _, err := s.Slack.Post(ctx, m.Channel, m.Thread, busyText); err != nil {
			log.Printf("slack: replying busy in thread %s: %v", m.Thread, err)
		}
		return
	}
	defer s.busy.Unlock()

	if strings.EqualFold(strings.TrimSpace(m.Text), "manual") {
		mark := "white_check_mark"
		if err := s.Store.SetAuto(m.Thread, false); err != nil {
			log.Printf("sessions: thread %s back to manual: %v", m.Thread, err)
			mark = "warning"
		} else if _, err := s.Slack.Post(ctx, m.Channel, m.Thread, manualText); err != nil {
			log.Printf("slack: replying in thread %s: %v", m.Thread, err)
		}
		if err := s.Slack.React(ctx, m.Channel, m.TS, mark); err != nil {
			log.Printf("slack: marking message %s: %v", m.TS, err)
		}
		return
	}

	resume, _ := s.Store.Get(m.Thread)
	prompt, fork := m.Text, false
	if s.Term != nil {
		if w := takeOver.FindStringSubmatch(m.Text); w != nil {
			session, p, ok := s.handOver(ctx, m, w[1] != "", w[2])
			if !ok {
				return
			}
			prompt = p
			if session != "" {
				resume, fork = session, true
			}
		}
		if since, dir, held := s.Term.Held(); held {
			text := fmt.Sprintf("A Claude session is open in a terminal on the Builder (since %s, in %s). "+
				"The terminal comes first: send this again once it has ended, or post `take over` to carry that "+
				"session on here.", since.Format("15:04"), dir) // Post escapes
			if _, err := s.Slack.Post(ctx, m.Channel, m.Thread, text); err != nil {
				log.Printf("slack: replying in thread %s: %v", m.Thread, err)
			}
			if err := s.Slack.React(ctx, m.Channel, m.TS, "no_entry"); err != nil {
				log.Printf("slack: marking message %s: %v", m.TS, err)
			}
			return
		}
		release, err := s.Term.SlackTurn()
		if err != nil {
			log.Printf("termlock: marking the Slack turn: %v", err)
		}
		defer release()
	}

	auto := s.Store.Auto(m.Thread)
	marks := []string{"eyes"}
	if auto {
		marks = append(marks, "robot_face") // this turn runs in auto mode
	}
	for _, r := range marks {
		if err := s.Slack.React(ctx, m.Channel, m.TS, r); err != nil {
			log.Printf("slack: marking message %s: %v", m.TS, err)
		}
	}
	out := &stream{slack: s.Slack, ctx: ctx, channel: m.Channel, thread: m.Thread, now: s.Now}
	turn := newID()
	if s.Turns != nil {
		s.Turns.Begin(turn, m.Channel, m.Thread, func() { out.asked.Store(true) }, func() {
			if err := s.Store.SetAuto(m.Thread, true); err != nil {
				log.Printf("sessions: thread %s to auto mode: %v", m.Thread, err)
			}
		})
		defer s.Turns.End(turn)
	}

	res, err := s.Claude.Turn(ctx, claude.TurnInput{Prompt: prompt, Resume: resume, Fork: fork, ID: turn, Auto: auto, Thread: m.Thread}, func(ev claude.Event) {
		switch ev.Kind {
		case claude.KindInit:
			// Recorded at once, so the thread can be carried on even if
			// this turn never finishes.
			if err := s.Store.Set(m.Thread, ev.SessionID); err != nil {
				log.Printf("sessions: recording thread %s: %v", m.Thread, err)
			}
		case claude.KindText:
			out.add(strings.TrimSpace(ev.Text) + "\n\n")
		case claude.KindTool:
			out.add("› " + ev.Text + "\n")
		}
	})

	mark := "white_check_mark"
	switch {
	case err != nil:
		mark = "warning"
		out.add("\n⚠ Couldn't run Claude: " + clip(err.Error(), 500) + "\n")
	case res.IsError:
		mark = "warning"
		out.add(fmt.Sprintf("\n⚠ The turn ended with an error (%s).\n", res.Subtype))
	}
	if err == nil && len(res.Denials) > 0 {
		out.add("\nNot done in this turn:\n")
		for _, d := range res.Denials {
			out.add("• " + d + "\n")
		}
	}
	if err == nil && res.SessionID != "" {
		if err := s.Store.Set(m.Thread, res.SessionID); err != nil {
			log.Printf("sessions: recording thread %s: %v", m.Thread, err)
		}
	}
	if s.Check != nil && err == nil && res.SessionID != "" {
		if line := s.Check(ctx, m.Thread, res.SessionID); line != "" {
			out.add("\n" + line + "\n")
		}
	}
	out.flush()
	if err := s.Slack.React(ctx, m.Channel, m.TS, mark); err != nil {
		log.Printf("slack: marking message %s: %v", m.TS, err)
	}
}

// stream shows a turn's output in the thread as it arrives: one message,
// edited as it grows, and a new one when it would grow too long.
type stream struct {
	slack   Poster
	ctx     context.Context
	channel string
	thread  string
	now     func() time.Time

	ts      string // the message being written, once posted
	text    string // what that message should say
	shown   string // what it says now
	flushed time.Time

	// asked is set when a question is posted in the thread: what comes after
	// it goes in a new message below it, not into one above.
	asked atomic.Bool
}

func (st *stream) breakIfAsked() {
	if st.asked.Swap(false) {
		st.flush()
		st.ts, st.text, st.shown = "", "", ""
	}
}

const (
	messageMax = 3500                    // well under Slack's limit, and readable on a phone
	flushEvery = 1500 * time.Millisecond // how often a growing message is edited
)

func (st *stream) clock() time.Time {
	if st.now != nil {
		return st.now()
	}
	return time.Now()
}

func (st *stream) add(s string) {
	st.breakIfAsked()
	if st.text != "" && len(st.text)+len(s) > messageMax {
		st.flush()
		st.ts, st.text, st.shown = "", "", ""
	}
	st.text += s
	if len(st.text) > messageMax { // one piece longer than a message
		for len(st.text) > messageMax {
			cut := messageMax
			if i := strings.LastIndex(st.text[:messageMax], "\n"); i > messageMax/2 {
				cut = i + 1
			}
			rest := st.text[cut:]
			st.text = st.text[:cut]
			st.flush()
			st.ts, st.text, st.shown = "", rest, ""
		}
	}
	if st.clock().Sub(st.flushed) >= flushEvery {
		st.flush()
	}
}

func (st *stream) flush() {
	text := strings.TrimSpace(st.text)
	if text == "" || text == st.shown {
		return
	}
	st.flushed = st.clock()
	if st.ts == "" {
		ts, err := st.slack.Post(st.ctx, st.channel, st.thread, text)
		if err != nil {
			log.Printf("slack: posting in thread %s: %v", st.thread, err)
			return
		}
		st.ts = ts
	} else if err := st.slack.Update(st.ctx, st.channel, st.ts, text); err != nil {
		log.Printf("slack: updating %s: %v", st.ts, err)
		return
	}
	st.shown = text
}

func clip(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}
