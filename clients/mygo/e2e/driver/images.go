//go:build !js

package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// The image flows: "PICTURE" makes the daemon half's guest answer with
// ![the chart](e2e/picture.png) and an image on the web. The file is the
// driver's own, in the directory the daemon half serves as tg's /workspace.

const (
	picPath = "e2e/picture.png"
	picWeb  = "https://example.com/koto-e2e.png"
	picW    = 1200
	picH    = 500
)

// chatImage is an image of a chat message as the snapshot has it.
type chatImage struct {
	Path   string     `json:"path"`
	State  string     `json:"state"`
	Reason string     `json:"reason"`
	Box    [4]float64 `json:"box"`
	Retry  [4]float64 `json:"retry"`
}

// drawn is the picture's size in its slot: as wide as the column unless the
// slot's height, less the caption line, is reached first. The slot can be
// higher than the picture, since it keeps the room it reserved.
func (p chatImage) drawn() (w, h float64) {
	w = min(p.Box[2], (p.Box[3]-20)*picW/picH)
	return w, w * picH / picW
}

// picturePNG is four coloured quarters, wider than the chat column.
func picturePNG() []byte {
	img := image.NewRGBA(image.Rect(0, 0, picW, picH))
	cols := []color.RGBA{{220, 40, 40, 255}, {40, 180, 60, 255}, {40, 80, 220, 255}, {230, 190, 40, 255}}
	for y := range picH {
		for x := range picW {
			img.SetRGBA(x, y, cols[x*2/picW+2*(y*2/picH)])
		}
	}
	var b bytes.Buffer
	_ = png.Encode(&b, img)
	return b.Bytes()
}

// pictures returns every image the chat shows or failed to.
func (s state) pictures() []chatImage {
	var out []chatImage
	for _, m := range s.App.Messages {
		out = append(out, m.Images...)
	}
	return out
}

// picture waits until the chat's one image is in the state want, drawn
// inside the window.
func (c *cdp) picture(want string) (chatImage, error) {
	st, err := c.until("the image "+want, 45*time.Second, func(s state) bool {
		p := s.pictures()
		return !s.App.Running && len(p) == 1 && p[0].State == want && p[0].Box[3] > 0
	})
	if err != nil {
		return chatImage{}, err
	}
	p := st.pictures()[0]
	if p.Path != picPath {
		return p, fmt.Errorf("image path %q, want %q", p.Path, picPath)
	}
	if p.Box[0] < 0 || p.Box[0]+p.Box[2] > float64(st.App.Width) {
		return p, fmt.Errorf("image box %v leaves the %v wide window", p.Box, st.App.Width)
	}
	return p, nil
}

// requests lists what the page asked the network for since it loaded: how
// often /file for the picture, and anything of the web image.
func (c *cdp) requests() (reads int, err error) {
	v, err := c.eval(`JSON.stringify(performance.getEntriesByType("resource").map(e => decodeURIComponent(e.name)))`)
	if err != nil {
		return 0, err
	}
	s, _ := v.(string)
	var urls []string
	if err := json.Unmarshal([]byte(s), &urls); err != nil {
		return 0, err
	}
	for _, u := range urls {
		if strings.Contains(u, "example.com") {
			return 0, fmt.Errorf("the page asked for %s", u)
		}
		if strings.Contains(u, "/file?") && strings.Contains(u, picPath) {
			reads++
		}
	}
	return reads, nil
}

// quarters checks the screenshot shows the picture's four colours, each in
// its place, for an image of w x h at box's top left.
func quarters(name string, box [4]float64, w, h, dpr float64) error {
	b, err := os.ReadFile(filepath.Join(*outDir, name))
	if err != nil {
		return err
	}
	img, err := png.Decode(bytes.NewReader(b))
	if err != nil {
		return err
	}
	is := func(x, y float64, ok func(r, g, b uint32) bool) bool {
		r, g, b, _ := img.At(int((box[0]+w*x)*dpr), int((box[1]+h*y)*dpr)).RGBA()
		return ok(r>>8, g>>8, b>>8)
	}
	if !is(.25, .25, func(r, g, b uint32) bool { return r > 150 && g < 110 && b < 110 }) ||
		!is(.75, .25, func(r, g, b uint32) bool { return g > 120 && r < 110 && b < 130 }) ||
		!is(.25, .75, func(r, g, b uint32) bool { return b > 150 && r < 110 && g < 140 }) ||
		!is(.75, .75, func(r, g, b uint32) bool { return r > 150 && g > 120 && b < 110 }) {
		return fmt.Errorf("%s does not show the picture's four colours in %v", name, box)
	}
	return nil
}

// openPicture presses the image and waits for it in the viewer.
func (c *cdp) openPicture(p chatImage, shot string, touch bool) error {
	if err := c.press(p.Box[0]+60, p.Box[1]+40, touch); err != nil {
		return err
	}
	if _, err := c.until("the picture in the viewer", 30*time.Second, func(s state) bool {
		return s.App.Viewer == "image" && s.App.ViewerPath == picPath && s.App.ViewerMime == "image/png"
	}); err != nil {
		return err
	}
	if _, err := c.shot(shot, 1500*time.Millisecond); err != nil {
		return err
	}
	return c.act(`window.__kotoE2E.closeViewer()`)
}

// reload loads the page anew and selects the thread again.
func (c *cdp) reload(ref, sess string) error {
	if _, err := c.call("Page.reload", map[string]any{"ignoreCache": true}); err != nil {
		return err
	}
	// The old page can still answer for a moment.
	time.Sleep(time.Second)
	if _, err := c.until("the app after reload", 60*time.Second, func(s state) bool {
		return s.Screen == "app" && s.App != nil && s.App.Loaded && len(s.App.Groups) > 0
	}); err != nil {
		return err
	}
	if err := c.act(fmt.Sprintf("window.__kotoE2E.select(%q, %q)", *group, sess)); err != nil {
		return err
	}
	_, err := c.until("selection "+ref, 30*time.Second, func(s state) bool {
		return s.App.Selected == ref && s.App.Link == "bridge connected"
	})
	return err
}

// imageFlows: the picture shows live and opens on a click, shows again
// after a reload, and once its file is deleted a line says so, until Retry
// finds it again. 1280x800.
func imageFlows(c *cdp, ref, sess string) error {
	if *wsDir == "" {
		return fmt.Errorf("-ws not set")
	}
	file := filepath.Join(*wsDir, filepath.FromSlash(picPath))
	data := picturePNG()
	if err := os.WriteFile(file, data, 0o600); err != nil {
		return err
	}

	// shown waits for the picture, checks its size and pixels.
	shown := func(shot string) (p chatImage, w, h float64, err error) {
		if p, err = c.picture("shown"); err != nil {
			return
		}
		if _, err = c.shot(shot, 1500*time.Millisecond); err != nil {
			return
		}
		if p, err = c.picture("shown"); err != nil {
			return
		}
		w, h = p.drawn()
		if h > 320 || w > 1280 {
			err = fmt.Errorf("shown %.0fx%.0f, over the limit", w, h)
			return
		}
		err = quarters(shot, p.Box, w, h, 1)
		return
	}

	err := c.act(`window.__kotoE2E.send("PICTURE please")`)
	var p chatImage
	var w, h float64
	if err == nil {
		p, w, h, err = shown("desktop-image.png")
	}
	n := 0
	if err == nil {
		n, err = c.requests()
	}
	if err == nil && n != 1 {
		err = fmt.Errorf("%d /file requests for the picture, want 1", n)
	}
	flow("image-live", err, fmt.Sprintf("%s (%dx%d) shown at %.0fx%.0f, box %v, 1 /file request, none to example.com", picPath, picW, picH, w, h, p.Box))
	if err != nil {
		return err
	}
	err = c.openPicture(p, "desktop-image-viewer.png", false)
	flow("image-open", err, "click on the image -> viewer image/png")
	if err != nil {
		return err
	}

	if err = c.reload(ref, sess); err == nil {
		p, w, h, err = shown("desktop-image-reload.png")
	}
	if err == nil {
		n, err = c.requests()
	}
	if err == nil && n != 1 {
		err = fmt.Errorf("%d /file requests after the reload, want 1", n)
	}
	flow("image-reload", err, fmt.Sprintf("read again after the reload, %.0fx%.0f, box %v", w, h, p.Box))
	if err != nil {
		return err
	}

	if err = os.Remove(file); err == nil {
		err = c.reload(ref, sess)
	}
	if err == nil {
		p, err = c.picture("failed")
	}
	if err == nil && p.Reason != "file gone" {
		err = fmt.Errorf("reason %q, want file gone", p.Reason)
	}
	if err == nil {
		// No retries of its own: still one request a while later.
		if _, err = c.shot("desktop-image-gone.png", 4*time.Second); err == nil {
			n, err = c.requests()
		}
		if err == nil && n != 1 {
			err = fmt.Errorf("%d /file requests for the deleted file, want 1", n)
		}
	}
	flow("image-gone", err, "file deleted, reload -> line \"file gone\", 1 /file request")
	if err != nil {
		return err
	}

	if err = os.WriteFile(file, data, 0o600); err == nil {
		p, err = c.picture("failed")
	}
	if err == nil && p.Retry[2] <= 0 {
		err = fmt.Errorf("no Retry on the line: %+v", p)
	}
	if err == nil {
		err = c.press(p.Retry[0]+p.Retry[2]/2, p.Retry[1]+p.Retry[3]/2, false)
	}
	if err == nil {
		p, w, h, err = shown("desktop-image-retry.png")
	}
	flow("image-retry", err, fmt.Sprintf("file back, click on Retry -> shown at %.0fx%.0f", w, h))
	return err
}

// imageMobileFlow: the picture on the phone, inside the 390 wide window,
// opened by a tap.
func imageMobileFlow(c *cdp) error {
	err := c.act(`window.__kotoE2E.send("PICTURE again")`)
	var p chatImage
	if err == nil {
		var st state
		st, err = c.until("the second picture", 45*time.Second, func(s state) bool {
			ps := s.pictures()
			return !s.App.Running && len(ps) == 2 && ps[1].State == "shown" && ps[1].Box[3] > 0
		})
		if err == nil {
			p = st.pictures()[1]
		}
	}
	if err == nil {
		_, err = c.shot("mobile-image.png", 1500*time.Millisecond)
	}
	if err == nil {
		var st state
		if st, err = c.state(); err == nil {
			p = st.pictures()[1]
			if p.Box[0] < 0 || p.Box[0]+p.Box[2] > 390 {
				err = fmt.Errorf("image box %v leaves the 390 wide window", p.Box)
			}
		}
	}
	w, h := p.drawn()
	if err == nil {
		err = quarters("mobile-image.png", p.Box, w, h, 2)
	}
	if err == nil {
		err = c.openPicture(p, "mobile-image-viewer.png", true)
	}
	flow("image-mobile", err, fmt.Sprintf("390x844: shown at %.0fx%.0f, box %v, tap -> viewer", w, h, p.Box))
	return err
}
