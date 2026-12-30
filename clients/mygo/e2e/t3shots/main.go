// Command t3shots renders the web client over the in-memory mock (?mock=1)
// in a real headless Chromium and saves DevTools screenshots of the T3
// layout: desktop 1440x900 and mobile 390x844, both at deviceScaleFactor 2,
// list, thread, composer and right panel (mobile: context sheet). It serves
// a -tags e2e build (window.__kotoE2E) itself. Screenshots are taken after
// fixed delays via Page.captureScreenshot: the wasm render loop never goes
// idle, so there is no "wait for idle".
//
//	t3shots -cdp http://127.0.0.1:9333 -dist dist/e2e -out shots
package main

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"flag"
	"fmt"
	"image/png"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"golang.org/x/net/websocket"
)

type cdp struct {
	scale int // of the device's pixels, in the pictures
	ws    *websocket.Conn
	mu    sync.Mutex
	id    int
	wait  map[int]chan reply
}

type reply struct {
	res json.RawMessage
	err string
}

func (c *cdp) read() {
	for {
		var m struct {
			ID     int             `json:"id"`
			Result json.RawMessage `json:"result"`
			Error  *struct {
				Message string `json:"message"`
			} `json:"error"`
		}
		if err := websocket.JSON.Receive(c.ws, &m); err != nil {
			c.mu.Lock()
			for _, ch := range c.wait {
				ch <- reply{err: err.Error()}
			}
			c.wait = map[int]chan reply{}
			c.mu.Unlock()
			return
		}
		if m.ID == 0 {
			continue
		}
		c.mu.Lock()
		ch := c.wait[m.ID]
		delete(c.wait, m.ID)
		c.mu.Unlock()
		if ch == nil {
			continue
		}
		r := reply{res: m.Result}
		if m.Error != nil {
			r.err = m.Error.Message
		}
		ch <- r
	}
}

func (c *cdp) call(method string, params any) (json.RawMessage, error) {
	c.mu.Lock()
	c.id++
	id := c.id
	ch := make(chan reply, 1)
	c.wait[id] = ch
	c.mu.Unlock()
	if err := websocket.JSON.Send(c.ws, map[string]any{"id": id, "method": method, "params": params}); err != nil {
		return nil, err
	}
	select {
	case r := <-ch:
		if r.err != "" {
			return nil, fmt.Errorf("%s: %s", method, r.err)
		}
		return r.res, nil
	case <-time.After(4 * time.Minute): // a 2x capture takes minutes on a busy host
		return nil, fmt.Errorf("%s: timeout", method)
	}
}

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
			Text string `json:"text"`
		} `json:"exceptionDetails"`
	}
	if err := json.Unmarshal(r, &v); err != nil {
		return nil, err
	}
	if v.Exc != nil {
		return nil, fmt.Errorf("js: %s", v.Exc.Text)
	}
	return v.Result.Value, nil
}

func (c *cdp) act(expr string) {
	v, err := c.eval("window.__kotoE2E." + expr)
	if err != nil || v != "ok" {
		fail("%s -> %v %v", expr, v, err)
	}
}

type snap struct {
	Screen string `json:"screen"`
	App    *struct {
		Layout string                `json:"layout"`
		Loaded bool                  `json:"loaded"`
		Rects  map[string][4]float64 `json:"rects"`
		New    *struct{}             `json:"new"`
		Delete *struct{}             `json:"delete"`
		Conf   *struct {
			Loading bool              `json:"loading"`
			Set     map[string]string `json:"set"`
		} `json:"conf"`
		Inbox      [4]float64            `json:"inbox"`
		InboxOnly  string                `json:"inbox_only"`
		InboxSev   string                `json:"inbox_sev"`
		InboxItems []snapItem            `json:"inbox_items"`
		InboxChips map[string][4]float64 `json:"inbox_chips"`
		UsageLine  []struct {
			Text string     `json:"text"`
			Box  [4]float64 `json:"box"`
			Need float64    `json:"need"`
		} `json:"usage_line"`
		Running bool   `json:"running"`
		Draft   string `json:"draft"`
		Voice   *struct {
			Recording bool     `json:"recording"`
			Locked    bool     `json:"locked"`
			Seconds   float64  `json:"seconds"`
			Hint      string   `json:"hint"`
			Notes     []string `json:"notes"`
		} `json:"voice"`
		Messages []struct {
			Role   string    `json:"role"`
			Text   string    `json:"text"`
			Images []picture `json:"images"`
		} `json:"messages"`
	} `json:"app"`
}

// snapItem is one inbox entry with its controls' places.
type snapItem struct {
	ID      string                `json:"id"`
	Status  string                `json:"status"`
	Buttons map[string][4]float64 `json:"buttons"`
}

func (c *cdp) state() snap {
	v, _ := c.eval(`typeof window.__kotoState === "function" ? window.__kotoState() : "{}"`)
	s, _ := v.(string)
	var st snap
	_ = json.Unmarshal([]byte(s), &st)
	return st
}

func (c *cdp) until(what string, ok func(snap) bool) snap {
	for dl := time.Now().Add(4 * time.Minute); time.Now().Before(dl); time.Sleep(250 * time.Millisecond) {
		if st := c.state(); ok(st) {
			return st
		}
	}
	fail("timed out waiting for %s", what)
	return snap{}
}

var outDir = flag.String("out", "shots", "screenshot directory")

// capture asks for the picture up to three times: on a busy box a frame can
// miss the call's time limit while the page is fine. Only the picture is asked
// for again, never an action or a check.
func (c *cdp) capture() (r json.RawMessage, err error) {
	for i := 1; i <= 3; i++ {
		if r, err = c.call("Page.captureScreenshot", map[string]any{"format": "png"}); err == nil {
			return r, nil
		}
		fmt.Printf("screenshot try %d of 3: %v\n", i, err)
	}
	return nil, err
}

// shot waits a fixed delay, captures the viewport and checks the png size.
func (c *cdp) shot(name string, w, h int) {
	time.Sleep(1500 * time.Millisecond)
	r, err := c.capture()
	if err != nil {
		fail("%s: %v", name, err)
	}
	var v struct{ Data string }
	_ = json.Unmarshal(r, &v)
	b, err := base64.StdEncoding.DecodeString(v.Data)
	if err != nil {
		fail("%s: %v", name, err)
	}
	img, err := png.Decode(bytes.NewReader(b))
	if err != nil {
		fail("%s: %v", name, err)
	}
	bd := img.Bounds()
	if bd.Dx() != c.scale*w || bd.Dy() != c.scale*h {
		fail("%s: %dx%d px, want %dx%d (dsf %d)", name, bd.Dx(), bd.Dy(), c.scale*w, c.scale*h, c.scale)
	}
	if err := os.WriteFile(filepath.Join(*outDir, name), b, 0o644); err != nil {
		fail("%s: %v", name, err)
	}
	fmt.Printf("shot %s %dx%d %d bytes layout=%s\n", name, bd.Dx(), bd.Dy(), len(b), c.state().App.Layout)
}

func fail(f string, a ...any) {
	fmt.Printf("FAIL: "+f+"\n", a...)
	os.Exit(1)
}

func page(base, url string, w, h int, mobile bool) *cdp {
	req, _ := http.NewRequest(http.MethodPut, base+"/json/new?about:blank", nil)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		fail("json/new: %v", err)
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	var t struct{ WebSocketDebuggerURL string }
	if err := json.Unmarshal(b, &t); err != nil {
		fail("json/new: %v %s", err, b)
	}
	ws, err := websocket.Dial(t.WebSocketDebuggerURL, "", "http://127.0.0.1")
	if err != nil {
		fail("dial: %v", err)
	}
	ws.MaxPayloadBytes = 64 << 20
	c := &cdp{ws: ws, wait: map[int]chan reply{}, scale: 2}
	go c.read()
	if _, err := c.call("Emulation.setDeviceMetricsOverride", map[string]any{"width": w, "height": h, "deviceScaleFactor": 2, "mobile": mobile}); err != nil {
		fail("metrics: %v", err)
	}
	if _, err := c.call("Emulation.setTouchEmulationEnabled", map[string]any{"enabled": mobile, "maxTouchPoints": 5}); err != nil {
		fail("touch: %v", err)
	}
	if _, err := c.call("Page.navigate", map[string]any{"url": url}); err != nil {
		fail("navigate: %v", err)
	}
	c.until("app loaded", func(s snap) bool { return s.Screen == "app" && s.App != nil && s.App.Loaded })
	c.act(`openAll()`) // the scenes look at the rows; a fresh browser has them folded
	return c
}

func main() {
	base := flag.String("cdp", "http://127.0.0.1:9333", "DevTools HTTP base")
	dist := flag.String("dist", "dist/e2e", "-tags e2e web build to serve")
	only := flag.Bool("layout", false, "only the layout scenes (?list=long)")
	images := flag.Bool("images", false, "only the chat image scenes (?images=1)")
	voice := flag.Bool("voice", false, "only voice messages (?voice=N); wants Chromium with --use-fake-device-for-media-stream")
	inbox := flag.String("inbox", "", "only the inbox scenes (?inbox=mixed): \"all\", or \"plain\" for a build without rows and filters")
	long := flag.Bool("long", false, "only the long conversations (?long=N), with the time of a frame")
	chat := flag.Bool("chat", false, "only what the phone's chat has around its messages (phonechat.go)")
	flag.Parse()
	if err := os.MkdirAll(*outDir, 0o755); err != nil {
		fail("%v", err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		fail("%v", err)
	}
	go http.Serve(ln, http.FileServer(http.Dir(*dist)))
	url := "http://" + ln.Addr().String() + "/?mock=1"
	fmt.Println("serving", *dist, "at", url)

	if *voice {
		voiceScenes(*base, url)
		fmt.Println("T3SHOTS PASS")
		return
	}
	if *inbox != "" {
		inboxScenes(*base, url+"&inbox=mixed", *inbox == "plain")
		fmt.Println("T3SHOTS PASS")
		return
	}
	if *chat {
		phoneChatScenes(*base, url)
		fmt.Println("T3SHOTS PASS")
		return
	}
	if *long {
		longScenes(*base, url)
		fmt.Println("T3SHOTS PASS")
		return
	}
	if *images {
		pictureScenes(*base, url+"&images=1")
		fmt.Println("T3SHOTS PASS")
		return
	}
	if *only {
		layoutScenes(*base, url+"&list=long")
		sessionScenes(*base, url+"&list=long")
		fmt.Println("T3SHOTS PASS")
		return
	}

	d := page(*base, url, 1440, 900, false)
	d.until("desktop layout", func(s snap) bool { return strings.HasPrefix(s.App.Layout, "desktop") })
	d.shot("desktop-list.png", 1440, 900)
	d.act(`select("main","default")`)
	d.shot("desktop-thread.png", 1440, 900)
	d.act(`select("researcher","btc-signal")`)
	d.act(`setDraft("check the 4h funding rate against the signal before the next iteration")`)
	d.shot("desktop-composer.png", 1440, 900)
	d.act(`togglePanel()`)
	d.shot("desktop-panel.png", 1440, 900)

	m := page(*base, url, 390, 844, true)
	m.until("mobile list", func(s snap) bool { return s.App.Layout == "mobile-tree" })
	m.shot("mobile-list.png", 390, 844)
	m.act(`tab("stats")`)
	m.shot("mobile-stats.png", 390, 844)
	m.act(`tab("chats")`)
	m.act(`select("main","default")`)
	m.until("mobile chat", func(s snap) bool { return s.App.Layout == "mobile-chat" })
	m.shot("mobile-thread.png", 390, 844)
	m.act(`select("researcher","btc-signal")`)
	m.act(`setDraft("check the 4h funding rate first")`)
	m.shot("mobile-composer.png", 390, 844)
	m.act(`openSheet()`)
	m.shot("mobile-panel.png", 390, 844)

	// The same with limits past the warning mark (?usage=high): the line
	// under the composer, then the panel.
	for _, v := range []struct {
		name   string
		w, h   int
		mobile bool
		open   string
	}{{"desktop", 1440, 900, false, `togglePanel()`}, {"mobile", 390, 844, true, `openSheet()`}} {
		p := page(*base, url+"&usage=high", v.w, v.h, v.mobile)
		p.act(`select("researcher","btc-signal")`)
		p.shot(v.name+"-high.png", v.w, v.h)
		p.act(v.open)
		p.shot(v.name+"-high-panel.png", v.w, v.h)
		_, _ = p.call("Page.close", nil) // each open page renders on
	}

	// The usage line in the browser's real font, from wide to very narrow:
	// every text whole, on one line, inside the window, the worst metric
	// always there.
	for _, w := range []int{1440, 390, 320, 240} {
		p := page(*base, url+"&usage=high", w, 844, w < 1000)
		p.act(`select("researcher","btc-signal")`)
		time.Sleep(800 * time.Millisecond)
		// A box is where the text was the frame before: a new text has none
		// yet. Reading the state goes through the UI, which then draws again.
		line := p.until(fmt.Sprintf("the usage line at %d", w), func(s snap) bool {
			if s.App == nil {
				return false
			}
			for _, u := range s.App.UsageLine {
				if u.Box[2] <= 0 {
					return false
				}
			}
			return len(s.App.UsageLine) > 0
		}).App.UsageLine
		worst := false
		for _, s := range line {
			worst = worst || s.Text == "memory 96%"
			if s.Need <= 0 || s.Box[2] < s.Need-0.5 || s.Box[0] < 0 || s.Box[0]+s.Box[2] > float64(w) || s.Box[1] != line[0].Box[1] {
				fail("usage line at %d: %q cut or off the line: box %v, needs %v", w, s.Text, s.Box, s.Need)
			}
		}
		if !worst || len(line) > 3 {
			fail("usage line at %d: %+v, want memory 96%% and at most 3 texts", w, line)
		}
		fmt.Printf("usage line ok at %d: %+v\n", w, line)
		_, _ = p.call("Page.close", nil)
	}

	// Browser pinch-zoom and pan at 390x844: the page zoomed 2x by the
	// browser (as a pinch the page does not stop would) and panned; the
	// app must stay inside the visual viewport, the page never scrolled
	// off it.
	m.act(`tab("chats")`)
	if _, err := m.call("Emulation.setPageScaleFactor", map[string]any{"pageScaleFactor": 2}); err != nil {
		fail("pageScale: %v", err)
	}
	time.Sleep(500 * time.Millisecond)
	_, _ = m.eval(`window.scrollTo(120, 300), window.visualViewport && window.visualViewport.scale`)
	m.shot("mobile-pinch.png", 390, 844)
	fit, err := m.eval(`(() => { const v = window.visualViewport, r = document.getElementById("mygo").getBoundingClientRect();
		const ok = Math.abs(r.left - v.offsetLeft) < 2 && Math.abs(r.top - v.offsetTop) < 2 &&
			Math.abs(r.width - v.width) < 2 && Math.abs(r.height - v.height) < 2 &&
			document.documentElement.scrollWidth <= window.innerWidth + 1;
		return (ok ? "ok" : "FAIL") + " vv=" + [v.offsetLeft, v.offsetTop, v.width, v.height, v.scale].map(Math.round) +
			" app=" + [r.left, r.top, r.width, r.height].map(Math.round) + " scrollW=" + document.documentElement.scrollWidth })()`)
	pinchBad := err != nil || !strings.HasPrefix(fmt.Sprint(fit), "ok")
	fmt.Printf("pinch fit: %v %v\n", fit, err)
	_, _ = m.call("Emulation.setPageScaleFactor", map[string]any{"pageScaleFactor": 1})

	// The inbox view with long notices (mock.LongInbox), both sizes:
	// shot first, then check it fills its place: the center column next to
	// the 300 wide sidebar under the 48 high top bar, the phone's screen.
	bad := false
	for _, v := range []struct {
		name   string
		w, h   int
		mobile bool
		layout string
		box    [4]float64
	}{{"desktop-inbox.png", 1440, 900, false, "desktop-inbox", [4]float64{300, 48, 1140, 852}},
		{"mobile-inbox.png", 390, 844, true, "mobile-inbox", [4]float64{0, 0, 390, 844}}} {
		p := page(*base, url+"&inbox=long", v.w, v.h, v.mobile)
		p.act(`inbox()`)
		// The render loop idles: a pointer move draws the frames that lay
		// the view out (its bounds are the last frame's).
		for i := 0; i < 3; i++ {
			_, _ = p.call("Input.dispatchMouseEvent", map[string]any{"type": "mouseMoved", "x": 2 + i, "y": 2})
			time.Sleep(200 * time.Millisecond)
		}
		p.shot(v.name, v.w, v.h)
		b := p.state().App.Inbox
		if b[2] <= 0 || b[3] <= 0 {
			fmt.Printf("INBOX FIT FAIL %s: no view rect %v (not open or not laid out)\n", v.name, b)
			bad = true
		} else if l := p.state().App.Layout; b != v.box || l != v.layout {
			fmt.Printf("INBOX FIT FAIL %s: layout %s view %v, want %s %v\n", v.name, l, b, v.layout, v.box)
			bad = true
		} else {
			fmt.Printf("inbox fit ok %s: view %v in %dx%d\n", v.name, b, v.w, v.h)
		}
		// The same filtered to one group, by its chip.
		if v.mobile {
			p.chip("more", true)
		}
		if r := p.state().App.InboxChips["group/builder"]; r[2] > 0 {
			for _, typ := range []string{"mouseMoved", "mousePressed", "mouseReleased"} {
				_, _ = p.call("Input.dispatchMouseEvent", map[string]any{"type": typ, "x": r[0] + r[2]/2, "y": r[1] + r[3]/2, "button": "left", "buttons": 1, "clickCount": 1})
			}
		}
		p.until("the inbox of builder", func(s snap) bool { return s.App.InboxOnly == "builder" })
		p.shot(strings.TrimSuffix(v.name, ".png")+"-group.png", v.w, v.h)
	}
	if pinchBad {
		fail("app outside the visual viewport after pinch-zoom + pan")
	}
	if bad {
		fail("inbox view not in its place")
	}

	// The layout scenes over mock.Options.Layout (17 sessions, every row
	// status, long titles): list, thread and panel on both sizes.
	layoutScenes(*base, url+"&list=long")
	inboxScenes(*base, url+"&inbox=mixed", false)
	pictureScenes(*base, url+"&images=1")
	fmt.Println("T3SHOTS PASS")
}
