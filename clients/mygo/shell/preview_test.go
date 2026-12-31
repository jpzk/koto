package shell

import (
	"image"
	"testing"

	"koto/clients/mygo/backend"
	"koto/clients/mygo/backend/mock"
	shrink "koto/clients/mygo/picture"
)

// previewLayouts is a chat on a guest that makes previews, desktop and phone.
func previewLayouts(t *testing.T, small, orig *files, fn func(t *testing.T, h *harness)) {
	for _, mobile := range []bool{false, true} {
		t.Run(map[bool]string{false: "desktop", true: "mobile"}[mobile], func(t *testing.T) {
			small.reads, orig.reads = nil, nil
			h := newHarnessWith(t, mock.Options{OnReadFile: orig.read, OnReadPreview: small.read})
			if mobile {
				h.tt.SetSize(390, 844)
				h.app.OpenChat()
			}
			h.tt.Frame()
			fn(t, h)
		})
	}
}

// The chat asks for the preview only. Opening it fetches the original, and the
// preview shows until that is there.
func TestPreviewThenOriginal(t *testing.T) {
	small := &files{data: map[string][]byte{"a/photo.jpg": pngBytes(t, 960, 640)}}
	orig := &files{data: map[string][]byte{"a/photo.jpg": pngBytes(t, 2400, 1600)}, hold: make(chan struct{})}
	previewLayouts(t, small, orig, func(t *testing.T, h *harness) {
		it := h.agent("i1", "![the photo](a/photo.jpg)")
		h.loaded(it)
		if small.count() != 1 || orig.count() != 0 {
			t.Fatalf("%d previews and %d originals fetched for the chat", small.count(), orig.count())
		}
		h.tt.Frame()
		h.click("Open image the photo")
		h.tt.Frame()
		h.want("Loading the original")
		h.want("Picture")
		if v := h.app.view; v.shown() != it.slots[0].pic.bmp || h.app.ViewerState() != "loading" {
			t.Fatalf("not the preview, state %s", h.app.ViewerState())
		}
		h.app.view.zoom.step(2) // zoomed while it loads
		h.tt.Frame()
		z := h.app.view.zoom
		wide := z.w * z.fit()
		orig.hold <- struct{}{}
		h.drainUntil("the original", func() bool { return h.app.ViewerState() == "image" })
		h.tt.Frame()
		h.wantNot("Loading the original")
		if w, hh := h.app.view.shown().Size(); w != 2400 || hh != 1600 || orig.count() != 1 {
			t.Errorf("shows %dx%d after %d reads", w, hh, orig.count())
		}
		if n := h.app.view.zoom; n.k != z.k || n.x != z.x || n.y != z.y || n.w*n.fit() != wide {
			t.Errorf("the view moved: %+v, was %+v", n, z)
		}
		// The chat still has its picture.
		h.tt.Frame()
		h.app.closeViewer()
		h.tt.Frame()
		h.want("Open image the photo")
	})
}

// When the original does not come, the preview stays and a line says why.
func TestPreviewOriginalFails(t *testing.T) {
	small := &files{data: map[string][]byte{"a/photo.jpg": pngBytes(t, 960, 640)}}
	for want, orig := range map[string]*files{
		"file gone":       {},
		"VM stopped":      {errs: map[string]error{"a/photo.jpg": backend.ErrVMStopped}},
		"too many pixels": {data: map[string][]byte{"a/photo.jpg": pngHeader(9000, 9000)}},
	} {
		previewLayouts(t, small, orig, func(t *testing.T, h *harness) {
			h.loaded(h.agent("i1", "![the photo](a/photo.jpg)"))
			h.tt.Frame()
			h.click("Open image the photo")
			h.drainUntil("the answer", func() bool { return !h.app.view.loading })
			h.want("This is the small preview. The original: " + want)
			if h.app.view.shown() == nil {
				t.Error("the preview is gone")
			}
		})
	}
}

// A guest, daemon or koto web without previews answers with the file itself: it
// shows as before, also when it is broken.
func TestPreviewOldGuest(t *testing.T) {
	f := &files{data: map[string][]byte{"a/photo.jpg": pngBytes(t, 2400, 1600), "a/bad.png": []byte("\x89PNG\r\n\x1a\nbad")}}
	previewLayouts(t, f, f, func(t *testing.T, h *harness) {
		it := h.agent("i1", "![the photo](a/photo.jpg)\n![bad](a/bad.png)")
		h.loaded(it)
		if p := it.slots[0].pic; p.state != picShown || p.w != 2400 || p.h != 1600 {
			t.Errorf("state %v, %dx%d", p.state, p.w, p.h)
		}
		if p := it.slots[1].pic; p.state != picFailed || imageReason(p.err) != "broken image" {
			t.Errorf("the broken one: state %v, %v", p.state, p.err)
		}
	})
}

// A preview has the same room in the chat as its original, so nothing in the
// chat depends on which of the two came.
func TestPreviewSameRoom(t *testing.T) {
	box := image.Pt(2*colW, 2*imageMaxH) // fcguest/preview.go
	for _, s := range [][2]int{{4032, 3024}, {3024, 4032}, {1920, 1080}, {1290, 2796}, {5120, 1440}, {1440, 9000}, {8000, 700}, {1600, 900}} {
		w, h := shrink.FitBox(s[0], s[1], box)
		for _, room := range [][2]float32{{colW - 32, imageMaxH}, {358, imageMaxHPhone}, {288, imageMaxHPhone}} {
			ow, oh := fitImage(s[0], s[1], room[0], room[1])
			pw, ph := fitImage(w, h, room[0], room[1])
			if d := max(ow-pw, pw-ow, oh-ph, ph-oh); d > 0.5 {
				t.Errorf("%v in %v: %vx%v, its preview %dx%d %vx%v", s, room, ow, oh, w, h, pw, ph)
			}
		}
	}
}
