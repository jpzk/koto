package shell

import (
	"math"
	"time"

	"github.com/egoist/mygo/ui"
)

// viewzoom.go: the zoom of the picture in the viewer. It is the picture's
// own: it starts at fit, is not stored, and the app's zoom (zoom.go) does
// not move while a picture is open.

const (
	picMaxZoom = 5   // times fit, or the picture's own pixels if that is more
	picTapZoom = 2.5 // what a double tap goes to
	picStep    = 1.5 // what + and - go by
	picKey     = 60  // DIPs an arrow key moves it

	picTapSlop  = 10 // DIPs a finger may move in a tap
	picTapTime  = 300 * time.Millisecond
	picTapAgain = 350 * time.Millisecond // from tap to tap of a double tap
	picTapNear  = 40                     // DIPs between them

	// picSafeSide is a texture side every GPU takes.
	picSafeSide = 4096
)

// picZoom is how the viewer shows its picture. The picture's point at the
// middle of the view is kept, not an offset, so a view of another size (the
// phone turned) shows the same place.
type picZoom struct {
	k    float32 // size, times fit; 0 before the first frame is fit
	x, y float32 // the picture's point at the middle of the view, 0 to 1

	w, h         float32 // the picture, in its pixels
	viewW, viewH float32 // the view, in content DIPs, as last painted
	px           float32 // device pixels in a DIP, as last painted

	// The fingers that move it, as of the last frame, by touch ID.
	ids [2]uint64
	at  [2]ui.Point
	// held is the picture's point that was between them when they landed. It
	// stays theirs while an edge or the middle holds the picture back.
	held ui.Point
	// tap is the finger that may be tapping, since tapFrom; tapped is when
	// and tappedAt where the last tap was.
	tap      uint64
	tapFrom  time.Time
	tapped   time.Time
	tappedAt ui.Point
	// The mouse that drags it.
	drag   bool
	dragAt ui.Point
}

// fit is the DIPs a picture pixel has at fit.
func (z *picZoom) fit() float32 { return min(z.viewW/z.w, z.viewH/z.h) }

// most is the largest zoom, times fit.
func (z *picZoom) most() float32 {
	if z.px <= 0 {
		return picMaxZoom
	}
	return max(picMaxZoom, 1/(z.fit()*z.px))
}

// ready tells whether the picture has been painted, so its size is known.
func (z *picZoom) ready() bool { return z.w > 0 && z.h > 0 && z.viewW > 0 && z.viewH > 0 }

// place keeps the picture in its bounds and returns where it is in the
// view: in the middle where it is smaller than the view, else up to its
// edges.
func (z *picZoom) place() ui.Rect {
	if !z.ready() {
		return ui.Rect{}
	}
	z.k = min(max(z.k, 1), z.most())
	s := z.fit() * z.k
	r := ui.Rect{W: z.w * s, H: z.h * s}
	keep := func(at, view, size float32) float32 {
		half := view / 2 / size
		if half >= 0.5 {
			return 0.5
		}
		return min(max(at, half), 1-half)
	}
	z.x, z.y = keep(z.x, z.viewW, r.W), keep(z.y, z.viewH, r.H)
	r.X, r.Y = z.viewW/2-z.x*r.W, z.viewH/2-z.y*r.H
	return r
}

// spot is the point of the picture, 0 to 1, that shows at p in the view.
func (z *picZoom) spot(p ui.Point) ui.Point {
	r := z.place()
	return ui.Point{X: (p.X - r.X) / r.W, Y: (p.Y - r.Y) / r.H}
}

// put zooms by f and brings the picture's spot to p in the view, as near as
// the picture's edges allow.
func (z *picZoom) put(spot, p ui.Point, f float32) {
	if !z.ready() || !(f > 0) || math.IsInf(float64(f), 0) {
		return
	}
	z.k = min(max(z.k*f, 1), z.most())
	s := z.fit() * z.k
	z.x, z.y = spot.X+(z.viewW/2-p.X)/(z.w*s), spot.Y+(z.viewH/2-p.Y)/(z.h*s)
	z.place()
}

// move zooms by f and brings what is at from to to, both in the view.
func (z *picZoom) move(from, to ui.Point, f float32) {
	if z.ready() {
		z.put(z.spot(from), to, f)
	}
}

// step zooms by f around the middle, as the buttons do.
func (z *picZoom) step(f float32) {
	m := ui.Point{X: z.viewW / 2, Y: z.viewH / 2}
	z.move(m, m, f)
}

// zoomed tells whether it shows larger than fit.
func (z *picZoom) zoomed() bool { return z.k > 1.001 }

// toggle goes to fit, or from fit to a closer view of what is at p.
func (z *picZoom) toggle(p ui.Point) {
	if z.zoomed() {
		z.k = 1
		return
	}
	z.move(p, p, picTapZoom)
}

// touch takes the fingers on the picture, once a frame. One moves it, two
// also zoom it around the point between them. Where a finger lands or lifts
// nothing moves: the others go on from where they are.
func (z *picZoom) touch(ts []ui.Touch, now time.Time) {
	var ids [2]uint64
	var at [2]ui.Point
	n, tap := 0, ui.Touch{}
	for _, t := range ts {
		if t.ID == z.tap {
			tap = t
		}
		if t.Phase >= ui.TouchEnded {
			continue
		}
		if n < 2 {
			ids[n], at[n] = t.ID, ui.Point{X: t.X, Y: t.Y}
		}
		n++
	}
	if !z.ready() {
		return
	}
	mid, f := at[0], float32(1)
	if n > 1 {
		mid = between(at[0], at[1])
		if a, b := distance(z.at[0], z.at[1]), distance(at[0], at[1]); a > 1 && b > 1 {
			f = b / a
		}
	}
	if ids != z.ids {
		z.held = z.spot(mid)
	} else if at != z.at {
		z.put(z.held, mid, f)
	}
	z.ids, z.at = ids, at

	switch {
	case n > 1:
		z.tap, z.tapped = 0, time.Time{}
	case tap.ID != 0 && (tap.Phase == ui.TouchCanceled || now.Sub(z.tapFrom) > picTapTime ||
		distance(ui.Point{X: tap.X, Y: tap.Y}, ui.Point{X: tap.StartX, Y: tap.StartY}) > picTapSlop):
		z.tap, z.tapped = 0, time.Time{}
	case tap.ID != 0 && tap.Phase == ui.TouchEnded:
		z.tap = 0
		p := ui.Point{X: tap.X, Y: tap.Y}
		if !z.tapped.IsZero() && now.Sub(z.tapped) <= picTapAgain && distance(p, z.tappedAt) <= picTapNear {
			z.tapped = time.Time{}
			z.toggle(p)
			return
		}
		z.tapped, z.tappedAt = now, p
	}
	if len(ts) == 1 && ts[0].Phase == ui.TouchBegan {
		z.tap, z.tapFrom = ts[0].ID, now
	}
}

// input takes a pinch that comes as one event (a touchpad, Safari), ctrl
// with the wheel, and the mouse: it drags, and a double click is a double
// tap. Fingers come through touch.
func (z *picZoom) input(ev ui.InputEvent) bool {
	p := ui.Point{X: ev.X, Y: ev.Y}
	switch ev.Kind {
	case ui.InputZoom:
		// Safari sends a pinch as this and as two fingers: once is enough.
		if z.ids[1] == 0 {
			z.move(p, p, ev.Scale)
		}
		return true
	case ui.InputScroll:
		if ev.Precise || ev.Mods&(ui.Ctrl|ui.Super) == 0 || ev.DY == 0 {
			return false
		}
		f := float32(picStep)
		if ev.DY > 0 {
			f = 1 / f
		}
		z.move(p, p, f)
		return true
	case ui.InputPointerDown:
		if ev.Pointer == ui.PointerTouch || ev.Button != 0 {
			return false
		}
		if ev.Clicks == 2 {
			z.toggle(p)
		}
		z.drag, z.dragAt = true, p
		return true
	case ui.InputPointerMove:
		if !z.drag {
			return false
		}
		z.move(z.dragAt, p, 1)
		z.dragAt = p
		return true
	case ui.InputPointerUp:
		was := z.drag
		z.drag = false
		return was
	}
	return false
}

// keys moves a zoomed picture with the arrows: the view goes their way.
func (z *picZoom) keys(c *ui.Context) {
	if !z.zoomed() {
		return
	}
	for _, k := range []struct {
		key  ui.Key
		x, y float32
	}{{ui.KeyLeft, picKey, 0}, {ui.KeyRight, -picKey, 0}, {ui.KeyUp, 0, picKey}, {ui.KeyDown, 0, -picKey}} {
		if c.Shortcut(0, k.key) {
			m := ui.Point{X: z.viewW / 2, Y: z.viewH / 2}
			z.move(m, ui.Point{X: m.X + k.x, Y: m.Y + k.y}, 1)
		}
	}
}

func distance(a, b ui.Point) float32 {
	return float32(math.Hypot(float64(a.X-b.X), float64(a.Y-b.Y)))
}

func between(a, b ui.Point) ui.Point { return ui.Point{X: (a.X + b.X) / 2, Y: (a.Y + b.Y) / 2} }

// viewPicture is the picture of the viewer in the room that is left.
func (a *App) viewPicture(c *ui.Context, v *fileView) {
	z := &v.zoom
	img := v.shown()
	w, h := img.Size()
	z.w, z.h = float32(w), float32(h)
	el := ui.Column(c.Key("viewer/picture")).Grow(1).MinHeight(120).Label("Picture").Role(ui.RoleImage)
	z.touch(el.Touches(), c.Now())
	el.HandleInput(z.input)
	z.keys(c)
	el.Clicked() // it takes presses: near the header a finger would press Back
	el.Draw(func(p *ui.Painter, r ui.Rect) {
		z.viewW, z.viewH, z.px = r.W, r.H, p.Scale()
		at := z.place()
		at.X, at.Y = at.X+r.X, at.Y+r.Y
		p.Clip(r, 0, func() { drawPicture(p, img, at, r) })
	})
}

// drawPicture draws b at r in the view from its textures alone.
//
// MyGo draws a picture that shows small from a copy halved until it is about
// as small, and makes and uploads a size when it first draws it. Once the
// pixels are released that means decoding the file again, and a size that no
// frame draws for a while is dropped. So every frame draws all sizes a zoom
// can need, as one all but clear pixel under the picture. In the middle of the
// view, not of the picture: what the clip leaves out is not drawn at all.
func drawPicture(p *ui.Painter, b *ui.Bitmap, r, view ui.Rect) {
	if r.W <= 0 || r.H <= 0 || p.Scale() <= 0 {
		return
	}
	w, h := b.Size()
	side, dot := max(w, h), 1/p.Scale()
	mid := ui.Rect{X: view.X + view.W/2, Y: view.Y + view.H/2, W: dot, H: dot}
	for half := 1; half == 1 || side/half >= 256; half *= 2 {
		src := 1.5 * float32(half) // between this size and the next
		p.ImageRegion(b, ui.Rect{W: src, H: src}, mid, ui.ImageOptions{Tint: ui.Color{R: 255, G: 255, B: 255, A: 1}})
	}
	if side > picSafeSide {
		// A GPU that does not take the full size draws nothing for it:
		// under it lies a size that every GPU takes.
		half := 2
		for side/half > picSafeSide {
			half *= 2
		}
		if k := r.W / (float32(w) / (1.5 * float32(half)) * dot); k > 1 {
			p.Transform(ui.Scaling(k, k), r.X, r.Y, func() {
				p.ImageRegion(b, ui.Rect{}, ui.Rect{X: r.X, Y: r.Y, W: r.W / k, H: r.H / k}, ui.ImageOptions{})
			})
		}
	}
	p.ImageRegion(b, ui.Rect{}, r, ui.ImageOptions{})
}

// zoomButtons zoom the picture without a pinch: out, fit, in. sz is their
// least size.
func (v *fileView) zoomButtons(c *ui.Context, sz float32) {
	if v.shown() == nil {
		return
	}
	z := &v.zoom
	button := func(key, label string, ic *ui.SVG, off bool, do func()) {
		if iconButtonEl(c, "viewer/"+key, label, label, ic, false, sz).Disabled(off).Clicked() {
			do()
		}
	}
	ui.Row(c.Key("viewer/zoom")).Shrink(0).AlignItems(ui.Center).Children(func() {
		button("out", "Zoom out", icMinus, !z.zoomed(), func() { z.step(1 / float32(picStep)) })
		button("fit", "Fit to screen", icFit, !z.zoomed(), func() { z.k = 1 })
		button("in", "Zoom in", icPlus, z.ready() && z.k >= z.most(), func() { z.step(picStep) })
	})
}

// pictureOpen tells whether the viewer has a picture, or may get one: then
// the app's zoom is not a pinch's to change. A text file zooms with the app.
func (a *App) pictureOpen() bool { return a.view != nil && a.ViewerState() != "text" }

// Pinch zooms the app by f, as two fingers on the canvas do where the
// browser has no event for it (zoom_js.go). Over an open picture the fingers
// are the picture's. UI thread.
func (a *App) Pinch(f float32) {
	if !a.pictureOpen() {
		a.zoom.Scale(f)
	}
}

// zoomInput takes a pinch and ctrl with the wheel for the app's zoom. An
// open picture takes them on itself, and beside it they do nothing.
func (a *App) zoomInput(ev ui.InputEvent) bool {
	if a.pictureOpen() && (ev.Kind == ui.InputZoom || ev.Kind == ui.InputScroll && ev.Mods&(ui.Ctrl|ui.Super) != 0) {
		return true
	}
	return a.zoom.Input(ev, a.zoomAnchor)
}
