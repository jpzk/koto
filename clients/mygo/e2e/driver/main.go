//go:build !js

// Command driver is the browser half of clients/mygo/e2e/run.sh: it drives
// a headless Chromium over the DevTools protocol (golang.org/x/net/websocket,
// already a dependency of this module) against the MyGo client served by
// koto-web, built with -tags e2e. It asserts on window.__kotoState (the
// shell.Snapshot as JSON) rather than on pixels, acts through
// window.__kotoE2E (each action does what its widget does), resizes with
// real device emulation, records OpenExternal as the page's window.open
// calls, and takes screenshots after fixed delays (never "wait for idle":
// SwiftShader never idles reliably). Each flow prints "FLOW <name>: PASS"
// or "FLOW <name>: FAIL"; the last line is DRIVER PASS when all passed.
package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"flag"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"golang.org/x/net/websocket"
)

type cdp struct {
	ws     *websocket.Conn
	mu     sync.Mutex
	id     int
	wait   map[int]chan reply
	events []string
}

type reply struct {
	res json.RawMessage
	err string
}

func dial(url string) (*cdp, error) {
	ws, err := websocket.Dial(url, "", "http://127.0.0.1")
	if err != nil {
		return nil, err
	}
	ws.MaxPayloadBytes = 64 << 20
	c := &cdp{ws: ws, wait: map[int]chan reply{}}
	go c.read()
	return c, nil
}

func (c *cdp) read() {
	for {
		var m struct {
			ID     int             `json:"id"`
			Result json.RawMessage `json:"result"`
			Error  *struct {
				Message string `json:"message"`
			} `json:"error"`
			Method string          `json:"method"`
			Params json.RawMessage `json:"params"`
		}
		if err := websocket.JSON.Receive(c.ws, &m); err != nil {
			return
		}
		c.mu.Lock()
		if m.Method != "" {
			switch m.Method {
			case "Runtime.consoleAPICalled", "Runtime.exceptionThrown", "Log.entryAdded":
				s := string(m.Params)
				if len(s) > 800 {
					s = s[:800]
				}
				c.events = append(c.events, m.Method+" "+s)
			}
		} else if ch, ok := c.wait[m.ID]; ok {
			r := reply{res: m.Result}
			if m.Error != nil {
				r.err = m.Error.Message
			}
			delete(c.wait, m.ID)
			ch <- r
		}
		c.mu.Unlock()
	}
}

func (c *cdp) call(method string, params any) (json.RawMessage, error) {
	c.mu.Lock()
	c.id++
	id := c.id
	ch := make(chan reply, 1)
	c.wait[id] = ch
	c.mu.Unlock()
	if params == nil {
		params = map[string]any{}
	}
	if err := websocket.JSON.Send(c.ws, map[string]any{"id": id, "method": method, "params": params}); err != nil {
		return nil, err
	}
	select {
	case r := <-ch:
		if r.err != "" {
			return r.res, fmt.Errorf("%s: %s", method, r.err)
		}
		return r.res, nil
	case <-time.After(60 * time.Second):
		return nil, fmt.Errorf("%s: timeout", method)
	}
}

// eval evaluates a JS expression (awaiting a Promise) and returns its value.
func (c *cdp) eval(expr string) (any, error) {
	r, err := c.call("Runtime.evaluate", map[string]any{"expression": expr, "returnByValue": true, "awaitPromise": true})
	if err != nil {
		return nil, err
	}
	var v struct {
		Result struct {
			Value any `json:"value"`
		} `json:"result"`
		Exc *struct {
			Text      string `json:"text"`
			Exception struct {
				Description string `json:"description"`
			} `json:"exception"`
		} `json:"exceptionDetails"`
	}
	if err := json.Unmarshal(r, &v); err != nil {
		return nil, err
	}
	if v.Exc != nil {
		return nil, fmt.Errorf("js: %s %s", v.Exc.Text, v.Exc.Exception.Description)
	}
	return v.Result.Value, nil
}

// state is window.__kotoState() decoded.
type state struct {
	Screen     string  `json:"screen"`
	LoginError string  `json:"login_error"`
	Zoom       float64 `json:"zoom"`
	App        *struct {
		Layout string  `json:"layout"`
		Width  float32 `json:"width"`
		Link   string  `json:"link"`
		Loaded bool    `json:"loaded"`
		Groups []struct {
			Name     string   `json:"name"`
			Sessions []string `json:"sessions"`
		} `json:"groups"`
		Selected string `json:"selected"`
		Running  bool   `json:"running"`
		Messages []struct {
			T         string `json:"t"`
			Role      string `json:"role"`
			Text      string `json:"text"`
			ImageMime string `json:"image_mime"`
			Thumb     bool   `json:"thumb"`
		} `json:"messages"`
		Thumbs     int    `json:"thumbs"`
		Viewer     string `json:"viewer"`
		ViewerPath string `json:"viewer_path"`
		ViewerMime string `json:"viewer_mime"`
		Attached   string `json:"attached"`
		AttachErr  string `json:"attach_error"`
		Error      string `json:"error"`
	} `json:"app"`
	raw string
}

func (c *cdp) state() (state, error) {
	v, err := c.eval(`typeof window.__kotoState === "function" ? window.__kotoState() : "{\"screen\":\"booting\"}"`)
	if err != nil {
		return state{}, err
	}
	s, _ := v.(string)
	var st state
	if err := json.Unmarshal([]byte(s), &st); err != nil {
		return state{}, fmt.Errorf("state %q: %v", s, err)
	}
	st.raw = s
	return st, nil
}

var (
	cdpBase = flag.String("cdp", "http://127.0.0.1:9333", "DevTools HTTP base")
	appURL  = flag.String("url", "", "koto-web URL serving the e2e build")
	code    = flag.String("code", "", "koto-web one-time login code")
	group   = flag.String("group", "tg", "test group")
	outDir  = flag.String("out", ".", "screenshots + state dumps")
	reply1  = flag.String("want", "PONG from the e2e guest", "assistant reply the daemon half plays")
	link    = flag.String("link", "https://example.com/koto-e2e", "https URL in the reply")
	path    = flag.String("path", "e2e/chart.png", "workspace png path in the reply")
)

var failed bool

func flow(name string, err error, detail string) {
	if err != nil {
		failed = true
		fmt.Printf("FLOW %s: FAIL: %v\n", name, err)
		return
	}
	fmt.Printf("FLOW %s: PASS (%s)\n", name, detail)
}

func logf(f string, a ...any) {
	fmt.Printf("[%s] driver: %s\n", time.Now().Format("15:04:05.000"), fmt.Sprintf(f, a...))
}

// until polls the state until ok holds or d passes.
func (c *cdp) until(what string, d time.Duration, ok func(state) bool) (state, error) {
	var last state
	var lerr error
	for dl := time.Now().Add(d); time.Now().Before(dl); time.Sleep(250 * time.Millisecond) {
		st, err := c.state()
		if err != nil {
			lerr = err
			continue
		}
		last = st
		if ok(st) {
			return st, nil
		}
	}
	return last, fmt.Errorf("timed out after %v waiting for %s; last state %s (err %v)", d, what, trunc(last.raw, 1500), lerr)
}

func trunc(s string, n int) string {
	if len(s) > n {
		return s[:n] + "..."
	}
	return s
}

func (c *cdp) act(expr string) error {
	v, err := c.eval(expr)
	if err != nil {
		return err
	}
	if v != "ok" {
		return fmt.Errorf("%s -> %v", expr, v)
	}
	return nil
}

type shotInfo struct {
	Name   string
	Bytes  int
	Colors int
	Sum    string
}

// shot captures the viewport after a fixed delay.
func (c *cdp) shot(name string, delay time.Duration) (shotInfo, error) {
	time.Sleep(delay)
	r, err := c.call("Page.captureScreenshot", map[string]any{"format": "png"})
	if err != nil {
		return shotInfo{}, err
	}
	var v struct{ Data string }
	if err := json.Unmarshal(r, &v); err != nil {
		return shotInfo{}, err
	}
	b, err := base64.StdEncoding.DecodeString(v.Data)
	if err != nil {
		return shotInfo{}, err
	}
	if err := os.WriteFile(filepath.Join(*outDir, name), b, 0o644); err != nil {
		return shotInfo{}, err
	}
	si := shotInfo{Name: name, Bytes: len(b), Sum: fmt.Sprintf("%x", sha256.Sum256(b))[:16]}
	if img, err := png.Decode(bytes.NewReader(b)); err == nil {
		seen := map[color.RGBA]bool{}
		bd := img.Bounds()
		for y := bd.Min.Y; y < bd.Max.Y; y += 3 {
			for x := bd.Min.X; x < bd.Max.X; x += 3 {
				r, g, b, _ := img.At(x, y).RGBA()
				seen[color.RGBA{uint8(r >> 8), uint8(g >> 8), uint8(b >> 8), 0}] = true
			}
		}
		si.Colors = len(seen)
	}
	logf("screenshot %s: %d bytes, %d colours, sha256 %s", name, si.Bytes, si.Colors, si.Sum)
	return si, nil
}

// smallPNG is the image the png flow drops: 48x32, two colours.
func smallPNG() []byte {
	img := image.NewRGBA(image.Rect(0, 0, 48, 32))
	for y := 0; y < 32; y++ {
		for x := 0; x < 48; x++ {
			c := color.RGBA{0x89, 0xb4, 0xfa, 0xff}
			if (x/8+y/8)%2 == 0 {
				c = color.RGBA{0xf3, 0x8b, 0xa8, 0xff}
			}
			img.Set(x, y, c)
		}
	}
	var b bytes.Buffer
	_ = png.Encode(&b, img)
	return b.Bytes()
}

func newPage(base string) (*cdp, error) {
	req, _ := http.NewRequest(http.MethodPut, base+"/json/new?about:blank", nil)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, err
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	var t struct{ WebSocketDebuggerURL string }
	if err := json.Unmarshal(b, &t); err != nil {
		return nil, fmt.Errorf("json/new: %v %s", err, b)
	}
	return dial(t.WebSocketDebuggerURL)
}

func (c *cdp) viewport(w, h int, dpr float64, mobile bool) error {
	if _, err := c.call("Emulation.setDeviceMetricsOverride", map[string]any{"width": w, "height": h, "deviceScaleFactor": dpr, "mobile": mobile}); err != nil {
		return err
	}
	_, err := c.call("Emulation.setTouchEmulationEnabled", map[string]any{"enabled": mobile, "maxTouchPoints": 5})
	return err
}

func main() {
	flag.Parse()
	if err := run(); err != nil {
		fmt.Printf("DRIVER FAIL: %v\n", err)
		os.Exit(1)
	}
	if failed {
		fmt.Println("DRIVER FAIL: a flow failed")
		os.Exit(1)
	}
	fmt.Println("DRIVER PASS")
}

func run() error {
	for i := 0; ; i++ {
		resp, err := http.Get(*cdpBase + "/json/version")
		if err == nil {
			b, _ := io.ReadAll(resp.Body)
			resp.Body.Close()
			var v struct{ Browser string }
			_ = json.Unmarshal(b, &v)
			logf("browser %s", v.Browser)
			break
		}
		if i > 120 {
			return fmt.Errorf("no DevTools at %s: %v", *cdpBase, err)
		}
		time.Sleep(500 * time.Millisecond)
	}
	c, err := newPage(*cdpBase)
	if err != nil {
		return err
	}
	defer func() {
		c.mu.Lock()
		ev := strings.Join(c.events, "\n")
		c.mu.Unlock()
		_ = os.WriteFile(filepath.Join(*outDir, "console.log"), []byte(ev+"\n"), 0o644)
	}()
	for _, m := range []string{"Page.bringToFront", "Runtime.enable", "Log.enable", "Page.enable"} {
		if _, err := c.call(m, nil); err != nil {
			return err
		}
	}
	// OpenExternal in the browser is window.open(url, "_blank", ...): record
	// each call instead of opening a tab.
	if _, err := c.call("Page.addScriptToEvaluateOnNewDocument", map[string]any{"source": `window.__opened = [];
window.open = function (u) { window.__opened.push(String(u)); return null; };`}); err != nil {
		return err
	}
	if err := c.viewport(1280, 800, 1, false); err != nil {
		return err
	}
	logf("navigate %s (1280x800)", *appURL)
	if _, err := c.call("Page.navigate", map[string]any{"url": *appURL}); err != nil {
		return err
	}

	// ---- login ---------------------------------------------------------------
	t0 := time.Now()
	if _, err := c.until("the login screen", 120*time.Second, func(s state) bool { return s.Screen == "login" }); err != nil {
		_, _ = c.shot("fail-boot.png", 0)
		return err
	}
	logf("login screen after %v", time.Since(t0).Round(time.Millisecond))
	if _, err := c.shot("desktop-login.png", 1500*time.Millisecond); err != nil {
		return err
	}
	err = c.act(fmt.Sprintf("window.__kotoE2E.login(%q)", *code))
	var st state
	if err == nil {
		st, err = c.until("the app after login", 30*time.Second, func(s state) bool {
			return s.Screen == "app" && s.App != nil && s.App.Loaded && len(s.App.Groups) > 0
		})
	}
	flow("login", err, "one-time code accepted (POST /auth), app shell loaded")
	if err != nil {
		return err
	}

	// ---- tree ----------------------------------------------------------------
	var sess string // the default session is ""
	var names []string
	found := false
	for _, g := range st.App.Groups {
		names = append(names, g.Name)
		if g.Name == *group && len(g.Sessions) > 0 {
			sess, found = g.Sessions[0], true
		}
	}
	if !found {
		err = fmt.Errorf("group %q with a session not in the tree %v", *group, names)
	}
	flow("tree", err, fmt.Sprintf("groups %v, %s has session %q", names, *group, sess))
	if err != nil {
		return err
	}
	ref := *group + "/" + sess
	if sess == "" {
		ref = *group + "/default" // shell.Ref.String shows "" as default
	}
	err = c.act(fmt.Sprintf("window.__kotoE2E.select(%q, %q)", *group, sess))
	if err == nil {
		_, err = c.until("selection "+ref, 15*time.Second, func(s state) bool {
			return s.App.Selected == ref && s.App.Link == "bridge connected"
		})
	}
	flow("select", err, "selected "+ref)
	if err != nil {
		return err
	}

	// ---- hello -> assistant reply ---------------------------------------------
	err = c.act(`window.__kotoE2E.send("hello")`)
	if err == nil {
		st, err = c.until("the assistant reply", 45*time.Second, func(s state) bool {
			user, asst := false, false
			for _, m := range s.App.Messages {
				user = user || (m.Role == "user" && strings.HasPrefix(m.Text, "hello"))
				asst = asst || (user && m.Role == "assistant" && strings.Contains(m.Text, *reply1))
			}
			return user && asst && !s.App.Running
		})
	}
	detail := ""
	if err == nil {
		detail = "user msg \"hello\" then assistant: " + trunc(st.App.Messages[len(st.App.Messages)-1].Text, 120)
	}
	flow("hello", err, detail)
	if err != nil {
		return err
	}

	// ---- png -> thumbnail -------------------------------------------------------
	b64 := base64.StdEncoding.EncodeToString(smallPNG())
	err = c.act(fmt.Sprintf("window.__kotoE2E.attach(%q, %q)", "dot.png", b64))
	if err == nil {
		_, err = c.until("the attachment chip", 10*time.Second, func(s state) bool { return s.App.Attached == "dot.png" })
	}
	if err == nil {
		err = c.act(`window.__kotoE2E.send("what is in this image?")`)
	}
	if err == nil {
		st, err = c.until("the thumbnail", 45*time.Second, func(s state) bool {
			for _, m := range s.App.Messages {
				if m.Role == "user" && m.ImageMime == "image/png" && m.Thumb {
					return s.App.Thumbs >= 1 && !s.App.Running && s.App.Attached == ""
				}
			}
			return false
		})
	}
	if err == nil {
		// The thumbnail stands for the daemon's "[image: .cs/uploads/..]"
		// marker: the internal path must not show in the chat.
		for _, m := range st.App.Messages {
			if m.Role == "user" && m.ImageMime == "image/png" && strings.Contains(m.Text, ".cs/uploads") {
				err = fmt.Errorf("png user msg shows the upload path: %q", trunc(m.Text, 120))
			}
		}
	}
	flow("png", err, fmt.Sprintf("attach chip dot.png, sent, user msg image_mime image/png, thumbs=%d, no .cs/uploads text", st.App.Thumbs))
	desk, serr := c.shot("desktop.png", 2*time.Second)
	if serr != nil {
		return serr
	}

	// ---- URL -> OpenExternal ------------------------------------------------------
	err = nil
	if !strings.Contains(st.raw, *link) {
		err = fmt.Errorf("reply does not show %s", *link)
	}
	if err == nil {
		err = c.act(fmt.Sprintf("window.__kotoE2E.click(%q)", *link))
	}
	var opened any
	for i := 0; err == nil && i < 40; i++ {
		opened, err = c.eval(`JSON.stringify(window.__opened)`)
		if err == nil && strings.Contains(fmt.Sprint(opened), *link) {
			break
		}
		time.Sleep(250 * time.Millisecond)
	}
	if err == nil && !strings.Contains(fmt.Sprint(opened), *link) {
		err = fmt.Errorf("window.open not called with %s: %v", *link, opened)
	}
	flow("url", err, fmt.Sprintf("OpenExternal recorded window.open %v", opened))

	// ---- workspace path -> viewer (GET /file -> ReadFile) -----------------------
	err = c.act(fmt.Sprintf("window.__kotoE2E.click(%q)", *path))
	if err == nil {
		st, err = c.until("the viewer image", 30*time.Second, func(s state) bool {
			return s.App.Viewer == "image" || s.App.Viewer == "error" || s.App.Viewer == "notfound" || s.App.Viewer == "unavailable"
		})
		if err == nil && (st.App.Viewer != "image" || st.App.ViewerMime != "image/png" || st.App.ViewerPath != *path) {
			err = fmt.Errorf("viewer %q mime %q path %q", st.App.Viewer, st.App.ViewerMime, st.App.ViewerPath)
		}
	}
	flow("viewer", err, fmt.Sprintf("%s -> viewer %s %s", *path, st.App.Viewer, st.App.ViewerMime))
	if _, serr := c.shot("desktop-viewer.png", 2*time.Second); serr != nil {
		return serr
	}
	if err := c.act(`window.__kotoE2E.closeViewer()`); err != nil {
		return err
	}

	// ---- ctrl+= twice -> 125%, ctrl+0 -> 100% (app zoom, not page zoom) ------
	if err := zoomFlow(c); err != nil {
		return err
	}

	// ---- 390x844 -> mobile layout -----------------------------------------------
	if err := c.viewport(390, 844, 2, true); err != nil {
		return err
	}
	st, err = c.until("the mobile layout", 20*time.Second, func(s state) bool {
		return s.App.Width == 390 && strings.HasPrefix(s.App.Layout, "mobile")
	})
	flow("mobile", err, fmt.Sprintf("width %v layout %s", st.App.Width, st.App.Layout))
	mob, serr := c.shot("mobile.png", 2500*time.Millisecond)
	if serr != nil {
		return serr
	}
	if err := c.act(`window.__kotoE2E.back()`); err == nil {
		if _, err := c.until("the mobile tree", 10*time.Second, func(s state) bool { return s.App.Layout == "mobile-tree" }); err == nil {
			_, _ = c.shot("mobile-tree.png", 2*time.Second)
		}
	}

	// ---- screenshots ----------------------------------------------------------------
	err = nil
	switch {
	case desk.Bytes < 10_000 || mob.Bytes < 10_000:
		err = fmt.Errorf("screenshot too small: desktop %d, mobile %d bytes", desk.Bytes, mob.Bytes)
	case desk.Colors < 20 || mob.Colors < 20:
		err = fmt.Errorf("screenshot looks blank: desktop %d, mobile %d colours", desk.Colors, mob.Colors)
	case desk.Sum == mob.Sum:
		err = fmt.Errorf("desktop and mobile screenshots are identical")
	}
	flow("screenshots", err, fmt.Sprintf("desktop.png %d B %d colours, mobile.png %d B %d colours, distinct", desk.Bytes, desk.Colors, mob.Bytes, mob.Colors))
	final, _ := c.state()
	_ = os.WriteFile(filepath.Join(*outDir, "final-state.json"), []byte(final.raw+"\n"), 0o644)
	return nil
}

// key presses a key with ctrl held through DevTools, as a keyboard does:
// keyDown then keyUp, reaching the page's listeners (the app's zoom keys).
func (c *cdp) key(key, code string, vk int) error {
	for _, typ := range []string{"rawKeyDown", "keyUp"} {
		if _, err := c.call("Input.dispatchKeyEvent", map[string]any{"type": typ, "modifiers": 2, "key": key, "code": code,
			"windowsVirtualKeyCode": vk, "nativeVirtualKeyCode": vk}); err != nil {
			return err
		}
	}
	return nil
}

// zoomFlow: ctrl+= twice zooms the app to 125% (__kotoState zoom 1.25,
// the content 1280/1.25 wide, the page itself not zoomed, a different
// picture), ctrl+0 back to 100%.
func zoomFlow(c *cdp) error {
	st, err := c.until("zoom 1 before", 10*time.Second, func(s state) bool { return s.Zoom == 1 && s.App != nil })
	var before, after shotInfo
	if err == nil {
		before, err = c.shot("zoom-100.png", 1500*time.Millisecond)
	}
	for i := 0; err == nil && i < 2; i++ {
		err = c.key("=", "Equal", 187)
		time.Sleep(300 * time.Millisecond)
	}
	if err == nil {
		st, err = c.until("zoom 1.25 after ctrl+= twice", 10*time.Second, func(s state) bool { return s.Zoom == 1.25 })
	}
	if err == nil && st.App.Width != 1280/1.25 {
		err = fmt.Errorf("content width %v at 125%%, want %v", st.App.Width, 1280/1.25)
	}
	var page any
	if err == nil {
		page, err = c.eval(`JSON.stringify([window.visualViewport ? visualViewport.scale : 1, window.innerWidth, devicePixelRatio])`)
		if err == nil && fmt.Sprint(page) != "[1,1280,1]" {
			err = fmt.Errorf("the page zoomed: [scale innerWidth dpr] %v", page)
		}
	}
	if err == nil {
		after, err = c.shot("zoom-125.png", 1500*time.Millisecond)
	}
	if err == nil && after.Sum == before.Sum {
		err = fmt.Errorf("zoom-125.png is identical to zoom-100.png (%s)", after.Sum)
	}
	flow("zoom-in", err, fmt.Sprintf("ctrl+= x2 -> zoom %v, content width %v, page %v, screenshot %s -> %s differs", st.Zoom, st.App.Width, page, before.Sum, after.Sum))
	if err != nil {
		return nil
	}
	err = c.key("0", "Digit0", 48)
	if err == nil {
		st, err = c.until("zoom 1 after ctrl+0", 10*time.Second, func(s state) bool { return s.Zoom == 1 })
	}
	if err == nil && st.App.Width != 1280 {
		err = fmt.Errorf("content width %v after ctrl+0", st.App.Width)
	}
	var stored any
	if err == nil {
		stored, err = c.eval(`localStorage.getItem("koto.zoom")`)
		if err == nil && fmt.Sprint(stored) != "1" {
			err = fmt.Errorf("localStorage koto.zoom = %v, want 1", stored)
		}
	}
	flow("zoom-reset", err, fmt.Sprintf("ctrl+0 -> zoom %v, content width %v, localStorage koto.zoom %v", st.Zoom, st.App.Width, stored))
	return nil
}
