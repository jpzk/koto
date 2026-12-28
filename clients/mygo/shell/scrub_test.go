package shell

import (
	"math"
	"slices"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
)

// scrubbed runs fn with a video of a minute open, playing at 10 s, and a
// slow player. at is the window point of a time on its bar.
func scrubbed(t *testing.T, fn func(t *testing.T, h *harness, p *fakePlayer, d *dragScroll, it *item, at func(sec float64) (x, y float32))) {
	videoLayouts(t, func(t *testing.T, h *harness, p *fakePlayer, f *files, d *dragScroll, mobile bool) {
		it := h.agent("v1", filler(40)+"out/a.webm")
		h.click("Play video a.webm")
		h.ready(p)
		p.st.Pos = 10 * time.Second
		p.tell()
		h.tt.Frame()
		p.calls, p.slow = nil, true
		s := h.video(it, 0).Seek
		fn(t, h, p, d, it, func(sec float64) (float32, float32) {
			const pad = 10 // half the knob
			return s[0] + pad + (s[2]-2*pad)*float32(sec/60), s[1] + s[3]/2
		})
	})
}

func about(a, b float64) bool { return math.Abs(a-b) < 0.5 }

// reported has the player say where it is, on its own.
func (h *harness) reported(p *fakePlayer, sec float64) {
	p.st.Pos = seconds(sec)
	p.tell()
	h.tt.Frame()
}

func (h *harness) bar(want float64) {
	h.t.Helper()
	if got := h.app.video.pos; !about(got, want) {
		h.t.Errorf("the bar is at %v, want %v", got, want)
	}
	h.want(clock(seconds(h.app.video.pos)) + " / 1:00")
}

func (p *fakePlayer) sought(t *testing.T, want ...float64) {
	t.Helper()
	if !slices.EqualFunc(p.seeks, want, about) || p.over != 0 {
		t.Fatalf("seeks %v, want %v; %d while another was under way", p.seeks, want, p.over)
	}
}

// The picture follows with one seek at a time, always to the newest place,
// and ends exactly where the bar was let go.
func TestScrubFollows(t *testing.T) {
	scrubbed(t, func(t *testing.T, h *harness, p *fakePlayer, d *dragScroll, it *item, at func(float64) (float32, float32)) {
		h.tt.Press(at(12))
		h.tt.Frame()
		p.sought(t, 12)
		for s := 13.0; s <= 30; s++ { // long past the pace, but none is done
			h.tt.Move(at(s))
			h.tt.Advance(50 * time.Millisecond)
			h.bar(s)
		}
		p.sought(t, 12)
		p.arrive()
		h.tt.Frame()
		p.sought(t, 12, 30) // none of those between
		p.arrive()          // at once: the next waits for the pace
		h.tt.Move(at(33))
		h.tt.Frame()
		h.tt.Move(at(35))
		h.tt.Frame()
		p.sought(t, 12, 30)
		h.tt.Advance(scrubEvery)
		p.sought(t, 12, 30, 35)
		h.tt.Move(at(40))
		h.tt.Release(at(42))
		h.tt.Frame()
		h.bar(42)
		p.sought(t, 12, 30, 35)
		p.arrive()
		h.tt.Frame()
		p.sought(t, 12, 30, 35, 42)
		if got, want := p.seeks[3], h.app.video.pos; math.Abs(got-want) > 1e-6 {
			t.Errorf("the last seek went to %v, the bar is at %v", got, want)
		}
		p.arrive()
		h.tt.Advance(time.Second)
		p.sought(t, 12, 30, 35, 42)
		h.reported(p, 43)
		h.bar(43)
	})
}

// However quick the browser, a drag asks about five times a second.
func TestScrubPace(t *testing.T) {
	scrubbed(t, func(t *testing.T, h *harness, p *fakePlayer, d *dragScroll, it *item, at func(float64) (float32, float32)) {
		p.slow = false
		h.tt.Press(at(1))
		for i := range 200 { // 2 s
			h.tt.Move(at(1 + float64(i)/4))
			h.tt.Advance(10 * time.Millisecond)
		}
		if n := len(p.seeks); n < 8 || n > 11 {
			t.Errorf("%d seeks in 2 s", n)
		}
		h.tt.Release(at(55))
		h.tt.Frame()
		if last := p.seeks[len(p.seeks)-1]; !about(last, 55) {
			t.Errorf("ended at %v", last)
		}
	})
}

// A playing video is paused while it is dragged and plays on after the last
// seek has started; a paused one stays paused.
func TestScrubPlaysOn(t *testing.T) {
	scrubbed(t, func(t *testing.T, h *harness, p *fakePlayer, d *dragScroll, it *item, at func(float64) (float32, float32)) {
		h.tt.Press(at(20))
		h.tt.Frame()
		h.tt.Move(at(30))
		h.tt.Frame()
		if want := []string{"pause", "seek"}; !slices.Equal(p.calls, want) {
			t.Fatalf("dragged: %q", p.calls)
		}
		if s := h.video(it, 0).State; s != "playing" {
			t.Errorf("the button flips to %q", s)
		}
		h.tt.Release(at(30))
		h.tt.Frame()
		if p.st.Playing {
			t.Error("plays before the last seek")
		}
		p.arrive()
		h.tt.Frame()
		if want := []string{"pause", "seek", "seek", "play"}; !slices.Equal(p.calls, want) {
			t.Fatalf("let go: %q", p.calls)
		}
		p.arrive()
		h.tt.Frame()

		h.app.player.Pause()
		h.tt.Advance(time.Second)
		p.calls = nil
		h.tt.Press(at(40))
		h.tt.Frame()
		p.arrive()
		h.tt.Release(at(45))
		h.tt.Advance(time.Second)
		p.arrive()
		h.tt.Advance(time.Second)
		if slices.Contains(p.calls, "play") || p.st.Playing {
			t.Errorf("a paused video: %q", p.calls)
		}
		// Playing on from the very end would start it over.
		h.app.player.Play()
		h.tt.Frame()
		p.calls = nil
		h.tt.Press(at(50))
		h.tt.Release(at(70))
		h.tt.Frame()
		p.arrive()
		h.tt.Frame()
		if slices.Contains(p.calls, "play") || p.seeks[len(p.seeks)-1] != 60 {
			t.Errorf("to the end: %q, %v", p.calls, p.seeks)
		}
	})
}

// What the player says of its position moves the thumb neither in a drag nor
// before the last seek is done.
func TestScrubLateReports(t *testing.T) {
	scrubbed(t, func(t *testing.T, h *harness, p *fakePlayer, d *dragScroll, it *item, at func(float64) (float32, float32)) {
		h.tt.Press(at(20))
		h.tt.Frame()
		h.reported(p, 11)
		h.bar(20)
		h.tt.Move(at(30))
		h.tt.Frame()
		h.reported(p, 11)
		h.bar(30)
		h.tt.Release(at(31))
		h.tt.Frame()
		h.reported(p, 20) // the seek on the way, still under way
		h.bar(31)
		p.arrive()
		h.tt.Frame()
		h.reported(p, 20) // the last one, under way
		h.bar(31)
		p.st.Pos = 31 * time.Second
		p.arrive()
		h.tt.Frame()
		h.reported(p, 32)
		h.bar(32)
	})
}

// A drag whose video closes, is replaced or fails leaves nothing behind.
func TestScrubVideoGone(t *testing.T) {
	for name, leave := range map[string]func(h *harness, p *fakePlayer){
		"session": func(h *harness, p *fakePlayer) { h.app.NextSession() },
		"message": func(h *harness, p *fakePlayer) { h.app.current().items = nil },
		"failed":  func(h *harness, p *fakePlayer) { p.st.Failed = "file gone"; p.tell() },
		"other":   func(h *harness, p *fakePlayer) { h.app.openVideo(&videoSlot{group: "main", path: "out/b.webm"}) },
	} {
		t.Run(name, func(t *testing.T) {
			scrubbed(t, func(t *testing.T, h *harness, p *fakePlayer, d *dragScroll, it *item, at func(float64) (float32, float32)) {
				h.tt.Press(at(20))
				h.tt.Frame()
				h.tt.Move(at(30))
				h.tt.Frame()
				old := p.changed
				leave(h, p)
				h.tt.Frame()
				n := len(p.calls)
				if h.app.video != nil || !slices.Contains(p.calls, "close") {
					t.Fatalf("still open: %q", p.calls)
				}
				old(VideoState{Ready: true, Dur: time.Minute})
				h.tt.Move(at(40))
				h.tt.Release(at(40))
				h.tt.Advance(time.Second)
				if len(p.calls) != n {
					t.Errorf("after it: %q", p.calls[n:])
				}
			})
		})
	}
}

// Scrolled out or covered mid-drag: the drag is over, the video stays paused
// where the bar was, and the pointer still down moves nothing.
func TestScrubShelved(t *testing.T) {
	for name, do := range map[string]func(h *harness, d *dragScroll){
		"scrolled": func(h *harness, d *dragScroll) { h.app.chatLog().pinned = false; d.st.Y = 0 },
		"dialog":   func(h *harness, d *dragScroll) { h.app.ClickLink("http://example.com/x") },
	} {
		t.Run(name, func(t *testing.T) {
			scrubbed(t, func(t *testing.T, h *harness, p *fakePlayer, d *dragScroll, it *item, at func(float64) (float32, float32)) {
				h.tt.Press(at(20))
				h.tt.Frame()
				h.tt.Move(at(30))
				h.tt.Frame()
				y := d.st.Y
				do(h, d)
				h.tt.Frame()
				h.tt.Frame()
				if p.shown || h.app.video == nil || h.app.video.held {
					t.Fatalf("shown %v, video %+v", p.shown, h.app.video)
				}
				h.tt.Move(at(50))
				h.tt.Frame()
				p.arrive()
				h.tt.Frame()
				h.tt.Release(at(50))
				h.tt.Frame()
				p.arrive()
				h.tt.Advance(time.Second)
				p.sought(t, 20, 30)
				if slices.Contains(p.calls, "play") {
					t.Errorf("plays on unseen: %q", p.calls)
				}
				h.app.ConfirmLink(false)
				d.st.Y = y
				h.tt.Frame()
				h.tt.Frame()
				h.bar(30)
				// And the bar works again.
				h.tt.Press(at(5))
				h.tt.Release(at(5))
				h.tt.Frame()
				p.sought(t, 20, 30, 5)
			})
		})
	}
}

// The system takes the finger, far off the bar: that is no place to go to.
func TestScrubCanceled(t *testing.T) {
	scrubbed(t, func(t *testing.T, h *harness, p *fakePlayer, d *dragScroll, it *item, at func(float64) (float32, float32)) {
		p.slow = false
		h.tt.FingerDown(at(20))
		h.tt.Advance(300 * time.Millisecond)
		h.tt.FingerMove(at(30))
		h.tt.Advance(300 * time.Millisecond)
		h.tt.FingerCancel()
		h.tt.Advance(time.Second)
		h.bar(30)
		if last := p.seeks[len(p.seeks)-1]; !about(last, 30) || !p.st.Playing || h.app.video.busy() {
			t.Errorf("seeks %v, playing %v, %+v", p.seeks, p.st.Playing, h.app.video.scrub)
		}
	})
}

// On the phone the bar is a finger high, to its edges, and a drag on it, even
// a crooked one, does not scroll the chat.
func TestScrubTouch(t *testing.T) {
	scrubbed(t, func(t *testing.T, h *harness, p *fakePlayer, d *dragScroll, it *item, at func(float64) (float32, float32)) {
		if !h.app.mobile {
			return
		}
		s := h.video(it, 0).Seek
		if s[3] < 44 {
			t.Fatalf("the bar is %v high", s[3])
		}
		if d.st.MaxY <= 0 {
			t.Fatal("the chat does not scroll")
		}
		p.slow = false
		y := d.st.Y + 200 // room both ways
		h.agent("v2", filler(40))
		d.pinned, d.st.Y = false, y
		h.tt.Frame()
		h.tt.Frame()
		s = h.video(it, 0).Seek
		for _, touch := range []bool{false, true} { // as the browser sends it, as phones do
			for _, off := range []float32{1, s[3] - 1} {
				down, move, up := h.tt.Press, h.tt.Move, h.tt.Release
				if touch {
					down, move, up = h.tt.FingerDown, h.tt.FingerMove, h.tt.FingerUp
				}
				p.seeks = nil
				x, _ := at(10)
				down(x, s[1]+off)
				h.tt.Advance(200 * time.Millisecond)
				for i := range 10 {
					x, _ = at(10 + float64(i+1)*2)
					move(x, s[1]+off-float32(i)*8)
					h.tt.Advance(50 * time.Millisecond)
				}
				up(x, s[1]+off-72)
				h.tt.Advance(time.Second)
				if d.st.Y != y {
					t.Errorf("touch %v at %v: the chat scrolled from %v to %v", touch, off, y, d.st.Y)
				}
				if len(p.seeks) < 3 || !about(p.seeks[len(p.seeks)-1], 30) {
					t.Errorf("touch %v at %v: seeks %v", touch, off, p.seeks)
				}
			}
		}
	})
}

// The arrow keys move by five seconds, without a pause.
func TestScrubKeys(t *testing.T) {
	scrubbed(t, func(t *testing.T, h *harness, p *fakePlayer, d *dragScroll, it *item, at func(float64) (float32, float32)) {
		p.slow = false
		h.tt.Press(at(20))
		h.tt.Release(at(20))
		h.tt.Advance(time.Second)
		p.seeks, p.calls = nil, nil
		for _, k := range []ui.Key{ui.KeyRight, ui.KeyRight, ui.KeyLeft, ui.KeyHome, ui.KeyLeft} {
			h.tt.Key(0, k)
			h.tt.Advance(time.Second)
		}
		p.sought(t, 25, 30, 25, 0)
		if slices.Contains(p.calls, "pause") {
			t.Errorf("calls %q", p.calls)
		}
	})
}
