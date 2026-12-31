package shell

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/gif"
	"image/jpeg"
	"math/rand"
	"strings"
	"sync"
	"testing"
	"time"

	"koto/clients/mygo/backend"
	"koto/clients/mygo/backend/mock"
)

// files is a workspace that counts its reads; hold, when set, keeps every
// read waiting for one receive.
type files struct {
	mu        sync.Mutex
	data      map[string][]byte
	errs      map[string]error
	reads     []string
	now, most int
	hold      chan struct{}
}

func (f *files) read(ctx context.Context, group, path string) (backend.File, error) {
	f.mu.Lock()
	f.reads = append(f.reads, group+"/"+path)
	f.now++
	f.most = max(f.most, f.now)
	hold := f.hold
	f.mu.Unlock()
	if hold != nil {
		select {
		case <-hold:
		case <-ctx.Done():
		}
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.now--
	if err := f.errs[path]; err != nil {
		return backend.File{}, err
	}
	if d, ok := f.data[path]; ok {
		mime := "image/png"
		if bytes.HasPrefix(d, []byte{0xff, 0xd8}) {
			mime = "image/jpeg"
		}
		return backend.File{Data: d, Mime: mime}, nil
	}
	return backend.File{}, backend.ErrFileNotFound
}

func (f *files) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.reads)
}

// imageLayouts runs fn in the desktop layout and on the phone, on an empty
// log that opened a while ago.
func imageLayouts(t *testing.T, f *files, fn func(t *testing.T, h *harness, ch *chat, d *dragScroll, mobile bool)) {
	for _, mobile := range []bool{false, true} {
		t.Run(map[bool]string{false: "desktop", true: "mobile"}[mobile], func(t *testing.T) {
			f.mu.Lock()
			f.reads, f.now, f.most = nil, 0, 0
			f.mu.Unlock()
			h := newHarnessWith(t, mock.Options{OnReadFile: f.read})
			d := &h.app.deskChat
			if mobile {
				h.tt.SetSize(390, 844)
				h.app.OpenChat()
				d = &h.app.chatScroll
			}
			h.tt.Frame()
			h.tt.Advance(3 * time.Second)
			fn(t, h, h.app.current(), d, mobile)
		})
	}
}

func (h *harness) agent(id, text string) *item {
	ch := h.app.current()
	h.app.apply(ch, backend.Event{T: backend.EvMsg, ID: id, Role: backend.RoleAssistant, Text: text})
	h.tt.Frame()
	return ch.byID[id]
}

// loaded waits until no image near the screen is left to load.
func (h *harness) loaded(it *item) {
	h.t.Helper()
	h.drainUntil("images of "+it.ID, func() bool {
		for _, s := range it.slots {
			if s.pic.state == picIdle || s.pic.state == picLoading {
				return false
			}
		}
		return len(it.slots) > 0
	})
}

func TestChatImageShowsAndOpens(t *testing.T) {
	f := &files{data: map[string][]byte{"goal/x/a.png": pngBytes(t, 900, 500), "goal/x/b.png": pngBytes(t, 40, 30)}}
	imageLayouts(t, f, func(t *testing.T, h *harness, ch *chat, d *dragScroll, mobile bool) {
		h.tt.SetSize(map[bool]int{false: 1100, true: 390}[mobile], 2000) // all of it in view
		it := h.agent("i1", "look:\n![the chart](goal/x/a.png)\ngoal/x/b.png\ndone")
		h.loaded(it)
		h.tt.Frame()
		if n := f.count(); n != 2 {
			t.Fatalf("%d reads: %v", n, f.reads)
		}
		if f.reads[0] != "main/goal/x/a.png" && f.reads[1] != "main/goal/x/a.png" {
			t.Errorf("not the message's own group: %v", f.reads)
		}
		h.want("look:")
		h.want("the chart")
		h.want("b.png")
		h.want("done")
		maxH := float32(imageMaxH)
		if mobile {
			maxH = imageMaxHPhone
		}
		r, ok := h.tt.Find("Open image the chart")
		if !ok || r.H > maxH+0.5 || r.W/r.H < 1.7 || r.W/r.H > 1.9 {
			t.Errorf("chart box %v %v, want 9:5 and at most %v high", r, ok, maxH)
		}
		if s := it.slots[1].pic; s.w != 40 || s.h != 30 {
			t.Errorf("icon %dx%d", s.w, s.h)
		}
		imgs := h.app.Snapshot().Messages[len(ch.items)-1].Images
		if len(imgs) != 2 || imgs[0].State != "shown" || imgs[1].State != "shown" {
			t.Errorf("snapshot images %+v", imgs)
		}
		h.click("Open image the chart")
		h.drainUntil("viewer", func() bool { return h.app.ViewerState() == "image" })
		if h.app.view.path != "goal/x/a.png" {
			t.Errorf("viewer on %s", h.app.view.path)
		}
	})
}

func TestChatImageNeverFetches(t *testing.T) {
	f := &files{}
	imageLayouts(t, f, func(t *testing.T, h *harness, ch *chat, d *dragScroll, mobile bool) {
		for i, s := range []string{
			"![x](http://evil.example/a/b.png)", "![x](https://evil.example/a/b.png?leak=1)", "![x](//evil.example/a/b.png)",
			"![x](data:image/png;base64,iVBORw0KGgo=)", "![x](file:///workspace/a/b.png)", "![x](blob:a/b.png)",
			"![x](../a/b.png)", "![x](a/../../b.png)", "![x](/etc/a/b.png)", "![x](/workspace/../a/b.png)",
			"![x](.cs/uploads/b.png)", "![x](a/.git/b.png)", "![x](a/.b.png)", "![x](./.cs/b.png)",
			"http://evil.example/a/b.png", "//evil.example/a/b.png", "../a/b.png", ".cs/uploads/b.png", "/etc/a/b.png",
			"see a/b.png here", "```\n![x](a/b.png)\n```", "`![x](a/b.png)`",
		} {
			it := h.agent(fmt.Sprintf("n%d", i), s)
			h.tt.Frame()
			if len(it.slots) != 0 {
				t.Errorf("%s: %d images", s, len(it.slots))
			}
		}
		// The user's own words and system lines are no agent images.
		h.app.apply(ch, backend.Event{T: backend.EvMsg, ID: "u", Role: backend.RoleUser, Text: "![x](a/b.png)\na/c.png"})
		h.app.apply(ch, backend.Event{T: backend.EvMsg, ID: "s", Role: "system", Text: "![x](a/b.png)"})
		h.tt.Frame()
		h.tt.Frame()
		if f.count() != 0 {
			t.Fatalf("fetched %v", f.reads)
		}
		if o := h.tt.OpenedURLs(); len(o) != 0 {
			t.Fatalf("opened %v", o)
		}
		// An http address still asks before it opens.
		h.agent("last", "![x](http://evil.example/ask)")
		h.tt.Frame()
		h.click("http://evil.example/ask")
		h.tt.Frame()
		if !h.app.confirmOpen || len(h.tt.OpenedURLs()) != 0 || f.count() != 0 {
			t.Errorf("confirm %v opened %v reads %v", h.app.confirmOpen, h.tt.OpenedURLs(), f.reads)
		}
	})
}

func TestChatImageStreaming(t *testing.T) {
	f := &files{data: map[string][]byte{"a/b.png": pngBytes(t, 40, 30)}}
	imageLayouts(t, f, func(t *testing.T, h *harness, ch *chat, d *dragScroll, mobile bool) {
		h.app.apply(ch, backend.Event{T: backend.EvTurn, State: backend.TurnRunning})
		for _, p := range []string{"here ![x", "](a/", "b.pn", "g"} {
			h.app.apply(ch, backend.Event{T: backend.EvDelta, ID: "d1", Text: p})
			h.tt.Frame()
			h.tt.Frame()
			if f.count() != 0 {
				t.Fatalf("fetched %v before the reference was whole", f.reads)
			}
		}
		h.app.apply(ch, backend.Event{T: backend.EvDelta, ID: "d1", Text: ") and"})
		h.tt.Frame()
		it := ch.byID["d1"]
		h.loaded(it)
		// More text and the final message keep the picture.
		h.app.apply(ch, backend.Event{T: backend.EvDelta, ID: "d1", Text: " more"})
		h.tt.Frame()
		h.app.apply(ch, backend.Event{T: backend.EvMsg, ID: "d1", Role: backend.RoleAssistant, Text: "here ![x](a/b.png) and more"})
		h.app.apply(ch, backend.Event{T: backend.EvTurn, State: "idle"})
		h.tt.Frame()
		h.tt.Frame()
		if f.count() != 1 || it.slots[0].pic.state != picShown {
			t.Errorf("reads %v state %v", f.reads, it.slots[0].pic.state)
		}
	})
}

// One message reads a path once; a later message reads it again.
func TestChatImageCachePerMessage(t *testing.T) {
	f := &files{data: map[string][]byte{"a/b.png": pngBytes(t, 40, 30)}}
	imageLayouts(t, f, func(t *testing.T, h *harness, ch *chat, d *dragScroll, mobile bool) {
		h.loaded(h.agent("c1", "![x](a/b.png) ![y](a/b.png)"))
		if f.count() != 1 {
			t.Fatalf("one message: reads %v", f.reads)
		}
		h.loaded(h.agent("c2", "![x](a/b.png)"))
		if f.count() != 2 {
			t.Errorf("later message: reads %v", f.reads)
		}
	})
}

func TestChatImageFailureAndRetry(t *testing.T) {
	big := append(pngBytes(t, 4, 4), make([]byte, MaxImageBytes)...)
	f := &files{
		data: map[string][]byte{"a/text.png": []byte("hello"), "a/cut.png": pngBytes(t, 90, 90)[:60], "a/px.png": pngHeader(5000, 5000), "a/big.png": big},
		errs: map[string]error{"a/off.png": backend.ErrVMStopped, "a/large.png": backend.ErrFileTooLarge, "a/type.png": backend.ErrFileType, "a/dim.png": backend.ErrFilePixels, "a/odd.png": errors.New("boom")},
	}
	imageLayouts(t, f, func(t *testing.T, h *harness, ch *chat, d *dragScroll, mobile bool) {
		for p, reason := range map[string]string{
			"a/gone.png": "file gone", "a/off.png": "VM stopped", "a/large.png": "over 10 MB", "a/big.png": "over 10 MB",
			"a/type.png": "not an image", "a/text.png": "not an image", "a/cut.png": "broken image", "a/px.png": "too many pixels", "a/dim.png": "too many pixels", "a/odd.png": "loading failed",
		} {
			n := f.count()
			it := h.agent("f"+p, "![pic]("+p+")")
			h.loaded(it)
			for range 5 {
				h.tt.Frame()
			}
			h.want("No image, " + reason + ":")
			h.want(p)
			h.want("Retry")
			if got := f.count() - n; got != 1 {
				t.Errorf("%s: %d reads, want no retry on its own", p, got)
			}
		}
		// The VM runs again: a tap loads it.
		f.mu.Lock()
		delete(f.errs, "a/off.png")
		f.data["a/off.png"] = pngBytes(t, 60, 40)
		f.mu.Unlock()
		it := ch.byID["fa/off.png"]
		it2 := h.agent("again", "![pic](a/off.png)")
		h.loaded(it2)
		if it.slots[0].pic.state != picFailed {
			t.Fatal("the old message loaded without a tap")
		}
		f.mu.Lock()
		f.errs["a/back.png"] = backend.ErrVMStopped
		f.mu.Unlock()
		it3 := h.agent("back", "![pic](a/back.png)")
		h.loaded(it3)
		f.mu.Lock()
		delete(f.errs, "a/back.png")
		f.data["a/back.png"] = pngBytes(t, 60, 40)
		f.mu.Unlock()
		h.tt.Frame()
		h.click("Retry a/back.png")
		h.drainUntil("the retry", func() bool { return it3.slots[0].pic.state == picShown })
		h.want("pic")
		// The path opens the viewer, which has its own words for it.
		it4 := h.agent("path", "![pic](a/none.png)")
		h.loaded(it4)
		h.tt.Frame()
		h.click("Open a/none.png")
		h.drainUntil("viewer", func() bool { return h.app.ViewerState() == "notfound" })
		h.app.CloseViewer()
		f.mu.Lock()
		delete(f.data, "a/off.png")
		delete(f.data, "a/back.png")
		f.errs["a/off.png"] = backend.ErrVMStopped
		f.mu.Unlock()
	})
}

// pump runs posted work and frames for a while.
func (h *harness) pump(d time.Duration) {
	for end := time.After(d); ; {
		select {
		case fn := <-h.q:
			fn()
			h.tt.Frame()
		case <-end:
			h.tt.Frame()
			return
		}
	}
}

func TestChatImageLoadLimits(t *testing.T) {
	f := &files{data: map[string][]byte{}, hold: make(chan struct{})}
	var msg strings.Builder
	for i := range 20 {
		p := fmt.Sprintf("a/%d.png", i)
		f.data[p] = pngBytes(t, 30, 20)
		fmt.Fprintf(&msg, "![](%s)\n", p)
	}
	imageLayouts(t, f, func(t *testing.T, h *harness, ch *chat, d *dragScroll, mobile bool) {
		it := h.agent("many", msg.String())
		if len(it.slots) != ImagesPerMessage {
			t.Fatalf("%d images in one message", len(it.slots))
		}
		h.pump(50 * time.Millisecond)
		if f.now != imageLoads || f.count() != imageLoads {
			t.Fatalf("%d loads under way, %d reads", f.now, f.count())
		}
		for range 3 * ImagesPerMessage {
			select {
			case f.hold <- struct{}{}:
			case <-time.After(20 * time.Millisecond):
			}
			h.pump(5 * time.Millisecond)
		}
		if f.most > imageLoads {
			t.Errorf("%d loads at once", f.most)
		}
		// The log is at its end; what is more than a screen away waits.
		if n := f.count(); n == 0 || n >= ImagesPerMessage {
			t.Errorf("%d of %d images loaded, want only the near ones", n, ImagesPerMessage)
		}
		if s := it.slots[0].pic; s.state != picIdle {
			t.Errorf("first image, far above the screen: state %v", s.state)
		}
	})
}

func TestChatImageMemory(t *testing.T) {
	f := &files{data: map[string][]byte{"a/b.png": pngBytes(t, 1800, 800)}}
	imageLayouts(t, f, func(t *testing.T, h *harness, ch *chat, d *dragScroll, mobile bool) {
		var its []*item
		peak := 0
		for i := range 24 {
			it := h.agent(fmt.Sprintf("m%d", i), fmt.Sprintf("n %d\n![](a/b.png)", i))
			h.loaded(it)
			its = append(its, it)
			peak = max(peak, h.app.imgBytes)
		}
		h.tt.Frame()
		sum := 0
		for _, it := range its {
			p := it.slots[0].pic
			if (p.bmp != nil) != (p.state == picShown) || (p.bmp == nil) != (p.bytes == 0) {
				t.Errorf("%s: bitmap %v, state %v, %d bytes", it.ID, p.bmp != nil, p.state, p.bytes)
			}
			sum += p.bytes
		}
		if sum != h.app.imgBytes || sum > imageMemory || peak > imageMemory+imageLoads*imageBytesMax {
			t.Errorf("holds %d bytes, counted %d, peak %d, limit %d", sum, h.app.imgBytes, peak, imageMemory)
		}
		first := its[0].slots[0]
		if first.pic.state != picIdle {
			t.Fatalf("the oldest picture stayed: state %v", first.pic.state)
		}
		// Back at the top it loads again, in the room it had.
		room := h.app.slotHeight(first.lay)
		n := f.count()
		d.pinned = false
		d.st.Y = max(0, d.st.Y+first.rect.Y-d.rect.Y-100)
		h.tt.Frame()
		h.drainUntil("the first picture again", func() bool { return first.pic.state == picShown })
		if f.count() == n || h.app.slotHeight(first.lay) != room {
			t.Errorf("reads %d -> %d, height %v -> %v", n, f.count(), room, h.app.slotHeight(first.lay))
		}
	})
}

// textY is where s was drawn last; it must be whole in the log's view (Find
// clips to it).
func (h *harness) textY(s string) float32 {
	h.t.Helper()
	r, ok := h.tt.Find(s)
	v := h.app.chatLog().rect
	if !ok || r.Y <= v.Y || r.Y+r.H >= v.Y+v.H {
		h.t.Fatalf("%q not in view: %v %v in %v", s, r, ok, v)
	}
	return r.Y
}

// inView is a line of fill(prefix) in the upper half of the view, its
// number and place, and the lines' distance.
func (h *harness) inView(prefix string) (k int, y, step float32) {
	h.t.Helper()
	v := h.app.chatLog().rect
	for i := range 40 {
		if r, ok := h.tt.Find(fmt.Sprintf("%s line %d", prefix, i)); ok && r.Y > v.Y+20 && r.Y < v.Y+v.H/2 {
			y = h.textY(fmt.Sprintf("%s line %d", prefix, i))
			return i, y, h.textY(fmt.Sprintf("%s line %d", prefix, i+1)) - y
		}
	}
	h.t.Fatalf("no line of %q in view", prefix)
	return
}

// A picture that arrives, smaller than the room kept for it or not at all,
// moves no text on the screen: with the image in view, and with it above.
func TestChatImageKeepsPlace(t *testing.T) {
	near := func(a, b float32) bool { return a-b < 0.6 && b-a < 0.6 }
	for name, data := range map[string][]byte{"icon": pngBytes(t, 32, 32), "wide": pngBytes(t, 1600, 300), "tall": pngBytes(t, 300, 900), "gone": nil} {
		t.Run(name, func(t *testing.T) {
			f := &files{data: map[string][]byte{}, hold: make(chan struct{})}
			if data != nil {
				f.data["a/b.png"] = data
			}
			imageLayouts(t, f, func(t *testing.T, h *harness, ch *chat, d *dragScroll, mobile bool) {
				fill(h, ch, "before", 40)
				it := h.agent("img", "above the image\n![pic](a/b.png)")
				fill(h, ch, "after", 40)
				h.tt.Frame()
				h.tt.Frame()
				s := it.slots[0]
				look := func(top float32) { // scrolls the slot's top to top, in the view
					d.pinned = false
					// A far jump goes by the heights the log estimates for rows it
					// never showed; a near one, as the user scrolls, is exact.
					for range 3 {
						d.st.Y += s.rect.Y - d.rect.Y - top
						h.tt.Frame()
						h.tt.Frame()
					}
					if at := s.rect.Y - d.rect.Y; !near(at, top) {
						t.Fatalf("the slot is at %v, want %v", at, top)
					}
				}
				// In view.
				look(100)
				if s.pic.state != picLoading {
					t.Fatalf("state %v, want loading", s.pic.state)
				}
				up, down := h.textY("above the image"), h.textY("after line 0")
				f.hold <- struct{}{}
				h.loaded(it)
				h.tt.Frame()
				if u, w := h.textY("above the image"), h.textY("after line 0"); u != up || w != down {
					t.Fatalf("text moved: above %v -> %v, below %v -> %v", up, u, down, w)
				}
				// Scrolled past by a known distance, the slot takes its real
				// height, and the text is where the scrolling put it.
				before := s.lay
				if s.lay == s.pic.layout() {
					t.Fatalf("nothing to settle: %+v", s.lay)
				}
				by := h.app.slotHeight(s.lay) + 200
				look(-h.app.slotHeight(s.lay) - 100)
				h.tt.Frame()
				k, y, step := h.inView("after")
				if want := down - by + float32(k)*step; !near(y, want) {
					t.Errorf("after line %d at %v, scrolling put it at %v: the image above moved it", k, y, want)
				}
				if s.lay == before || s.lay != s.pic.layout() {
					t.Errorf("above the screen the slot kept %+v, picture %+v", s.lay, s.pic.layout())
				}
				// A new one that loads while it is above the screen.
				it2 := h.agent("img2", "x\n![pic](a/b.png)")
				fill(h, ch, "tail", 40)
				h.tt.Frame()
				h.tt.Frame()
				s = it2.slots[0]
				look(-h.app.slotHeight(s.lay) - 100)
				if s.pic.state != picLoading {
					t.Fatalf("near above: state %v", s.pic.state)
				}
				k, y, _ = h.inView("tail")
				f.hold <- struct{}{}
				h.loaded(it2)
				h.tt.Frame()
				h.tt.Frame()
				if got := h.textY(fmt.Sprintf("tail line %d", k)); !near(got, y) || s.lay != s.pic.layout() {
					t.Errorf("text moved %v -> %v as an image above loaded, slot %+v", y, got, s.lay)
				}
			})
		})
	}
}

// At the end of the log, an image that loads leaves it at the end.
func TestChatImageStaysAtEnd(t *testing.T) {
	f := &files{data: map[string][]byte{"a/i.png": pngBytes(t, 32, 32), "a/b.png": pngBytes(t, 900, 900)}}
	imageLayouts(t, f, func(t *testing.T, h *harness, ch *chat, d *dragScroll, mobile bool) {
		fill(h, ch, "before", 60)
		for i, p := range []string{"a/i.png", "a/b.png", "a/none.png"} {
			it := h.agent(fmt.Sprint("e", i), "![pic]("+p+")\nthe last words "+p)
			h.tt.Frame()
			at := h.textY("the last words " + p)
			h.loaded(it)
			h.tt.Frame()
			h.tt.Frame()
			if !atEnd(d) || !d.pinned {
				t.Fatalf("%s left the end: y %v of %v, pinned %v", p, d.st.Y, d.st.MaxY, d.pinned)
			}
			y := h.textY("the last words " + p)
			if y != at {
				t.Errorf("%s moved the last words %v -> %v", p, at, y)
			}
			fill(h, ch, fmt.Sprint("more", i), 1) // the log moves on: the slot settles
			h.tt.Frame()
			h.tt.Frame()
			if !atEnd(d) || it.slots[0].lay != it.slots[0].pic.layout() {
				t.Fatalf("%s after a new entry: y %v of %v, lay %+v; was at %v", p, d.st.Y, d.st.MaxY, it.slots[0].lay, y)
			}
		}
	})
}

// Nothing of an image, its caption or its failure line leaves the column.
func TestChatImageFits(t *testing.T) {
	long := strings.Repeat("a very long alt text ", 20)
	name := "a/" + strings.Repeat("long-directory-name/", 8) + "x.png"
	f := &files{
		data: map[string][]byte{"a/wide.png": pngBytes(t, 3000, 200), "a/tall.png": pngBytes(t, 200, 3000), "a/line.png": pngBytes(t, 4000, 1), "a/dot.png": pngBytes(t, 1, 1), "a/big.png": pngBytes(t, 1500, 1500)},
		errs: map[string]error{"a/px.png": errManyPixels},
	}
	paths := []string{"a/wide.png", "a/tall.png", "a/line.png", "a/dot.png", "a/big.png", "a/px.png", name}
	for _, w := range []int{320, 390, 900, 1440} {
		t.Run(fmt.Sprint(w), func(t *testing.T) {
			h := newHarnessWith(t, mock.Options{OnReadFile: f.read})
			h.tt.SetSize(w, 844)
			h.app.OpenChat()
			h.tt.Frame()
			d := h.app.chatLog()
			for i, p := range paths {
				it := h.agent(fmt.Sprint("w", i), "!["+long+"]("+p+")")
				h.loaded(it)
				h.tt.Frame()
				h.tt.Frame()
				for _, s := range []string{"Open image " + strings.TrimSpace(long), "Open " + p, "Retry " + p, strings.TrimSpace(long)} {
					r, ok := h.tt.Find(s)
					if !ok {
						continue
					}
					pad := h.app.metrics().chatPad
					if r.X < d.rect.X+pad-0.5 || r.X+r.W > d.rect.X+d.rect.W-pad+0.5 {
						t.Errorf("%s: %.20q spans %v..%v, log %v..%v", p, s, r.X, r.X+r.W, d.rect.X, d.rect.X+d.rect.W)
					}
					if h.app.mobile && strings.HasPrefix(s, "Retry") && (r.H < TouchTarget || r.W < TouchTarget) {
						t.Errorf("%s: retry is %vx%v", p, r.W, r.H)
					}
				}
				p := it.slots[0].pic
				_, maxH := h.app.imageBox()
				if iw, ih := fitImage(p.w, p.h, 1e9, maxH); p.state == picShown && (iw > float32(p.w) && p.w > 0 || ih > maxH) {
					t.Errorf("%s shows %vx%v from %dx%d", p.path, iw, ih, p.w, p.h)
				}
			}
		})
	}
}

// ---- hostile files ----

// pngHeader is a png that claims w x h and has no pixels.
func pngHeader(w, h int) []byte {
	b := hugePNGHeader()
	for i, v := range []int{w, h} {
		at := 16 + 4*i
		b[at], b[at+1], b[at+2], b[at+3] = byte(v>>24), byte(v>>16), byte(v>>8), byte(v)
	}
	c := crc32IEEE(b[12:29])
	b[29], b[30], b[31], b[32] = byte(c>>24), byte(c>>16), byte(c>>8), byte(c)
	return b
}

func sampleImages(t *testing.T) map[string][]byte {
	t.Helper()
	src := image.NewPaletted(image.Rect(0, 0, 60, 40), []color.Color{color.Black, color.White})
	for i := range src.Pix {
		src.Pix[i] = byte(i / 7 % 2)
	}
	var j, g bytes.Buffer
	if err := jpeg.Encode(&j, src, nil); err != nil {
		t.Fatal(err)
	}
	second := image.NewPaletted(image.Rect(0, 0, 60, 40), src.Palette)
	if err := gif.EncodeAll(&g, &gif.GIF{Image: []*image.Paletted{src, second}, Delay: []int{5, 5}}); err != nil {
		t.Fatal(err)
	}
	out := map[string][]byte{"png": pngBytes(t, 60, 40), "jpeg": j.Bytes(), "gif": g.Bytes()}
	for k, s := range map[string]string{
		"webp lossy":    "UklGRiIAAABXRUJQVlA4IBYAAAAwAQCdASoBAAEADsD+JaQAA3AAAAAA",
		"webp lossless": "UklGRhoAAABXRUJQVlA4TA0AAAAvAAAAEAcQERGIiP4HAA==",
	} {
		b, err := base64.StdEncoding.DecodeString(s)
		if err != nil {
			t.Fatal(err)
		}
		out[k] = b
	}
	return out
}

// Every format decodes; cut short or with bytes changed it gives an error
// or a picture within the limits, and never a panic.
func TestDecodeInlineHostile(t *testing.T) {
	r := rand.New(rand.NewSource(1))
	for name, data := range sampleImages(t) {
		d, err := decodeInline(data)
		if err != nil || d.bmp == nil || d.w < 1 || d.h < 1 {
			t.Fatalf("%s: %+v %v", name, d, err)
		}
		try := func(what string, b []byte) {
			d, err := decodeInline(b)
			if (err == nil) == (d.bmp == nil) {
				t.Fatalf("%s %s: bitmap %v, err %v", name, what, d.bmp != nil, err)
			}
			if err == nil && (d.w*d.h > MaxInlinePixels || d.bytes > imageBytesMax) {
				t.Fatalf("%s %s: %dx%d, %d bytes", name, what, d.w, d.h, d.bytes)
			}
		}
		for i := 0; i < len(data); i += max(1, len(data)/60) {
			try(fmt.Sprintf("cut at %d", i), data[:i])
		}
		for i := range 300 {
			b := bytes.Clone(data)
			for range 1 + r.Intn(4) {
				b[r.Intn(len(b))] = byte(r.Intn(256))
			}
			try(fmt.Sprintf("mutation %d", i), b)
		}
	}
	for _, c := range []struct {
		name string
		data []byte
		want error
	}{
		{"empty", nil, errNotImage},
		{"svg", []byte("<svg xmlns='http://www.w3.org/2000/svg'/>"), errNotImage},
		{"html", []byte("<html>"), errNotImage},
		{"bmp", append([]byte("BM"), make([]byte, 60)...), errNotImage},
		{"png magic only", []byte("\x89PNG\r\n\x1a\n"), errBroken},
		{"over 20 MP", pngHeader(5000, 4001), errManyPixels},
		{"one side", pngHeader(MaxImageDim+1, 1), errManyPixels},
		{"zero wide", pngHeader(0, 5), errBroken},
		{"no pixels", pngHeader(100, 100), errBroken},
		{"over 10 MiB", append(pngBytes(t, 4, 4), make([]byte, MaxImageBytes)...), backend.ErrFileTooLarge},
	} {
		if _, err := decodeInline(c.data); !errors.Is(err, c.want) {
			t.Errorf("%s: %v, want %v", c.name, err, c.want)
		}
	}
}

func TestDecodeInlineScales(t *testing.T) {
	d, err := decodeInline(pngBytes(t, 3000, 2000))
	if err != nil {
		t.Fatal(err)
	}
	w, h := d.bmp.Size()
	if d.w != 3000 || d.h != 2000 || h != 2*imageMaxH || w != 960 {
		t.Errorf("real %dx%d, kept %dx%d", d.w, d.h, w, h)
	}
	for _, c := range [][2]int{{16384, 1}, {1, 16384}, {4000, 5000}, {5000, 4000}, {760, 320}} {
		s := inlineSide(c[0], c[1])
		w, h := fitImage(c[0], c[1], float32(s), float32(s))
		if int(w)*int(h)*4*4/3 > imageBytesMax {
			t.Errorf("%v keeps %vx%v", c, w, h)
		}
	}
}

// The viewer refuses what would not fit in memory.
func TestViewerPixelLimit(t *testing.T) {
	f := &files{data: map[string][]byte{"a/b.png": pngHeader(16000, 16000)}}
	h := newHarnessWith(t, mock.Options{OnReadFile: f.read})
	h.app.OpenPath("a/b.png")
	h.drainUntil("viewer", func() bool { return h.app.ViewerState() != "loading" })
	if h.app.ViewerState() != "error" || !strings.Contains(h.app.view.err.Error(), "too many pixels") {
		t.Errorf("%s %v", h.app.ViewerState(), h.app.view.err)
	}
}
