package shell

import (
	"errors"
	"fmt"
	"strings"

	"github.com/egoist/mygo/ui"

	"koto/clients/mygo/backend"
	"koto/clients/mygo/telemetry"
)

// fileView is the in-app viewer of a guest /workspace file.
type fileView struct {
	group, path string
	title       string // shown for path, if not ""
	again       func() // opens it once more (history forward)
	loading     bool
	mime        string
	text        string
	img         *ui.Bitmap
	preview     *ui.Bitmap // the chat's copy, shown until img is there
	zoom        picZoom    // of img
	frames      int        // frames the image has shown; its pixels go after the first
	err         error
}

// name is what the viewer calls the file.
func (v *fileView) name() string {
	if v.title != "" {
		return v.title
	}
	return v.path
}

// ViewerState is the viewer's state for tests and the e2e probe: "" when
// closed, else "loading", "text", "image", "notfound", "unavailable" or
// "error".
func (a *App) ViewerState() string {
	v := a.view
	switch {
	case v == nil:
		return ""
	case v.loading:
		return "loading"
	case errors.Is(v.err, backend.ErrFileUnavailable):
		return "unavailable"
	case errors.Is(v.err, backend.ErrFileNotFound):
		return "notfound"
	case v.err != nil:
		return "error"
	case v.img != nil:
		return "image"
	}
	return "text"
}

// OpenPath opens the viewer on path, relative to the selected group's
// /workspace, and loads it with GET /file. UI thread only.
func (a *App) OpenPath(path string) {
	if !a.hasSel {
		return
	}
	v := &fileView{group: a.selected.Group, path: path, loading: true, again: func() { a.OpenPath(path) }}
	a.view, a.viewOpen = v, true
	fr, ok := a.be.(backend.FileReader)
	if !ok {
		v.loading, v.err = false, backend.ErrFileUnavailable
		return
	}
	go func() {
		f, err := fr.ReadFile(a.ctx, v.group, v.path)
		var img *ui.Bitmap
		if err == nil && strings.HasPrefix(f.Mime, "image/") {
			// Size, type and header dimensions first; only then decode.
			var w, h int
			if w, h, err = CheckImage(f.Data, f.Mime); err == nil && w*h > MaxViewPixels {
				err = fmt.Errorf("image is %dx%d, %w to show", w, h, errManyPixels)
			}
			if err == nil {
				img, err = ui.DecodeBitmap(f.Data)
			}
		} else if err == nil && len(f.Data) > MaxImageBytes {
			err = errors.New("file larger than 10 MiB")
		}
		a.post(func() {
			v.loading, v.err, v.mime, v.img = false, err, f.Mime, img
			if img != nil { // the chat keeps its copy
				v.preview = nil
			}
			a.tel.fail(telemetry.FileFailed, err)
			if err == nil && img == nil {
				v.text = string(f.Data)
			}
		})
	}()
}

// openPicture opens the original of p. Until it is there, the viewer shows what
// the chat has of it. UI thread.
func (a *App) openPicture(p *picture) {
	a.OpenPath(p.path)
	if v := a.view; v != nil {
		v.preview, v.again = p.bmp, func() { a.openPicture(p) }
	}
}

// shown is the picture there is to look at, nil for none.
func (v *fileView) shown() *ui.Bitmap {
	if v.img == nil {
		return v.preview
	}
	return v.img
}

// closeViewer closes the viewer and drops its picture.
func (a *App) closeViewer() { a.view, a.viewOpen = nil, false }

// viewerBody shows the file, or why it cannot.
func (a *App) viewerBody(c *ui.Context, v *fileView) {
	t := c.Theme()
	switch {
	case v.shown() != nil:
		ui.Column(c.Key("viewer/shown")).Grow(1).MinHeight(0).Children(func() {
			a.viewPicture(c, v)
			if v.preview == nil {
				// Once it has shown, the GPU keeps the textures; drop the CPU copy.
				if v.frames++; v.frames == 2 {
					v.img.ReleasePixels()
				}
				return
			}
			line, col := "Loading the original", t.TextMuted
			if v.err != nil {
				line, col = "This is the small preview. The original: "+imageReason(v.err), t.Danger
			}
			// Over the picture: in a row of its own it would move the picture
			// when it goes.
			ui.Row(c.Key("viewer/note")).Absolute().Left(0).Right(0).Top(0).PaddingX(sp3).PaddingY(sp1).
				Background(t.Background.Alpha(0.72)).PassThrough().Children(func() {
				ui.Text(c, line).FontSize(txtS).TextColor(col).SingleLine().MinWidth(0)
			})
		})
	case v.loading:
		ui.Text(c, "loading "+v.name()).TextColor(t.TextMuted).Padding(12)
	case errors.Is(v.err, backend.ErrFileUnavailable):
		ui.Column(c).Padding(12).Gap(6).Children(func() {
			ui.Text(c, "not available yet").Bold()
			ui.Text(c, "this koto-web cannot read guest files (no ReadFile RPC).").TextColor(t.TextMuted)
		})
	case errors.Is(v.err, backend.ErrFileNotFound):
		ui.Column(c).Padding(12).Gap(6).Children(func() {
			ui.Text(c, "file not found").Bold()
			ui.Text(c, v.name()).TextColor(t.TextMuted).Font(mono).FontSize(txtS)
		})
	case v.err != nil:
		ui.Text(c, "error: "+v.err.Error()).TextColor(t.Danger).Padding(12)
	default:
		ui.Scroll(c.Key("viewer/scroll")).Grow(1).Padding(12).Children(func() {
			if v.mime == "text/markdown" {
				a.markdown(c, v.text)
				return
			}
			a.codeText(c, v.text).Selectable()
		})
	}
}

// viewerModal is the desktop viewer, a dialog over the window.
func (a *App) viewerModal(c *ui.Context) {
	v := a.view
	if v == nil {
		return
	}
	w, h := c.Size()
	ui.Modal(c.Key("viewer"), &a.viewOpen, func() {
		ui.Column(c).Width(min(w-80, 960)).Height(h - 120).Gap(8).Children(func() {
			ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
				ui.Text(c, v.name()).Font(mono).Bold().Grow(1).Shrink(1).NoWrap()
				v.zoomButtons(c, 0)
				if ui.Button(c.Key("viewer/close"), "Close").Label("Close").Clicked() {
					a.closeViewer()
				}
			})
			if a.view != nil {
				a.viewerBody(c, v)
			}
		})
	})
	if !a.viewOpen {
		a.closeViewer()
	}
}

// mobileViewer is the viewer as a full panel with a back button.
func (a *App) mobileViewer(c *ui.Context) {
	v := a.view
	header(c, func() {
		if ui.Button(c.Key("m/vback"), "‹ Back").Label("Back").MinHeight(TouchTarget).MinWidth(TouchTarget).Clicked() {
			a.Back()
		}
		ui.Text(c, v.name()).Font(mono).Bold().Grow(1).Shrink(1).NoWrap()
		v.zoomButtons(c, TouchTarget)
	})
	if a.view != nil {
		a.viewerBody(c, v)
	}
}

// confirmModal asks before a link opens that is not encrypted or hides
// where it goes: it shows the real address, and why it asks.
func (a *App) confirmModal(c *ui.Context) {
	if !a.confirmOpen {
		return
	}
	var hmin float32
	if a.mobile {
		hmin = TouchTarget
	}
	t := c.Theme()
	w, _ := parseWebURL(a.confirmURL)
	ui.Modal(c.Key("confirm"), &a.confirmOpen, func() {
		ui.Column(c).Gap(10).MaxWidth(520).Children(func() {
			if len(a.confirmWhy) == 1 && a.confirmWhy[0] == httpReason {
				ui.Text(c, "Open an unencrypted http link?").Bold()
			} else {
				ui.Text(c, "Open this link?").Bold()
				for i, r := range a.confirmWhy {
					ui.Text(c.Key(i), r).TextColor(t.Warning)
				}
			}
			ui.Text(c, "It goes to "+plainAddress(w.host)).Bold()
			// A long address scrolls: it must not push the buttons away.
			ui.Scroll(c.Key("confirm/address")).MaxHeight(120).Children(func() {
				ui.Text(c, plainAddress(a.confirmURL)).Font(mono).FontSize(txtS).Selectable()
			})
			ui.Row(c).Gap(8).Children(func() {
				ui.Spacer(c)
				if ui.Button(c.Key("confirm/cancel"), "Cancel").Label("Cancel").MinHeight(hmin).Clicked() {
					a.confirmOpen = false
				}
				b := ui.PrimaryButton(c.Key("confirm/open"), "Open").Label("Open").MinHeight(hmin)
				a.confirmBox = b.Bounds()
				a.onTap(c, b, "confirm/open", func(gesture bool) {
					if a.confirmOpen {
						a.confirmOpen = false
						a.openURL(a.confirmURL, gesture)
					}
				})
			})
		})
	})
}
