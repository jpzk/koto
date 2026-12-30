package shell

import (
	"context"
	"errors"
	"time"

	"github.com/egoist/mygo/ui"

	"koto/clients/mygo/backend"
	"koto/clients/mygo/telemetry"
)

// measure is what the app tells the Collector (telemetry.go of the package
// telemetry): kinds and times, never a text. Without a Collector it is idle.
type measure struct {
	to *telemetry.Collector

	// The frame: when View began, and when its last element was painted. It is
	// counted in the next one. end is made once, so a frame allocates nothing.
	at, painted time.Time
	doing       telemetry.Doing
	messages    int
	phone       bool
	end         func(*ui.Painter, ui.Rect)

	draft   string // as of the last frame
	typed   time.Time
	scrollY [4]float32 // where the scroll containers were
	delta   time.Time  // the last text that streamed in

	began  time.Time // of the start, until the client is usable
	opened *chat     // the session being opened, until its first message
	openAt time.Time
	openAs telemetry.What
	sent   []sentAt // messages on their way
	lostAt time.Time
}

type sentAt struct {
	ch *chat
	at time.Time
}

const (
	// waitMax: what takes longer was left alone, or a computer slept.
	waitMax = 5 * time.Minute
	// busyFor is how long after a key, a drag or a piece of an answer a frame
	// still counts as one of those.
	busyFor = 300 * time.Millisecond
	sentMax = 8
	// openMax: a session without an answer by then no longer counts as opening.
	openMax = 10 * time.Second
)

// SetTelemetry has the app count for t; began is when the client started. Call
// it before Start.
func (a *App) SetTelemetry(t *telemetry.Collector, began time.Time) {
	a.tel = measure{to: t, began: began}
	a.tel.end = func(*ui.Painter, ui.Rect) { a.tel.painted = time.Now() }
}

// frameBegin counts the frame before this one and starts the clock.
func (m *measure) frameBegin() {
	if m.to == nil {
		return
	}
	if !m.at.IsZero() && m.painted.After(m.at) {
		m.to.Frame(m.doing, m.messages, m.phone, m.at, m.painted.Sub(m.at))
	}
	m.at, m.painted = time.Now(), time.Time{}
}

// frameEnd is after everything else of the frame: the box is the last thing
// painted, so the time has the layout and the drawing in it.
func (a *App) frameEnd(c *ui.Context) {
	m := &a.tel
	if !m.to.Counting() {
		m.at = time.Time{}
		return
	}
	m.doing, m.phone, m.messages = a.doing(m.at), a.mobile, 0
	if ch := a.current(); ch != nil {
		m.messages = len(ch.items)
	}
	ui.Box(c.Key("frame/end")).Absolute().Left(0).Top(0).Width(1).Height(1).Draw(m.end)
}

// doing is what the user or the agent makes the client draw for.
func (a *App) doing(now time.Time) telemetry.Doing {
	m := &a.tel
	if a.draft != m.draft {
		m.draft, m.typed = a.draft, now
	}
	scrolls := false
	for i, d := range [...]*dragScroll{&a.chatScroll, &a.deskChat, &a.treeScroll, &a.inboxScroll} {
		// A log at its end moves with an answer.
		if d.moving() || d.st.Y != m.scrollY[i] && !d.pinned {
			scrolls = true
		}
		m.scrollY[i] = d.st.Y
	}
	switch {
	case m.opened != nil && now.Sub(m.openAt) < openMax:
		return telemetry.Opening
	case scrolls:
		return telemetry.Scrolling
	case now.Sub(m.typed) < busyFor:
		return telemetry.Typing
	case now.Sub(m.delta) < busyFor:
		return telemetry.Streaming
	}
	return telemetry.Idle
}

func (m *measure) took(w telemetry.What, since time.Time) {
	if d := time.Since(since); d < waitMax {
		m.to.Took(w, d)
	}
}

// opening is a session about to show; seen if it was shown before.
func (m *measure) opening(ch *chat, seen bool) {
	if m.to == nil {
		return
	}
	if m.opened != nil && m.opened != ch { // left before it had a message: no end of the start
		m.began = time.Time{}
	}
	m.opened, m.openAt, m.openAs = ch, time.Now(), telemetry.SessionOpen
	if seen {
		m.openAs = telemetry.SessionSwitch
	}
}

// event looks at an event of the backend for ch; dup is a message that was there.
func (m *measure) event(ch *chat, ev *backend.Event, dup bool) {
	if m.to == nil {
		return
	}
	switch ev.T {
	case backend.EvDelta:
		m.delta = time.Now()
	case backend.EvMsg, backend.EvTool: // the others come for an empty session too
	case backend.EvErr:
		m.to.Event(telemetry.DaemonError)
		return
	default:
		return
	}
	if m.opened == ch {
		m.took(m.openAs, m.openAt)
		m.opened = nil
		m.usable()
	}
	if ev.T == backend.EvMsg && ev.Role == backend.RoleUser && !dup {
		for i, s := range m.sent {
			if s.ch == ch {
				m.took(telemetry.Send, s.at)
				m.sent = append(m.sent[:i], m.sent[i+1:]...)
				break
			}
		}
	}
}

// usable ends the start: the list is there, and the messages of the session
// that opened with it.
func (m *measure) usable() {
	if m.to != nil && !m.began.IsZero() {
		m.took(telemetry.Start, m.began)
		m.began = time.Time{}
	}
}

// sending is a message on its way that will show at once: not one that waits
// for a turn.
func (m *measure) sending(ch *chat) {
	if m.to == nil || ch == nil {
		return
	}
	for _, s := range m.sent {
		if s.ch == ch && time.Since(s.at) < waitMax {
			return // the next to show is that one, so this one is not measured
		}
	}
	m.notSent(ch)       // one that never showed
	if m.opened == ch { // it is empty: that was the user typing, not the client loading
		m.opened, m.began = nil, time.Time{}
	}
	if len(m.sent) < sentMax {
		m.sent = append(m.sent, sentAt{ch, time.Now()})
	}
}

func (m *measure) notSent(ch *chat) {
	for i, s := range m.sent {
		if s.ch == ch {
			m.sent = append(m.sent[:i], m.sent[i+1:]...)
			return
		}
	}
}

// fail counts an error of kind e, unless the client itself gave up.
func (m *measure) fail(e telemetry.Event, err error) {
	if err != nil && !errors.Is(err, context.Canceled) {
		m.to.Event(e)
	}
}

// link looks at the state of the connection.
func (m *measure) link(s string) {
	switch {
	case m.to == nil:
	case s == linkLost:
		if m.lostAt.IsZero() {
			m.lostAt = time.Now()
			m.to.Event(telemetry.LinkLost)
		}
	case s == linkUp:
		if !m.lostAt.IsZero() {
			m.took(telemetry.Reconnect, m.lostAt)
			m.lostAt = time.Time{}
		}
	}
}
