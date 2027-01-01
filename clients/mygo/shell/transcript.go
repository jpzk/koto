package shell

import (
	"context"
	"time"

	"github.com/egoist/mygo/ui"

	"koto/clients/mygo/backend"
)

// slowHistory is how long a session may open without a word about it: most
// come sooner, and a word that flashes up is worse than none.
const slowHistory = 400 * time.Millisecond

// loading reports whether ch has nothing to show yet because its transcript
// is on its way.
func (ch *chat) loading() bool { return !ch.loaded && len(ch.items) == 0 }

// awaitHistory has the log of ch say that it loads, if that takes long.
func (a *App) awaitHistory(ctx context.Context, ch *chat) {
	if !ch.loading() {
		return
	}
	ch.slow = false
	time.AfterFunc(slowHistory, func() {
		if ctx.Err() == nil {
			a.post(func() { ch.slow = true })
		}
	})
}

// setHistory puts the transcript into ch in one step, as koto-tui shows a
// page only when it is whole. It is what the daemon has: entries older than it
// stay, the others are replaced. An entry that did not change is not touched,
// so nothing moves when a session is shown again or the connection comes back.
func (a *App) setHistory(ch *chat, ev backend.Event) {
	if ev.Before > 0 {
		a.setOlder(ch, ev)
		return
	}
	ch.loaded = true
	if ev.Msg != "" {
		ch.histErr, a.errText = ev.Msg, ev.Msg
		return
	}
	if ch.histErr != "" && a.errText == ch.histErr {
		a.errText = ""
	}
	ch.histErr = ""
	n := ch.olderThan(ev)
	ch.older.asked, ch.older.settle = false, 0
	if n == 0 {
		ch.older.next = ev.Older
	}
	if len(ev.Events) == 0 {
		return
	}
	items := append(make([]*item, 0, n+len(ev.Events)), ch.items[:n]...)
	byID := make(map[string]*item, cap(items))
	for _, it := range items {
		byID[it.ID] = it
	}
	for _, e := range ev.Events {
		it, dup := ch.byID[e.ID]
		a.tel.event(ch, &e, dup)
		fresh := !dup
		switch {
		case fresh:
			it = &item{Event: e}
		case !sameEntry(&it.Event, &e):
			if e.T == backend.EvTool && e.Out == "" {
				e.Out = it.Out
			}
			it.Event, it.looked = e, 0
			fresh = true
		}
		items = append(items, it)
		byID[e.ID] = it
		if fresh {
			a.echoImage(ch, it)
		}
		if !dup {
			a.voiceEcho(ch, it)
		}
	}
	ch.items, ch.byID, ch.rowsOK = items, byID, false
	ch.streamID = ""
	if last := items[len(items)-1]; ch.turn == backend.TurnRunning && last.T == backend.EvMsg && last.Role == backend.RoleAssistant {
		ch.streamID = last.ID
	}
}

// olderThan is how many of the first entries of ch came before the transcript
// ev and go on into it. Without an entry in both there may be a gap between
// them, and then none stays: scrolling up gets them again.
func (ch *chat) olderThan(ev backend.Event) int {
	if len(ev.Events) == 0 {
		return len(ch.items)
	}
	ids := make(map[string]bool, len(ev.Events))
	for i := range ev.Events {
		ids[ev.Events[i].ID] = true
	}
	for i, it := range ch.items {
		if ids[it.ID] {
			return i
		}
	}
	if ev.Older > 0 {
		return 0
	}
	first := ev.Events[0].TS
	for i, it := range ch.items {
		if first > 0 && it.TS >= first {
			return i
		}
	}
	return len(ch.items)
}

// olderPages is the part of the transcript before the entries.
type olderPages struct {
	next   float64   // asks for it; 0: there is none
	asked  bool      // it is on its way
	failed time.Time // the last time it did not come
	settle int       // frames since the entries changed
}

const (
	// olderAhead: older messages are asked for while there are still so many
	// screens of the log above, so that they are there in time.
	olderAhead = 2
	olderRetry = 5 * time.Second
	olderWait  = 30 * time.Second // no answer: the connection lost it
)

// wantOlder asks for the messages before the log once the user comes near its
// start, as koto-tui does. Every frame, with the place of the log.
func (a *App) wantOlder(c *ui.Context, ch *chat, d *dragScroll) {
	o := &ch.older
	if o.next <= 0 || o.asked || !ch.loaded || a.now().Sub(o.failed) < olderRetry {
		return
	}
	if o.settle < 3 { // the place is of the log as it was
		o.settle++
		c.AnimationFrame()
		return
	}
	if d.st.Y > olderAhead*max(d.rect.H, 1) {
		return
	}
	o.asked = true
	ref, before := a.subRef, o.next
	fail := func() {
		if a.chats[ref] == ch && o.asked && o.next == before {
			o.asked, o.failed = false, a.now()
			time.AfterFunc(olderRetry, func() { a.post(func() {}) }) // a frame, to try again
		}
	}
	time.AfterFunc(olderWait, func() { a.post(fail) })
	go func() {
		if _, err := a.be.History(a.ctx, ref.Group, ref.Session, before); err != nil {
			a.post(fail)
		}
	}()
}

// setOlder puts older messages ahead of the entries; the log keeps its place,
// which it knows by the row (chatLogList).
func (a *App) setOlder(ch *chat, ev backend.Event) {
	o := &ch.older
	if ev.Before != o.next { // of a log that is no more
		return
	}
	o.asked = false
	if ev.Msg != "" {
		o.failed = a.now()
		time.AfterFunc(olderRetry, func() { a.post(func() {}) })
		return
	}
	o.next, o.settle = ev.Older, 0
	items := make([]*item, 0, len(ev.Events)+len(ch.items))
	for _, e := range ev.Events {
		if _, dup := ch.byID[e.ID]; !dup {
			it := &item{Event: e}
			items = append(items, it)
			ch.byID[e.ID] = it
		}
	}
	n := len(items)
	ch.items, ch.rowsOK = append(items, ch.items...), false
	if a.current() == ch { // nothing new came below
		a.chatScroll.readTo.entries += n
		a.deskChat.readTo.entries += n
	}
}

// sameEntry reports whether two events show the same.
func sameEntry(a, b *backend.Event) bool {
	return a.T == b.T && a.Role == b.Role && a.Text == b.Text && a.TS == b.TS && a.ImageMime == b.ImageMime &&
		a.Name == b.Name && a.Summary == b.Summary && a.Out == b.Out
}
