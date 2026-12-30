package shell

import (
	"context"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/egoist/mygo/ui"

	"koto/clients/mygo/backend"
	"koto/clients/mygo/backend/mock"
)

// another is a second client of the same koto, or the same one after a reload.
func (h *harness) another(mobile bool) *harness {
	h.t.Helper()
	n := &harness{t: h.t, q: make(chan func(), 4096)}
	n.app = New(h.app.be, func(fn func()) { n.q <- fn })
	ctx, cancel := context.WithCancel(context.Background())
	h.t.Cleanup(cancel)
	n.tt = ui.NewTester(n.app.View, 1100, 720)
	n.app.Start(ctx)
	n.drainUntil("the other client's chat", func() bool {
		ch := n.app.current()
		return n.app.loaded && ch != nil && ch.hasUse && ch.turn != ""
	})
	if mobile {
		n.tt.SetSize(390, 844)
		n.app.OpenChat()
	}
	n.tt.Frame()
	return n
}

// A picture that was sent shows in a client that never had its bytes, and opens
// whole with a tap.
func TestSentPictureElsewhere(t *testing.T) {
	layouts(t, func(t *testing.T, h *harness, ch *chat, d *dragScroll, mobile bool) {
		h.drainUntil("turn idle", func() bool { return ch.turn == backend.TurnIdle })
		if err := h.app.Attach("shot.png", pngBytes(t, 400, 300)); err != nil {
			t.Fatal(err)
		}
		h.app.draft = "look at this"
		h.tt.Frame()
		h.click("Send")
		h.drainUntil("the sender's own picture", func() bool { return h.app.ThumbCount() == 1 })

		n := h.another(mobile)
		n.drainUntil("the picture from the workspace", func() bool { return n.tt.HasText("Open sent picture") })
		n.want("look at this")
		n.wantNot(".cs/uploads")
		n.wantNot("[image")
		n.click("Open sent picture")
		n.drainUntil("the viewer", func() bool { return n.app.ViewerState() == "image" })
		if w, h := n.app.view.img.Size(); w != 400 || h != 300 {
			t.Errorf("the viewer has %dx%d, want the whole 400x300", w, h)
		}
		n.wantNot(".cs/uploads")
	})
}

// A picture whose file is gone is one plain line, without the internal path.
// Retry shows it once the file is there.
func TestSentPictureGone(t *testing.T) {
	var there atomic.Bool
	var asked atomic.Value
	h, ch := phone(t, mock.Options{OnReadFile: func(_ context.Context, g, p string) (backend.File, error) {
		asked.Store(g + "/" + p)
		if !there.Load() {
			return backend.File{}, backend.ErrFileNotFound
		}
		return backend.File{Data: pngBytes(t, 40, 30), Mime: "image/png"}, nil
	}})
	const file = ".cs/uploads/img-1797000000000000000-0123456789abcdef.png"
	h.app.apply(ch, backend.Event{T: backend.EvMsg, ID: "u-gone", Role: backend.RoleUser, ImageMime: "image/png",
		Text: "an old one\n[image: " + file + "]"})
	h.drainUntil("the line", func() bool { return h.tt.HasText("No picture, file gone") })
	h.want("an old one")
	h.wantNot(".cs/uploads")
	if got := asked.Load(); got != h.app.selected.Group+"/"+file {
		t.Errorf("asked for %v", got)
	}
	n := 0
	for _, s := range h.tt.Texts() {
		if strings.Contains(s, "icture") && s != "Retry picture" { // the button's label
			n++
		}
	}
	if n != 1 {
		t.Errorf("%d lines about the picture, want one: %q", n, h.tt.Texts())
	}
	there.Store(true)
	h.click("Retry picture")
	h.drainUntil("the picture", func() bool { return h.tt.HasText("Open sent picture") })
	h.wantNot("No picture")
}
