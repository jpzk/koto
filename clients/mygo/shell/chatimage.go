package shell

import (
	"bytes"
	"context"
	"errors"
	"image"
	"math"
	"sort"
	"time"

	"github.com/egoist/mygo/ui"

	"koto/clients/mygo/backend"
	"koto/clients/mygo/telemetry"
)

// Images of agent messages in the chat (docs/DESIGN.md, "Images").
//
// The agent writes both the reference and the file, so every step is
// bounded: what may be named (imageref.go), how many show per message, how
// many load at once and only near the screen, how many pixels decode, and
// how many decoded bytes stay.

const (
	imageMaxH      = 320 // shown height at most, desktop
	imageMaxHPhone = 240
	imageCaptionH  = 16
	imageLoads     = 3        // fetches at once
	imageMemory    = 64 << 20 // decoded bytes kept
	imageTimeout   = 45 * time.Second
	// imageOpening is how long after a log opened its images may still take
	// their real size in view.
	imageOpening = 2 * time.Second

	// MaxInlinePixels is the largest image the chat decodes.
	MaxInlinePixels = 20_000_000
	// MaxViewPixels is the largest image the viewer decodes: 4 bytes each,
	// twice while it converts.
	MaxViewPixels = 50_000_000
)

// Why an image does not show, as its line says it.
var (
	errNotImage   = errors.New("not an image")
	errBroken     = errors.New("broken image")
	errManyPixels = errors.New("too many pixels")
)

type picState int

const (
	picIdle picState = iota // not loaded yet, or let go to free memory
	picLoading
	picShown
	picFailed
)

// picture is a workspace image of one message. The same path in another
// message is another picture: the file may have changed in between.
type picture struct {
	group, path string
	state       picState
	bmp         *ui.Bitmap
	bytes       int // decoded, its smaller copies included
	w, h        int // real size, upright; 0 until known
	err         error
	retry       bool // the user asked for it again
	used        uint64
	wanted      float32 // how far from the screen it is, 0 on it
	sent        bool    // the user sent it (sentimage.go)
}

// picLayout is what a slot's height is made of.
type picLayout struct {
	failed bool
	w, h   int  // the image's real size; 0 reserves the largest height
	sent   bool // a thumbnail, of one size
}

func (p *picture) layout() picLayout {
	if p.state == picFailed || p.retry && p.state != picShown {
		return picLayout{failed: true}
	}
	if p.sent {
		return picLayout{sent: true}
	}
	return picLayout{w: p.w, h: p.h}
}

// picSlot is one place in a message that shows a picture. Its height
// follows lay, not the picture: settleImages moves lay on when that does
// not move the text on the screen.
type picSlot struct {
	pic   *picture
	lay   picLayout
	rect  ui.Rect // last frame, in content DIPs
	drawn bool    // asked for the frame that knows rect
	again ui.Rect // the Retry button, last frame
}

// slot is the item's n-th image, which names path.
func (it *item) slot(n int, group, path string) *picSlot {
	for len(it.slots) <= n {
		it.slots = append(it.slots, &picSlot{})
	}
	s := it.slots[n]
	if s.pic == nil || s.pic.path != path || s.pic.group != group {
		var pic *picture
		for _, o := range it.slots {
			if o.pic != nil && o.pic.path == path && o.pic.group == group {
				pic = o.pic
			}
		}
		if pic == nil {
			pic = &picture{group: group, path: path}
		}
		*s = picSlot{pic: pic, lay: pic.layout()}
	}
	return s
}

// fitImage scales w x h down, never up, to fit maxW x maxH.
func fitImage(w, h int, maxW, maxH float32) (float32, float32) {
	if w <= 0 || h <= 0 {
		return 0, 0
	}
	k := min(1, maxW/float32(w), maxH/float32(h))
	return max(1, float32(w)*k), max(1, float32(h)*k)
}

// chatLog is the scroll state of the log that shows.
func (a *App) chatLog() *dragScroll {
	if a.mobile {
		return &a.chatScroll
	}
	return &a.deskChat
}

// imageBox is the room an image has: the chat column inside its padding,
// and the height limit.
func (a *App) imageBox() (w, h float32) {
	w = a.chatLog().rect.W
	if w <= 0 { // the log's first frame
		w = a.width
		if !a.mobile && !a.hideSide {
			w -= sidebarWidth
		}
	}
	h = imageMaxH
	if a.mobile {
		h = imageMaxHPhone
	}
	return max(1, min(w, colW)-2*a.metrics().chatPad), h
}

// slotHeight is the height of a slot laid out as l.
func (a *App) slotHeight(l picLayout) float32 {
	if l.failed {
		return max(20, a.touchMin())
	}
	if l.sent {
		return thumbH
	}
	w, h := a.imageBox()
	if l.w > 0 {
		_, h = fitImage(l.w, l.h, w, h)
	}
	return max(h, a.touchMin()) + sp1 + imageCaptionH
}

// settleImages gives the log's images the height of what they show now,
// where that does not move the text being read: off the screen (above it
// the scroll offset makes up for the change), when the user asked, when a
// log that follows its end moves on anyway (a new entry, the turn's end),
// and while the log opens. Until then an image keeps the room it had. It
// runs before the log's beforeLog.
func (a *App) settleImages(c *ui.Context, ch *chat, d *dragScroll) {
	if ch == nil {
		return
	}
	first := !d.seen
	if first {
		a.logOpened = c.Now()
	}
	atEnd := first || d.pinned
	step := [2]int{len(ch.items), 0}
	if ch.turn == backend.TurnRunning {
		step[1] = 1
	}
	moves := atEnd && (step != a.logStep || c.Now().Sub(a.logOpened) < imageOpening)
	a.logStep = step
	changed := false
	var asked []*picture
	for _, it := range ch.items {
		for _, s := range it.slots {
			if s.pic == nil {
				continue
			}
			if first {
				s.rect, s.drawn = ui.Rect{}, false
			}
			to := s.pic.layout()
			if s.pic.retry && s.pic.state != picLoading && s.pic.state != picIdle {
				asked = append(asked, s.pic)
			}
			if to == s.lay {
				continue
			}
			placed := s.rect.H > 0 && d.rect.H > 0
			above := placed && s.rect.Y+s.rect.H <= d.rect.Y
			below := placed && s.rect.Y >= d.rect.Y+d.rect.H
			if placed && !above && !below && !moves && !s.pic.retry {
				continue
			}
			// In a row wholly above the list makes up for it itself.
			if above && !atEnd && it.row.split(d.rect) {
				d.st.Y = max(0, d.st.Y+a.slotHeight(to)-a.slotHeight(s.lay))
			}
			s.lay, changed = to, true
		}
	}
	for _, p := range asked {
		p.retry = false
	}
	if changed && atEnd {
		d.st.Y = math.MaxFloat32
	}
}

// chatImage shows the n-th image of a message in its slot.
func (a *App) chatImage(c *ui.Context, it *item, n int, ref ImageRef) {
	s := it.slot(n, a.selected.Group, ref.Path)
	p := s.pic
	height := a.slotHeight(s.lay)
	maxW, maxH := a.imageBox()
	if !s.lay.failed {
		maxH = min(maxH, height-sp1-imageCaptionH)
	}
	el := ui.Column(c).Height(height).Shrink(0).Gap(sp1).AlignItems(ui.Start).Children(func() {
		t := c.Theme()
		switch {
		case p.layout().failed && p.state != picFailed:
			a.imageLine(c, "Loading image", ref.Path, nil)
			return
		case p.state == picFailed:
			s.again = a.imageLine(c, "No image, "+imageReason(p.err)+":", ref.Path, func() { a.retryImage(p) })
			return
		case p.state == picShown && !s.lay.failed:
			w, h := fitImage(p.w, p.h, maxW, maxH)
			b := ui.ButtonBase(c.Key("open")).Label("Open image " + ref.Caption()).MinHeight(a.touchMin()).MinWidth(a.touchMin()).
				Shrink(0).Justify(ui.Start).Children(func() {
				ui.Image(c, p.bmp).Fit(ui.Contain).Width(w).Height(h).Radius(radS).Shrink(0)
			})
			if a.tapped(c, b) {
				a.openPicture(p)
			}
		default:
			w, h := min(maxW, maxH*1.5), maxH
			if p.w > 0 {
				w, h = fitImage(p.w, p.h, maxW, maxH)
			}
			ui.Column(c).Width(w).Height(h).Radius(radS).Background(t.Surface).Shrink(0)
		}
		ui.Text(c, ref.Caption()).FontSize(txtS).TextColor(t.TextMuted).SingleLine().MaxWidth(maxW).Height(imageCaptionH).Shrink(0)
	})
	a.placeSlot(c, s, el)
}

// placeSlot notes where el shows s, and asks for its picture there.
func (a *App) placeSlot(c *ui.Context, s *picSlot, el ui.Element) {
	s.rect = el.Bounds()
	if s.rect.H <= 0 {
		if !s.drawn {
			s.drawn = true
			c.AnimationFrame() // its place is known in the next frame
		}
		return
	}
	s.drawn = false // built again later, it is asked again
	a.wantImage(s)
}

// wantImage asks for the picture of s, whose place is known, when that is on
// the screen or less than a screen away: load it, or keep it.
func (a *App) wantImage(s *picSlot) {
	p := s.pic
	view := a.chatLog().rect
	away := max(0, view.Y-(s.rect.Y+s.rect.H), s.rect.Y-(view.Y+view.H))
	if view.H <= 0 || away > view.H {
		return
	}
	if p.used != a.imgFrame {
		p.used, p.wanted = a.imgFrame, away
		a.imgNear = append(a.imgNear, p)
	}
	p.wanted = min(p.wanted, away)
}

// tapped is Clicked for something in the chat that also takes a finger's
// drag: there the drag scrolls the log and its end is not a tap.
func (a *App) tapped(c *ui.Context, e ui.Element) bool {
	if !a.mobile {
		return e.Clicked()
	}
	a.chatScroll.grab(c, e)
	return e.Clicked() && !a.chatScroll.justDragged(c)
}

// imageLine stands for an image that does not show: what is wrong, the
// path as a link, and a retry if there is one. One line at any width: the
// path gives way.
func (a *App) imageLine(c *ui.Context, what, path string, retry func()) (again ui.Rect) {
	t := c.Theme()
	w, _ := a.imageBox()
	ui.Row(c.Key("line")).Height(max(20, a.touchMin())).MaxWidth(w).Gap(sp1).AlignItems(ui.Center).Children(func() {
		ui.Text(c, what).FontSize(txtS).TextColor(t.TextMuted).NoWrap().Shrink(0)
		l := ui.ButtonBase(c.Key("path")).Label("Open " + path).MinHeight(a.touchMin()).Shrink(1).MinWidth(0).Cursor(ui.CursorPointer).Children(func() {
			ui.Text(c, path).FontSize(txtS).TextColor(info).Underline().SingleLine().Shrink(1).MinWidth(0)
		})
		if a.tapped(c, l) {
			a.OpenPath(path)
		}
		if retry == nil {
			return
		}
		r := ui.ButtonBase(c.Key("retry")).Label("Retry " + path).MinHeight(a.touchMin()).MinWidth(a.touchMin()).Shrink(0).Cursor(ui.CursorPointer).Children(func() {
			ui.Text(c, "Retry").FontSize(txtS).TextColor(info).NoWrap()
		})
		again = r.Bounds()
		if a.tapped(c, r) {
			retry()
		}
	})
	return again
}

// imageReason is why an image does not show, in two or three words.
func imageReason(err error) string {
	switch {
	case errors.Is(err, backend.ErrFileNotFound):
		return "file gone"
	case errors.Is(err, backend.ErrVMStopped):
		return "VM stopped"
	case errors.Is(err, backend.ErrFileTooLarge):
		return "over 10 MB"
	case errors.Is(err, backend.ErrFileType):
		return errNotImage.Error()
	case errors.Is(err, backend.ErrFilePixels):
		return errManyPixels.Error()
	case errors.Is(err, backend.ErrFileUnavailable):
		return "not available"
	case errors.Is(err, context.DeadlineExceeded):
		return "timed out"
	case errors.Is(err, errNotImage), errors.Is(err, errBroken), errors.Is(err, errManyPixels):
		return err.Error()
	}
	return "loading failed"
}

// retryImage loads a failed picture again; its line stays until it is there.
func (a *App) retryImage(p *picture) {
	if p.state == picFailed {
		p.state, p.err, p.retry = picIdle, nil, true
	}
}

// loadImages runs after the log is built: it lets go of pictures over the
// memory limit, the longest unseen first, and starts loading the ones near
// the screen, the nearest first, at most imageLoads at once.
func (a *App) loadImages() {
	near := a.imgNear
	a.imgNear = nil
	sort.SliceStable(near, func(i, j int) bool { return near[i].wanted < near[j].wanted })
	a.freeImages()
	for _, p := range near {
		if a.imgBusy >= imageLoads {
			break
		}
		// What is only near waits until there is room for it; what is on
		// the screen is bounded by the screen.
		if p.state != picIdle || p.wanted > 0 && a.imgBytes+(a.imgBusy+1)*imageBytesMax > imageMemory {
			continue
		}
		a.loadImage(p)
	}
	a.imgFrame++
}

// freeImages drops the pixels of pictures not on the screen until the
// rest is within imageMemory.
func (a *App) freeImages() {
	if a.imgBytes <= imageMemory {
		return
	}
	sort.SliceStable(a.imgShown, func(i, j int) bool { return a.imgShown[i].used < a.imgShown[j].used })
	kept := a.imgShown[:0]
	for _, p := range a.imgShown {
		if a.imgBytes <= imageMemory || p.used == a.imgFrame && p.wanted == 0 {
			kept = append(kept, p)
			continue
		}
		a.imgBytes -= p.bytes
		p.state, p.bmp, p.bytes = picIdle, nil, 0
	}
	clear(a.imgShown[len(kept):])
	a.imgShown = kept
}

// loadImage fetches and decodes p in the background: a preview, or the file
// itself where it is small or no preview can be made. A preview is as large in
// the chat as the original (fcguest/preview.go), so both keep the same room.
// UI thread.
func (a *App) loadImage(p *picture) {
	fr, ok := a.be.(backend.FileReader)
	if !ok {
		p.state, p.err = picFailed, backend.ErrFileUnavailable
		return
	}
	p.state = picLoading
	a.imgBusy++
	go func() {
		ctx, cancel := context.WithTimeout(a.ctx, imageTimeout)
		defer cancel()
		read := fr.ReadFile
		if pr, ok := a.be.(backend.PreviewReader); ok {
			read = pr.ReadPreview
		}
		f, err := read(ctx, p.group, p.path)
		var d decoded
		if err == nil {
			d, err = decodeInline(f.Data)
		}
		a.post(func() {
			a.imgBusy--
			if err != nil {
				p.state, p.err, p.w, p.h = picFailed, err, 0, 0
				a.tel.fail(telemetry.ImageFailed, err)
				return
			}
			p.state, p.err, p.bmp, p.bytes, p.w, p.h = picShown, nil, d.bmp, d.bytes, d.w, d.h
			a.imgShown = append(a.imgShown, p)
			a.imgBytes += p.bytes
		})
	}()
}

// decoded is an image ready to show: its pixels, scaled down to what the
// chat needs, and its real size.
type decoded struct {
	bmp   *ui.Bitmap
	bytes int
	w, h  int
}

// decodeSlot lets one image decode at a time: a decode holds many times
// the bytes the picture keeps.
var decodeSlot = make(chan struct{}, 1)

// decodeInline checks and decodes the bytes of an image file. What it is,
// its content decides; the pixel count comes from the header, before
// anything decodes. It never panics.
func decodeInline(data []byte) (d decoded, err error) {
	if len(data) > MaxImageBytes {
		return d, backend.ErrFileTooLarge
	}
	mime := SniffImageMime(data)
	if _, ok := ImageMimes[mime]; !ok {
		return d, errNotImage
	}
	decodeSlot <- struct{}{}
	defer func() { <-decodeSlot }()
	defer func() {
		if r := recover(); r != nil { // a decoder bug
			d, err = decoded{}, errBroken
		}
	}()
	w, h, err := imageSize(data)
	if err != nil {
		return d, errBroken
	}
	if w > MaxImageDim || h > MaxImageDim || w*h > MaxInlinePixels {
		return d, errManyPixels
	}
	if _, _, err := CheckImage(data, mime); err != nil {
		return d, errBroken
	}
	bmp, err := ui.DecodeBitmapScaled(data, inlineSide(w, h))
	if err != nil {
		return d, errBroken
	}
	bw, bh := bmp.Size()
	if (bw > bh) != (w > h) && bw != bh { // turned upright by its EXIF data
		w, h = h, w
	}
	// Smaller copies for drawing it smoothly add a third.
	return decoded{bmp: bmp, bytes: bw * bh * 4 * 4 / 3, w: w, h: h}, nil
}

// imageSize is an image's size from its header.
func imageSize(data []byte) (w, h int, err error) {
	cfg, _, err := image.DecodeConfig(bytes.NewReader(data))
	if err == nil && (cfg.Width <= 0 || cfg.Height <= 0) {
		err = errBroken
	}
	return cfg.Width, cfg.Height, err
}

// imagePx is the device pixels the chat keeps per DIP.
const imagePx = 2

// imageBytesMax is the most a picture keeps: the chat's largest box.
const imageBytesMax = (colW * imagePx) * (imageMaxH * imagePx) * 4 * 4 / 3

// inlineSide is the longer side, in pixels, a w x h image is scaled down
// to: sharp in the chat's largest box, whichever way up it is.
func inlineSide(w, h int) int {
	fw, fh := fitImage(w, h, colW, imageMaxH)
	gw, gh := fitImage(h, w, colW, imageMaxH)
	return int(math.Ceil(float64(max(fw, fh, gw, gh)))) * imagePx
}

// snapImages is an entry's images for Snapshot.
func snapImages(it *item) []SnapImage {
	var out []SnapImage
	for _, s := range it.slots {
		if s.pic == nil {
			continue
		}
		si := SnapImage{Path: s.pic.path, State: "loading", Box: [4]float32{s.rect.X, s.rect.Y, s.rect.W, s.rect.H}}
		switch s.pic.state {
		case picShown:
			si.State = "shown"
		case picFailed:
			si.State, si.Reason = "failed", imageReason(s.pic.err)
			si.Retry = [4]float32{s.again.X, s.again.Y, s.again.W, s.again.H}
		}
		out = append(out, si)
	}
	return out
}
