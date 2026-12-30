package shell

import (
	"regexp"

	"github.com/egoist/mygo/ui"

	"koto/clients/mygo/backend"
)

// sentimage.go: a picture the user sent, in a client that does not have its
// bytes: after a reload, or on another device. The daemon left the file in the
// group's workspace, so it loads like an agent's image (chatimage.go), with the
// same limits, through backend.FileReader: the native build has it too.

// The room of a sent picture, the same for bytes at hand and loaded ones.
const (
	thumbW = 160
	thumbH = 120
)

// uploadRef is the last line the daemon gives a prompt with an image. The
// daemon serves no other file of .cs (daemon/readfile_check.go).
var uploadRef = regexp.MustCompile(`(?:^|\n)\[image: (\.cs/uploads/img-[0-9]{1,20}-[0-9a-f]{1,32}\.(?:png|jpg|gif|webp))\]$`)

// uploadPath is the workspace file of the picture the user sent with it, ""
// when there is none.
func uploadPath(it *item) string {
	if it.Role != backend.RoleUser || it.ImageMime == "" {
		return ""
	}
	if m := uploadRef.FindStringSubmatch(it.Text); m != nil {
		return m[1]
	}
	return ""
}

// sentSlot is the place of the picture it was sent with, nil when this client
// has the bytes (thumb) or the message names no file.
func (a *App) sentSlot(it *item) *picSlot {
	p := uploadPath(it)
	if p == "" || it.thumb != nil {
		return nil
	}
	s := it.slot(0, a.selected.Group, p)
	if !s.pic.sent {
		s.pic.sent = true
		s.lay = s.pic.layout()
	}
	return s
}

// sentImage shows the picture in s: the thumbnail, its empty room while it
// loads, or one line that says why it does not show.
func (a *App) sentImage(c *ui.Context, s *picSlot) {
	t, p := c.Theme(), s.pic
	el := ui.Column(c.Key("sent")).Height(a.slotHeight(s.lay)).Shrink(0).AlignItems(ui.Start).Children(func() {
		switch {
		case p.layout().failed:
			ui.Row(c).Height(max(20, a.touchMin())).Gap(sp2).AlignItems(ui.Center).Children(func() {
				if p.state != picFailed {
					ui.Text(c, "Loading picture").FontSize(txtS).TextColor(t.TextMuted).NoWrap()
					return
				}
				ui.Text(c, "No picture, "+imageReason(p.err)).FontSize(txtS).TextColor(t.TextMuted).SingleLine().Shrink(1).MinWidth(0)
				r := ui.ButtonBase(c.Key("retry")).Label("Retry picture").MinHeight(a.touchMin()).MinWidth(a.touchMin()).Shrink(0).
					Cursor(ui.CursorPointer).Children(func() {
					ui.Text(c, "Retry").FontSize(txtS).TextColor(info).NoWrap()
				})
				s.again = r.Bounds()
				if a.tapped(c, r) {
					a.retryImage(p)
				}
			})
		case p.state == picShown && !s.lay.failed:
			b := ui.ButtonBase(c.Key("open")).Label("Open sent picture").Shrink(0).Children(func() {
				ui.Image(c, p.bmp).Fit(ui.Contain).Width(thumbW).Height(thumbH).Shrink(0)
			})
			if a.tapped(c, b) {
				a.openSent(p.path)
			}
		default:
			ui.Column(c).Width(thumbW).Height(thumbH).Radius(radS).Background(t.SurfaceHover).Shrink(0)
		}
	})
	a.placeSlot(c, s, el)
}

// openSent opens the whole picture in the viewer. Its header does not show the
// internal path.
func (a *App) openSent(path string) {
	a.OpenPath(path)
	if a.view != nil {
		a.view.title, a.view.again = "image", func() { a.openSent(path) }
	}
}
