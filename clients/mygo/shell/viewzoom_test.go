package shell

import (
	"context"
	"image"
	"image/png"
	"io"
	"math"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"koto/clients/mygo/backend"
	"koto/clients/mygo/backend/mock"
)

// picHarness is a phone with a wide picture open: 1200x800 on 390 across.
func picHarness(t *testing.T, store Store) *harness {
	t.Helper()
	f := &files{data: map[string][]byte{"shot.png": pngBytes(t, 1200, 800), "big.png": pngBytes(t, 6000, 200), "notes.md": []byte("hello")}}
	read := func(ctx context.Context, group, path string) (backend.File, error) {
		file, err := f.read(ctx, group, path)
		if strings.HasSuffix(path, ".md") {
			file.Mime = "text/markdown"
		}
		return file, err
	}
	h := newHarnessWith(t, mock.Options{OnReadFile: read})
	h.app.SetZoom(NewZoom(store))
	h.tt.SetSize(390, 844)
	h.app.OpenChat()
	h.tt.Frame()
	h.openPic("shot.png")
	return h
}

func (h *harness) openPic(path string) {
	h.t.Helper()
	h.app.OpenPath(path)
	h.drainUntil("picture", func() bool { return h.app.ViewerState() == "image" })
	h.tt.Frame()
}

// pic is where the picture is in the window, view the room it has.
func (h *harness) pic() (pic, view ui.Rect) {
	h.t.Helper()
	h.tt.Frame()
	view, ok := h.tt.Find("Picture")
	if !ok || view.W <= 0 {
		h.t.Fatalf("no picture; texts %q", h.tt.Texts())
	}
	pic = h.app.view.zoom.place()
	pic.X, pic.Y = pic.X+view.X, pic.Y+view.Y
	return pic, view
}

func (h *harness) wantK(want float32) {
	h.t.Helper()
	h.tt.Frame()
	if got := h.app.view.zoom.k; !within(got, want, 0.01) {
		h.t.Fatalf("picture at %v times fit, want %v", got, want)
	}
}

func within(a, b, by float32) bool { return math.Abs(float64(a-b)) <= float64(by) }

// sameRect: float rounding is no move.
func sameRect(a, b ui.Rect) bool {
	return within(a.X, b.X, 0.01) && within(a.Y, b.Y, 0.01) && within(a.W, b.W, 0.01) && within(a.H, b.H, 0.01)
}

// under is the point of the picture, 0 to 1, that shows at x, y.
func (h *harness) under(x, y float32) (u, v float32) {
	r, _ := h.pic()
	return (x - r.X) / r.W, (y - r.Y) / r.H
}

// wantUnder checks that u, v of the picture shows at x, y, within a DIP.
func (h *harness) wantUnder(what string, x, y, u, v float32) {
	h.t.Helper()
	r, _ := h.pic()
	if gx, gy := r.X+u*r.W, r.Y+v*r.H; !within(gx, x, 1) || !within(gy, y, 1) {
		h.t.Fatalf("%s: that point shows at %v,%v, want %v,%v", what, gx, gy, x, y)
	}
}

// spread has two fingers go apart (or together) around x, y, sideways, in
// steps, and stay down.
func (h *harness) spread(x, y, from, to float32) {
	h.tt.TouchDown(1, x-from/2, y)
	h.tt.TouchDown(2, x+from/2, y)
	for i := 1; i <= 4; i++ {
		d := from + (to-from)*float32(i)/4
		h.tt.TouchMove(1, x-d/2, y)
		h.tt.TouchMove(2, x+d/2, y)
	}
}

func (h *harness) lift(ids ...uint64) {
	for _, id := range ids {
		h.tt.TouchCancel(id)
	}
}

func (h *harness) fingerTap(x, y float32) {
	h.tt.TouchDown(7, x, y)
	h.tt.Advance(50 * time.Millisecond)
	h.tt.TouchUp(7, x, y)
}

// Two fingers zoom around the point between them, and carry it along.
func TestPicturePinchAroundFingers(t *testing.T) {
	h := picHarness(t, nil)
	r, view := h.pic()
	if !within(r.W, view.W, 0.1) || !within(r.H, view.W*800/1200, 0.1) || !within(r.Y-view.Y, view.Y+view.H-r.Y-r.H, 0.1) {
		t.Fatalf("a new picture does not fit: %v in %v", r, view)
	}
	x, y := view.X+120, view.Y+view.H/2-20
	u, v := h.under(x, y)
	// 4 times, so that the picture is larger than the view both ways.
	h.spread(x, y, 60, 240)
	h.wantK(4)
	h.wantUnder("zoomed at the fingers", x, y, u, v)
	// Both go right: what is between them goes with them.
	h.tt.TouchMove(1, x-120+20, y)
	h.tt.TouchMove(2, x+120+20, y)
	h.wantK(4)
	h.wantUnder("moved with both", x+20, y, u, v)
	h.lift(1, 2)
}

// Out to fit and no further, in to 5 times fit, or to the picture's own
// pixels where that is more.
func TestPicturePinchLimits(t *testing.T) {
	h := picHarness(t, nil)
	_, view := h.pic()
	x, y := view.X+view.W/2, view.Y+view.H/2
	h.spread(x, y, 200, 50)
	h.wantK(1)
	h.lift(1, 2)
	for range 3 {
		h.spread(x, y, 60, 300)
		h.lift(1, 2)
	}
	h.wantK(picMaxZoom)
	h.spread(x, y, 300, 20)
	h.lift(1, 2)
	h.wantK(1)

	h.openPic("big.png") // 6000 wide: its pixels are more than 5 times fit
	h.tt.SetScale(3)
	for range 3 {
		h.spread(x, y, 60, 300)
		h.lift(1, 2)
	}
	if r, _ := h.pic(); !within(r.W, 2000, 1) {
		t.Fatalf("at 3 device pixels a DIP 6000 pixels are %v wide, want 2000", r.W)
	}
}

// One finger moves a zoomed picture, up to its edges.
func TestPictureMoveAndEdges(t *testing.T) {
	h := picHarness(t, nil)
	_, view := h.pic()
	x, y := view.X+view.W/2, view.Y+view.H/2
	h.tt.TouchDown(1, x, y) // at fit there is nowhere to go
	before, _ := h.pic()
	h.tt.TouchMove(1, x+100, y+100)
	if r, _ := h.pic(); !sameRect(r, before) {
		t.Fatalf("moved at fit: %v, was %v", r, before)
	}
	h.lift(1)

	h.app.view.zoom.step(4.5)
	u, v := h.under(x, y)
	h.tt.TouchDown(1, x, y)
	h.tt.TouchMove(1, x+40, y-25)
	h.wantUnder("one finger", x+40, y-25, u, v)
	h.tt.TouchMove(1, x+5000, y+5000)
	if r, _ := h.pic(); !within(r.X, view.X, 0.1) || !within(r.Y, view.Y, 0.1) {
		t.Fatalf("past the top left edges: %v in %v", r, view)
	}
	h.tt.TouchMove(1, x-9000, y-9000)
	if r, _ := h.pic(); !within(r.X+r.W, view.X+view.W, 0.1) || !within(r.Y+r.H, view.Y+view.H, 0.1) {
		t.Fatalf("past the bottom right edges: %v in %v", r, view)
	}
	h.lift(1)
}

// A double tap goes closer to what was tapped, the next one back to fit. Two
// slow taps, or taps far apart, do nothing.
func TestPictureDoubleTap(t *testing.T) {
	h := picHarness(t, nil)
	_, view := h.pic()
	x, y := view.X+130, view.Y+view.H/2
	u, v := h.under(x+8, y)
	h.fingerTap(x, y)
	h.tt.Advance(time.Second)
	h.fingerTap(x, y)
	h.tt.Advance(100 * time.Millisecond)
	h.fingerTap(x+100, y)
	h.wantK(1)
	h.tt.Advance(time.Second)
	h.fingerTap(x, y)
	h.tt.Advance(100 * time.Millisecond)
	h.fingerTap(x+8, y) // fingers do not hit the same spot
	h.wantK(picTapZoom)
	h.wantUnder("tapped point", x+8, y, u, v)
	h.tt.Advance(time.Second)
	h.fingerTap(x, y)
	h.tt.Advance(100 * time.Millisecond)
	h.fingerTap(x, y)
	h.wantK(1)
}

// A picture opens at fit, whatever the one before was at.
func TestPictureOpensAtFit(t *testing.T) {
	h := picHarness(t, nil)
	_, view := h.pic()
	h.spread(view.X+100, view.Y+view.H/2, 60, 200)
	h.lift(1, 2)
	if !h.app.view.zoom.zoomed() {
		t.Fatal("the pinch did not zoom")
	}
	h.openPic("shot.png")
	h.wantK(1)
	if r, view := h.pic(); !within(r.W, view.W, 0.1) {
		t.Fatalf("not at fit: %v in %v", r, view)
	}
}

// A finger that lifts, or lands, moves nothing; the other goes on from where
// it is.
func TestPictureFingerLifted(t *testing.T) {
	h := picHarness(t, nil)
	_, view := h.pic()
	x, y := view.X+view.W/2, view.Y+view.H/2
	h.spread(x, y, 60, 180)
	before, _ := h.pic()
	h.tt.TouchUp(1, x-90, y)
	if r, _ := h.pic(); !sameRect(r, before) {
		t.Fatalf("jumped as a finger lifted: %v, was %v", r, before)
	}
	u, v := h.under(x+90, y)
	h.tt.TouchMove(2, x+70, y)
	h.wantUnder("the finger left", x+70, y, u, v)
	before, _ = h.pic()
	h.tt.TouchDown(3, x-100, y+40)
	if r, _ := h.pic(); !sameRect(r, before) {
		t.Fatalf("jumped as a finger landed: %v, was %v", r, before)
	}
	h.lift(2, 3)
}

// Turning the phone keeps the picture in its bounds and the same place in
// the middle; the header stays.
func TestPictureRotate(t *testing.T) {
	h := picHarness(t, nil)
	_, view := h.pic()
	head, _ := h.tt.Find("Back")
	h.spread(view.X+view.W/2, view.Y+view.H/2, 50, 200)
	h.lift(1, 2)
	h.tt.TouchDown(1, 200, 400)
	h.tt.TouchMove(1, 150, 400)
	h.lift(1)
	if got, _ := h.tt.Find("Back"); got != head {
		t.Fatalf("Back at %v, was %v", got, head)
	}
	u, v := h.under(view.X+view.W/2, view.Y+view.H/2)
	h.tt.SetSize(844, 390)
	r, view := h.pic()
	if view.W < 800 {
		t.Fatalf("view %v after turning", view)
	}
	h.wantUnder("middle", view.X+view.W/2, view.Y+view.H/2, u, v)
	if r.X > view.X+0.1 || r.X+r.W < view.X+view.W-0.1 || r.Y > view.Y+0.1 || r.Y+r.H < view.Y+view.H-0.1 {
		t.Fatalf("%v leaves room in %v", r, view)
	}
	h.click("Back")
	if h.app.ViewerState() != "" {
		t.Error("Back does not close it")
	}
}

// The buttons do it without a pinch.
func TestPictureButtons(t *testing.T) {
	h := picHarness(t, nil)
	for _, l := range []string{"Zoom out", "Fit to screen", "Zoom in"} {
		if r, ok := h.tt.Find(l); !ok || r.W < TouchTarget || r.H < TouchTarget || r.X+r.W > 390 {
			t.Fatalf("%s: %v %v", l, r, ok)
		}
	}
	h.click("Zoom in")
	h.wantK(1.5)
	h.click("Zoom in")
	h.wantK(2.25)
	h.click("Zoom out")
	h.wantK(1.5)
	h.click("Zoom in")
	h.click("Fit to screen")
	h.wantK(1)
	for range 5 {
		if h.app.view.zoom.k < picMaxZoom {
			h.click("Zoom in")
		}
	}
	h.wantK(picMaxZoom)
}

// On the desktop a touchpad pinch, ctrl with the wheel, a double click and a
// drag do the same.
func TestPictureDesktop(t *testing.T) {
	h := picHarness(t, nil)
	h.tt.SetSize(1100, 720)
	h.openPic("shot.png")
	_, view := h.pic()
	x, y := view.X+view.W/3, view.Y+view.H/2
	u, v := h.under(x, y)
	h.tt.Pinch(x, y, 2)
	h.wantK(2)
	h.wantUnder("touchpad", x, y, u, v)
	h.tt.HoldModifiers(ui.Ctrl)
	h.tt.Wheel(x, y, 0, -120)
	h.tt.HoldModifiers(0)
	h.wantK(3)
	h.tt.Press(x, y)
	h.tt.Move(x+30, y+10)
	h.tt.Release(x+30, y+10)
	h.wantUnder("dragged", x+30, y+10, u, v)
	h.tt.Advance(time.Second)
	h.tt.ClickAt(x, y)
	h.tt.ClickAt(x, y)
	h.wantK(1)
	if got := h.app.Zoom().Value(); got != 1 {
		t.Fatalf("app zoom %v", got)
	}
}

// A pinch over an open picture is the picture's: the app's zoom and what is
// stored of it stay. In the chat it zooms the app as before. Fingers come to
// the viewer as touches; the app hears of them as InputZoom (Safari) or
// through Pinch (Android, zoom_js.go).
func TestPicturePinchLeavesAppZoom(t *testing.T) {
	store := MemStore{ZoomKey: "1.1"}
	h := picHarness(t, store)
	same := func(what string) {
		t.Helper()
		h.wantZoom(1.1)
		if store[ZoomKey] != "1.1" {
			t.Fatalf("%s: stored %q", what, store[ZoomKey])
		}
	}
	_, view := h.pic()
	x, y := view.X+view.W/2, view.Y+view.H/2

	h.tt.Pinch(x, y, 1.5) // Safari, before the fingers are known
	same("gesture")
	h.wantK(1.5)
	h.tt.Pinch(x, 10, 1.5) // beside the picture, on the header
	same("gesture on the header")
	h.wantK(1.5)

	h.tt.TouchDown(1, x-30, y)
	h.tt.TouchDown(2, x+30, y)
	h.tt.TouchMove(1, x-60, y)
	h.tt.TouchMove(2, x+60, y)
	h.tt.Pinch(x, y, 2) // Safari says it twice
	h.app.Pinch(2)      // Android's listener
	same("two fingers")
	h.wantK(3)
	h.lift(1, 2)

	h.app.CloseViewer()
	h.tt.Frame()
	h.tt.Pinch(x, y, 1.2)
	h.wantZoom(1.1 * 1.2)
	h.app.Pinch(1.25)
	h.tt.Frame()
	if got := h.app.Zoom().Value(); !within(got, 1.65, 0.001) || store[ZoomKey] != "1.65" {
		t.Fatalf("in the chat: app zoom %v, stored %q, want 1.65", got, store[ZoomKey])
	}
	// A text file is no picture: it zooms with the app.
	h.app.OpenPath("notes.md")
	h.drainUntil("text", func() bool { return h.app.ViewerState() == "text" })
	h.tt.Pinch(x, y, 1/1.65)
	if got := h.app.Zoom().Value(); !within(got, 1, 0.001) {
		t.Fatalf("over a text file: app zoom %v, want 1", got)
	}
}

// The arrows move a zoomed picture, on the desktop too, and stop at its edges.
func TestPictureArrowKeys(t *testing.T) {
	h := picHarness(t, nil)
	h.tt.SetSize(1100, 720)
	h.openPic("shot.png")
	before, view := h.pic()
	h.tt.Key(0, ui.KeyRight) // at fit there is nowhere to go
	if r, _ := h.pic(); !sameRect(r, before) {
		t.Fatalf("moved at fit: %v, was %v", r, before)
	}
	h.app.view.zoom.step(2)
	x, y := view.X+view.W/2, view.Y+view.H/2
	u, v := h.under(x, y)
	h.tt.Key(0, ui.KeyRight)
	h.tt.Key(0, ui.KeyDown)
	h.wantUnder("right and down", x-picKey, y-picKey, u, v)
	h.tt.Key(0, ui.KeyLeft)
	h.tt.Key(0, ui.KeyUp)
	h.wantUnder("left and up", x, y, u, v)
	for range 10 {
		h.tt.Key(0, ui.KeyLeft)
	}
	if r, view := h.pic(); !within(r.X, view.X, 0.1) {
		t.Fatalf("past the left edge: %v in %v", r, view)
	}
}

// A corner of a zoomed picture draws every size that zooming out needs. MyGo
// drops the texture of a size that is not drawn for a while, and making it
// again decodes the file. The renderer of the tests has no textures: there a
// size decodes when it is first drawn after the pixels went.
func TestPictureCornerKeepsSizes(t *testing.T) {
	var decodes atomic.Int32
	const magic = "KOTO-COUNTED"
	image.RegisterFormat("counted", magic, func(r io.Reader) (image.Image, error) {
		decodes.Add(1)
		if _, err := io.CopyN(io.Discard, r, int64(len(magic))); err != nil {
			return nil, err
		}
		return png.Decode(r)
	}, nil)
	h := picHarness(t, nil)
	img, err := ui.DecodeBitmap(append([]byte(magic), pngBytes(t, 1200, 800)...))
	if err != nil {
		t.Fatal(err)
	}
	h.app.view.img = img
	h.app.view.zoom.step(picMaxZoom)
	h.tt.Frame()
	h.tt.TouchDown(1, 200, 400)
	h.tt.TouchMove(1, 5000, 5000)
	img.ReleasePixels()
	decodes.Store(0)
	for i := range 3 { // about the top left corner; a frame draws what moved
		h.tt.TouchMove(1, 900-float32(i), 5000)
		h.tt.TouchMove(1, 5000, 5000)
		h.tt.Image()
	}
	h.lift(1)
	if r, view := h.pic(); !within(r.X, view.X, 0.1) || !within(r.Y, view.Y, 0.1) {
		t.Fatalf("not in the corner: %v in %v", r, view)
	}
	if decodes.Load() == 0 {
		t.Fatal("nothing was drawn in the corner")
	}
	decodes.Store(0)
	h.click("Fit to screen")
	h.wantK(1)
	h.tt.Image()
	if n := decodes.Load(); n != 0 {
		t.Errorf("back to fit decoded the file %d times: the corner did not draw all sizes", n)
	}
}
