package shell

import (
	"time"

	"github.com/egoist/mygo/ui"
)

// Scrubbing: while the seek bar of the open video is dragged the picture
// follows (docs/DESIGN.md, "Videos"). Every seek reads the guest's file, so
// one is under way at a time and the next goes to where the bar is by then.

const (
	scrubEvery = 200 * time.Millisecond // between the starts of two seeks of a drag
	scrubKey   = 5.0                    // seconds an arrow key moves
)

// scrub is the seek bar of the open video and the seeks it asks for.
type scrub struct {
	pos    float64 // the bar, in seconds
	held   bool    // the user drags it
	resume bool    // the video played when the drag began: it plays on after
	want   bool    // a seek to pos is to start
	flying bool    // a seek is under way, to sought
	letGo  bool    // the drag is over: its last seek does not wait for scrubEvery
	// dropped: the drag ended without the pointer letting go. The bar stays
	// until it does.
	dropped bool
	sought  float64
	began   time.Time // when the last seek started
	keys    float64   // what the arrow keys moved since the last frame
}

// busy: the bar is where the user put it, not where the picture is.
func (s *scrub) busy() bool { return s.held || s.want || s.flying }

// end ends a drag where the bar is, which still gets its seek.
func (s *scrub) end() {
	if s.held {
		s.held, s.letGo = false, true
		s.want = s.pos != s.sought
	}
}

// drop is end while the pointer still presses the bar.
func (s *scrub) drop() {
	if s.held {
		s.end()
		s.dropped = true
	}
}

// told takes a state the player reports.
func (v *video) told(st VideoState) {
	v.st = st
	if !st.Seeking {
		v.flying = false
	}
	if !v.busy() {
		v.pos = st.Pos.Seconds()
	}
}

// playing: it plays, or will when the drag is over.
func (v *video) playing() bool { return v.st.Playing || v.resume }

// toggleVideo is a tap on play or pause.
func (a *App) toggleVideo(v *video) {
	switch {
	case v.st.Playing:
		a.player.Pause()
	case v.held || v.want || v.resume:
		v.resume = !v.resume
	default:
		a.player.Play()
	}
}

// seekBar is the bar of the open video, bar high.
func (a *App) seekBar(c *ui.Context, v *video, name string, bar float32) ui.Element {
	dur := v.st.Dur.Seconds()
	was, hi := v.pos, max(dur, 0.1)
	sl := ui.Slider(c.Key("seek"), &v.pos, 0, hi).Label("Position in " + name).Grow(1).Shrink(1).MinWidth(0).Disabled(dur <= 0)
	if a.mobile { // a finger high, looking the same
		tallSlider(c, sl, bar, func() float32 { return float32(v.pos / hi) })
	}
	sl.ObserveInput(func(ev ui.InputEvent) {
		switch {
		case ev.Kind == ui.InputPointerUp && ev.Canceled:
			// Where the pointer is now says nothing.
			v.drop()
		case ev.Kind == ui.InputKeyDown && ev.Mods == 0 && ev.Key == ui.KeyLeft:
			v.keys -= scrubKey
		case ev.Kind == ui.InputKeyDown && ev.Mods == 0 && ev.Key == ui.KeyRight:
			v.keys += scrubKey
		}
	})
	a.scrubVideo(c, v, was, barHeld(sl))
	return sl
}

// barHeld reports whether the pointer drags the bar, on it or off it (Pressed
// is false off it).
func barHeld(e ui.Element) bool {
	b, ok := e.PressedButton()
	return ok && b == 0
}

// scrubVideo runs once a frame, after the slider has moved v.pos from was.
func (a *App) scrubVideo(c *ui.Context, v *video, was float64, pressed bool) {
	keys := v.keys
	v.keys = 0
	switch {
	case v.dropped:
		v.pos, v.dropped = was, pressed
		c.AnimationFrame() // the slider has drawn itself where the pointer is
	case pressed && !v.held:
		v.held, v.letGo, v.sought = true, false, -1
		if v.st.Playing {
			v.resume, v.st.Playing = true, false
			a.player.Pause()
		}
		v.want = v.pos != was
	case v.held:
		if v.pos != was {
			v.want = true
		}
		if !pressed {
			v.end()
		}
	default:
		if keys != 0 { // the slider's own step is a hundredth of the video
			v.pos = max(0, min(was+keys, v.st.Dur.Seconds()))
			c.AnimationFrame()
		}
		if v.pos != was {
			v.want, v.letGo = true, false
		}
	}
	if v.want && !v.flying {
		if wait := scrubEvery - c.Now().Sub(v.began); wait > 0 && !v.letGo {
			c.After(wait)
		} else {
			v.want, v.flying, v.sought, v.began = false, true, v.pos, c.Now()
			v.st.Pos = seconds(v.pos)
			a.player.Seek(v.st.Pos)
		}
	}
	if v.resume && !v.held && !v.want {
		v.resume = false
		// Play at the very end would start it over.
		if seconds(v.pos) < v.st.Dur {
			v.st.Playing = true
			a.player.Play()
		}
	}
}

// tallSlider makes a ui.Slider h high for the finger and draws it as the
// library does, which paints at the top of the box, in its middle. frac is
// where the knob is.
func tallSlider(c *ui.Context, s ui.Element, h float32, frac func() float32) {
	t := c.Theme()
	kw, kh := t.Space(5), t.Space(4)
	var on float32
	if barHeld(s) {
		on = 1
	}
	held := s.Animate("lens", on, 150*time.Millisecond)
	focus := s.FocusVisible()
	s.Height(h).Draw(func(p *ui.Painter, r ui.Rect) {
		th, cy := t.Space(1.5), r.Y+r.H/2
		x := r.X + kw/2 + (r.W-kw)*max(0, min(1, frac()))
		g := 1 + 0.35*held
		k := ui.Rect{X: x - kw*g/2, Y: cy - kh*g/2, W: kw * g, H: kh * g}
		if held > 0 {
			p.Fill(k, ui.RGBA(255, 255, 255, 0.1*held), k.H/2)
		}
		p.Fill(ui.Rect{X: r.X, Y: cy - th/2, W: r.W, H: th}, t.Border, th/2)
		p.Fill(ui.Rect{X: r.X, Y: cy - th/2, W: x - r.X, H: th}, t.Accent, th/2)
		face, rim, drop := ui.RGB(255, 255, 255), ui.RGBA(0, 0, 0, 0.22), ui.RGBA(0, 0, 0, 0.14)
		if t.Dark {
			face, rim, drop = ui.RGB(224, 225, 225), ui.RGBA(0, 0, 0, 0.7), ui.RGBA(0, 0, 0, 0.3)
		}
		rad := k.H / 2
		if held > 0 {
			p.Shadow(k, rad, 0, 8, 14, -3, drop.Alpha(held))
		}
		if held < 1 {
			p.Shadow(k, rad, 0, 0.5, 1, 0, ui.RGBA(0, 0, 0, 0.08*(1-held)))
			p.Shadow(k, rad, 0, 1.5, 7, 0, ui.RGBA(0, 0, 0, 0.1*(1-held)))
			p.Fill(k, face.Alpha(1-held), rad)
		}
		if held > 0 {
			p.Stroke(k, rim.Alpha(held), rad, 1)
			p.Stroke(ui.Rect{X: k.X + 1, Y: k.Y + 1, W: k.W - 2, H: k.H - 2}, ui.RGBA(255, 255, 255, 0.25*held), rad-1, 1)
		}
		if focus {
			p.FocusRing(k, [4]float32{rad, rad, rad, rad})
		}
	})
}
