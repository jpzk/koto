package shell

import (
	"fmt"
	"path"
	"strings"
	"time"

	"github.com/egoist/mygo/ui"

	"koto/clients/mygo/telemetry"
)

// Videos of agent messages in the chat (docs/DESIGN.md, "Videos").
//
// The agent names a workspace path and nothing else. Its tile asks for
// nothing until a tap; then the one player of the app opens the file and
// plays it in the tile. The picture is a browser's video element laid over
// the canvas (video_js.go), so every frame says where it is, or hides it.

// VideoPlayer is the platform's video player: one picture, over the canvas.
// All calls are on the UI thread.
type VideoPlayer interface {
	// Open loads a video of the group's workspace and plays it, closing what
	// was open. It is called inside the event of the tap, where a browser
	// lets sound start. changed runs on the UI thread with each new state,
	// never after the next Open or Close.
	Open(group, path string, changed func(VideoState))
	Play()
	Pause()
	// Seek goes to a time. States say Seeking from then on until the picture
	// is there.
	Seek(to time.Duration)
	Mute(on bool)
	// Place shows the picture in box, cut to clip, both in content DIPs, at
	// the content zoom. The box keeps the picture's proportions.
	Place(box, clip ui.Rect, zoom float32)
	// Hide takes the picture off the screen; it stays open.
	Hide()
	Close()
}

// VideoState is what an open video does.
type VideoState struct {
	Ready    bool // its length and size are known
	Playing  bool // it plays, or will once enough is loaded
	Waiting  bool // it plays but waits for data
	Seeking  bool // a seek is under way
	Ended    bool
	Muted    bool
	Pos, Dur time.Duration
	Failed   string // why it cannot play, "" while it can (VideoFailure)
}

// videoSlot is one place in a message that shows a video.
type videoSlot struct {
	group, path string
	failed      string // the last try's failure
	// Boxes of the last frame for Snapshot, in content DIPs.
	stage, toggle, seek, mute ui.Rect
}

// video is the open video.
type video struct {
	slot *videoSlot
	st   VideoState
	scrub
	// built and painted tell whether this frame has its tile, and whether
	// any of it is on the screen.
	built, painted bool
	hidden         bool
}

// videoExts are the endings of what the bridge streams.
var videoExts = []string{".mp4", ".m4v", ".webm"}

// Video reports whether the reference is to a video, by its ending.
func (r ImageRef) Video() bool { return hasExt(r.Path, videoExts) }

func hasExt(p string, exts []string) bool {
	ext := strings.ToLower(path.Ext(p))
	for _, e := range exts {
		if ext == e {
			return true
		}
	}
	return false
}

// videoCaption is the text under a video: its file name, after the alt text
// if there is one.
func videoCaption(r ImageRef) string {
	if strings.HasPrefix(r.Path, ".cs/uploads/") { // sent by a user: the name is koto's
		return "sent video"
	}
	if r.Alt == "" {
		return path.Base(r.Path)
	}
	return r.Alt + " · " + path.Base(r.Path)
}

// VideoFailure words, in a few words, why a video does not play: the HTTP
// status and text the bridge gives for it (status 0: no answer), and
// whether it had begun.
func VideoFailure(status int, text string, begun bool) string {
	has := func(s string) bool { return strings.Contains(text, s) }
	switch {
	case status == 0:
		return "no connection"
	case status >= 200 && status < 300 && begun:
		return "playback stopped"
	case status >= 200 && status < 300:
		return "format not supported"
	case status == 401:
		return "log in again"
	case status == 403:
		return "not allowed"
	case status == 404:
		return "file gone"
	case status == 501, status == 409 && has("newer guest image"):
		return "koto needs an update"
	case status == 409 && has("larger than"):
		return "over 512 MB"
	case status == 409 && has("changed"):
		return "file changed"
	case status == 409 && has("type not allowed"):
		return "not mp4 or webm"
	case status == 503 && has("too many"):
		return "too many videos open"
	case status == 503:
		return "VM stopped"
	}
	return "loading failed"
}

// SetVideo installs the platform's video player. UI thread only.
func (a *App) SetVideo(p VideoPlayer) { a.player = p }

// openVideo plays s from its start, in place of any other. UI thread, in
// the event of the tap.
func (a *App) openVideo(s *videoSlot) {
	a.closeVideo()
	s.failed = ""
	if a.player == nil {
		s.failed = "not available here"
		return
	}
	v := &video{slot: s, st: VideoState{Playing: true}, built: true, painted: true}
	a.video = v
	a.player.Open(s.group, s.path, func(st VideoState) {
		if a.video != v {
			return
		}
		if st.Failed != "" {
			s.failed = st.Failed
			a.tel.to.Event(telemetry.VideoFailed)
			a.closeVideo()
			return
		}
		v.told(st)
	})
}

// closeVideo stops the open video and drops its element and connection.
func (a *App) closeVideo() {
	if a.video != nil {
		a.video = nil
		a.player.Close()
	}
}

// videoStart runs before the frame is built, videoEnd after it: a video
// whose tile the frame does not have (another session or screen, a message
// that is gone) closes, one under a dialog or scrolled away stops and hides.
func (a *App) videoStart() {
	if v := a.video; v != nil {
		v.built, v.painted = false, false
	}
}

func (a *App) videoEnd(c *ui.Context) {
	v := a.video
	if v == nil {
		return
	}
	if !v.built {
		a.closeVideo()
		return
	}
	if a.videoCovered() {
		a.shelveVideo(v)
		return
	}
	// The last thing painted: by then the tile was, if any of it shows.
	ui.Box(c.Key("video/end")).Absolute().Left(0).Top(0).Width(1).Height(1).Draw(func(*ui.Painter, ui.Rect) {
		if a.video == v && !v.painted {
			a.shelveVideo(v)
		}
	})
}

// videoCovered: a dialog, a drawn menu or the viewer is over the chat. The
// canvas has them, below the video element. A context menu needs nothing: the
// library puts it on the page itself, over everything (TestVideoContextMenu).
// The session menu is the desktop header's: a window made narrow leaves it open.
func (a *App) videoCovered() bool { return a.dialogOpen() || !a.mobile && a.sessMenu || a.view != nil }

func (a *App) shelveVideo(v *video) {
	if v.hidden {
		return
	}
	v.hidden = true
	v.drop()
	v.resume = false
	a.player.Hide()
	if v.st.Playing {
		a.player.Pause()
	}
}

// placeVideo puts the picture where its tile is painted, in that frame.
func (a *App) placeVideo(v *video, box ui.Rect) {
	if a.video != v || a.videoCovered() {
		return
	}
	v.painted, v.hidden = true, false
	a.player.Place(box, a.chatLog().painted, a.zoom.Value())
}

// videoSlot is the item's n-th video, which names path.
func (it *item) videoSlot(n int, group, path string) *videoSlot {
	for len(it.videos) <= n {
		it.videos = append(it.videos, nil)
	}
	s := it.videos[n]
	if s == nil || s.path != path || s.group != group {
		s = &videoSlot{group: group, path: path}
		it.videos[n] = s
	}
	return s
}

// videoSize is the picture's box, 16:9 in the room an image has, and the
// height of the row of controls under it, inside the tile. The tile keeps
// this size whatever happens to the video, so the text never moves.
func (a *App) videoSize() (w, h, bar float32) {
	w, h = a.imageBox()
	bar = max(btnH, a.touchMin())
	w = min(w, h*16/9)
	return w, w * 9 / 16, bar
}

// chatVideo shows the n-th video of a message.
func (a *App) chatVideo(c *ui.Context, it *item, n int, ref ImageRef) {
	t := c.Theme()
	s := it.videoSlot(n, a.selected.Group, ref.Path)
	id := fmt.Sprintf("video/%s/%d/", it.ID, n)
	name := path.Base(ref.Path)
	w, h, bar := a.videoSize()
	v := a.video
	if v != nil && v.slot != s {
		v = nil
	}
	s.toggle, s.seek, s.mute = ui.Rect{}, ui.Rect{}, ui.Rect{}
	ui.Column(c).Shrink(0).Gap(sp1).AlignItems(ui.Start).Children(func() {
		if a.player == nil { // no play button that does nothing
			box := ui.Column(c.Key("none")).Width(w).Height(h + bar).Radius(radS).Background(t.Surface).Shrink(0).PaddingX(sp3).
				Justify(ui.Center).AlignItems(ui.Center)
			box.Children(func() {
				ui.Text(c, "This app cannot play videos yet.").FontSize(txtS).TextColor(t.TextMuted)
			})
			s.stage = box.Bounds()
		} else if v == nil {
			b := ui.ButtonBase(c.Key("play")).Column().Width(w).Height(h + bar).Radius(radS).Background(t.Surface).Shrink(0).
				Justify(ui.Center).AlignItems(ui.Center).Cursor(ui.CursorPointer)
			if s.failed == "" {
				b.Label("Play video " + name).Children(func() { a.playMark(c) })
			} else {
				b.Label("Retry video " + name).PaddingX(sp3).Children(func() {
					ui.Row(c).Gap(sp2).AlignItems(ui.Center).MaxWidth(w - 2*sp3).Children(func() {
						ui.Text(c, "No video, "+s.failed).FontSize(txtS).TextColor(t.TextMuted).SingleLine().Shrink(1).MinWidth(0)
						ui.Text(c, "Retry").FontSize(txtS).TextColor(info).NoWrap().Shrink(0)
					})
				})
			}
			s.stage = b.Bounds()
			a.videoTap(c, b, id+"open", func() { a.openVideo(s) })
		} else {
			v.built = true
			ui.Column(c.Key("open")).Width(w).Height(h + bar).Radius(radS).Background(t.Surface).Shrink(0).Draw(func(_ *ui.Painter, r ui.Rect) {
				a.placeVideo(v, ui.Rect{X: r.X, Y: r.Y, W: w, H: h})
			}).Children(func() { a.videoOpen(c, v, id, name, w, h, bar) })
		}
		ui.Text(c, videoCaption(ref)).FontSize(txtS).TextColor(t.TextMuted).SingleLine().MaxWidth(w).Height(imageCaptionH).Shrink(0)
	})
}

// playMark is the play button on a tile.
func (a *App) playMark(c *ui.Context) {
	t := c.Theme()
	const d = 56
	ui.Row(c).Width(d).Height(d).Radius(d / 2).Background(t.Accent).Justify(ui.Center).AlignItems(ui.Center).Children(func() {
		ui.Icon(c, icPlay).Width(28).Height(28).TextColor(t.AccentText)
	})
}

// videoOpen is the inside of the open video's tile: the picture, which
// takes a tap as the button does, over the controls.
func (a *App) videoOpen(c *ui.Context, v *video, id, name string, w, h, bar float32) {
	t := c.Theme()
	s := v.slot
	act, ic := "Pause", icPause
	if !v.playing() {
		act, ic = "Play", icPlay
	}
	toggle := func() { a.toggleVideo(v) }
	stage := ui.ButtonBase(c.Key("stage")).Label(act + " picture of " + name).Width(w).Height(h).Shrink(0).
		Justify(ui.Center).AlignItems(ui.Center).Children(func() {
		if !v.st.Ready { // the picture covers it once there is one
			ui.Text(c, "Loading video").FontSize(txtS).TextColor(t.TextMuted)
		}
	})
	s.stage = stage.Bounds()
	a.videoTap(c, stage, id+"stage", toggle)
	ui.Row(c.Key("bar")).Width(w).Height(bar).Shrink(0).Gap(sp1).AlignItems(ui.Center).Children(func() {
		b := iconButtonEl(c, "toggle", act+" "+name, act, ic, false, bar)
		s.toggle = b.Bounds()
		a.videoTap(c, b, id+"toggle", toggle)
		dur := v.st.Dur.Seconds()
		sl := a.seekBar(c, v, name, bar)
		s.seek = sl.Bounds()
		at := clock(seconds(v.pos))
		if dur > 0 {
			at += " / " + clock(v.st.Dur)
		}
		ui.Text(c, at).FontSize(txtS).TextColor(t.TextMuted).NoWrap().Shrink(0)
		snd, si := "Mute", icSound
		if v.st.Muted {
			snd, si = "Unmute", icMuted
		}
		m := iconButtonEl(c, "mute", snd+" "+name, snd, si, false, bar)
		s.mute = m.Bounds()
		a.videoTap(c, m, id+"mute", func() { a.player.Mute(!v.st.Muted) })
	})
}

// videoTap runs fn in the event of a tap on e, where the browser lets sound
// start; on the phone a drag on e scrolls the log.
func (a *App) videoTap(c *ui.Context, e ui.Element, id string, fn func()) {
	if a.mobile {
		a.chatScroll.grab(c, e)
	}
	a.onTap(c, e, id, func(bool) { fn() })
}

func seconds(s float64) time.Duration { return time.Duration(s * float64(time.Second)) }

// clock is a time as 1:05 or 1:02:05.
func clock(d time.Duration) string {
	s := int(d.Seconds())
	if s >= 3600 {
		return fmt.Sprintf("%d:%02d:%02d", s/3600, s/60%60, s%60)
	}
	return fmt.Sprintf("%d:%02d", s/60, s%60)
}

// snapVideos is an entry's videos for Snapshot.
func (a *App) snapVideos(it *item) []SnapVideo {
	var out []SnapVideo
	box := func(r ui.Rect) [4]float32 { return [4]float32{r.X, r.Y, r.W, r.H} }
	for _, s := range it.videos {
		if s == nil {
			continue
		}
		sv := SnapVideo{Path: s.path, State: "idle", Reason: s.failed, Box: box(s.stage), Toggle: box(s.toggle), Seek: box(s.seek), Mute: box(s.mute)}
		if s.failed != "" {
			sv.State = "failed"
		}
		if v := a.video; v != nil && v.slot == s {
			sv.Pos, sv.Dur, sv.Muted, sv.Hidden = v.st.Pos.Seconds(), v.st.Dur.Seconds(), v.st.Muted, v.hidden
			switch {
			case !v.st.Ready:
				sv.State = "loading"
			case v.st.Ended:
				sv.State = "ended"
			case v.playing():
				sv.State = "playing"
			default:
				sv.State = "paused"
			}
		}
		out = append(out, sv)
	}
	return out
}
