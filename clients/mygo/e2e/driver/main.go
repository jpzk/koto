//go:build !js

// Command driver is the browser half of clients/mygo/e2e/run.sh: it drives
// a headless Chromium over the DevTools protocol (golang.org/x/net/websocket,
// already a dependency of this module) against the MyGo client served by
// koto-web, built with -tags e2e. It asserts on window.__kotoState (the
// shell.Snapshot as JSON) rather than on pixels, acts through
// window.__kotoE2E (each action does what its widget does) or real input
// (Input.dispatchKeyEvent / dispatchMouseEvent / dispatchTouchEvent: the
// composer is clicked, typed into and sent with Enter), resizes with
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
	"errors"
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
	net    []string // "req URL" and "STATUS CONTENT-RANGE URL", in order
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
			case "Network.requestWillBeSent", "Network.responseReceived":
				c.net = append(c.net, netLine(m.Params))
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

// netLine words a request or an answer of the page for cdp.net.
func netLine(params json.RawMessage) string {
	var p struct {
		Request  struct{ URL string }
		Response *struct {
			URL     string
			Status  int
			Headers map[string]string
		}
	}
	_ = json.Unmarshal(params, &p)
	if r := p.Response; r != nil {
		return fmt.Sprintf("%d %s %s", r.Status, r.Headers["Content-Range"], r.URL)
	}
	return "req " + p.Request.URL
}

func (c *cdp) call(method string, params any) (json.RawMessage, error) {
	return c.callIn(60*time.Second, method, params)
}

func (c *cdp) callIn(limit time.Duration, method string, params any) (json.RawMessage, error) {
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
	case <-time.After(limit):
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

type message struct {
	T         string      `json:"t"`
	Role      string      `json:"role"`
	Text      string      `json:"text"`
	ImageMime string      `json:"image_mime"`
	Thumb     bool        `json:"thumb"`
	Images    []chatImage `json:"images"`
	Videos    []chatVideo `json:"videos"`
}

// state is window.__kotoState() decoded.
type state struct {
	Screen     string     `json:"screen"`
	LoginError string     `json:"login_error"`
	LoginField [4]float64 `json:"login_field"`
	Zoom       float64    `json:"zoom"`
	App        *struct {
		Layout string  `json:"layout"`
		Width  float32 `json:"width"`
		Link   string  `json:"link"`
		Loaded bool    `json:"loaded"`
		Groups []struct {
			Name     string   `json:"name"`
			Sessions []string `json:"sessions"`
		} `json:"groups"`
		Selected   string                `json:"selected"`
		Running    bool                  `json:"running"`
		Draft      string                `json:"draft"`
		Composer   [4]float64            `json:"composer"`
		Rects      map[string][4]float64 `json:"rects"`
		Inbox      [4]float64            `json:"inbox"`
		InboxItems []inboxItem           `json:"inbox_items"`
		InboxOnly  string                `json:"inbox_only"`
		InboxChips map[string][4]float64 `json:"inbox_chips"`
		Messages   []message             `json:"messages"`
		Thumbs     int                   `json:"thumbs"`
		New        *newForm              `json:"new"`
		Delete     *deleteForm           `json:"delete"`
		Conf       *confForm             `json:"conf"`
		Tree       []treeRow             `json:"tree"`
		Viewer     string                `json:"viewer"`
		ViewerPath string                `json:"viewer_path"`
		ViewerMime string                `json:"viewer_mime"`
		Attached   string                `json:"attached"`
		Place      string                `json:"place"`
		Voice      *struct {
			Recording bool     `json:"recording"`
			Seconds   float64  `json:"seconds"`
			Hint      string   `json:"hint"`
			Notes     []string `json:"notes"`
		} `json:"voice"` // nil: no engine
		AttachErr   string `json:"attach_error"`
		AttachStill bool   `json:"attach_still"`
		Upload      *struct {
			Sent int64 `json:"sent"`
			Size int64 `json:"size"`
		} `json:"upload"`
		Error      string     `json:"error"`
		NavNote    string     `json:"nav_note"`
		Status     string     `json:"status"`
		Cards      []card     `json:"cards"`
		Links      []snapLink `json:"links"`
		Confirm    string     `json:"confirm"`
		ConfirmBtn [4]float64 `json:"confirm_btn"`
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
	codes   = flag.String("codes", "", "file with koto-web stdout, where it prints its codes")
	pid     = flag.Int("pid", 0, "koto-web process, sent SIGHUP for a new code")
	group   = flag.String("group", "tg", "test group")
	outDir  = flag.String("out", ".", "screenshots + state dumps")
	reply1  = flag.String("want", "PONG from the e2e guest", "assistant reply the daemon half plays")
	link    = flag.String("link", "https://example.com/koto-e2e", "https URL in the reply")
	path    = flag.String("path", "e2e/chart.png", "workspace png path in the reply")
	wsDir   = flag.String("ws", "", "the directory the daemon half serves as the group's /workspace")
	only    = flag.String("only", "", "after login run only these flows: video, video-send, voice, or real-video (e2e/video.sh)")

	kbDist  = flag.String("keyboard", "", "run only the keyboard flow, on the e2e build in this directory (no daemon)")
	locDist = flag.String("location", "", "run only the location flows, on the e2e build in this directory (no daemon)")
	hisDist = flag.String("history", "", "run only the history flows, on the e2e build in this directory (no daemon)")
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
	d = max(d, 45*time.Second) // a frame can take seconds on a busy host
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

// capture has patience instead of asking twice: on a busy box a frame can take
// a minute, and with two captures under way Chromium keeps the scale of the
// first one. Every later tap then lands at half its coordinates.
func (c *cdp) capture() (json.RawMessage, error) {
	return c.callIn(5*time.Minute, "Page.captureScreenshot", map[string]any{"format": "png"})
}

// shot captures the viewport after a fixed delay.
func (c *cdp) shot(name string, delay time.Duration) (shotInfo, error) {
	time.Sleep(delay)
	r, err := c.capture()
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
	if *kbDist != "" {
		return keyboardOnly(*kbDist)
	}
	if *locDist != "" {
		return locationOnly(*locDist)
	}
	if *hisDist != "" {
		return historyOnly(*hisDist)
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
	for _, m := range []string{"Page.bringToFront", "Runtime.enable", "Log.enable", "Page.enable", "Network.enable"} {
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
	cs, err := bridgeCodes()
	if err != nil || len(cs) == 0 {
		return fmt.Errorf("no code from koto-web (%v)", err)
	}
	logf("navigate %s#pair=<code> (1280x800)", *appURL)
	if _, err := c.call("Page.navigate", map[string]any{"url": *appURL + "#pair=" + cs[len(cs)-1]}); err != nil {
		return err
	}

	// ---- login ---------------------------------------------------------------
	// First by the QR code's link, whose fragment carries the code; then, with
	// the cookies gone and a new code, by typing it.
	inApp := func(s state) bool {
		return s.Screen == "app" && s.App != nil && s.App.Loaded && len(s.App.Groups) > 0
	}
	t0 := time.Now()
	_, err = c.until("the app after the QR link", 120*time.Second, inApp)
	if err == nil {
		var href any
		if href, err = c.eval("location.href"); err == nil && href != *appURL {
			err = fmt.Errorf("the address bar is not the plain URL after the link was used")
		}
	}
	flow("login-qr", err, fmt.Sprintf("the pairing link logged in after %v, code gone from the address", time.Since(t0).Round(time.Millisecond)))
	if err != nil {
		_, _ = c.shot("fail-boot.png", 0)
		return err
	}
	st, err := c.state()
	if *only != "voice" { // its made-up camera opens the login screen on the scanner, without the field
		st, err = c.typedLogin(inApp)
		flow("login", err, "code typed as shown (a3f 9c1) + Enter accepted, field fits 320 px")
	}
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

	if *only == "real-video" {
		return realVideoFlows(c, sess)
	}
	if *only == "voice" {
		return voiceFlows(c, ref, sess)
	}
	if strings.HasPrefix(*only, "video") {
		return videoFlows(c, sess, "peer")
	}

	// ---- hello -> assistant reply, typed and sent with a real Enter ------------
	// Click into the message box; Shift+Enter must keep a newline in the
	// draft (then the draft is reset); type "hello" as key events and a
	// plain Enter (Input.dispatchKeyEvent key/code Enter, vk 13) must send.
	var shift string
	err = c.focusComposer(false)
	if err == nil {
		shift, err = c.shiftEnterKeepsNewline("1280x800")
	}
	flow("shift-enter", err, shift)
	if err != nil {
		return err
	}
	err = c.enterSends("hello", "1280x800")
	if err == nil {
		st, err = c.until("the assistant reply", 45*time.Second, func(s state) bool {
			user, asst := false, false
			for _, m := range s.App.Messages {
				user = user || (m.Role == "user" && m.Text == "hello")
				asst = asst || (user && m.Role == "assistant" && strings.Contains(m.Text, *reply1))
			}
			return user && asst && !s.App.Running
		})
	}
	detail := ""
	if err == nil {
		detail = "typed \"hello\" + CDP Enter at 1280x800 -> user msg \"hello\", draft empty, then assistant: " +
			trunc(st.App.Messages[len(st.App.Messages)-1].Text, 120)
	}
	flow("hello", err, detail)
	if err != nil {
		return err
	}

	// ---- list row, decision, history (T3 relayout, real daemon frames) ---------
	// The list row of ref is in the snapshot's cards with its title from the
	// latest prompt (or session name) and a right-column chip.
	st, err = c.until("the list row of "+ref, 10*time.Second, func(s state) bool {
		cd := s.card(ref)
		// The daemon half sets tg's model and effort through the real
		// config path; koto-web carries GroupInfo.Effort to the row.
		return cd != nil && cd.Title != "" && cd.Chip != "" && cd.Meta == "claude-opus-5 · high"
	})
	if err == nil {
		cd := st.card(ref)
		detail = fmt.Sprintf("row %s title %q bucket %s chip %q (%s) meta %q, header %q", cd.Ref, cd.Title, cd.Bucket, cd.Chip, cd.Kind, cd.Meta, st.App.Status)
	}
	flow("list", err, detail)
	if err != nil {
		return err
	}
	// "DECIDE" makes the daemon half's guest send a real ApprovalRequest
	// frame and hold the turn: the daemon's PendingApprovals reach the
	// client through koto-web, the row moves to Working with "Decision 1"
	// and the header says "decision 1"; when the held turn ends the daemon
	// denies it (stream-end) and the row settles again.
	err = c.act(`window.__kotoE2E.send("DECIDE please")`)
	if err == nil {
		st, err = c.until("the pending decision", 30*time.Second, func(s state) bool {
			cd := s.card(ref)
			return cd != nil && cd.Pending == 1 && cd.Kind == "decision" &&
				strings.HasPrefix(s.App.Status, "decision 1")
		})
	}
	if err == nil {
		cd := st.card(ref)
		detail = fmt.Sprintf("ApprovalRequest frame -> row chip %q bucket %s, header %q", cd.Chip, cd.Bucket, st.App.Status)
		_, _ = c.shot("desktop-decision.png", 1500*time.Millisecond)
		st, err = c.until("the decision to close at turn end", 40*time.Second, func(s state) bool {
			cd := s.card(ref)
			return cd != nil && cd.Pending == 0 && !s.App.Running && cd.Kind != "decision"
		})
		if err == nil {
			detail += fmt.Sprintf("; turn end -> chip %q bucket %s header %q", st.card(ref).Chip, st.card(ref).Bucket, st.App.Status)
		}
	}
	flow("decision", err, detail)
	if err != nil {
		return err
	}
	// ---- answer a decision in the inbox view, desktop -------------------------
	for _, b := range []string{"deny", "allow"} {
		detail, err = inboxFlow(c, "desktop", "desktop-inbox", b, 1280, 800, false)
		flow("inbox-desktop-"+b, err, detail)
		if err != nil {
			return err
		}
	}
	if err = (&inboxRun{c: c, tag: "desktop", from: "desktop", view: "desktop-inbox", w: 1280, h: 800, typed: "wait for monday"}).decisions(); err != nil {
		return err
	}
	// Reload the page: the session cookie keeps the login, and the thread's
	// history (hello + the reply) comes back from koto-web/the daemon.
	if _, err = c.call("Page.reload", map[string]any{"ignoreCache": true}); err == nil {
		_, err = c.until("the app after reload", 60*time.Second, func(s state) bool {
			return s.Screen == "app" && s.App != nil && s.App.Loaded && len(s.App.Groups) > 0
		})
	}
	if err == nil {
		err = c.act(fmt.Sprintf("window.__kotoE2E.select(%q, %q)", *group, sess))
	}
	if err == nil {
		st, err = c.until("the thread history", 30*time.Second, func(s state) bool {
			user, asst := false, false
			for _, m := range s.App.Messages {
				user = user || (m.Role == "user" && m.Text == "hello")
				asst = asst || (user && m.Role == "assistant" && strings.Contains(m.Text, *reply1))
			}
			return s.App.Selected == ref && s.App.Link == "bridge connected" && user && asst
		})
	}
	if err == nil {
		detail = fmt.Sprintf("reload -> %s history has user \"hello\" and the assistant reply (%d messages)", ref, len(st.App.Messages))
		_, _ = c.shot("desktop-history.png", 1500*time.Millisecond)
	}
	flow("history", err, detail)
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

	// ---- images with metadata -> stored without it (metadata.go) ------------------
	detail, err = metadataFlow(c, *wsDir)
	flow("metadata", err, detail)
	if err != nil {
		return err
	}

	// ---- a place -> the guest gets the line (location.go) ------------------------
	detail, err = locationDaemonFlow(c)
	flow("location", err, detail)
	if err != nil {
		_, _ = c.shot("fail-location.png", 0)
		return err
	}
	_, _ = c.shot("desktop-location.png", time.Second)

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

	// ---- an image of the agent in the chat (images.go) --------------------------
	if err := imageFlows(c, ref, sess); err != nil {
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

	// ---- 390x844: tap the message box, Shift+Enter, type, Enter sends ---------
	err = nil
	if st.App == nil || st.App.Layout != "mobile-chat" {
		err = fmt.Errorf("layout %v, want mobile-chat", st.App)
	}
	if err == nil {
		err = c.focusComposer(true)
	}
	var mshift string
	if err == nil {
		mshift, err = c.shiftEnterKeepsNewline("390x844")
	}
	if err == nil {
		err = c.enterSends("hi from the phone", "390x844")
	}
	if err == nil {
		_, err = c.until("the mobile turn to finish", 45*time.Second, func(s state) bool { return !s.App.Running })
	}
	flow("mobile-enter", err, "tap message box; "+mshift+"; typed \"hi from the phone\" + CDP Enter at 390x844 -> user msg, draft empty")
	// ---- and on the phone, by tap, from the thread --------------------------
	for _, b := range []string{"allow", "deny"} {
		detail, err = inboxFlow(c, "mobile-chat", "mobile-inbox", b, 390, 844, true)
		flow("inbox-mobile-"+b, err, detail)
		if err != nil {
			return err
		}
	}
	if err = (&inboxRun{c: c, tag: "mobile", from: "mobile-chat", view: "mobile-inbox", w: 390, h: 844, touch: true, typed: "ask the team first"}).decisions(); err != nil {
		return err
	}
	if err := imageMobileFlow(c); err != nil {
		return err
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

	// ---- videos of the agent in the chat (video.go) --------------------------------
	// What fails here does not keep the rest from being looked at.
	failed := videoFlows(c, sess, "peer")
	if failed != nil {
		if err := c.reload(); err != nil {
			return errors.Join(failed, err)
		}
	}

	// ---- the tree: goal > job, folds, create and delete a session --------------------
	failed = errors.Join(failed, c.treeFlows())

	// ---- layout with long titles, real fonts (mock data) ----------------------------
	detail, err = c.layoutFlow()
	flow("layout", err, detail)

	// ---- links by real mouse and touch (links.go, mock data) ------------------------
	detail, err = linkFlow(1440, 900, false)
	flow("links-desktop", err, detail)
	detail, err = linkFlow(390, 844, true)
	flow("links-mobile", err, detail)
	_, _ = c.call("Page.bringToFront", nil)
	detail, err = c.linkFitFlow()
	flow("links-fit", err, detail)

	// ---- location by real mouse and touch, emulated position (mock data) ------------
	locationFlows()

	// ---- the browser's back and forward (history.go, mock data) ---------------------
	historyFlows()
	_, _ = c.call("Page.bringToFront", nil)

	// ---- the phone's keyboard stays while its user sends (mock data) ----------------
	detail, err = c.keyboardFlow()
	flow("keyboard", err, detail)
	return failed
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

// focusComposer clicks (or, with touch, taps) the middle of the message
// box where the last frame drew it, as a user does before typing.
func (c *cdp) focusComposer(touch bool) error {
	st, err := c.until("the message box", 10*time.Second, func(s state) bool { return s.App.Composer[2] > 0 && s.App.Composer[3] > 0 })
	if err != nil {
		return err
	}
	r := st.App.Composer
	// The box moves when late data reflows the layout (the usage strip
	// under it appears once usage arrives): click only once its rect held
	// still for two reads, else the click lands on whatever moved in.
	for end := time.Now().Add(10 * time.Second); time.Now().Before(end); {
		time.Sleep(400 * time.Millisecond)
		s, err := c.state()
		if err != nil {
			return err
		}
		if s.App == nil {
			continue
		}
		if s.App.Composer == r {
			break
		}
		logf("message box moved %v -> %v", r, s.App.Composer)
		r = s.App.Composer
	}
	x, y := r[0]+r[2]/2, r[1]+r[3]/2
	if touch {
		logf("message box at %v, tap at %.0f,%.0f", r, x, y)
		for _, ev := range []map[string]any{
			{"type": "touchStart", "touchPoints": []map[string]any{{"x": x, "y": y}}},
			{"type": "touchEnd", "touchPoints": []map[string]any{}},
		} {
			if _, err := c.call("Input.dispatchTouchEvent", ev); err != nil {
				return err
			}
		}
	} else {
		logf("message box at %v, click at %.0f,%.0f", r, x, y)
		for _, typ := range []string{"mouseMoved", "mousePressed", "mouseReleased"} {
			if _, err := c.call("Input.dispatchMouseEvent", map[string]any{"type": typ, "x": x, "y": y, "button": "left", "buttons": 1, "clickCount": 1}); err != nil {
				return err
			}
		}
	}
	time.Sleep(300 * time.Millisecond)
	return nil
}

// typeText types s (lower-case letters, digits and spaces) as key events,
// keyDown with its text then keyUp, as a keyboard does.
func (c *cdp) typeText(s string) error {
	for _, r := range s {
		code, vk := "", 0
		switch {
		case r >= 'a' && r <= 'z':
			code, vk = "Key"+strings.ToUpper(string(r)), int(r-'a'+'A')
		case r >= '0' && r <= '9':
			code, vk = "Digit"+string(r), int(r)
		case r == ' ':
			code, vk = "Space", 32
		default:
			return fmt.Errorf("typeText: no key for %q", r)
		}
		k := string(r)
		for _, ev := range []map[string]any{
			{"type": "keyDown", "key": k, "code": code, "windowsVirtualKeyCode": vk, "nativeVirtualKeyCode": vk, "text": k, "unmodifiedText": k},
			{"type": "keyUp", "key": k, "code": code, "windowsVirtualKeyCode": vk, "nativeVirtualKeyCode": vk},
		} {
			if _, err := c.call("Input.dispatchKeyEvent", ev); err != nil {
				return err
			}
		}
	}
	return nil
}

// enter presses Enter through DevTools (keyDown with key Enter, code
// Enter, windowsVirtualKeyCode 13 and its "\r" text, then keyUp), with
// Shift held around it when shift is set.
func (c *cdp) enter(shift bool) error {
	mods := 0
	var evs []map[string]any
	if shift {
		mods = 8
		evs = append(evs, map[string]any{"type": "rawKeyDown", "key": "Shift", "code": "ShiftLeft", "windowsVirtualKeyCode": 16, "nativeVirtualKeyCode": 16, "modifiers": mods})
	}
	evs = append(evs,
		map[string]any{"type": "keyDown", "key": "Enter", "code": "Enter", "windowsVirtualKeyCode": 13, "nativeVirtualKeyCode": 13, "text": "\r", "unmodifiedText": "\r", "modifiers": mods},
		map[string]any{"type": "keyUp", "key": "Enter", "code": "Enter", "windowsVirtualKeyCode": 13, "nativeVirtualKeyCode": 13, "modifiers": mods})
	if shift {
		evs = append(evs, map[string]any{"type": "keyUp", "key": "Shift", "code": "ShiftLeft", "windowsVirtualKeyCode": 16, "nativeVirtualKeyCode": 16, "modifiers": 0})
	}
	for _, ev := range evs {
		if _, err := c.call("Input.dispatchKeyEvent", ev); err != nil {
			return err
		}
	}
	return nil
}

// userCount counts the user messages that read exactly text.
func userCount(s state, text string) int {
	n := 0
	for _, m := range s.App.Messages {
		if m.Role == "user" && m.Text == text {
			n++
		}
	}
	return n
}

// shiftEnterKeepsNewline types two lines split by Shift+Enter into the
// focused message box: the draft must hold both with a newline and
// nothing is sent. The draft is reset after.
func (c *cdp) shiftEnterKeepsNewline(where string) (string, error) {
	if err := c.act(`window.__kotoE2E.setDraft("")`); err != nil {
		return "", err
	}
	before, err := c.until("an empty draft", 10*time.Second, func(s state) bool { return s.App.Draft == "" })
	if err != nil {
		return "", err
	}
	msgs := len(before.App.Messages)
	if err := c.typeText("line one"); err != nil {
		return "", err
	}
	if err := c.enter(true); err != nil {
		return "", err
	}
	if err := c.typeText("line two"); err != nil {
		return "", err
	}
	want := "line one\nline two"
	if _, err := c.until("a two-line draft after Shift+Enter at "+where, 10*time.Second, func(s state) bool { return s.App.Draft == want }); err != nil {
		return "", err
	}
	time.Sleep(500 * time.Millisecond)
	st, err := c.state()
	if err != nil {
		return "", err
	}
	if len(st.App.Messages) != msgs || st.App.Draft != want {
		return "", fmt.Errorf("Shift+Enter at %s sent or changed the draft: %d -> %d msgs, draft %q", where, msgs, len(st.App.Messages), st.App.Draft)
	}
	if err := c.act(`window.__kotoE2E.setDraft("")`); err != nil {
		return "", err
	}
	if _, err := c.until("the draft reset", 10*time.Second, func(s state) bool { return s.App.Draft == "" }); err != nil {
		return "", err
	}
	// The reset reaches the message box only when a frame is built: a key
	// typed before that edits the old text and writes it back. Wait for
	// two animation frames so the next flow types into an empty box.
	if err := c.act(`new Promise(r => requestAnimationFrame(() => requestAnimationFrame(() => r("ok"))))`); err != nil {
		return "", err
	}
	return fmt.Sprintf("Shift+Enter at %s kept a newline: draft %q, nothing sent", where, want), nil
}

// enterSends types text into the focused message box and presses Enter:
// the user message must appear and the draft be empty.
func (c *cdp) enterSends(text, where string) error {
	st, err := c.state()
	if err != nil {
		return err
	}
	n := userCount(st, text)
	if err := c.typeText(text); err != nil {
		return err
	}
	if _, err := c.until(fmt.Sprintf("draft %q typed at %s", text, where), 10*time.Second, func(s state) bool { return s.App.Draft == text }); err != nil {
		return err
	}
	if err := c.enter(false); err != nil {
		return err
	}
	if _, err := c.until(fmt.Sprintf("user msg %q sent by Enter at %s, draft empty", text, where), 20*time.Second, func(s state) bool {
		return userCount(s, text) > n && s.App.Draft == ""
	}); err != nil {
		return err
	}
	logf("Enter at %s sent %q, draft empty", where, text)
	return nil
}

// card is one list row of the snapshot (shell.SnapCard).
type card struct {
	Ref     string `json:"ref"`
	Title   string `json:"title"`
	Bucket  string `json:"bucket"`
	Kind    string `json:"kind"`
	Chip    string `json:"chip"`
	Pending int    `json:"pending"`
	Meta    string `json:"meta"`
}

// card returns the list row of ref, or nil.
func (s state) card(ref string) *card {
	if s.App == nil {
		return nil
	}
	for i := range s.App.Cards {
		if s.App.Cards[i].Ref == ref {
			return &s.App.Cards[i]
		}
	}
	return nil
}

// inboxItem returns the inbox entry of kind whose id has the prefix, or nil.
func (s state) inboxItem(kind, prefix string) *inboxItem {
	if s.App == nil {
		return nil
	}
	for i := range s.App.InboxItems {
		if it := &s.App.InboxItems[i]; it.Kind == kind && strings.HasPrefix(it.ID, prefix) {
			return it
		}
	}
	return nil
}

// inboxFlow answers a real decision in the inbox view. "ANSWER" makes the
// daemon half's guest ask for a tool approval and wait; the item reaches the
// view through WatchInbox, a click (mobile: a tap) on the card's button where
// the last frame drew it goes back through Approve, and the guest says in its
// reply which answer it got. The unsent draft must survive, and leaving must
// return to from, the layout the inbox was opened from.
func inboxFlow(c *cdp, from, view, button string, w, h float64, touch bool) (string, error) {
	const draft = "unsent while deciding"
	st, err := c.until("layout "+from+", idle", 20*time.Second, func(s state) bool { return s.App != nil && s.App.Layout == from && !s.App.Running })
	if err != nil {
		return "", err
	}
	if err := c.act(`window.__kotoE2E.send("ANSWER in the inbox, please")`); err != nil {
		return "", err
	}
	st, err = c.until("the approval in the inbox", 30*time.Second, func(s state) bool { return s.inboxItem("approval", "e2e-answer-") != nil })
	if err != nil {
		return "", err
	}
	id := st.inboxItem("approval", "e2e-answer-").ID
	if err := c.act(fmt.Sprintf("window.__kotoE2E.setDraft(%q)", draft)); err != nil {
		return "", err
	}
	if err := c.act(`window.__kotoE2E.inbox()`); err != nil {
		return "", err
	}
	if touch { // the phone has rows: a tap opens the card
		if err := c.unfoldInbox(); err != nil {
			return "", err
		}
	}
	st, err = c.until("the inbox view with its "+button+" button", 15*time.Second, func(s state) bool {
		it := s.inboxItem("approval", id)
		return s.App.Layout == view && s.App.Inbox[2] > 0 && s.App.Inbox[3] > 0 && it != nil && it.Buttons[button][2] > 0 && it.Buttons[button][3] > 0
	})
	if err != nil {
		return "", err
	}
	box, b := st.App.Inbox, st.inboxItem("approval", id).Buttons[button]
	if box[0] < 0 || box[1] < 0 || box[0]+box[2] > w || box[1]+box[3] > h {
		return "", fmt.Errorf("inbox view %v outside %vx%v", box, w, h)
	}
	if b[0] < box[0] || b[1] < box[1] || b[0]+b[2] > box[0]+box[2] || b[1]+b[3] > box[1]+box[3] {
		return "", fmt.Errorf("%s button %v outside the inbox view %v", button, b, box)
	}
	if st.App.Composer != ([4]float64{}) {
		return "", fmt.Errorf("the message box still shows at %v", st.App.Composer)
	}
	if _, err := c.shot(view+".png", 1500*time.Millisecond); err != nil {
		return "", err
	}
	if err := c.press(b[0]+b[2]/2, b[1]+b[3]/2, touch); err != nil {
		return "", err
	}
	if _, err = c.until("the answered approval to leave the view", 20*time.Second, func(s state) bool {
		return s.App.Layout == view && s.inboxItem("approval", id) == nil
	}); err != nil {
		return "", err
	}
	if err := c.act(`window.__kotoE2E.back()`); err != nil {
		return "", err
	}
	want := fmt.Sprintf("operator answered %s allow=%v", id, button == "allow")
	st, err = c.until("the chat with "+want, 30*time.Second, func(s state) bool {
		for _, m := range s.App.Messages {
			if m.Role == "assistant" && strings.Contains(m.Text, want) {
				return s.App.Layout == from && !s.App.Running
			}
		}
		return false
	})
	if err != nil {
		return "", err
	}
	if st.App.Draft != draft {
		return "", fmt.Errorf("draft %q after the inbox, want %q", st.App.Draft, draft)
	}
	if err := c.act(`window.__kotoE2E.setDraft("")`); err != nil {
		return "", err
	}
	return fmt.Sprintf("%s view %v, %s at %v -> guest: %q; back to %s, draft kept", view, box, button, b, want, from), nil
}

// press clicks (or, with touch, taps) at x, y.
func (c *cdp) press(x, y float64, touch bool) error {
	if touch {
		for _, ev := range []map[string]any{
			{"type": "touchStart", "touchPoints": []map[string]any{{"x": x, "y": y}}},
			{"type": "touchEnd", "touchPoints": []map[string]any{}},
		} {
			if _, err := c.call("Input.dispatchTouchEvent", ev); err != nil {
				return err
			}
		}
		return nil
	}
	for _, typ := range []string{"mouseMoved", "mousePressed", "mouseReleased"} {
		if _, err := c.call("Input.dispatchMouseEvent", map[string]any{"type": typ, "x": x, "y": y, "button": "left", "buttons": 1, "clickCount": 1}); err != nil {
			return err
		}
	}
	return nil
}

// inboxItem is one inbox entry with its buttons' places while the view shows.
type inboxItem struct {
	Kind    string                `json:"kind"`
	Group   string                `json:"group"`
	Session string                `json:"session"`
	Title   string                `json:"title"`
	Status  string                `json:"status"`
	ID      string                `json:"id"`
	Buttons map[string][4]float64 `json:"buttons"`
}
