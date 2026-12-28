package shell

import (
	"errors"
	"fmt"
	"strings"

	"github.com/egoist/mygo/ui"

	"koto/clients/mygo/backend"
)

// fileView is the in-app viewer of a guest /workspace file.
type fileView struct {
	group, path string
	loading     bool
	mime        string
	text        string
	img         *ui.Bitmap
	frames      int // frames the image has shown; its pixels go after the first
	err         error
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

// activateLink follows a clicked link: https opens in the browser, http
// asks first (it is not encrypted), and a workspace path opens the
// viewer. UI thread only.
func (a *App) activateLink(c *ui.Context, sp LinkSpan) {
	switch sp.Kind {
	case LinkURL:
		if strings.HasPrefix(strings.ToLower(sp.Target), "https://") {
			c.OpenURL(sp.Target)
			return
		}
		a.confirmURL, a.confirmOpen = sp.Target, true
	case LinkPath:
		a.OpenPath(sp.Target)
	}
}

// OpenPath opens the viewer on path, relative to the selected group's
// /workspace, and loads it with GET /file. UI thread only.
func (a *App) OpenPath(path string) {
	if !a.hasSel {
		return
	}
	v := &fileView{group: a.selected.Group, path: path, loading: true}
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
				err = fmt.Errorf("image is %dx%d, too many pixels to show", w, h)
			}
			if err == nil {
				img, err = ui.DecodeBitmap(f.Data)
			}
		} else if err == nil && len(f.Data) > MaxImageBytes {
			err = errors.New("file larger than 10 MiB")
		}
		a.post(func() {
			v.loading, v.err, v.mime, v.img = false, err, f.Mime, img
			if err == nil && img == nil {
				v.text = string(f.Data)
			}
		})
	}()
}

// closeViewer closes the viewer and drops its picture.
func (a *App) closeViewer() { a.view, a.viewOpen = nil, false }

// viewerBody shows the file, or why it cannot.
func (a *App) viewerBody(c *ui.Context, v *fileView) {
	t := c.Theme()
	switch {
	case v.loading:
		ui.Text(c, "loading "+v.path).TextColor(t.TextMuted).Padding(12)
	case errors.Is(v.err, backend.ErrFileUnavailable):
		ui.Column(c).Padding(12).Gap(6).Children(func() {
			ui.Text(c, "not available yet").Bold()
			ui.Text(c, "this koto-web cannot read guest files (no ReadFile RPC).").TextColor(t.TextMuted)
		})
	case errors.Is(v.err, backend.ErrFileNotFound):
		ui.Column(c).Padding(12).Gap(6).Children(func() {
			ui.Text(c, "file not found").Bold()
			ui.Text(c, v.path).TextColor(t.TextMuted).Font(mono).FontSize(txtS)
		})
	case v.err != nil:
		ui.Text(c, "error: "+v.err.Error()).TextColor(t.Danger).Padding(12)
	case v.img != nil:
		ui.Image(c, v.img).Fit(ui.Contain).Grow(1).MinHeight(120)
		// Once it has shown, the GPU keeps the texture; drop the CPU copy.
		if v.frames++; v.frames == 2 {
			v.img.ReleasePixels()
		}
	default:
		ui.Scroll(c.Key("viewer/scroll")).Grow(1).Padding(12).Children(func() {
			if v.mime == "text/markdown" {
				a.markdown(c, v.text)
				return
			}
			ui.Text(c, v.text).Font(mono).FontSize(txtS).Selectable()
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
				ui.Text(c, v.path).Font(mono).Bold().Grow(1).Shrink(1).NoWrap()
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
			a.closeViewer()
		}
		ui.Text(c, v.path).Font(mono).Bold().Grow(1).Shrink(1).NoWrap()
	})
	if a.view != nil {
		a.viewerBody(c, v)
	}
}

// confirmModal asks before opening an http (unencrypted) URL.
func (a *App) confirmModal(c *ui.Context) {
	if !a.confirmOpen {
		return
	}
	var hmin float32
	if a.mobile {
		hmin = TouchTarget
	}
	ui.Modal(c.Key("confirm"), &a.confirmOpen, func() {
		ui.Column(c).Gap(10).MaxWidth(520).Children(func() {
			ui.Text(c, "Open an unencrypted http link?").Bold()
			ui.Text(c, a.confirmURL).Font(mono).FontSize(txtS).Selectable()
			ui.Row(c).Gap(8).Children(func() {
				ui.Spacer(c)
				if ui.Button(c.Key("confirm/cancel"), "Cancel").Label("Cancel").MinHeight(hmin).Clicked() {
					a.confirmOpen = false
				}
				if ui.PrimaryButton(c.Key("confirm/open"), "Open").Label("Open").MinHeight(hmin).Clicked() {
					c.OpenURL(a.confirmURL)
					a.confirmOpen = false
				}
			})
		})
	})
}

// linkText shows a link inside a paragraph; a click follows it.
func (a *App) linkText(c *ui.Context, sp LinkSpan, bold, code bool) {
	t := c.Theme()
	e := ui.Text(c, sp.Text).TextColor(info).Underline().Cursor(ui.CursorPointer)
	if bold {
		e.Bold()
	}
	if code {
		e.Font(mono).Background(t.Surface)
	}
	if e.Clicked() {
		a.activateLink(c, sp)
	}
}

// linkified shows plain text with its URLs and workspace paths clickable;
// run keeps the keys of several runs in one paragraph apart.
func (a *App) linkified(c *ui.Context, s string, bold bool, run int) {
	for i, sp := range DetectLinks(s) {
		k := c.Key([2]int{run, i}) // keys are per parent, not nested
		if sp.Kind == LinkPlain {
			e := ui.Text(k, sp.Text)
			if bold {
				e.Bold()
			}
			continue
		}
		a.linkText(k, sp, bold, false)
	}
}
