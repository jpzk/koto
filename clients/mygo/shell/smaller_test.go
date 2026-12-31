package shell

import (
	"bytes"
	"errors"
	"image"
	"image/color"
	"image/jpeg"
	"math/rand/v2"
	"testing"
	"time"

	"koto/clients/mygo/backend"
	"koto/clients/mygo/backend/dirtyimg"
)

// largePhoto is a jpeg over the size that is made smaller, turned as EXIF
// orientation 6 says and with a place in it.
func largePhoto(t testing.TB) []byte {
	t.Helper()
	r := rand.New(rand.NewPCG(1, 2))
	m := image.NewRGBA(image.Rect(0, 0, 2600, 1300))
	for y := range 1300 {
		for x := range 2600 {
			n := uint8(r.IntN(40))
			m.SetRGBA(x, y, color.RGBA{60 + n, 90 + n, 120 + n, 255})
		}
	}
	var b bytes.Buffer
	if err := jpeg.Encode(&b, m, &jpeg.Options{Quality: 90}); err != nil {
		t.Fatal(err)
	}
	p := append([]byte("Exif\x00\x00"), dirtyimg.EXIF(6)...)
	out := append([]byte{0xff, 0xd8, 0xff, 0xe1, byte((len(p) + 2) >> 8), byte(len(p) + 2)}, p...)
	return append(out, b.Bytes()[2:]...)
}

func (h *harness) attachPhoto(data []byte) {
	h.t.Helper()
	if err := h.app.Attach("photo.jpg", data); err != nil {
		h.t.Fatal(err)
	}
	h.tt.Frame()
}

func (h *harness) made() {
	h.t.Helper()
	h.drainUntil("made smaller", func() bool { return h.app.attach != nil && !h.app.attach.small.busy })
	h.tt.Frame()
}

// A large photo goes smaller, "Original" is a choice of this one message, and
// neither carries the place.
func TestSmallerSend(t *testing.T) {
	h, got := imgHarness(t)
	data := largePhoto(t)
	for _, original := range []bool{false, true, false} {
		h.attachPhoto(data)
		h.made()
		at := h.app.attach
		h.want(kBytes(len(at.small.sm.img.Data())))
		h.want("was " + kBytes(len(at.small.orig.img.Data())))
		if at.w != 1080 || at.h != 2160 {
			t.Errorf("the chip says %dx%d", at.w, at.h)
		}
		if original {
			h.click("Send the original picture")
			h.tt.Frame()
			h.want(kBytes(len(at.small.orig.img.Data())))
			h.want("original")
			h.click("Send the smaller picture") // and back, and again
			h.tt.Frame()
			h.click("Send the original picture")
			h.tt.Frame()
		}
		h.click("Send")
		s := <-got
		n := len(s.img.Data())
		if original != (n > len(data)*9/10) || n >= len(data) {
			t.Errorf("original %v: %d of %d bytes", original, n, len(data))
		}
		if bytes.Contains(s.img.Data(), dirtyimg.GPS) || bytes.Contains(s.img.Data(), []byte("MARK")) {
			t.Errorf("original %v: private data was sent", original)
		}
		if h.app.Attached() != "" {
			t.Fatal("still attached")
		}
	}
}

// While it works nothing goes, the page draws on, and Remove ends the work.
func TestSmallerWorking(t *testing.T) {
	h, got := imgHarness(t)
	var stopped = make(chan error, 1)
	h.app.makeSmaller = func(img backend.Image, step func() error) (backend.Image, int, int, error) {
		for {
			if err := step(); err != nil {
				stopped <- err
				return backend.Image{}, 0, 0, err
			}
			time.Sleep(time.Millisecond)
		}
	}
	h.attachPhoto(largePhoto(t))
	h.want("Making it smaller")
	if h.app.canSubmit() || h.app.submitText("look") {
		t.Fatal("it went before it was ready")
	}
	if len(got) != 0 || h.app.Attached() == "" {
		t.Fatal("sent or lost")
	}
	h.click("Remove image")
	select {
	case <-stopped:
	case <-time.After(5 * time.Second):
		t.Fatal("the work goes on after Remove")
	}
	h.app.makeSmaller = backend.Image.Smaller
	h.attachPhoto(largePhoto(t))
	h.made()
	if !h.app.attach.small.made {
		t.Fatal("the next one is not made smaller")
	}
}

// When it fails the chip says so, and the original goes, without its place.
func TestSmallerFails(t *testing.T) {
	h, got := imgHarness(t)
	h.app.makeSmaller = func(backend.Image, func() error) (backend.Image, int, int, error) {
		return backend.Image{}, 0, 0, errors.New("no memory")
	}
	data := largePhoto(t)
	h.attachPhoto(data)
	h.made()
	h.want("not made smaller, the original goes")
	h.wantNot("Send the original picture")
	h.click("Send")
	s := <-got
	if s.img == nil || len(s.img.Data()) < len(data)*9/10 || bytes.Contains(s.img.Data(), dirtyimg.GPS) {
		t.Fatal("not the original without its place")
	}
}

// A small picture and a gif go as they are, at once.
func TestSmallerLeaves(t *testing.T) {
	h, got := imgHarness(t)
	for name, data := range map[string][]byte{"small.png": pngBytes(t, 40, 30), "a.gif": dirtyimg.GIF().Data} {
		if err := h.app.Attach(name, data); err != nil {
			t.Fatal(err)
		}
		h.tt.Frame()
		if h.app.attach.small != nil {
			t.Errorf("%s: worked on", name)
		}
		h.wantNot("Send the original picture")
		want := h.app.attach.img.Data()
		h.click("Send")
		if s := <-got; !bytes.Equal(s.img.Data(), want) {
			t.Errorf("%s: changed", name)
		}
	}
}
