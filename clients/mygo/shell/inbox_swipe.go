package shell

// inbox_swipe.go: the phone's inbox as a mail app's. Every item is a compact
// row; a tap opens it to the whole card with its buttons (inboxCard). A note
// swiped left is dismissed, with a few seconds to undo it, swiped right it
// opens its session. A decision swiped either way only opens: a swipe never
// answers. Each of these has a visible control too.

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/egoist/mygo/ui"

	"koto/clients/mygo/backend"
)

const (
	// inboxUndo is how long a dismissal can be taken back. Only then koto
	// hears of it: it has no way to bring a note back.
	inboxUndo = 5 * time.Second
	// swipeSlop is how far a finger moves before the drag has a direction.
	swipeSlop = 8
	// swipeEdge is the strip at the screen's edges that is left to the
	// browser's own back swipe.
	swipeEdge = 24
	// swipeAct is how much of its width a row is dragged to act, swipeActMax
	// the most it takes.
	swipeAct    = 0.35
	swipeActMax = 140
	swipeBack   = 180 * time.Millisecond // the spring back
	// rowText cuts a row's text before it is laid out: two lines show.
	rowText = 300
)

type swipeDir int

const (
	swipeOpen   swipeDir = iota // not decided yet: still a tap
	swipeAcross                 // moves the row
	swipeScroll                 // scrolls the list
)

// inboxSwipe is the finger on the inbox list, one at a time.
type inboxSwipe struct {
	k      string // the card under it, inboxKey
	it     backend.InboxItem
	down   bool // since the frame the press began, to the one that saw it end
	held   bool // the press was seen this frame
	cancel bool // the system took the finger: no release
	drawn  bool // its row was built this frame
	row    bool // on a compact row, which a swipe can move
	fixed  bool // it cannot this time: at the edge, or the row just moved
	dir    swipeDir
	dx, dy float32   // moved in all
	w      float32   // the row's width
	up     time.Time // when it was lifted after a drag
	from   float32   // where the spring back starts
}

// slid reports whether the finger is dragging, or did just now: the release
// that ends a drag is never a tap, on whatever it lets go. This, and
// swipeEnd, is why a swipe cannot answer a decision.
func (s *inboxSwipe) slid(now time.Time) bool {
	return s.dir != swipeOpen && s.down || !s.up.IsZero() && now.Sub(s.up) < inboxSettle
}

// reach is how far the row has to go to act.
func (s *inboxSwipe) reach() float32 { return min(s.w*swipeAct, swipeActMax) }

// inboxFolded reports whether k shows as a compact row.
func (a *App) inboxFolded(k string) bool { return a.mobile && a.inboxRows[k].IsZero() }

// inboxUnfold opens row k to its whole card, or folds it. The buttons it
// uncovers ignore taps for a moment (inboxMoved), as those of a new card do.
func (a *App) inboxUnfold(k string, now time.Time) {
	if a.inboxRows == nil {
		a.inboxRows = map[string]time.Time{}
	}
	if !a.inboxRows[k].IsZero() {
		delete(a.inboxRows, k)
		return
	}
	a.inboxRows[k] = now
}

// inboxGrab follows a finger that went down on e, a part of card k, in every
// frame. Mostly up or down it scrolls the list; mostly sideways it moves the
// row. That is decided once per touch.
func (a *App) inboxGrab(c *ui.Context, k string, e ui.Element) {
	s := &a.inboxSwipe
	dx, dy, held := e.Dragged()
	if e.PressCanceled() && s.k == k {
		s.cancel = true
	}
	if _, vy, ok := e.DragEnded(); ok && s.down && s.k == k && s.dir == swipeScroll {
		a.inboxScroll.vel = max(-flingMax, min(flingMax, -vy))
		a.inboxScroll.last = c.Now()
	}
	if !held {
		return
	}
	if !s.down {
		*s = inboxSwipe{k: k, down: true, row: a.inboxFolded(k)}
		px, _, _ := e.PointerPosition()
		x := e.Bounds().X + px - dx
		s.fixed = !s.row || x < swipeEdge || x > a.width-swipeEdge || a.inboxMoved(c, k)
		a.inboxScroll.vel = 0 // a press catches a fling
	}
	if s.k != k {
		return
	}
	s.held = true
	s.dx, s.dy = s.dx+dx, s.dy+dy
	if s.dir == swipeOpen {
		ax, ay := max(s.dx, -s.dx), max(s.dy, -s.dy)
		if max(ax, ay) < swipeSlop {
			return
		}
		// What the slop held back is made up for.
		s.dir, dy = swipeScroll, s.dy
		if ax > 1.5*ay {
			s.dir = swipeAcross
		}
	}
	if s.dir == swipeScroll && dy != 0 {
		d := &a.inboxScroll
		d.st.Y, _ = d.clampY(min(d.st.Y, d.st.MaxY) - dy)
		d.movedAt = c.Now()
	}
}

// swipeX is where row k is drawn, off its place.
func (a *App) swipeX(c *ui.Context, k string) float32 {
	s := &a.inboxSwipe
	switch {
	case s.k != k || !s.row || s.fixed || s.dir != swipeAcross:
		return 0
	case s.down:
		return s.dx
	}
	t := 1 - float32(c.Now().Sub(s.up))/float32(swipeBack)
	if t <= 0 || s.from == 0 || c.Preferences().ReduceMotion {
		return 0
	}
	c.AnimationFrame()
	return s.from * t * t * t
}

// inboxLift ends the touch once its press is no longer there. It runs after
// the cards were built, so what they made of the release is done.
func (a *App) inboxLift(c *ui.Context) {
	s := &a.inboxSwipe
	if s.down && !s.held {
		s.down = false
		if s.dir != swipeOpen {
			s.up = c.Now()
			if s.dir == swipeAcross && s.drawn && !s.fixed && !s.cancel {
				s.from = s.dx
				if x := s.dx; x >= s.reach() || -x >= s.reach() {
					a.swipeEnd(c, *s)
				}
			}
		}
		c.AnimationFrame()
	}
	s.held, s.drawn = false, false
	if !s.down && a.inboxLater != nil {
		items := *a.inboxLater
		a.inboxLater = nil
		a.setInbox(items)
		c.AnimationFrame()
	}
}

// swipeEnd does what a swipe past the threshold does. For a decision that is
// to uncover its buttons and never more: an approval lets an agent run
// something, a slip of the thumb must not grant it.
func (a *App) swipeEnd(c *ui.Context, s inboxSwipe) {
	if s.it.Kind != "note" {
		a.inboxUnfold(s.k, c.Now())
		return
	}
	if s.dx < 0 {
		a.inboxDismiss(c, s.it)
		return
	}
	if ref, ok := a.noteSession(s.it); ok {
		a.inboxVisit(ref)
	}
}

// noteSession is the session a note leads to; one that was deleted, or a note
// of no group, leads nowhere.
func (a *App) noteSession(it backend.InboxItem) (Ref, bool) {
	ref := Ref{Group: it.Group, Session: it.Session}
	return ref, it.Group != "" && !a.sessionGone(ref)
}

// ---- dismissals that can be taken back ----

// inboxUndoing is the notes dismissed on the phone that koto has not heard
// of yet. They go out together when the time is over, wherever the user is
// then. If the page closes first nothing was sent and the notes are back at
// the next visit; without a connection sending fails and the rows come back
// with the error.
type inboxUndoing struct {
	items []backend.InboxItem
	until time.Time
	more  time.Duration // on top of inboxUndo, only for the e2e pictures
}

// inboxDismiss takes note it off the list, to be sent when the undo time is
// over. A second one starts the time again for both.
func (a *App) inboxDismiss(c *ui.Context, it backend.InboxItem) {
	if it.Kind != "note" || a.inboxClearing || a.inboxAway(it) || a.inboxSent[inboxKey(it)].locked() {
		return
	}
	delete(a.inboxSent, inboxKey(it)) // an earlier failure
	a.inboxUndo.items = append(a.inboxUndo.items, it)
	a.inboxUndo.until = c.Now().Add(inboxUndo + a.inboxUndo.more)
	c.AnimationFrame()
}

// inboxAway reports whether it is dismissed and so off the list: it can be
// undone, or it is on its way to koto.
func (a *App) inboxAway(it backend.InboxItem) bool {
	k := inboxKey(it)
	if st := a.inboxSent[k]; st != nil && st.swept {
		return true
	}
	return slices.ContainsFunc(a.inboxUndo.items, func(x backend.InboxItem) bool { return inboxKey(x) == k })
}

// inboxTick runs in every frame of every view: it sends dismissals whose undo
// time is over and brings failed ones back.
func (a *App) inboxTick(c *ui.Context) {
	if a.inboxSwipe.down && (!a.inboxOpen || !a.mobile) {
		a.inboxSwipe = inboxSwipe{} // the list went from under the finger
		a.inboxLift(c)
	}
	if u := &a.inboxUndo; len(u.items) > 0 {
		if left := u.until.Sub(c.Now()); left > 0 {
			c.After(left)
		} else {
			items := u.items
			u.items = nil
			for _, it := range items {
				a.inboxAnswer(it, backend.InboxAct{Kind: it.Kind, ID: it.ID, Group: it.Group, Session: it.Session}, "Dismissed")
				a.inboxSent[inboxKey(it)].swept = true
			}
		}
	}
	if a.inboxSwipe.down {
		return // no row comes back under a finger
	}
	for _, it := range a.inbox {
		if st := a.inboxSent[inboxKey(it)]; st != nil && st.swept {
			a.inboxState(c, it) // taken, but still listed: opens again after a while
			st.swept = st.err == ""
		}
	}
}

// inboxUndoBar is the way back, below the list, where it moves no row.
func (a *App) inboxUndoBar(c *ui.Context, padX float32) {
	n := len(a.inboxUndo.items)
	if n == 0 {
		return
	}
	t := c.Theme()
	m := a.metrics()
	txt := fmt.Sprintf("Dismissed %d notes", n)
	if n == 1 {
		txt = "Dismissed: " + shortTitle(a.inboxUndo.items[0].Title)
	}
	ui.Row(c.Key("inbox/undo")).MaxWidth(colW).FillWidth().AlignSelf(ui.Center).PaddingX(padX).PaddingY(sp1).Gap(sp2).AlignItems(ui.Center).Shrink(0).Background(t.Surface).Children(func() {
		ui.Text(c, txt).FontSize(m.sub).SingleLine().Grow(1).Shrink(1).MinWidth(0).PaddingX(rowPad)
		b := ui.Button(c.Key("undo"), "Undo").Label("Undo").MinHeight(a.touchMin()).Shrink(0)
		a.chipHit("undo", b)
		if b.Clicked() {
			a.inboxUndo.items = nil
			c.AnimationFrame()
		}
	})
}

// ---- the compact row ----

// inboxRow fills card with it as a compact row: whose it is and when, one or
// two lines of text, and a control for what a swipe does.
func (a *App) inboxRow(c *ui.Context, card ui.Element, k string, it backend.InboxItem) {
	t := c.Theme()
	m := a.metrics()
	s := &a.inboxSwipe
	if s.k == k && s.down {
		s.it, s.w, s.drawn = it, card.Bounds().W, true
	}
	x := a.swipeX(c, k)
	st := a.inboxState(c, it)
	note := it.Kind == "note"
	open := func(b ui.Element, name string) {
		if a.inboxTap(c, k, name, b) {
			a.inboxUnfold(k, c.Now())
			c.AnimationFrame()
		}
	}
	card.Radius(radM).Clip().Children(func() {
		face := ui.Row(c.Key("face")).AlignItems(ui.Stretch).Radius(radM).Background(inboxFill(it.Kind)).MinHeight(TouchTarget).Translate(x, 0)
		open(face, "row")
		face.Children(func() {
			ui.Column(c.Key("text")).Grow(1).Shrink(1).MinWidth(0).PaddingStart(rowPad).PaddingY(sp2).Gap(sp1).AlignItems(ui.Stretch).Children(func() {
				ui.Row(c).Gap(sp2).AlignItems(ui.Center).Children(func() {
					a.inboxFrom(c, k, it)
				})
				open(ui.ButtonBase(c.Key("open")).Label("Open "+shortTitle(it.Title)).Expanded(false).AlignItems(ui.Stretch).Children(func() {
					ui.Column(c).Grow(1).Shrink(1).MinWidth(0).Gap(sp1).AlignItems(ui.Stretch).Children(func() {
						body := rowLine(it.Body)
						if it.Kind == "approval" {
							if body == "" {
								body = rowLine(toolInput(it.Input, ""))
							}
							body = visible(body)
						}
						title := ui.Text(c, rowLine(it.Title)).FontSize(m.title).FontWeight(wtMedium).MinWidth(0)
						if body == "" {
							title.MaxLines(2)
						} else {
							title.MaxLines(1)
							ui.Text(c, body).FontSize(m.sub).TextColor(t.TextMuted).MaxLines(1).MinWidth(0)
						}
						if w := a.inboxWait(it); w != "" {
							ui.Text(c, w).FontSize(txtS).TextColor(t.TextMuted).MaxLines(1).MinWidth(0)
						}
					})
				}), "open")
				a.inboxStatus(c, st)
			})
			side := func(name, label, tip string, ic *ui.SVG) bool {
				b := iconButtonEl(c, name, label, tip, ic, false, TouchTarget).AlignSelf(ui.Center).Disabled(st.locked())
				return a.inboxTap(c, k, name, b)
			}
			if !note {
				if side("answers", "Show the answers", "Show the answers", icChevDown) {
					a.inboxUnfold(k, c.Now())
					c.AnimationFrame()
				}
			} else if side("dismiss", "Dismiss", "Dismiss", icClose) {
				a.inboxDismiss(c, it)
			}
		})
		if x != 0 {
			a.swipeHint(c, it, x)
		}
	})
}

// swipeHint is what a swipe will do, in the room the row has left; in full
// colour once letting go does it.
func (a *App) swipeHint(c *ui.Context, it backend.InboxItem, x float32) {
	t := c.Theme()
	m := a.metrics()
	s := &a.inboxSwipe
	txt, col, does := "Show answers", t.Warning, true
	if it.Kind == "note" {
		txt, col = "Dismiss", t.Danger
		if x > 0 {
			txt, col = "Open session", info
			if _, does = a.noteSession(it); !does {
				txt = "No session"
			}
		}
	}
	w, far := x, does && s.down && (x >= s.reach() || -x >= s.reach())
	b := ui.Row(c.Key("hint")).Absolute().Top(0).Bottom(0).Clip().AlignItems(ui.Center).PaddingX(sp3).PassThrough()
	if x < 0 {
		w = -x
		b.Right(0).Justify(ui.End)
	} else {
		b.Left(0)
	}
	b.Width(w).Background(t.Surface).Children(func() {
		l := ui.Text(c, txt).FontSize(m.sub).FontWeight(wtMedium).NoWrap().Shrink(0).TextColor(col)
		if far {
			l.TextColor(ink)
		}
	})
	if far {
		b.Background(col)
	}
}

// rowLine is s for a row, on one line and not longer than two can show.
func rowLine(s string) string {
	if len(s) > 4*rowText {
		s = strings.ToValidUTF8(s[:4*rowText], "")
	}
	s = strings.Join(strings.Fields(s), " ")
	if r := []rune(s); len(r) > rowText {
		return string(r[:rowText]) + "…"
	}
	return s
}
