package shell

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path"
	"runtime"
	"strings"
	"time"

	"github.com/egoist/mygo/ui"

	"koto/clients/mygo/backend"
	shrink "koto/clients/mygo/picture"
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
	small  *smaller       // nil: there is only img
}

// smaller is the work of making an attached picture smaller, and its result.
type smaller struct {
	busy     bool
	stop     func()
	made     bool // false: only the original is there
	failed   bool // it did not work, so the original goes
	original bool // the user wants the original sent
	orig, sm sized
}

type sized struct {
	img  backend.Image
	w, h int
}

// shrinkFunc is backend.Image.Smaller, or what a test puts in its place.
type shrinkFunc func(img backend.Image, step func() error) (small backend.Image, w, h int, err error)

// use makes the smaller picture or the original the one that is sent.
func (at *attachment) use(original bool) {
	at.small.original = original
	s := at.small.sm
	if original {
		s = at.small.orig
	}
	at.img, at.w, at.h = s.img, s.w, s.h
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
	if img.CanShrink() {
		a.shrink(at)
	} else {
		a.preview(at)
	}
	return nil
}

// preview decodes the picture of at's chip. One that does not decode is not
// sent. UI thread.
func (a *App) preview(at *attachment) {
	if at.w*at.h > MaxViewPixels {
		return
	}
	data := at.img.Data()
	go func() {
		bmp, err := ui.DecodeBitmap(data)
		a.post(func() {
			if err != nil {
				if a.attach == at {
					a.attach, a.attachErr = nil, errImage(at.name, err).Error()
				}
				return
			}
			at.bmp = bmp
		})
	}()
}

// shrink makes the picture of at smaller in the background. Until then it
// cannot be sent (attachWaits). When it does not work, the original goes, and
// the chip says so. UI thread.
func (a *App) shrink(at *attachment) {
	ctx, stop := context.WithCancel(a.ctx)
	at.small = &smaller{busy: true, stop: stop, orig: sized{at.img, at.w, at.h}}
	img, work := at.img, a.makeSmaller
	go func() {
		defer stop()
		decodeSlot <- struct{}{}
		small, w, h, err := work(img, breathe(ctx))
		<-decodeSlot
		if ctx.Err() != nil { // removed
			return
		}
		a.post(func() {
			s := at.small
			s.busy = false
			switch {
			case err == nil:
				s.made, s.sm = true, sized{small, w, h}
				at.use(false)
			case errors.Is(err, shrink.ErrKeep):
			default:
				s.failed = true
			}
			a.preview(at)
		})
	}()
}

// breathe is called often by long work. It ends the work with ctx, and in the
// browser, where the page has one thread, it lets the page go on in between.
func breathe(ctx context.Context) func() error {
	last := time.Now()
	return func() error {
		if runtime.GOOS == "js" && time.Since(last) > 8*time.Millisecond {
			time.Sleep(time.Millisecond)
			last = time.Now()
		}
		return ctx.Err()
	}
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
	a.imageChip(c, at)
}

// imageChip is the attached picture: what will be sent and how large it is,
// and the choice between the smaller one and the original.
func (a *App) imageChip(c *ui.Context, at *attachment) {
	t := c.Theme()
	s := at.small
	ui.Row(c.Key("attach/image")).PaddingX(sp3).PaddingY(sp1).Children(func() {
		ui.Row(c).Padding(sp1).Gap(sp2).Radius(radS).Background(t.Surface).AlignItems(ui.Center).Shrink(1).MinWidth(0).Children(func() {
			switch {
			case at.bmp != nil:
				ui.Image(c, at.bmp).Fit(ui.Contain).Width(40).Height(40).Shrink(0)
				if at.frames++; at.frames == 2 {
					at.bmp.ReleasePixels()
				}
			default:
				ui.Row(c.Key("room")).Width(40).Height(40).Radius(radS).Background(t.SurfacePressed).Shrink(0).
					Justify(ui.Center).AlignItems(ui.Center).Children(func() {
					if s != nil && s.busy {
						spinner(c, "attach/spin", 14, t.TextMuted, true)
					}
				})
			}
			ui.Column(c).Shrink(1).MinWidth(0).Children(func() {
				line := func(text string) {
					ui.Text(c, text).FontSize(txtS).TextColor(t.TextMuted).SingleLine().MinWidth(0)
				}
				ui.Text(c, at.name).FontSize(txtS).SingleLine().MinWidth(0)
				if s != nil && s.busy {
					line("Making it smaller")
				} else {
					line(fmt.Sprintf("%dx%d · %s", at.w, at.h, kBytes(len(at.img.Data()))))
				}
				switch {
				case s != nil && s.failed:
					line("not made smaller, the original goes")
				case s != nil && s.made && s.original:
					line("original")
				case s != nil && s.made:
					line("was " + kBytes(len(s.orig.img.Data())))
				}
				if at.img.PersonalRemoved() {
					line("personal data removed")
				}
			})
			if s != nil && s.made {
				if s.original {
					if a.attachText(c, "attach/size", "Smaller", "Send the smaller picture") {
						at.use(false)
					}
				} else if a.attachText(c, "attach/size", "Original", "Send the original picture") {
					at.use(true)
				}
			}
			if a.attachText(c, "attach/remove", "Remove", "Remove image") {
				a.setAttach(nil)
			}
		})
	})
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
