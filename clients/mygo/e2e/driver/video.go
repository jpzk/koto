//go:build !js

package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"image/png"
	"math"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// The video flows: "VIDEO" makes the daemon half's guest answer with the
// videos of videoPaths and one on the web. run.sh made e2e/clip.webm with
// e2e/videodriver: 60 s, one key frame and one flat colour per second, so a
// screenshot tells which second is on the screen.

const (
	clipPath   = "e2e/clip.webm"
	secondPath = "e2e/second.webm"  // the same clip, a path alone on its line
	gonePath   = "e2e/gone.mp4"     // not there
	codecPath  = "e2e/nocodec.webm" // the clip with a codec no browser has
	clipLen    = 60.0
)

var videoPaths = []string{clipPath, secondPath, gonePath, codecPath}

// chatVideo is a video of a chat message as the snapshot has it.
type chatVideo struct {
	Path   string     `json:"path"`
	State  string     `json:"state"`
	Reason string     `json:"reason"`
	Box    [4]float64 `json:"box"`
	Toggle [4]float64 `json:"toggle"`
	Seek   [4]float64 `json:"seek"`
	Mute   [4]float64 `json:"mute"`
	Pos    float64    `json:"pos"`
	Dur    float64    `json:"dur"`
	Hidden bool       `json:"hidden"`
}

// video is the last message's video of that path.
func (s state) video(path string) (v chatVideo) {
	if s.App == nil {
		return v
	}
	for _, m := range s.App.Messages {
		for _, x := range m.Videos {
			if x.Path == path {
				v = x
			}
		}
	}
	return v
}

// element is the page's video elements: how many, and the last one.
type element struct {
	N          int
	X, Y, W, H float64
	Visible    bool
	Clip       string
	Paused     bool
	Seeking    bool // the picture is still the one before the jump
	Muted      bool
	At         float64
	Controls   bool
	Inline     bool
	Full       bool
	PageWidth  float64
}

func (c *cdp) element() (e element, err error) {
	v, err := c.eval(`(() => { const all = document.querySelectorAll('video'), v = all[all.length-1], o = {N: all.length,
		PageWidth: document.documentElement.scrollWidth, Full: !!document.fullscreenElement};
		if (v) { const r = v.getBoundingClientRect(), s = getComputedStyle(v); Object.assign(o, {X: r.x, Y: r.y, W: r.width, H: r.height,
			Visible: s.visibility === 'visible', Clip: s.clipPath, Paused: v.paused, Seeking: v.seeking, Muted: v.muted, At: v.currentTime, Controls: v.controls, Inline: v.playsInline}); }
		return JSON.stringify(o); })()`)
	if err != nil {
		return e, err
	}
	s, _ := v.(string)
	return e, json.Unmarshal([]byte(s), &e)
}

// videoRun is the flows at one size.
type videoRun struct {
	c     *cdp
	tag   string
	w, h  int
	dpr   float64
	touch bool
	other string // a group without videos
}

// asked is what the page asked the network for since mark, as "status
// content-range url"; anything of the web video is an error.
func (c *cdp) videoAsked(mark int) (video []string, err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, u := range c.net[mark:] {
		if strings.Contains(u, "example.com") {
			return nil, fmt.Errorf("the page asked for %s", u)
		}
		if strings.Contains(u, "/video?") {
			video = append(video, u)
		}
	}
	return video, nil
}

func (c *cdp) netMark() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.net)
}

// still waits until path's tile stopped moving.
func (r *videoRun) still(path string) (chatVideo, error) {
	var last chatVideo
	for range 60 {
		st, err := r.c.state()
		if err != nil {
			return last, err
		}
		v := st.video(path)
		if v.Box[3] > 0 && v.Box == last.Box {
			return v, nil
		}
		last = v
		time.Sleep(300 * time.Millisecond)
	}
	return last, fmt.Errorf("the tile of %s never came to rest: %+v", path, last)
}

// scroll moves the log by dy (down is positive) with the wheel or a finger.
func (r *videoRun) scroll(dy float64) error {
	x, y := float64(r.w)*0.6, float64(r.h)*0.45
	if r.touch {
		// A finger moves at most a third of the screen, slowly at the end.
		dy = max(-280, min(280, dy))
		return r.c.drag(x, y, true, [][2]float64{{0, -dy}, {0, -dy}, {0, -dy}})
	}
	_, err := r.c.call("Input.dispatchMouseEvent", map[string]any{"type": "mouseWheel", "x": x, "y": y, "deltaX": 0, "deltaY": dy})
	return err
}

// underHeader is where the log starts, at most: the header is 48 high, on the
// phone 56. The first message cannot be scrolled further down than that.
const underHeader = 56

// bring scrolls until all of path's picture and its controls show.
func (r *videoRun) bring(path string) (v chatVideo, err error) {
	for range 25 {
		if v, err = r.still(path); err != nil {
			return v, err
		}
		if v.Box[1] >= underHeader && v.Box[1]+v.Box[3]+50 < float64(r.h)-190 {
			return v, nil
		}
		if err = r.scroll(v.Box[1] + v.Box[3]/2 - float64(r.h)*0.42); err != nil {
			return v, err
		}
		time.Sleep(200 * time.Millisecond)
	}
	return v, fmt.Errorf("%s cannot be scrolled into view: %v", path, v.Box)
}

func (r *videoRun) until(path, what string, ok func(chatVideo) bool) (chatVideo, error) {
	st, err := r.c.until(path+" "+what, 45*time.Second, func(s state) bool { return ok(s.video(path)) })
	return st.video(path), err
}

func is(state string) func(chatVideo) bool {
	return func(v chatVideo) bool { return v.State == state }
}

func (r *videoRun) tap(box [4]float64) error {
	return r.c.press(box[0]+box[2]/2, box[1]+box[3]/2, r.touch)
}

// onTile checks the one element lies on path's tile at the zoom, shows, and
// is the app's: no controls, inline, not full screen.
func (r *videoRun) onTile(path string, zoom float64) (element, error) {
	v, err := r.still(path)
	if err != nil {
		return element{}, err
	}
	e, err := r.c.element()
	if err != nil {
		return e, err
	}
	near := func(a, b float64) bool { return math.Abs(a-b) <= 1.5 }
	if e.N != 1 || !e.Visible || !near(e.X, v.Box[0]*zoom) || !near(e.Y, v.Box[1]*zoom) || !near(e.W, v.Box[2]*zoom) || !near(e.H, v.Box[3]*zoom) {
		return e, fmt.Errorf("the element %+v is not on the tile %v at zoom %v", e, v.Box, zoom)
	}
	if e.Controls || !e.Inline || e.Full {
		return e, fmt.Errorf("the element has controls, is not inline or is full screen: %+v", e)
	}
	return e, nil
}

// second is the second of the clip a screenshot shows in the middle of box,
// -1 for none (colourJS in e2e/videodriver).
func (r *videoRun) second(shot string, box [4]float64) (int, error) {
	b, err := os.ReadFile(filepath.Join(*outDir, shot))
	if err != nil {
		return 0, err
	}
	img, err := png.Decode(bytes.NewReader(b))
	if err != nil {
		return 0, err
	}
	cr, cg, cb, _ := img.At(int((box[0]+box[2]/2)*r.dpr), int((box[1]+box[3]/2)*r.dpr)).RGBA()
	best, dist := -1, 18.0
	for s := range 72 {
		d := math.Hypot(math.Hypot(float64(30+s%6*38)-float64(cr>>8), float64(30+s/6%6*38)-float64(cg>>8)), float64(60+s/36*120)-float64(cb>>8))
		if d < dist {
			best, dist = s, d
		}
	}
	return best, nil
}

// shows takes a screenshot of the paused video and compares its pixels with
// the position the app shows.
func (r *videoRun) shows(path, shot string) (int, error) {
	// The position jumps at once, the picture only when the browser has
	// loaded and decoded it.
	begin := time.Now()
	for {
		e, err := r.c.element()
		if err != nil {
			return 0, err
		}
		if !e.Seeking {
			break
		}
		if time.Since(begin) > 45*time.Second {
			return 0, fmt.Errorf("still seeking to %.2f s after 45 s", e.At)
		}
		time.Sleep(100 * time.Millisecond)
	}
	fmt.Printf("%s: picture there after %.1f s\n", shot, time.Since(begin).Seconds())
	if _, err := r.c.shot(shot, 1200*time.Millisecond); err != nil {
		return 0, err
	}
	v, err := r.until(path, "paused", is("paused"))
	if err != nil {
		return 0, err
	}
	got, err := r.second(shot, v.Box)
	if err == nil && math.Abs(float64(got)-math.Floor(v.Pos)) > 1 {
		err = fmt.Errorf("%s shows second %d of the clip at %.2f s", shot, got, v.Pos)
	}
	return got, err
}

// flows runs all of them; each needs the one before.
func (r *videoRun) flows() error {
	for _, f := range []struct {
		name string
		run  func() (string, error)
	}{
		{"video-idle", r.idle}, {"video-play", r.play}, {"video-pause", r.pause}, {"video-seek", r.seek}, {"video-scroll", r.follow},
		{"video-zoom", r.zoom}, {"video-one", r.one}, {"video-leave", r.leave}, {"video-gone", r.gone}, {"video-codec", r.codec}, {"video-fit", r.fit}, {"video-send", r.send},
	} {
		if strings.HasPrefix(*only, "video-") && *only != f.name {
			continue
		}
		detail, err := f.run()
		flow(f.name+"-"+r.tag, err, detail)
		if err != nil {
			_, _ = r.c.shot("fail-"+f.name+"-"+r.tag+".png", 0)
			return err
		}
	}
	return nil
}

func (r *videoRun) idle() (string, error) {
	_ = os.Remove(filepath.Join(*wsDir, filepath.FromSlash(gonePath)))
	mark := r.c.netMark()
	st, err := r.c.state()
	if err != nil {
		return "", err
	}
	before := len(st.App.Messages)
	if err := r.c.act(`window.__kotoE2E.send("VIDEO please")`); err != nil {
		return "", err
	}
	if _, err := r.c.until("four idle videos", 45*time.Second, func(s state) bool {
		if s.App.Running || len(s.App.Messages) < before+2 || len(s.App.Messages[len(s.App.Messages)-1].Videos) != len(videoPaths) {
			return false
		}
		for _, p := range videoPaths {
			if s.video(p).State != "idle" {
				return false
			}
		}
		return true
	}); err != nil {
		return "", err
	}
	v, err := r.bring(clipPath)
	if err != nil {
		return "", err
	}
	if _, err := r.c.shot("video-"+r.tag+"-idle.png", 3*time.Second); err != nil {
		return "", err
	}
	e, err := r.c.element()
	if err != nil {
		return "", err
	}
	got, err := r.c.videoAsked(mark)
	if err == nil && (len(got) > 0 || e.N != 0) {
		err = fmt.Errorf("before any tap: %d video elements, requests %v", e.N, got)
	}
	return fmt.Sprintf("4 tiles, first %v; no element, no /video request, none to example.com", v.Box), err
}

func (r *videoRun) play() (string, error) {
	mark := r.c.netMark()
	v, err := r.bring(clipPath)
	if err != nil {
		return "", err
	}
	if err := r.tap(v.Box); err != nil {
		return "", err
	}
	if v, err = r.until(clipPath, "playing past 1.5 s", func(v chatVideo) bool { return v.State == "playing" && v.Pos > 1.5 }); err != nil {
		return "", err
	}
	if v.Dur != clipLen {
		return "", fmt.Errorf("length %v s, want %v", v.Dur, clipLen)
	}
	e, err := r.onTile(clipPath, 1)
	if err != nil {
		return "", err
	}
	if e.Muted || e.Paused {
		return "", fmt.Errorf("muted or paused after the tap: %+v", e)
	}
	got, err := r.c.videoAsked(mark)
	if err == nil {
		for _, u := range got {
			if !strings.Contains(u, "clip.webm") {
				err = fmt.Errorf("a request for another video: %s", u)
			}
		}
	}
	if err == nil && len(got) == 0 {
		err = fmt.Errorf("no /video request seen: the watch is broken")
	}
	return fmt.Sprintf("tap -> plays in place, sound on, at %.1f of %.0f s, element %.0f,%.0f %.0fx%.0f on its tile, only this file asked for", v.Pos, v.Dur, e.X, e.Y, e.W, e.H), err
}

func (r *videoRun) pause() (string, error) {
	v, err := r.still(clipPath)
	if err != nil {
		return "", err
	}
	if err := r.tap(v.Toggle); err != nil {
		return "", err
	}
	if v, err = r.until(clipPath, "paused", is("paused")); err != nil {
		return "", err
	}
	sec, err := r.shows(clipPath, "video-"+r.tag+"-paused.png")
	if err != nil {
		return "", err
	}
	w, err := r.until(clipPath, "paused", is("paused"))
	if err != nil {
		return "", err
	}
	if w.Pos != v.Pos {
		return "", fmt.Errorf("paused at %v s, later at %v s", v.Pos, w.Pos)
	}
	// The picture is the second way to play and pause.
	if err := r.tap(w.Box); err != nil {
		return "", err
	}
	x, err := r.until(clipPath, "playing on", func(x chatVideo) bool { return x.State == "playing" && x.Pos > w.Pos+0.5 })
	if err != nil {
		return "", err
	}
	if err := r.tap(x.Box); err != nil {
		return "", err
	}
	_, err = r.until(clipPath, "paused by its picture", is("paused"))
	return fmt.Sprintf("button -> stays at %.2f s, pixels are second %d; a tap on the picture plays on, another stops", w.Pos, sec), err
}

func (r *videoRun) seek() (string, error) {
	mark := r.c.netMark()
	v, err := r.still(clipPath)
	if err != nil {
		return "", err
	}
	s, y := v.Seek, v.Seek[1]+v.Seek[3]/2
	// A tap near the end of the bar, then a drag back.
	if err := r.c.press(s[0]+s[2]*0.9, y, r.touch); err != nil {
		return "", err
	}
	if v, err = r.until(clipPath, "at about 54 s", func(v chatVideo) bool { return v.Pos > 48 && v.Pos < 59 }); err != nil {
		return "", err
	}
	far, err := r.shows(clipPath, "video-"+r.tag+"-seek.png")
	if err != nil {
		return "", err
	}
	got, err := r.c.videoAsked(mark)
	if err != nil {
		return "", err
	}
	ranged := ""
	for _, u := range got {
		if strings.HasPrefix(u, "206 bytes ") && !strings.HasPrefix(u, "206 bytes 0-") {
			ranged = strings.Fields(u)[2]
		}
	}
	if ranged == "" {
		return "", fmt.Errorf("no 206 from the middle of the file for the seek: %v", got)
	}
	if err := r.c.drag(s[0]+s[2]*v.Pos/clipLen, y, r.touch, [][2]float64{{-s[2] * 0.5, 0}}); err != nil {
		return "", err
	}
	w, err := r.until(clipPath, "dragged back to about 24 s", func(w chatVideo) bool { return w.Pos > 15 && w.Pos < 33 })
	if err != nil {
		return "", err
	}
	back, err := r.shows(clipPath, "video-"+r.tag+"-seek-back.png")
	return fmt.Sprintf("bar at 90%% -> %.1f s, pixels second %d, answered 206 bytes %s; dragged back -> %.1f s, second %d", v.Pos, far, ranged, w.Pos, back), err
}

// follow: the picture stays on its tile while the log scrolls, is cut at the
// log's edge, and hides and stops once it is out.
func (r *videoRun) follow() (string, error) {
	v, err := r.bring(clipPath)
	if err != nil {
		return "", err
	}
	// From near the start: on a slow machine the scrolling takes half a minute.
	if err := r.c.press(v.Seek[0]+v.Seek[2]*0.03, v.Seek[1]+v.Seek[3]/2, r.touch); err != nil {
		return "", err
	}
	if v, err = r.until(clipPath, "near its start", func(v chatVideo) bool { return v.Pos < 6 }); err != nil {
		return "", err
	}
	if err := r.tap(v.Toggle); err != nil {
		return "", err
	}
	if _, err := r.until(clipPath, "playing", is("playing")); err != nil {
		return "", err
	}
	from := v.Box[1]
	moved, cut := 0.0, ""
	top := 0.0 // the upper edge of the log, once it cuts the picture
	for range 30 {
		if err := r.scroll(70); err != nil {
			return "", err
		}
		w, err := r.still(clipPath)
		if err != nil {
			return "", err
		}
		if w.Hidden {
			break
		}
		if top > 0 && w.Box[1]+w.Box[3] <= top {
			// Only the controls are left in the log: they still work, the
			// picture must not show above it.
			e, err := r.c.element()
			if err != nil {
				return "", err
			}
			if e.Visible {
				return "", fmt.Errorf("the picture shows above the log: %+v", e)
			}
			continue
		}
		e, err := r.onTile(clipPath, 1)
		if err != nil {
			return "", err
		}
		moved = from - w.Box[1]
		var inset float64
		if n, _ := fmt.Sscanf(e.Clip, "inset(%fpx", &inset); n == 1 && inset > 0 {
			top = e.Y + inset
		}
		if cut == "" && w.Box[1] < 20 {
			cut = e.Clip
			if !strings.HasPrefix(cut, "inset(") || strings.HasPrefix(cut, "inset(0px") {
				return "", fmt.Errorf("the picture at %v is not cut at the top of the log: %s", w.Box, cut)
			}
			if _, err := r.c.shot("video-"+r.tag+"-cut.png", time.Second); err != nil {
				return "", err
			}
		}
	}
	v, err = r.until(clipPath, "hidden and stopped", func(v chatVideo) bool { return v.Hidden && v.State == "paused" })
	if err != nil {
		return "", err
	}
	e, err := r.c.element()
	if err != nil {
		return "", err
	}
	if e.N != 1 || e.Visible || !e.Paused || moved < 100 || cut == "" {
		return "", fmt.Errorf("out of the log: %+v, moved %v, cut %q", e, moved, cut)
	}
	if _, err := r.bring(clipPath); err != nil {
		return "", err
	}
	_, err = r.onTile(clipPath, 1)
	return fmt.Sprintf("on its tile over %.0f px of scrolling, cut at the edge (%s), hidden and stopped outside, back on its tile after", moved, cut), err
}

func (r *videoRun) zoom() (string, error) {
	for range 2 {
		if err := r.c.key("=", "Equal", 187); err != nil {
			return "", err
		}
		time.Sleep(300 * time.Millisecond)
	}
	if _, err := r.c.until("zoom 1.25", 10*time.Second, func(s state) bool { return s.Zoom == 1.25 }); err != nil {
		return "", err
	}
	v, err := r.still(clipPath)
	if err != nil {
		return "", err
	}
	detail := ""
	if v.Hidden { // the zoom may have moved it out of the log
		if v, err = r.bring(clipPath); err != nil {
			return "", err
		}
	}
	e, err := r.onTile(clipPath, 1.25)
	if err != nil {
		return "", err
	}
	if e.X < 0 || e.X+e.W > float64(r.w)+0.5 || e.PageWidth > float64(r.w) {
		return "", fmt.Errorf("at 125%% the picture leaves the window: %+v", e)
	}
	detail = fmt.Sprintf("at 125%% the element is %.0fx%.0f at %.0f,%.0f, on its tile", e.W, e.H, e.X, e.Y)
	if _, err := r.c.shot("video-"+r.tag+"-zoom.png", time.Second); err != nil {
		return "", err
	}
	if err := r.c.key("0", "Digit0", 48); err != nil {
		return "", err
	}
	if _, err := r.c.until("zoom 1", 10*time.Second, func(s state) bool { return s.Zoom == 1 }); err != nil {
		return "", err
	}
	if _, err := r.bring(clipPath); err != nil {
		return "", err
	}
	_, err = r.onTile(clipPath, 1)
	return detail + ", and back at 100%", err
}

func (r *videoRun) one() (string, error) {
	v, err := r.bring(secondPath)
	if err != nil {
		return "", err
	}
	if err := r.tap(v.Box); err != nil {
		return "", err
	}
	if _, err := r.until(secondPath, "playing past 1 s", func(v chatVideo) bool { return v.State == "playing" && v.Pos > 1 }); err != nil {
		return "", err
	}
	st, err := r.c.state()
	if err != nil {
		return "", err
	}
	if s := st.video(clipPath).State; s != "idle" {
		return "", fmt.Errorf("the first video is %s while the second plays", s)
	}
	_, err = r.onTile(secondPath, 1)
	return "the second plays, the first is a tile again, one element", err
}

func (r *videoRun) leave() (string, error) {
	st, err := r.c.state()
	if err != nil {
		return "", err
	}
	ref := st.App.Selected
	if err := r.c.act(fmt.Sprintf("window.__kotoE2E.select(%q, %q)", r.other, "")); err != nil {
		return "", err
	}
	if _, err := r.c.until("the other session", 20*time.Second, func(s state) bool { return s.App.Selected != ref }); err != nil {
		return "", err
	}
	time.Sleep(500 * time.Millisecond)
	mark := r.c.netMark()
	time.Sleep(2 * time.Second)
	e, err := r.c.element()
	if err != nil {
		return "", err
	}
	got, err := r.c.videoAsked(mark)
	if err != nil {
		return "", err
	}
	if e.N != 0 || len(got) != 0 {
		return "", fmt.Errorf("after leaving: %d elements, requests %v", e.N, got)
	}
	if _, err := r.c.shot("video-"+r.tag+"-left.png", 0); err != nil {
		return "", err
	}
	g, sess, _ := strings.Cut(ref, "/")
	if sess == "default" {
		sess = ""
	}
	if err := r.c.act(fmt.Sprintf("window.__kotoE2E.select(%q, %q)", g, sess)); err != nil {
		return "", err
	}
	_, err = r.until(secondPath, "idle again", is("idle"))
	return "in " + r.other + " no element and no request; back in " + ref + " it is a tile again", err
}

// line taps path and waits for its one line.
func (r *videoRun) line(path, reason string) (chatVideo, error) {
	v, err := r.bring(path)
	if err != nil {
		return v, err
	}
	box := v.Box
	if err := r.tap(box); err != nil {
		return v, err
	}
	if v, err = r.until(path, "failed", is("failed")); err != nil {
		return v, err
	}
	if v.Reason != reason {
		return v, fmt.Errorf("reason %q, want %q", v.Reason, reason)
	}
	if v.Box != box {
		return v, fmt.Errorf("the tile moved from %v to %v", box, v.Box)
	}
	e, err := r.c.element()
	if err == nil && e.N != 0 {
		err = fmt.Errorf("%d elements left after the failure", e.N)
	}
	return v, err
}

func (r *videoRun) gone() (string, error) {
	v, err := r.line(gonePath, "file gone")
	if err != nil {
		return "", err
	}
	if _, err := r.c.shot("video-"+r.tag+"-gone.png", time.Second); err != nil {
		return "", err
	}
	// The file comes, Retry plays it. What it is, its content decides.
	b, err := os.ReadFile(filepath.Join(*wsDir, filepath.FromSlash(clipPath)))
	if err == nil {
		err = os.WriteFile(filepath.Join(*wsDir, filepath.FromSlash(gonePath)), b, 0o600)
	}
	if err == nil {
		err = r.tap(v.Box)
	}
	if err == nil {
		_, err = r.until(gonePath, "playing after Retry", func(v chatVideo) bool { return v.State == "playing" && v.Pos > 0.3 })
	}
	return "missing file -> one line \"No video, file gone\" in the same tile; the file is there, Retry -> plays", err
}

func (r *videoRun) codec() (string, error) {
	v, err := r.line(codecPath, "format not supported")
	if err != nil {
		return "", err
	}
	_, err = r.c.shot("video-"+r.tag+"-codec.png", time.Second)
	return "unknown codec -> one line \"No video, " + v.Reason + "\"", err
}

// fit: every tile, idle, open or failed, is inside the window at each width.
func (r *videoRun) fit() (string, error) {
	widths := []int{r.w}
	if r.touch {
		widths = append(widths, 320)
	}
	for _, w := range widths {
		if err := r.c.viewport(w, r.h, r.dpr, r.touch); err != nil {
			return "", err
		}
		if _, err := r.c.until(fmt.Sprintf("the app %d wide", w), 20*time.Second, func(s state) bool { return int(s.App.Width) == w }); err != nil {
			return "", err
		}
		at := *r
		at.w = w
		v, err := at.bring(clipPath)
		if err != nil {
			return "", err
		}
		if v.State == "idle" {
			if err := r.tap(v.Box); err != nil {
				return "", err
			}
		}
		if _, err := r.until(clipPath, "playing", func(v chatVideo) bool { return v.State == "playing" && v.Pos > 0.3 }); err != nil {
			return "", err
		}
		e, err := at.onTile(clipPath, 1)
		if err != nil {
			return "", err
		}
		st, err := r.c.state()
		if err != nil {
			return "", err
		}
		boxes := [][4]float64{{e.X, e.Y, e.W, e.H}}
		for _, p := range videoPaths {
			v := st.video(p)
			boxes = append(boxes, v.Box)
			if v.State == "playing" {
				boxes = append(boxes, v.Toggle, v.Seek, v.Mute)
			}
		}
		for _, b := range boxes {
			if b[2] <= 0 || b[0] < 0 || b[0]+b[2] > float64(w)+0.5 {
				return "", fmt.Errorf("at %d a box leaves the window: %v", w, b)
			}
		}
		if e.PageWidth > float64(w) {
			return "", fmt.Errorf("at %d the page is %v wide", w, e.PageWidth)
		}
		if _, err := r.c.shot(fmt.Sprintf("video-fit-%d.png", w), 0); err != nil {
			return "", err
		}
	}
	err := r.c.viewport(r.w, r.h, r.dpr, r.touch)
	return fmt.Sprintf("tiles, controls and page inside the window at %v", widths), err
}

// videoFlows is all of it on desktop and phone.
func videoFlows(c *cdp, sess, other string) error {
	if *wsDir == "" {
		return fmt.Errorf("-ws not set")
	}
	var failed error
	for _, r := range []*videoRun{
		{c: c, tag: "desktop", w: 1440, h: 900, dpr: 1, other: other},
		{c: c, tag: "mobile", w: 390, h: 844, dpr: 2, touch: true, other: other},
	} {
		if err := c.viewport(r.w, r.h, r.dpr, r.touch); err != nil {
			return err
		}
		// By way of the other group: it closes what the size before left open.
		if err := c.act(fmt.Sprintf("window.__kotoE2E.select(%q, %q)", other, "")); err != nil {
			return err
		}
		if _, err := c.until("group "+other, 20*time.Second, func(s state) bool { return strings.HasPrefix(s.App.Selected, other+"/") }); err != nil {
			return err
		}
		if err := c.act(fmt.Sprintf("window.__kotoE2E.select(%q, %q)", *group, sess)); err != nil {
			return err
		}
		if _, err := c.until("the window's size", 20*time.Second, func(s state) bool { return int(s.App.Width) == r.w && s.App.Composer[2] > 0 }); err != nil {
			return err
		}
		failed = errors.Join(failed, r.flows())
	}
	return failed
}

// realVideoFlows is the player over the whole real path (e2e/video.sh): the
// agent of a sandbox group makes e2e/clip.webm in its VM and shows it.
func realVideoFlows(c *cdp, sess string) error {
	for i, r := range []*videoRun{
		{c: c, tag: "real-desktop", w: 1440, h: 900, dpr: 1},
		{c: c, tag: "real-mobile", w: 390, h: 844, dpr: 2, touch: true},
	} {
		err := c.viewport(r.w, r.h, r.dpr, r.touch)
		if err == nil && i > 0 {
			// The same history again on the phone, nothing open.
			err = c.reloadTo(*group+"/default", sess)
		}
		mark := c.netMark()
		if err == nil && i == 0 {
			err = c.act(`window.__kotoE2E.send("SHOWVIDEO please")`)
		}
		if err == nil {
			_, err = c.until("the agent's video", 10*time.Minute, func(s state) bool {
				return !s.App.Running && int(s.App.Width) == r.w && s.video(clipPath).State == "idle"
			})
		}
		if err == nil {
			_, err = c.shot("video-"+r.tag+"-idle.png", 3*time.Second)
		}
		var got []string
		if err == nil {
			got, err = c.videoAsked(mark)
		}
		if err == nil && len(got) > 0 {
			err = fmt.Errorf("asked for before the tap: %v", got)
		}
		flow("video-shown-"+r.tag, err, "the agent's answer has a tile, no /video request yet")
		if err != nil {
			return err
		}
		for _, f := range []struct {
			name string
			run  func() (string, error)
		}{{"video-play", r.play}, {"video-pause", r.pause}, {"video-seek", r.seek}} {
			detail, err := f.run()
			flow(f.name+"-"+r.tag, err, detail)
			if err != nil {
				_, _ = c.shot("fail-"+f.name+"-"+r.tag+".png", 0)
				return err
			}
		}
	}
	return nil
}
