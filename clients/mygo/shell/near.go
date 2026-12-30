package shell

import "github.com/egoist/mygo/ui"

// near.go: a frame builds only the parts of a long message that are near the
// screen, as the log does with its rows: for one word more a reply of 1600
// lines would build all of its pieces again. What is not built leaves room as
// high as it was. Only on the phone: on desktop text is selected and copied
// over what is not on the screen, and for that it has to be there.

// longScreens: a message less screens high than this is built whole.
const longScreens = 4

// room is how high a part of a message was in a message w wide.
type room struct {
	h, w float32
	// since is dragScroll.paints when the part got the text it has: what was
	// measured by then is of another text.
	since int
}

// nearby goes down the parts of a message, one under the other. The zero nearby
// builds all of them.
type nearby struct {
	c       *ui.Context
	d       *dragScroll
	lo, hi  float32 // built is what shows some of it between them
	y       float32 // where the next part is, in this frame
	w       float32 // the message's width in the last frame, 0 if it was not there
	gap     float32
	skipped float32 // the room of the parts just passed, which no element has yet
	n       int     // elements that hold room
}

// nearIn is the way down message it, whose parts are in e.
func (a *App) nearIn(c *ui.Context, e ui.Element, it *item, gap float32) nearby {
	d := a.chatLog()
	if !a.mobile || d.painted.H <= 0 || it.row.h < longScreens*d.painted.H {
		return nearby{}
	}
	half := d.painted.H / 2
	n := nearby{c: c, d: d, lo: d.painted.Y - half, hi: d.painted.Y + d.painted.H + half, gap: gap}
	moved := min(d.st.Y, d.st.MaxY) - d.paintedY
	if b := e.Bounds(); b.H > 0 {
		n.y, n.w = b.Y-moved, b.W
	} else if moved < 0 { // it comes in at the top
		n.y = d.painted.Y - it.row.h
	} else {
		n.y = d.painted.Y + d.painted.H
	}
	return n
}

// inside is the way down the parts of the part that is next, pad inside it.
func (n *nearby) inside(c *ui.Context, pad float32) nearby {
	in := *n
	in.c, in.y, in.gap, in.skipped, in.n = c, n.y+pad, 0, 0, 0
	return in
}

// skip passes the part that has r if it is not near the screen.
func (n *nearby) skip(r *room) bool {
	if n.d == nil || r.h <= 0 || n.w > 0 && r.w != n.w || n.y+r.h >= n.lo && n.y <= n.hi {
		return false
	}
	n.y += r.h + n.gap
	n.skipped += r.h + n.gap
	return true
}

// built measures the part e that has r, which was not skipped.
func (n *nearby) built(e ui.Element, r *room) {
	if n.d == nil {
		return
	}
	if b := e.Bounds(); b.H > 0 && n.w > 0 && n.d.paints > r.since {
		r.h, r.w = b.H, n.w
	}
	n.y += r.h + n.gap
}

// hold makes the element that has the room of the parts skipped. It goes
// before the next part that is built, and after the last.
func (n *nearby) hold() {
	if n.skipped <= 0 {
		return
	}
	c, d := n.c, n.d
	n.n++
	ui.Column(c.Key(-1 - n.n)).Shrink(0).Height(n.skipped - n.gap).Draw(func(_ *ui.Painter, r ui.Rect) {
		// The log went somewhere else than it was thought to.
		if r.Y < d.painted.Y+d.painted.H && r.Y+r.H > d.painted.Y {
			d.holes++
			c.Invalidate()
		}
	})
	n.skipped = 0
}

// changed tells that the part that has r has another text from now on.
func (r *room) changed(d *dragScroll) { *r = room{since: d.paints} }
