package shell

// gfx.go: the indicators' vector drawings. They move with Painter.Now and
// ask for the next frame (AnimationFrameRate) only while they move, so an
// idle window paints nothing.

import (
	"math"

	"github.com/egoist/mygo/ui"
)

const animFPS = 30

// arcPath is the arc of a circle from a0 to a1, in turns clockwise from 12
// o'clock (0.25 is 3 o'clock).
func arcPath(cx, cy, r, a0, a1 float32) *ui.Path {
	var p ui.Path
	n := max(2, int(math.Ceil(float64((a1-a0)*64))))
	for i := 0; i <= n; i++ {
		a := float64(a0+(a1-a0)*float32(i)/float32(n)) * 2 * math.Pi
		x, y := cx+r*float32(math.Sin(a)), cy-r*float32(math.Cos(a))
		if i == 0 {
			p.MoveTo(x, y)
		} else {
			p.LineTo(x, y)
		}
	}
	return &p
}

func fade(c ui.Color, a uint8) ui.Color { c.A = a; return c }

// spinner is a ring with an arc running round it, growing and shrinking
// as it goes: the working indicator. Static, an empty ring, when !on.
func spinner(c *ui.Context, key string, size float32, col ui.Color, on bool) ui.Element {
	return ui.Box(c.Key(key)).Width(size).Height(size).Draw(func(p *ui.Painter, r ui.Rect) {
		paintSpinner(p, r, col, on)
	})
}

func paintSpinner(p *ui.Painter, r ui.Rect, col ui.Color, on bool) {
	cx, cy := r.X+r.W/2, r.Y+r.H/2
	w := max(1.5, min(r.W, r.H)/7)
	rad := min(r.W, r.H)/2 - w/2
	var ring ui.Path
	ring.Circle(cx, cy, rad)
	p.StrokePath(&ring, w, fade(col, 60))
	if !on {
		return
	}
	t := float64(p.Now().UnixMilli()%1400) / 1400
	head := float32(t)
	// The arc breathes between a fifth and a half of the ring.
	span := 0.2 + 0.3*float32(0.5-0.5*math.Cos(t*4*math.Pi))
	p.StrokePath(arcPath(cx, cy, rad, head, head+span), w, col)
	p.AnimationFrameRate(animFPS)
}

// pulseDot is a dot with a ring swelling out of it and fading: a group at
// work, in the tree.
func pulseDot(p *ui.Painter, cx, cy, r float32, col ui.Color) {
	t := float64(p.Now().UnixMilli()%1600) / 1600
	var halo ui.Path
	halo.Circle(cx, cy, r*(1+1.6*float32(t)))
	p.FillPath(&halo, fade(col, uint8(110*(1-t))))
	var dot ui.Path
	dot.Circle(cx, cy, r)
	p.FillPath(&dot, col)
	p.AnimationFrameRate(animFPS)
}

// gauge is a ring filled clockwise from 12 o'clock to frac, easing to a
// new value rather than jumping. shown holds the value drawn last.
func gauge(c *ui.Context, key string, size float32, frac float64, col, track ui.Color, shown *float32) ui.Element {
	return ui.Box(c.Key(key)).Width(size).Height(size).Draw(func(p *ui.Painter, r ui.Rect) {
		want := float32(max(0, min(frac, 1)))
		if d := want - *shown; d > 0.002 || d < -0.002 {
			*shown += d * 0.25
			p.AnimationFrameRate(animFPS)
		} else {
			*shown = want
		}
		cx, cy := r.X+r.W/2, r.Y+r.H/2
		w := max(2, min(r.W, r.H)/5)
		rad := min(r.W, r.H)/2 - w/2
		var ring ui.Path
		ring.Circle(cx, cy, rad)
		p.StrokePath(&ring, w, track)
		if *shown > 0.001 {
			p.StrokePath(arcPath(cx, cy, rad, 0, *shown), w, col)
		}
	})
}

// sparkline is a series as a filled area under a line, newest on the
// right, scaled to its own peak (at least floor).
func sparkline(c *ui.Context, key string, w, h float32, vals []float64, floor float64, col ui.Color) ui.Element {
	return ui.Box(c.Key(key)).Width(w).Height(h).Draw(func(p *ui.Painter, r ui.Rect) {
		if len(vals) < 2 {
			return
		}
		peak := floor
		for _, v := range vals {
			peak = max(peak, v)
		}
		x := func(i int) float32 { return r.X + r.W*float32(i)/float32(len(vals)-1) }
		y := func(v float64) float32 { return r.Y + r.H - 1 - (r.H-2)*float32(v/peak) }
		var line, area ui.Path
		area.MoveTo(r.X, r.Y+r.H)
		for i, v := range vals {
			if i == 0 {
				line.MoveTo(x(i), y(v))
			} else {
				line.LineTo(x(i), y(v))
			}
			area.LineTo(x(i), y(v))
		}
		area.LineTo(r.X+r.W, r.Y+r.H).Close()
		p.FillPath(&area, fade(col, 55))
		p.StrokePath(&line, 1.5, col)
	})
}
