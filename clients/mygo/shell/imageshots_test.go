package shell

import (
	"bytes"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"math"
	"os"
	"path/filepath"
	"testing"

	"github.com/egoist/mygo/ui"

	"koto/clients/mygo/backend"
	"koto/clients/mygo/backend/mock"
)

// landscape is a made-up photo: sky, sun, hills and a lake, with some grain.
func landscape(w, h int) *image.RGBA {
	m := image.NewRGBA(image.Rect(0, 0, w, h))
	seed := uint32(7)
	for y := range h {
		fy := float64(y) / float64(h)
		for x := range w {
			fx := float64(x) / float64(w)
			seed = seed*1664525 + 1013904223
			n := float64(seed>>24)/255*16 - 8
			r, g, b := 250-150*(1-fy), 170+20*fy, 120+130*(1-fy)
			if d := math.Hypot((fx-0.7)*float64(w)/float64(h), fy-0.33); d < 0.07 {
				r, g, b = 255, 240, 200
			}
			for i, base := range []float64{0.5, 0.62} {
				if fy > base+0.07*math.Sin(fx*(9-3*float64(i))+2*float64(i))+0.02*math.Sin(fx*41) {
					k := float64(i)
					r, g, b = 70-30*k, 95-25*k, 110-50*k
				}
			}
			if fy > 0.8 {
				r, g, b = 90+60*math.Sin(fy*300)*0.2, 120, 150
			}
			c := func(v float64) uint8 { return uint8(max(0, min(255, v+n))) }
			m.SetRGBA(x, y, color.RGBA{c(r), c(g), c(b), 255})
		}
	}
	return m
}

func jpegBytes(t *testing.T, m image.Image, q int) []byte {
	t.Helper()
	var b bytes.Buffer
	if err := jpeg.Encode(&b, m, &jpeg.Options{Quality: q}); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

// TestImageShots draws the chip and the previews to $KOTO_SHOTS/306 and /305,
// phone and desktop, with made-up data. Without it, no test.
func TestImageShots(t *testing.T) {
	dir := os.Getenv("KOTO_SHOTS")
	if dir == "" {
		t.Skip("KOTO_SHOTS is not set")
	}
	photo := jpegBytes(t, landscape(4032, 3024), 95)
	small := jpegBytes(t, landscape(853, 640), 82)
	for _, mobile := range []bool{true, false} {
		size, name := [2]float32{390, 780}, "phone"
		if !mobile {
			size, name = [2]float32{1100, 720}, "desktop"
		}
		hold := make(chan struct{})
		orig := &files{data: map[string][]byte{"out/lake.jpg": photo}, hold: hold}
		pre := &files{data: map[string][]byte{"out/lake.jpg": small}}
		h := newHarnessWith(t, mock.Options{OnReadFile: orig.read, OnReadPreview: pre.read})
		shot := func(issue, what string) {
			h.t.Helper()
			for range 4 {
				h.tt.Frame()
			}
			p := filepath.Join(dir, issue, name+"-"+what+".png")
			if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
				t.Fatal(err)
			}
			f, err := os.Create(p)
			if err != nil {
				t.Fatal(err)
			}
			defer f.Close()
			if err := png.Encode(f, h.tt.Image()); err != nil {
				t.Fatal(err)
			}
		}
		h.tt = ui.NewTester(h.app.View, size[0], size[1])
		h.tt.SetScale(2)
		h.tt.SetDark(true)
		h.tt.Frame()
		if mobile {
			h.app.OpenChat()
		}
		h.tt.Frame()

		// #306
		real, wait := h.app.makeSmaller, make(chan struct{})
		h.app.makeSmaller = func(i backend.Image, step func() error) (backend.Image, int, int, error) {
			<-wait
			return real(i, step)
		}
		if err := h.app.Attach("lake.jpg", photo); err != nil {
			t.Fatal(err)
		}
		shot("306", "1-working")
		close(wait)
		h.made()
		h.drainUntil("the chip's picture", func() bool { return h.app.attach.bmp != nil })
		shot("306", "2-smaller")
		h.click("Send the original picture")
		shot("306", "3-original")
		h.app.attach.small.made, h.app.attach.small.failed = false, true
		shot("306", "4-failed")
		h.click("Remove image")

		// #305
		it := h.agent("lake", "Here is the picture of the lake:\n![The lake in the evening](out/lake.jpg)")
		h.loaded(it)
		shot("305", "1-preview-in-chat")
		h.click("Open image The lake in the evening")
		shot("305", "2-original-loads")
		close(hold)
		h.drainUntil("the original", func() bool { return h.app.ViewerState() == "image" })
		shot("305", "3-original")
	}
}
