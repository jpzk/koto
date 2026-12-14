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
	if d.follow && d.vel == 0 && d.st.Y >= d.st.MaxY-2 {
		d.st.Y = math.MaxFloat32
	}
}

// attach tracks e's scrolling in d and turns pointer drags on e into
// scrolling. Call it after building e, in every frame.
func (d *dragScroll) attach(c *ui.Context, e ui.Element) ui.Element {
	e = e.TrackScroll(&d.st)
	d.grab(c, e)
	d.tick(c)
	return e
}

// grab turns a drag on e, the container or a tappable row inside it
// (which takes the press from the container), into scrolling.
func (d *dragScroll) grab(c *ui.Context, e ui.Element) {
	if _, dy, ok := e.Dragged(); ok {
		d.vel = 0 // a press catches a fling
		if dy != 0 {
			d.st.Y, _ = d.clampY(min(d.st.Y, d.st.MaxY) - dy)
		}
	}
	if _, vy, ok := e.DragEnded(); ok {
		d.vel = max(-flingMax, min(flingMax, -vy))
		d.last = c.Now()
	}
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
