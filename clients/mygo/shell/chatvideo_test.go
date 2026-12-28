package shell

import (
	"fmt"
	"math"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"koto/clients/mygo/backend"
)

// fakePlayer is a VideoPlayer that records what it is told and stands for
// the element: where it is, whether it shows.
type fakePlayer struct {
	calls     []string // all but Place and Hide
	open      string
	st        VideoState
	changed   func(VideoState)
	box, clip ui.Rect
	zoom      float32
	shown     bool
	// slow: a seek is under way until arrive. seeks are the seconds asked for,
	// over how often one was asked for while another was under way.
	slow  bool
	seeks []float64
	over  int
}

func (p *fakePlayer) say(f string, a ...any) { p.calls = append(p.calls, fmt.Sprintf(f, a...)) }
func (p *fakePlayer) tell()                  { p.changed(p.st) }

func (p *fakePlayer) Open(group, path string, changed func(VideoState)) {
	p.say("open %s/%s", group, path)
	p.open, p.changed, p.shown = group+"/"+path, changed, false
	p.st = VideoState{Playing: true}
}
func (p *fakePlayer) Play()        { p.say("play"); p.st.Playing = true; p.tell() }
func (p *fakePlayer) Pause()       { p.say("pause"); p.st.Playing = false; p.tell() }
func (p *fakePlayer) Mute(on bool) { p.say("mute %v", on); p.st.Muted = on; p.tell() }
func (p *fakePlayer) Hide()        { p.shown = false }
func (p *fakePlayer) Close()       { p.say("close"); p.open, p.shown = "", false }
func (p *fakePlayer) Seek(to time.Duration) {
	p.say("seek")
	if p.st.Seeking {
		p.over++
	}
	p.seeks = append(p.seeks, to.Seconds())
	p.st.Pos, p.st.Seeking = to, p.slow
	p.tell()
}

// arrive ends the seek under way.
func (p *fakePlayer) arrive() { p.st.Seeking = false; p.tell() }

func (p *fakePlayer) Place(box, clip ui.Rect, zoom float32) {
	p.box, p.clip, p.zoom, p.shown = box, clip, zoom, true
}

// ready has the open video know its length, a minute.
func (h *harness) ready(p *fakePlayer) {
	p.st.Ready, p.st.Dur = true, time.Minute
	p.tell()
	h.tt.Frame()
}

// videoLayouts is imageLayouts with a player.
func videoLayouts(t *testing.T, fn func(t *testing.T, h *harness, p *fakePlayer, f *files, d *dragScroll, mobile bool)) {
	f := &files{}
	imageLayouts(t, f, func(t *testing.T, h *harness, ch *chat, d *dragScroll, mobile bool) {
		p := &fakePlayer{}
		h.app.SetVideo(p)
		fn(t, h, p, f, d, mobile)
	})
}

func (h *harness) video(it *item, n int) SnapVideo { h.t.Helper(); return h.app.snapVideos(it)[n] }

func filler(n int) string { return strings.Repeat("a line of the log\n\n", n) }

func near(a, b float32) bool { return math.Abs(float64(a-b)) < 0.6 }

func TestParseChatVideos(t *testing.T) {
	for in, want := range map[string]string{
		"![a run](out/run.webm)":                "<a run|out/run.webm>",
		"see:\nout/run.mp4\ndone":               "x",
		"- `/workspace/out/RUN.MP4`":            "<|out/RUN.MP4>",
		"out/run.m4v":                           "<|out/run.m4v>",
		"the file out/run.mp4 is ready":         "",
		"![x](https://evil.example/a.mp4)":      "",
		"https://evil.example/a/b.mp4":          "",
		"![x](//evil.example/a.mp4)":            "",
		"![x](../other/a.mp4)":                  "",
		"![x](/etc/a.mp4)":                      "",
		"![x](.ssh/a.mp4)":                      "",
		"![x](out/a.mp4?group=other)":           "",
		"![x](out/a.mp4&group=other)":           "",
		"![x](javascript:a/b.mp4)":              "",
		"<video src=\"out/a.mp4\" autoplay>":    "",
		"out/run.mp4.exe":                       "",
		"```\nout/run.mp4\n```":                 "",
		"![x](blob:https://evil.example/a.mp4)": "",
	} {
		n, vid := 0, 0
		for _, b := range ParseChat(in) {
			if b.Image != nil {
				n++
				if b.Image.Video() {
					vid++
				}
			}
		}
		if want == "" {
			if vid != 0 {
				t.Errorf("%q shows a video", in)
			}
			continue
		}
		if n != 1 || vid != 1 {
			t.Errorf("%q: %d references, %d videos", in, n, vid)
		}
	}
	if (ImageRef{Path: "a/b.png"}).Video() {
		t.Error("a png is no video")
	}
}

func TestVideoFailure(t *testing.T) {
	for _, c := range []struct {
		status int
		text   string
		begun  bool
		want   string
	}{
		{0, "", true, "no connection"}, {206, "", false, "format not supported"}, {200, "", false, "format not supported"},
		{206, "", true, "playback stopped"}, {401, "", false, "log in again"}, {403, "", false, "not allowed"}, {404, "", false, "file gone"},
		{501, "", false, "koto needs an update"},
		{409, "Conflict: video reads need a newer guest image; update", false, "koto needs an update"},
		{409, "Conflict: video is larger than 536870912 bytes", false, "over 512 MB"},
		{409, "Conflict: file changed while it was being read", true, "file changed"},
		{409, "Conflict: file type not allowed (mp4, webm video only)", false, "not mp4 or webm"},
		{503, "Service Unavailable: too many concurrent video reads", false, "too many videos open"},
		{503, "Service Unavailable: group not running", false, "VM stopped"}, {502, "<b>x</b>", false, "loading failed"},
	} {
		if got := VideoFailure(c.status, c.text, c.begun); got != c.want {
			t.Errorf("%d %q %v: %q, want %q", c.status, c.text, c.begun, got, c.want)
		}
	}
}

// Nothing is asked for until a tap: not when it shows, scrolls, or waits.
func TestVideoNothingBeforeTap(t *testing.T) {
	videoLayouts(t, func(t *testing.T, h *harness, p *fakePlayer, f *files, d *dragScroll, mobile bool) {
		it := h.agent("v1", filler(5)+"![the run](out/a.webm)\n\nout/b.mp4\n\nhttps://evil.example/x/c.mp4\n\n![w](https://evil.example/d.mp4)")
		h.tt.Advance(5 * time.Second)
		d.st.Y = 0
		h.tt.Frame()
		d.toEnd()
		h.tt.Frame()
		if len(p.calls) != 0 || p.shown || f.count() != 0 {
			t.Fatalf("before a tap: player %q, reads %v", p.calls, f.reads)
		}
		if len(it.videos) != 2 {
			t.Fatalf("%d videos", len(it.videos))
		}
		h.want("the run · a.webm")
		h.want("b.mp4")
		if mobile && h.tt.FramePending() { // the desktop's list has timers of its own
			t.Error("a tile at rest asks for frames")
		}
		h.click("Play video b.mp4")
		if !slices.Equal(p.calls, []string{"open main/out/b.mp4"}) || f.count() != 0 {
			t.Fatalf("after the tap: player %q, reads %v", p.calls, f.reads)
		}
		if s := h.video(it, 1); s.State != "loading" {
			t.Errorf("state %q", s.State)
		}
		h.want("Loading video")
		if mobile && h.tt.FramePending() { // the desktop's list has timers of its own
			t.Error("an open video asks for frames by itself")
		}
	})
}

// The tap opens inside its own event, as browsers want for sound.
func TestVideoOpensInTheEvent(t *testing.T) {
	videoLayouts(t, func(t *testing.T, h *harness, p *fakePlayer, f *files, d *dragScroll, mobile bool) {
		h.agent("v1", "out/a.webm")
		inside := false
		ev := h.app.player.(*fakePlayer)
		h.app.SetVideo(&eventPlayer{fakePlayer: ev, open: func() { inside = h.app.tap.last != "" && h.app.tap.lastAt.Equal(h.tt.Now()) }})
		h.click("Play video a.webm")
		if !inside {
			t.Error("opened outside the pointer event")
		}
	})
}

type eventPlayer struct {
	*fakePlayer
	open func()
}

func (p *eventPlayer) Open(g, path string, ch func(VideoState)) {
	p.open()
	p.fakePlayer.Open(g, path, ch)
}

func TestVideoOneAtATime(t *testing.T) {
	videoLayouts(t, func(t *testing.T, h *harness, p *fakePlayer, f *files, d *dragScroll, mobile bool) {
		h.tt.SetSize(map[bool]int{false: 1100, true: 390}[mobile], 1800)
		it := h.agent("v1", "out/a.webm\n\nout/b.webm")
		it2 := h.agent("v2", "out/a.webm") // the same file in another message is another tile
		h.click("Play video b.webm")
		old := p.changed
		h.ready(p)
		if s := h.video(it, 1); s.State != "playing" || s.Dur != 60 {
			t.Fatalf("b: %+v", s)
		}
		h.click("Play video a.webm")
		if want := []string{"open main/out/b.webm", "close", "open main/out/a.webm"}; !slices.Equal(p.calls, want) {
			t.Fatalf("calls %q", p.calls)
		}
		old(VideoState{Ready: true, Playing: true, Failed: "late"}) // of the closed one
		h.tt.Frame()
		if a, b, c := h.video(it, 0), h.video(it, 1), h.video(it2, 0); a.State != "loading" || b.State != "idle" || b.Reason != "" || c.State != "idle" {
			t.Errorf("a %q, b %q, the other message's a %q", a.State, b.State, c.State)
		}
	})
}

// The element is where its tile is painted, in the same frame, through
// scrolling, zooming and resizing, and cut to the log.
func TestVideoFollowsScrollAndZoom(t *testing.T) {
	videoLayouts(t, func(t *testing.T, h *harness, p *fakePlayer, f *files, d *dragScroll, mobile bool) {
		if !mobile {
			h.tt.SetSize(1440, 900) // stays the desktop layout at every zoom below
		}
		it := h.agent("v1", filler(30)+"out/a.webm\n\n"+filler(30))
		tile := func() ui.Rect { // where the last frame laid out the picture
			h.t.Helper()
			r, ok := h.tt.Find(map[bool]string{true: "Pause", false: "Play"}[p.st.Playing] + " picture of a.webm")
			if !ok {
				t.Fatalf("no picture: element %v shown %v, log %v, scroll %v of %v, zoom %v", p.box, p.shown, h.app.chatLog().painted, h.app.chatLog().st.Y, h.app.chatLog().st.MaxY, h.app.zoom.Value())
			}
			return r
		}
		check := func(what string) {
			t.Helper()
			b, z := p.box, h.app.zoom.Value()
			// Find is in window DIPs and cut to the log, the element in the
			// content's DIPs at a zoom.
			l := h.app.chatLog().painted
			top, bottom := max(b.Y, l.Y), min(b.Y+b.H, l.Y+l.H)
			if r := tile(); !p.shown || p.zoom != z || !near(b.X*z, r.X) || !near(top*z, r.Y) || !near(b.W*z, r.W) || !near((bottom-top)*z, r.H) {
				t.Errorf("%s: element %v shown=%v zoom %v, tile %v at zoom %v", what, b, p.shown, p.zoom, r, z)
			}
			if p.clip != h.app.chatLog().painted || p.clip.H <= 0 {
				t.Errorf("%s: clip %v, log %v", what, p.clip, h.app.chatLog().painted)
			}
		}
		// Bring it to the middle and open it.
		h.app.chatLog().pinned = false
		d.st.Y = 0
		h.tt.Frame()
		h.tt.Frame()
		r := it.videos[0].stage
		d.st.Y = r.Y - 250
		h.tt.Frame()
		h.tt.Frame()
		h.click("Play video a.webm")
		h.ready(p)
		check("open")
		y := p.box.Y
		for _, by := range []float32{40, -90, 7, 300} {
			d.st.Y += by
			h.tt.Frame()
			check(fmt.Sprintf("scrolled by %v", by))
		}
		if near(p.box.Y, y) {
			t.Error("the scrolling moved nothing")
		}
		d.st.Y -= 257
		h.tt.Frame()
		if !mobile { // the wheel over the picture scrolls the log
			before := p.box.Y
			h.tt.Wheel(p.box.X+20, p.box.Y+20, 0, 60)
			h.tt.Advance(time.Second)
			h.tt.Frame()
			if near(before, p.box.Y) {
				t.Error("the wheel over the picture does not scroll")
			}
			check("wheel")
		} else { // a finger that starts on the picture drags the log, and is no tap
			n, before := len(p.calls), p.box.Y
			x, y := p.box.X+30, p.box.Y+60
			h.tt.Press(x, y)
			for i := range 6 {
				h.tt.Move(x, y-float32(i+1)*8)
			}
			h.tt.Release(x, y-48)
			h.tt.Advance(2 * time.Second)
			h.tt.Frame()
			if near(before, p.box.Y) {
				t.Error("a drag on the picture does not scroll")
			}
			if len(p.calls) != n && slices.Contains(p.calls[n:], "play") {
				t.Errorf("the drag was a tap: %q", p.calls[n:])
			}
		}
		h.app.player.Play()
		h.tt.Frame()
		for _, z := range []float32{0.8, 1.25, 1.1, 1} {
			h.app.zoom.Set(z)
			h.tt.Frame()
			h.tt.Frame()
			h.tt.Frame()
			r := it.videos[0].stage
			d.st.Y += r.Y - 200
			h.tt.Frame()
			h.tt.Frame()
			if h.app.mobile != mobile {
				t.Fatalf("zoom %v changed the layout", z)
			}
			check(fmt.Sprintf("zoom %v", z))
		}
	})
}

// Scrolled away it hides and stops, in that frame; back again it shows, and
// waits for the user.
func TestVideoScrolledAway(t *testing.T) {
	videoLayouts(t, func(t *testing.T, h *harness, p *fakePlayer, f *files, d *dragScroll, mobile bool) {
		h.agent("v1", filler(60)+"out/a.webm")
		h.click("Play video a.webm")
		h.ready(p)
		if !p.shown {
			t.Fatal("not shown")
		}
		h.app.chatLog().pinned = false
		y := d.st.Y
		d.st.Y = 0
		h.tt.Frame()
		if p.shown || !slices.Equal(p.calls, []string{"open main/out/a.webm", "pause"}) {
			t.Fatalf("scrolled away: shown %v, calls %q", p.shown, p.calls)
		}
		d.st.Y = y
		h.tt.Frame()
		if !p.shown || p.st.Playing || p.open == "" {
			t.Errorf("back: shown %v playing %v open %q", p.shown, p.st.Playing, p.open)
		}
	})
}

// It goes away with its message, its session and the chat itself.
func TestVideoGoneWithItsPlace(t *testing.T) {
	for name, leave := range map[string]func(h *harness, it *item){
		"session": func(h *harness, it *item) { h.app.NextSession() },
		"inbox":   func(h *harness, it *item) { h.app.ToggleInbox() },
		"back": func(h *harness, it *item) {
			if h.app.mobile {
				h.app.Back()
			} else {
				h.app.NextSession()
			}
		},
		"text": func(h *harness, it *item) {
			h.app.apply(h.app.current(), backend.Event{T: backend.EvMsg, ID: it.ID, Role: backend.RoleAssistant, Text: "never mind"})
		},
		"other file": func(h *harness, it *item) {
			h.app.apply(h.app.current(), backend.Event{T: backend.EvMsg, ID: it.ID, Role: backend.RoleAssistant, Text: "out/b.webm"})
		},
		"message": func(h *harness, it *item) { h.app.current().items = nil },
	} {
		t.Run(name, func(t *testing.T) {
			videoLayouts(t, func(t *testing.T, h *harness, p *fakePlayer, f *files, d *dragScroll, mobile bool) {
				it := h.agent("v1", "out/a.webm")
				h.click("Play video a.webm")
				h.ready(p)
				leave(h, it)
				h.tt.Frame()
				if p.open != "" || p.shown || h.app.video != nil || p.calls[len(p.calls)-1] != "close" {
					t.Errorf("still there: open %q shown %v, calls %q", p.open, p.shown, p.calls)
				}
			})
		})
	}
}

// A dialog or a menu is drawn on the canvas, below the element: the element
// gives way, for each of them, and is back when it closes.
func TestVideoUnderDialog(t *testing.T) {
	for name, over := range map[string]struct {
		desktop bool // only there
		open    func(h *harness)
		shut    func(a *App)
	}{
		"link":    {open: func(h *harness) { h.app.ClickLink("http://example.com/x") }, shut: func(a *App) { a.ConfirmLink(false) }},
		"viewer":  {open: func(h *harness) { h.app.ClickLink("notes/y.md") }, shut: (*App).closeViewer, desktop: true},
		"new":     {open: func(h *harness) { h.app.NewSession("main") }, shut: func(a *App) { a.newSess.open = false }},
		"delete":  {open: func(h *harness) { h.app.AskDelete(Ref{"researcher", "btc-signal"}) }, shut: func(a *App) { a.delSess.open = false }},
		"conf":    {open: func(h *harness) { h.app.EditGroup("researcher") }, shut: func(a *App) { a.conf = nil }},
		"session": {open: func(h *harness) { h.click("Session menu") }, shut: func(a *App) { a.sessMenu = false }, desktop: true},
	} {
		t.Run(name, func(t *testing.T) {
			videoLayouts(t, func(t *testing.T, h *harness, p *fakePlayer, f *files, d *dragScroll, mobile bool) {
				if mobile && over.desktop {
					return // a screen of its own there, or not there at all
				}
				h.agent("v1", "out/a.webm")
				h.click("Play video a.webm")
				h.ready(p)
				if !p.shown || !p.st.Playing {
					t.Fatal("does not play")
				}
				was := len(h.app.layers())
				over.open(h)
				h.tt.Frame()
				h.tt.Frame()
				if len(h.app.layers()) <= was {
					t.Fatalf("nothing opened: %v", h.app.layers())
				}
				if p.shown || p.st.Playing || p.open == "" {
					t.Fatalf("under it: shown %v playing %v open %q", p.shown, p.st.Playing, p.open)
				}
				over.shut(h.app)
				h.tt.Frame()
				h.tt.Frame()
				if !p.shown {
					t.Error("hidden after it closed")
				}
			})
		})
	}
}

// A context menu is the page's own element above everything (the library's
// SystemMenus). Were the window to draw it, it would lie under the video.
func TestVideoContextMenu(t *testing.T) {
	videoLayouts(t, func(t *testing.T, h *harness, p *fakePlayer, f *files, d *dragScroll, mobile bool) {
		if mobile {
			return // no right button
		}
		h.agent("v1", "see [the docs](https://md.example/a)\n\nout/a.webm")
		h.click("Play video a.webm")
		h.ready(p)
		x, y := h.link("the docs")
		h.tt.RightClickAt(x, y)
		if len(h.tt.Menu()) == 0 {
			t.Fatal("no context menu")
		}
		if h.tt.HasText("Copy link address") {
			t.Error("context menus are drawn on the canvas, under the video: videoCovered has to know them")
		}
	})
}

// The attach menu is a row of the message box: the log makes room for it, the
// picture is cut to the log.
func TestVideoBesideAttachMenu(t *testing.T) {
	videoLayouts(t, func(t *testing.T, h *harness, p *fakePlayer, f *files, d *dragScroll, mobile bool) {
		h.app.SetLocator(func(func(Position, error)) {})
		h.agent("v1", filler(30)+"out/a.webm")
		h.tt.Frame()
		h.click("Play video a.webm")
		h.ready(p)
		h.click("Attach")
		h.tt.Frame()
		h.tt.Frame()
		r, ok := h.tt.Find("Location")
		if !ok {
			t.Fatal("no attach menu")
		}
		if p.shown && p.clip.Y+p.clip.H > r.Y {
			t.Errorf("picture to %v, over the menu at %v", p.clip.Y+p.clip.H, r.Y)
		}
	})
}

func TestVideoControls(t *testing.T) {
	videoLayouts(t, func(t *testing.T, h *harness, p *fakePlayer, f *files, d *dragScroll, mobile bool) {
		it := h.agent("v1", "out/a.webm")
		h.click("Play video a.webm")
		h.ready(p)
		h.want("0:00 / 1:00")
		h.click("Pause a.webm")
		h.tt.Advance(time.Second)
		h.click("Play picture of a.webm")
		h.tt.Advance(time.Second)
		h.click("Mute a.webm")
		if want := []string{"open main/out/a.webm", "pause", "play", "mute true"}; !slices.Equal(p.calls, want) {
			t.Fatalf("calls %q", p.calls)
		}
		h.click("Unmute a.webm")
		p.st.Ended, p.st.Playing = true, false
		p.tell()
		h.tt.Frame()
		if s := h.video(it, 0); s.State != "ended" {
			t.Errorf("state %q", s.State)
		}
	})
}

// A failure is one line in the tile, which keeps its size; Retry opens again.
func TestVideoFailureLine(t *testing.T) {
	videoLayouts(t, func(t *testing.T, h *harness, p *fakePlayer, f *files, d *dragScroll, mobile bool) {
		it := h.agent("v1", "out/a.webm\n\nafter it")
		h.tt.Frame()
		at := h.textY("after it")
		h.click("Play video a.webm")
		p.st.Failed = "format not supported"
		p.tell()
		h.tt.Frame()
		h.want("No video, format not supported")
		if s := h.video(it, 0); s.State != "failed" || p.open != "" || p.shown {
			t.Errorf("%+v, open %q", s, p.open)
		}
		if y := h.textY("after it"); !near(y, at) {
			t.Errorf("the text moved from %v to %v", at, y)
		}
		h.tt.Advance(time.Second)
		h.click("Retry video a.webm")
		if p.open != "main/out/a.webm" {
			t.Errorf("retry: %q", p.calls)
		}
		h.wantNot("No video, format not supported")
	})
}

// Nothing is wider than the chat, idle, open or failed, and every control
// on the phone is a finger high.
func TestVideoFits(t *testing.T) {
	for _, size := range [][2]int{{320, 640}, {390, 844}, {1440, 900}} {
		h := newHarness(t, 0)
		p := &fakePlayer{}
		h.app.SetVideo(p)
		h.tt.SetSize(size[0], size[1])
		h.app.OpenChat()
		h.tt.Frame()
		name := strings.Repeat("long-name-", 20) + ".webm"
		it := h.agent("v1", "!["+strings.Repeat("a long title ", 12)+"](out/"+name+")")
		fits := func(what string, labels ...string) {
			t.Helper()
			h.tt.Frame()
			log := h.app.chatLog().rect
			for _, l := range labels {
				r, ok := h.tt.Find(l)
				if !ok || r.X < log.X || r.X+r.W > log.X+log.W+0.5 {
					t.Errorf("%v %s: %.20s %v %v outside the log %v", size, what, l, ok, r, log)
				}
				if h.app.mobile && r.H < TouchTarget {
					t.Errorf("%v %s: %.20s only %v high", size, what, l, r.H)
				}
			}
		}
		fits("idle", "Play video "+name)
		h.click("Play video " + name)
		p.st.Dur = 3*time.Hour + 5*time.Second
		p.st.Pos = 2 * time.Hour
		p.st.Ready = true
		p.tell()
		fits("open", "Pause picture of "+name, "Pause "+name, "Position in "+name, "Mute "+name)
		if s := h.video(it, 0); s.Seek[2] < 40 || s.Mute[0]+s.Mute[2] > s.Box[0]+s.Box[2]+0.5 {
			t.Errorf("%v: seek %v, mute %v in %v", size, s.Seek, s.Mute, s.Box)
		}
		if p.box.X < 0 || p.box.X+p.box.W > float32(size[0]) || !near(p.box.W/p.box.H*9, 16) {
			t.Errorf("%v: element %v", size, p.box)
		}
		p.st.Failed = "too many videos open"
		p.tell()
		fits("failed", "Retry video "+name)
	}
}

// The session menu is the desktop's. A window made narrow while it is open
// has nothing over the video.
func TestVideoAfterMenuAndNarrowWindow(t *testing.T) {
	videoLayouts(t, func(t *testing.T, h *harness, p *fakePlayer, f *files, d *dragScroll, mobile bool) {
		if mobile {
			return
		}
		h.agent("v1", "out/a.webm")
		h.click("Play video a.webm")
		h.ready(p)
		h.click("Session menu")
		h.tt.Frame()
		h.tt.Frame()
		if p.shown {
			t.Fatal("shown under the menu")
		}
		h.app.OpenChat()
		h.tt.SetSize(390, 844)
		h.tt.Frame()
		h.tt.Frame()
		if !h.app.mobile || h.app.videoCovered() {
			t.Errorf("mobile %v, covered %v", h.app.mobile, h.app.videoCovered())
		}
	})
}
