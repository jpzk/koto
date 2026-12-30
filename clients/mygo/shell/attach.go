package shell

import (
	"errors"
	"fmt"
	"os"
	"path"
	"strings"

	"github.com/egoist/mygo/ui"

	"koto/clients/mygo/backend"
	"koto/clients/mygo/telemetry"
)

// attachment is the image waiting in the composer: checked, and decoded
// for its preview chip.
type attachment struct {
	name   string
	img    backend.Image
	w, h   int
	bmp    *ui.Bitmap
	frames int
	video  *attachedVideo // a video instead of img (attachvideo.go)
}

// thumb is an image this client sent and still has the bytes of. In any other
// client it loads from the workspace (sentimage.go).
type thumb struct {
	img    backend.Image
	bmp    *ui.Bitmap
	frames int
}

// Picker asks the user for an image file and calls done with its name
// and bytes, from any goroutine; a cancel calls done with no data and no
// error, or not at all.
type Picker func(done func(name string, data []byte, err error))

// SetPicker enables the paperclip button; nil hides it.
func (a *App) SetPicker(p Picker) { a.picker = p }

// SetCamera adds "Camera" to the paperclip on a phone: p opens the camera
// straight away. nil (native) keeps the paperclip a plain file picker.
func (a *App) SetCamera(p Picker) { a.camera = p }

// SniffImageMime is the mime of image bytes from their content, the way
// browsers sniff it; CheckImage then holds the header to it.
func SniffImageMime(data []byte) string {
	return sniffImage(data)
}

// errImage prefixes image errors in the error line.
func errImage(name string, err error) error { return fmt.Errorf("image %s: %w", name, err) }

// AttachFile attaches a dropped file. Its size is checked before it is
// read, so a huge drop is refused without loading it. UI thread.
func (a *App) AttachFile(p string) error {
	name := path.Base(p)
	fi, err := os.Stat(p)
	if err == nil && fi.Size() > MaxImageBytes {
		err = errors.New("larger than 10 MiB")
	}
	var data []byte
	if err == nil {
		data, err = os.ReadFile(p)
	}
	if err != nil {
		err = errImage(name, err)
		a.attachErr = err.Error()
		return err
	}
	return a.Attach(name, data)
}

// Attach vets image bytes, removes their metadata (backend.NewImage) and
// puts the result in the composer's chip: every way to attach ends here. A bad
// file shows its error and leaves any earlier attachment. UI thread.
func (a *App) Attach(name string, data []byte) error {
	mime := SniffImageMime(data)
	w, h, err := CheckImage(data, mime)
	if err != nil {
		err = errImage(name, err)
		a.attachErr = err.Error()
		return err
	}
	img, err := backend.NewImage(data, mime)
	if err != nil {
		err = errImage(name, err)
		a.attachErr = err.Error()
		return err
	}
	at := &attachment{name: name, img: img, w: w, h: h}
	a.setAttach(at)
	a.attachErr = ""
	go func() {
		bmp, err := ui.DecodeBitmap(img.Data())
		a.post(func() {
			if err != nil {
				if a.attach == at {
					a.attach, a.attachErr = nil, errImage(name, err).Error()
				}
				return
			}
			at.bmp = bmp
		})
	}()
	return nil
}

// Attached is the name of the attached image, "" when none (state for
// tests and the e2e driver).
func (a *App) Attached() string {
	if a.attach == nil {
		return ""
	}
	return a.attach.name
}

// AttachError is the last refused image's error, "" when none.
func (a *App) AttachError() string { return a.attachErr }

// pick runs the picker and attaches what it returns.
func (a *App) pick() {
	if a.videoKit != nil {
		a.pickAny()
		return
	}
	a.pickWith(a.picker)
}

// pickWith runs picker p (the file dialog or the camera).
func (a *App) pickWith(p Picker) {
	a.attachMenu = false
	if p == nil {
		return
	}
	p(func(name string, data []byte, err error) {
		a.post(func() {
			switch {
			case err != nil:
				a.attachErr = errImage(name, err).Error()
			case data != nil:
				a.Attach(name, data)
			}
		})
	})
}

// takeDrops attaches files dropped on el (the chat column); the last
// image that passes wins. UI thread, during View.
func (a *App) takeDrops(el ui.Element) {
	for _, p := range el.DroppedFiles() {
		if !a.hasSel {
			a.attachErr = "select a session before dropping an image"
			return
		}
		a.AttachFile(p)
	}
}

// attachChip is the preview of the attached image with its remove button.
func (a *App) attachChip(c *ui.Context, touch bool) {
	t := c.Theme()
	if a.attachErr != "" {
		ui.Row(c).PaddingX(12).PaddingY(4).Children(func() {
			ui.Text(c, a.attachErr).TextColor(t.Danger).FontSize(txtS)
		})
	}
	a.videoRows(c)
	at := a.attach
	if at == nil {
		return
	}
	if at.video != nil {
		a.videoChip(c, at)
		return
	}
	var hmin float32
	if touch {
		hmin = TouchTarget
	}
	ui.Row(c).PaddingX(12).PaddingY(4).Gap(8).AlignItems(ui.Center).Children(func() {
		ui.Row(c).Padding(4).Gap(8).Radius(6).Background(t.Surface).AlignItems(ui.Center).Children(func() {
			if at.bmp != nil {
				ui.Image(c, at.bmp).Fit(ui.Contain).Width(40).Height(40)
				if at.frames++; at.frames == 2 {
					at.bmp.ReleasePixels()
				}
			}
			ui.Text(c, fmt.Sprintf("%s %dx%d %s", at.name, at.w, at.h, kBytes(len(at.img.Data())))).FontSize(txtS)
			if a.keepKeyboard(c, "remove", ui.Button(c.Key("attach/remove"), "Remove").Label("Remove image").MinHeight(hmin).MinWidth(hmin)).Clicked() {
				a.attach = nil
			}
		})
	})
	if at.img.PersonalRemoved() {
		ui.Row(c).PaddingX(12).Children(func() {
			ui.Text(c, "personal data removed").FontSize(txtS).TextColor(t.TextMuted)
		})
	}
}

func kBytes(n int) string {
	if n < 1024 {
		return fmt.Sprintf("%d B", n)
	}
	if n < 1<<20 {
		return fmt.Sprintf("%.1f KB", float64(n)/1024)
	}
	return fmt.Sprintf("%.1f MB", float64(n)/(1<<20))
}

// thumbView is a sent image in the chat: a thumbnail that opens full size.
func (a *App) thumbView(c *ui.Context, it *item) {
	t := c.Theme()
	th := it.thumb
	if s := a.sentSlot(it); s != nil {
		a.sentImage(c, s)
		return
	}
	if th == nil || th.bmp == nil {
		ui.Text(c, "[image "+it.ImageMime+"]").FontSize(txtS).TextColor(t.TextMuted)
		return
	}
	el := ui.Image(c.Key("thumb"), th.bmp).Fit(ui.Contain).Width(thumbW).Height(thumbH).Label("image thumbnail")
	if th.frames++; th.frames == 2 {
		th.bmp.ReleasePixels()
	}
	if el.Clicked() {
		a.openImage(it)
	}
}

// openImage shows a sent image full size in the viewer, decoded again
// from its bytes (the thumbnail's pixels are gone).
func (a *App) openImage(it *item) {
	v := &fileView{path: "image", loading: true, again: func() { a.openImage(it) }}
	a.view, a.viewOpen = v, true
	data := it.thumb.img
	go func() {
		bmp, err := ui.DecodeBitmap(data.Data())
		a.post(func() {
			v.loading, v.err, v.mime, v.img = false, err, data.Mime(), bmp
			a.tel.fail(telemetry.ImageFailed, err)
		})
	}()
}

// ThumbCount is how many chat images of the selected session show as
// thumbnails (state for tests and the e2e driver).
func (a *App) ThumbCount() int {
	ch := a.current()
	if ch == nil {
		return 0
	}
	n := 0
	for _, it := range ch.items {
		if it.thumb != nil && it.thumb.bmp != nil {
			n++
		}
	}
	return n
}

// shownText is the text a chat entry shows. A user msg whose image shows
// as a thumbnail drops the daemon's trailing "[image: .cs/uploads/..]"
// marker line: the thumbnail stands for it and the internal path is not
// the user's business. The same goes for a picture that loads from there, or
// the line that says why not. Else the marker is all there is.
func shownText(it *item) string {
	if itemVideo(it) != "" { // a tile of its own
		rest, _ := sentVideo(it.Text)
		return rest
	}
	if it.Role != backend.RoleUser || (it.thumb == nil || it.thumb.bmp == nil) && uploadPath(it) == "" {
		return it.Text
	}
	i := strings.LastIndex(it.Text, "\n")
	line := it.Text[i+1:]
	if !strings.HasPrefix(line, "[image: .cs/uploads/") || !strings.HasSuffix(line, "]") {
		return it.Text
	}
	if i < 0 {
		return ""
	}
	return it.Text[:i]
}

// echoImage gives a user msg with image_mime the bytes this client sent,
// oldest first, and decodes its thumbnail. UI thread.
func (a *App) echoImage(ch *chat, it *item) {
	if it.thumb != nil || it.Role != backend.RoleUser || it.ImageMime == "" || len(ch.sentImgs) == 0 {
		return
	}
	img := ch.sentImgs[0]
	ch.sentImgs = ch.sentImgs[1:]
	th := &thumb{img: img}
	it.thumb = th
	go func() {
		bmp, err := ui.DecodeBitmap(img.Data())
		if err != nil {
			return
		}
		a.post(func() { th.bmp = bmp })
	}()
}
