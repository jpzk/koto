package shell

import (
	"math"
	"time"

	"github.com/egoist/mygo/ui"
)

// Fling tuning for drag-to-scroll.
const (
	flingDecay = 4.0  // 1/s: velocity falls as e^(-decay * t)
	flingStop  = 20.0 // DIP/s: below this the fling stops
	flingMax   = 6000 // DIP/s: cap on a release velocity
)

// dragScroll scrolls a scroll container by dragging it with the pointer,
// with momentum after release. MyGo v0.7.4's web backend hands touch to
// the app as pointer events only, so a finger swipe does not scroll a
// ScrollView by itself (goal/mygo-mobile/report.md). Frames are asked for
// only while the fling moves; a list at rest asks for none.
type dragScroll struct {
	st     ui.ScrollState
	vel    float32 // scroll velocity in DIP/s, positive = towards the end
	last   time.Time
	follow bool // stick to the end while it is shown (a chat log)
	// list is the same place by the rows of the log, which only a chat log has
	// (chatLogList): it holds the end, or the row being read, as rows change.
	list ui.ListState
	// seen tells a first frame, which opens the log at its end (beforeLog).
	seen bool
	// pinned: following the end; prevY: the offset last frame, to tell the
	// user scrolling up from growth.
	pinned bool
	prevY  float32
	// readTo is how far the chat went when the log last followed its end
	// (toend.go).
	readTo logEnd
	// held counts the frames until st knows what holdLog let change.
	held int
	// movedAt is when a grabbed row last dragged the view: a release
	// right after is the end of a drag, not a tap (justDragged).
	movedAt time.Time
	// stale: a fling moved st in this pass, before the list is built (ahead).
	stale bool
	// rect is the container's box in the last frame, in content DIPs:
	// where a zoom around the pointer finds it.
	rect ui.Rect
	// painted is the same box as this frame paints it, for what goes over
	// the canvas (placeVideo), and paintedY the offset it had then; paints
	// counts these frames (near.go).
	painted  ui.Rect
	paintedY float32
	paints   int
	holes    int // times room that was held for a part showed
}

// track tracks e's scrolling in d and where e is, without dragging (the
// desktop layout, where the wheel and touchpad scroll).
func (d *dragScroll) track(e ui.Element) ui.Element {
	d.rect = e.Bounds()
	e.Draw(func(_ *ui.Painter, r ui.Rect) {
		d.painted, d.paintedY, d.paints = r, min(d.st.Y, d.st.MaxY), d.paints+1
	})
	return e.TrackScroll(&d.st)
}

// zoomed keeps the content under the pointer (x, y in content DIPs at
// zoom from) in place as the zoom goes to to, if the pointer is over the
// container. A following log at its end stays at its end.
func (d *dragScroll) zoomed(x, y, from, to float32) {
	r := d.rect
	if r.W <= 0 || x < r.X || x > r.X+r.W || y < r.Y || y > r.Y+r.H {
		return
	}
	if d.follow && (d.pinned || d.st.Y >= d.st.MaxY-2) {
		return
	}
	d.vel = 0
	d.st.Y = anchorY(min(d.st.Y, d.st.MaxY), r.Y, y, from, to)
}

// clampY keeps y within the content.
func (d *dragScroll) clampY(y float32) (float32, bool) {
	if y <= 0 {
		return 0, true
	}
	if y >= d.st.MaxY {
		return d.st.MaxY, true
	}
	return y, false
}

// before runs ahead of building the container: a following log jumps to
// its end while the user is not moving it.
func (d *dragScroll) before() {
	d.beforeLog()
}

// beforeLog is before for the chat log.
//
// A following log is pinned to its end until the user scrolls up, and
// pinned again once they scroll back to the end. The list keeps the end in
// view as the log grows or changes; here it goes there when it is short of
// it, as when it opens.
//
// It does not write Y in every frame, as MyGo's documented follow pattern
// does: that cancels a wheel notch. The wheel moves the offset in the
// frame after the notch; a Y written before it differs from the
// container's offset, and MyGo then lets the app take over from the wheel,
// so the user could never scroll up from the end (the "chat does not
// scroll" bug on desktop).
func (d *dragScroll) beforeLog() {
	if !d.follow {
		return
	}
	y, maxY := d.st.Y, d.st.MaxY
	defer func() { d.prevY, d.seen = min(d.st.Y, d.st.MaxY), true }()
	if !d.seen {
		d.pinned = true
	}
	if d.vel != 0 {
		// A fling: the user is moving it.
		d.pinned = false
		return
	}
	switch {
	case d.pinned && y < d.prevY-0.5 && y < maxY-2:
		d.pinned = false // the user scrolled up
	case d.held > 0:
		d.held-- // y and maxY are of before it
	case !d.pinned && y >= maxY-2:
		d.pinned = true // back at the end
	}
	if !d.pinned {
		return
	}
	if !d.seen || y < maxY-0.5 {
		d.st.Y = math.MaxFloat32
	}
}

// toEnd scrolls to the end and follows it again, as after sending.
func (d *dragScroll) toEnd() {
	d.vel = 0
	d.pinned = true
	d.st.Y = math.MaxFloat32
}

// attach tracks e's scrolling in d and turns pointer drags on e into
// scrolling. Call it after building e, in every frame.
func (d *dragScroll) attach(c *ui.Context, e ui.Element) ui.Element {
	d.grab(c, e)
	d.tick(c)
	return d.track(e) // last: a List lays itself out where it is told by then
}

// grab turns a drag on e, the container or a tappable row inside it
// (which takes the press from the container), into scrolling.
func (d *dragScroll) grab(c *ui.Context, e ui.Element) {
	if _, dy, ok := e.Dragged(); ok {
		d.vel = 0 // a press catches a fling
		if dy != 0 {
			d.st.Y, _ = d.clampY(min(d.st.Y, d.st.MaxY) - dy)
			d.movedAt = c.Now()
		}
	}
	if _, vy, ok := e.DragEnded(); ok {
		d.vel = max(-flingMax, min(flingMax, -vy))
		d.last = c.Now()
	}
}

// ahead moves a fling on before its list is built. The library takes a new
// st.Y only once the rows are there (TrackScroll), and then builds the whole
// view a second time, at the same instant: so the first time needs no rows.
func (d *dragScroll) ahead(c *ui.Context) {
	y := d.st.Y
	d.tick(c)
	d.stale = d.st.Y != y
}

// tick moves a fling on, asking for the next frame only while it moves.
func (d *dragScroll) tick(c *ui.Context) {
	if d.vel == 0 {
		return
	}
	now := c.Now()
	if dt := float32(now.Sub(d.last).Seconds()); dt > 0 {
		d.last = now
		y, edge := d.clampY(min(d.st.Y, d.st.MaxY) + d.vel*dt)
		d.st.Y = y
		d.vel *= float32(math.Exp(-flingDecay * float64(dt)))
		if edge {
			d.vel = 0
		}
	}
	if math.Abs(float64(d.vel)) < flingStop {
		d.vel = 0
		return
	}
	c.AnimationFrame()
}

// moving reports whether a fling is under way.
func (d *dragScroll) moving() bool { return d.vel != 0 }

// justDragged reports whether a grabbed row dragged the view within the
// last 600ms: its click is the end of that drag.
func (d *dragScroll) justDragged(c *ui.Context) bool {
	return !d.movedAt.IsZero() && c.Now().Sub(d.movedAt) < 600*time.Millisecond
}
