package slackagent

import (
	"context"
	"fmt"
	"log"
	"strings"
	"sync"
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
	Turn(ctx context.Context, prompt, resume string, onEvent func(claude.Event)) (*claude.Result, error)
}

// Store remembers each thread's session.
type Store interface {
	Get(thread string) (string, bool)
	Set(thread, session string) error
}

// Sessions is the handler that makes a thread a Claude Code session: the first
// message in a thread starts one, and each reply carries it on. One turn runs
// at a time; a message that arrives meanwhile is turned away, not queued.
type Sessions struct {
	Slack  Poster
	Claude Turner
	Store  Store
	Now    func() time.Time // for tests; time.Now if nil

	busy sync.Mutex
}

const busyText = "Another turn is still running. Send this again when it has finished."

func (s *Sessions) Handle(ctx context.Context, m Message) {
	if !s.busy.TryLock() {
		if _, err := s.Slack.Post(ctx, m.Channel, m.Thread, busyText); err != nil {
			log.Printf("slack: replying busy in thread %s: %v", m.Thread, err)
		}
		return
	}
	defer s.busy.Unlock()

	if err := s.Slack.React(ctx, m.Channel, m.TS, "eyes"); err != nil {
		log.Printf("slack: marking message %s: %v", m.TS, err)
	}
	resume, _ := s.Store.Get(m.Thread)
	out := &stream{slack: s.Slack, ctx: ctx, channel: m.Channel, thread: m.Thread, now: s.Now}

	res, err := s.Claude.Turn(ctx, m.Text, resume, func(ev claude.Event) {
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
		out.add("\nRefused, because approvals aren't built yet:\n")
		for _, d := range res.Denials {
			out.add("• " + d + "\n")
		}
	}
	if err == nil && res.SessionID != "" {
		if err := s.Store.Set(m.Thread, res.SessionID); err != nil {
			log.Printf("sessions: recording thread %s: %v", m.Thread, err)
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
