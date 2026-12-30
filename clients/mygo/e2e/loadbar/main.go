//go:build !js

// Command loadbar checks the web client's loading overlay (web/index.html)
// in a headless Chromium over the DevTools protocol, against a served build
// (koto-web or any static server of dist/web):
//
//   - ok:  throttled download in a fresh browser context, 360x740 mobile
//     viewport; the bar's percentage climbs to 100, the last download text
//     reads "<raw MB> / <raw MB> MB", a "starting" phase follows, and the
//     overlay is removed only once the Go app's window shows its canvas.
//   - 404: the wasm request is rewritten to a missing name on the same
//     server (a real 404); the overlay shows the error state, the HTTP
//     status and a visible retry button, never a stuck bar.
//   - again: a second load with the wasm in a cache, with and without the
//     service worker, shows no download; with the wasm gone from the caches
//     (as after a new deploy) a controlled page shows the bar.
//
// Prints "CHECK <name>: PASS|FAIL", then LOADBAR PASS when both passed.
package main

import (
	"encoding/base64"
	"encoding/json"
	"flag"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/net/websocket"
)

var (
	cdpURL = flag.String("cdp", "http://127.0.0.1:9222", "DevTools HTTP endpoint")
	pageU  = flag.String("url", "", "served web client URL")
	out    = flag.String("out", "", "screenshot dir (optional)")
)

type conn struct {
	ws    *websocket.Conn
	mu    sync.Mutex
	id    int
	wait  map[int]chan msg
	event func(method string, params json.RawMessage)
}

type msg struct {
	ID     int             `json:"id"`
	Result json.RawMessage `json:"result"`
	Error  *struct {
		Message string `json:"message"`
	} `json:"error"`
	Method string          `json:"method"`
	Params json.RawMessage `json:"params"`
}

func dial(u string) (*conn, error) {
	ws, err := websocket.Dial(u, "", "http://127.0.0.1")
	if err != nil {
		return nil, err
	}
	ws.MaxPayloadBytes = 64 << 20
	c := &conn{ws: ws, wait: map[int]chan msg{}}
	go func() {
		for {
			var m msg
			if err := websocket.JSON.Receive(ws, &m); err != nil {
				return
			}
			c.mu.Lock()
			ch, ok := c.wait[m.ID]
			ev := c.event
			if ok && m.Method == "" {
				delete(c.wait, m.ID)
			}
			c.mu.Unlock()
			if m.Method != "" {
				if ev != nil {
					go ev(m.Method, m.Params)
				}
			} else if ok {
				ch <- m
			}
		}
	}()
	return c, nil
}

func (c *conn) call(method string, params any) (json.RawMessage, error) {
	c.mu.Lock()
	c.id++
	id := c.id
	ch := make(chan msg, 1)
	c.wait[id] = ch
	c.mu.Unlock()
	if params == nil {
		params = map[string]any{}
	}
	if err := websocket.JSON.Send(c.ws, map[string]any{"id": id, "method": method, "params": params}); err != nil {
		return nil, err
	}
	select {
	case m := <-ch:
		if m.Error != nil {
			return nil, fmt.Errorf("%s: %s", method, m.Error.Message)
		}
		return m.Result, nil
	case <-time.After(60 * time.Second):
		return nil, fmt.Errorf("%s: timeout", method)
	}
}

func (c *conn) eval(expr string, v any) error {
	r, err := c.call("Runtime.evaluate", map[string]any{"expression": expr, "returnByValue": true, "awaitPromise": true})
	if err != nil {
		return err
	}
	var res struct {
		Result struct {
			Value json.RawMessage `json:"value"`
		} `json:"result"`
		Exc *struct {
			Text string `json:"text"`
		} `json:"exceptionDetails"`
	}
	if err := json.Unmarshal(r, &res); err != nil {
		return err
	}
	if res.Exc != nil {
		return fmt.Errorf("js: %s", res.Exc.Text)
	}
	return json.Unmarshal(res.Result.Value, v)
}

// recorder logs every change of the overlay into window.__kl, installed
// before the page's own scripts run.
const recorder = `(() => {
  const log = window.__kl = [];
  let last = "";
  const snap = () => {
    const el = document.getElementById("kload");
    const w = document.querySelector("#mygo > .mygo-window");
    const app = !!(w && w.style.display !== "none" && w.querySelector("canvas"));
    const s = el ? { state: el.dataset.state, pct: el.dataset.pct || "0", msg: (document.getElementById("kload-msg") || {}).textContent || "" }
                 : { state: "removed", pct: "", msg: "" };
    s.app = app;
    const k = JSON.stringify(s);
    if (k !== last) { last = k; s.t = Math.round(performance.now()); log.push(s); }
  };
  new MutationObserver(snap).observe(document, { subtree: true, childList: true, attributes: true, characterData: true });
})();`

type rec struct {
	State string `json:"state"`
	Pct   string `json:"pct"`
	Msg   string `json:"msg"`
	App   bool   `json:"app"`
	T     int    `json:"t"`
}

// page opens a page in a fresh browser context (no service worker, no
// cache shared with another check).
func page(base string) (*conn, func(), error) {
	resp, err := http.Get(base + "/json/version")
	if err != nil {
		return nil, nil, err
	}
	var v struct{ WebSocketDebuggerURL string }
	err = json.NewDecoder(resp.Body).Decode(&v)
	resp.Body.Close()
	if err != nil {
		return nil, nil, err
	}
	b, err := dial(v.WebSocketDebuggerURL)
	if err != nil {
		return nil, nil, err
	}
	r, err := b.call("Target.createBrowserContext", map[string]any{"disposeOnDetach": true})
	if err != nil {
		return nil, nil, err
	}
	var ctx struct{ BrowserContextID string }
	json.Unmarshal(r, &ctx)
	r, err = b.call("Target.createTarget", map[string]any{"url": "about:blank", "browserContextId": ctx.BrowserContextID})
	if err != nil {
		return nil, nil, err
	}
	var t struct{ TargetID string }
	json.Unmarshal(r, &t)
	host := strings.TrimPrefix(strings.TrimPrefix(base, "http://"), "https://")
	p, err := dial("ws://" + host + "/devtools/page/" + t.TargetID)
	if err != nil {
		return nil, nil, err
	}
	done := func() {
		p.ws.Close()
		b.call("Target.disposeBrowserContext", map[string]any{"browserContextId": ctx.BrowserContextID})
		b.ws.Close()
	}
	for _, m := range []string{"Page.enable", "Runtime.enable", "Network.enable"} {
		if _, err := p.call(m, nil); err != nil {
			done()
			return nil, nil, err
		}
	}
	if _, err := p.call("Page.addScriptToEvaluateOnNewDocument", map[string]any{"source": recorder}); err != nil {
		done()
		return nil, nil, err
	}
	if _, err := p.call("Emulation.setDeviceMetricsOverride", map[string]any{"width": 360, "height": 740, "deviceScaleFactor": 2, "mobile": true}); err != nil {
		done()
		return nil, nil, err
	}
	return p, done, nil
}

func (c *conn) log() ([]rec, error) {
	var l []rec
	err := c.eval(`window.__kl || []`, &l)
	return l, err
}

func (c *conn) until(d time.Duration, ok func([]rec) bool) ([]rec, error) {
	end := time.Now().Add(d)
	for {
		l, err := c.log()
		if err == nil && ok(l) {
			return l, nil
		}
		if time.Now().After(end) {
			return l, fmt.Errorf("timeout after %s (last err %v)", d, err)
		}
		time.Sleep(100 * time.Millisecond)
	}
}

func (c *conn) shot(name string) {
	if *out == "" {
		return
	}
	r, err := c.call("Page.captureScreenshot", map[string]any{"format": "png"})
	if err != nil {
		fmt.Printf("  shot %s: %v\n", name, err)
		return
	}
	var s struct{ Data string }
	json.Unmarshal(r, &s)
	b, _ := base64.StdEncoding.DecodeString(s.Data)
	p := filepath.Join(*out, name)
	if err := os.WriteFile(p, b, 0o644); err == nil {
		fmt.Printf("  shot %s (%d bytes)\n", p, len(b))
	}
}

func dump(l []rec) {
	for _, r := range l {
		fmt.Printf("  t=%6dms state=%-8s pct=%-3s app=%-5v msg=%q\n", r.T, r.State, r.Pct, r.App, r.Msg)
	}
}

var dl = regexp.MustCompile(`^([0-9.]+) / ([0-9.]+) MB`)

func checkOK(base string) error {
	p, done, err := page(base)
	if err != nil {
		return err
	}
	defer done()
	// ~2 MB/s on the wire: the gzip'd download takes a few seconds, so the
	// bar is observed mid-way, not just at 0 and 100.
	if _, err := p.call("Network.emulateNetworkConditions", map[string]any{"offline": false, "latency": 20, "downloadThroughput": 2 << 20, "uploadThroughput": 1 << 20}); err != nil {
		return err
	}
	// dark here, light (the headless default) in the 404 check
	if _, err := p.call("Emulation.setEmulatedMedia", map[string]any{"features": []map[string]string{{"name": "prefers-color-scheme", "value": "dark"}}}); err != nil {
		return err
	}
	if _, err := p.call("Page.navigate", map[string]any{"url": *pageU}); err != nil {
		return err
	}
	var bg string
	for i := 0; i < 50 && bg == ""; i++ {
		p.eval(`(() => { const e = document.getElementById("kload"); return e ? getComputedStyle(e).backgroundColor : ""; })()`, &bg)
		time.Sleep(20 * time.Millisecond)
	}
	if bg != "rgb(30, 30, 46)" {
		return fmt.Errorf("dark scheme: overlay background %q, want rgb(30, 30, 46)", bg)
	}
	fmt.Printf("  dark scheme overlay background %s\n", bg)
	mid := false
	l, err := p.until(120*time.Second, func(l []rec) bool {
		if !mid {
			for _, r := range l {
				if n, _ := strconv.Atoi(r.Pct); r.State == "loading" && n >= 30 && n < 100 {
					mid = true
					p.shot("loadbar-progress.png")
					break
				}
			}
		}
		return len(l) > 0 && l[len(l)-1].State == "removed"
	})
	if err != nil {
		dump(l)
		return err
	}
	dump(l)
	time.Sleep(time.Second)
	p.shot("loadbar-app.png")
	var (
		lastDL     string
		mids       int
		sawStart   bool
		hundred    bool
		startAfter = true
	)
	for _, r := range l {
		switch r.State {
		case "loading":
			if sawStart {
				startAfter = false
			}
			if r.Pct != "0" && r.Pct != "100" {
				mids++
			}
			if dl.MatchString(r.Msg) {
				lastDL = r.Msg
			}
		case "starting":
			sawStart = true
			if r.Pct == "100" {
				hundred = true
			}
		case "error":
			return fmt.Errorf("error state: %s", r.Msg)
		}
	}
	last := l[len(l)-1]
	prev := l[len(l)-2]
	switch {
	case !hundred:
		return fmt.Errorf("bar never reached 100%% in the starting phase")
	case !sawStart || !startAfter:
		return fmt.Errorf("no clean starting phase after the download")
	case mids < 3:
		return fmt.Errorf("only %d intermediate progress steps", mids)
	case lastDL == "":
		return fmt.Errorf("no download text")
	case !prev.App && !last.App:
		return fmt.Errorf("overlay removed before the app's canvas showed")
	}
	tApp := -1
	for _, r := range l {
		if r.App {
			tApp = r.T
			break
		}
	}
	if lag := last.T - tApp; tApp < 0 || lag > 1000 {
		return fmt.Errorf("overlay removed %dms after the app's canvas showed", lag)
	}
	fmt.Printf("  overlay removed %dms after the app's canvas showed\n", last.T-tApp)
	m := dl.FindStringSubmatch(lastDL)
	if m[1] != m[2] {
		return fmt.Errorf("download ended at %s of %s MB: baked size != streamed bytes", m[1], m[2])
	}
	var gone bool
	if err := p.eval(`!document.getElementById("kload") && !!document.querySelector("#mygo > .mygo-window canvas")`, &gone); err != nil || !gone {
		return fmt.Errorf("final DOM: overlay still there or no app canvas (%v)", err)
	}
	fmt.Printf("  %d intermediate steps, last download %q, removed with app canvas shown\n", mids, lastDL)
	return nil
}

func check404(base string) error {
	p, done, err := page(base)
	if err != nil {
		return err
	}
	defer done()
	var paused int
	p.mu.Lock()
	p.event = func(method string, params json.RawMessage) {
		if method != "Fetch.requestPaused" {
			return
		}
		var e struct {
			RequestID string
			Request   struct{ URL string }
		}
		json.Unmarshal(params, &e)
		u := regexp.MustCompile(`app\.[0-9a-f]+\.wasm`).ReplaceAllString(e.Request.URL, "app.0000000000000000.wasm")
		p.mu.Lock()
		paused++
		p.mu.Unlock()
		fmt.Printf("  rewrite %s -> %s\n", e.Request.URL, u)
		p.call("Fetch.continueRequest", map[string]any{"requestId": e.RequestID, "url": u})
	}
	p.mu.Unlock()
	if _, err := p.call("Fetch.enable", map[string]any{"patterns": []map[string]any{{"urlPattern": "*.wasm", "requestStage": "Request"}}}); err != nil {
		return err
	}
	if _, err := p.call("Page.navigate", map[string]any{"url": *pageU}); err != nil {
		return err
	}
	l, err := p.until(60*time.Second, func(l []rec) bool { return len(l) > 0 && l[len(l)-1].State == "error" })
	dump(l)
	if err != nil {
		return err
	}
	time.Sleep(500 * time.Millisecond)
	p.shot("loadbar-404.png")
	last := l[len(l)-1]
	var bg string
	if err := p.eval(`getComputedStyle(document.getElementById("kload")).backgroundColor`, &bg); err != nil || bg != "rgb(239, 241, 245)" {
		return fmt.Errorf("light scheme: overlay background %q (%v)", bg, err)
	}
	if !strings.Contains(last.Msg, "404") {
		return fmt.Errorf("error text %q has no 404", last.Msg)
	}
	var vis bool
	if err := p.eval(`(() => { const b = document.getElementById("kload-retry"); const r = b.getBoundingClientRect();
	  return getComputedStyle(b).display !== "none" && r.width > 0 && r.right <= innerWidth; })()`, &vis); err != nil || !vis {
		return fmt.Errorf("retry button not visible within the viewport (%v)", err)
	}
	var fits bool
	if err := p.eval(`document.querySelector("#kload .box").getBoundingClientRect().right <= innerWidth && document.documentElement.scrollWidth <= innerWidth`, &fits); err != nil || !fits {
		return fmt.Errorf("overlay overflows 360px (%v)", err)
	}
	if paused == 0 {
		return fmt.Errorf("wasm request never intercepted")
	}
	fmt.Printf("  error state %q, retry visible, fits 360px\n", last.Msg)
	return nil
}

// checkAgain loads the page a second time in the same browser. With the wasm
// in a cache (the service worker's, or the browser's own when the worker is
// bypassed) no download is shown; with the wasm gone from both, as after a new
// deploy, a page that the worker controls still shows the bar.
func checkAgain(worker, gone bool) func(string) error {
	return func(base string) error {
		p, done, err := page(base)
		if err != nil {
			return err
		}
		defer done()
		if _, err := p.call("Network.setBypassServiceWorker", map[string]any{"bypass": !worker}); err != nil {
			return err
		}
		removed := func(l []rec) bool { return len(l) > 0 && l[len(l)-1].State == "removed" }
		if _, err := p.call("Page.navigate", map[string]any{"url": *pageU}); err != nil {
			return err
		}
		if l, err := p.until(120*time.Second, removed); err != nil {
			dump(l)
			return fmt.Errorf("first load: %w", err)
		}
		if worker {
			var ok bool
			for end := time.Now().Add(60 * time.Second); !ok; time.Sleep(100 * time.Millisecond) {
				if time.Now().After(end) {
					return fmt.Errorf("the service worker does not control the page")
				}
				p.eval(`!!(navigator.serviceWorker && navigator.serviceWorker.controller)`, &ok)
			}
		}
		if gone {
			var n int
			if err := p.eval(`(async () => { let n = 0; for (const k of await caches.keys()) { const c = await caches.open(k);
			  for (const r of await c.keys()) if (r.url.endsWith(".wasm") && await c.delete(r)) n++; } return n; })()`, &n); err != nil || n != 1 {
				return fmt.Errorf("%d wasm files taken out of the worker's cache, want 1 (%v)", n, err)
			}
			if _, err := p.call("Network.clearBrowserCache", nil); err != nil {
				return err
			}
		}
		if err := p.eval(`(window.__kl = [], true)`, new(bool)); err != nil {
			return err
		}
		if _, err := p.call("Page.navigate", map[string]any{"url": *pageU}); err != nil {
			return err
		}
		l, err := p.until(120*time.Second, removed)
		dump(l)
		if err != nil {
			return err
		}
		var ctl bool
		if err := p.eval(`!!(navigator.serviceWorker && navigator.serviceWorker.controller)`, &ctl); err != nil || ctl != worker {
			return fmt.Errorf("page controlled by the service worker: %v, want %v (%v)", ctl, worker, err)
		}
		steps := 0
		for _, r := range l {
			if r.State == "loading" && dl.MatchString(r.Msg) {
				steps++
			}
		}
		if gone && steps < 3 {
			return fmt.Errorf("a real download showed %d progress steps", steps)
		}
		if !gone && steps > 0 {
			return fmt.Errorf("nothing to download, but %d progress steps", steps)
		}
		fmt.Printf("  %d progress steps, controlled by the service worker: %v\n", steps, ctl)
		return nil
	}
}

func main() {
	flag.Parse()
	if *pageU == "" {
		fmt.Println("LOADBAR FAIL: -url required")
		os.Exit(2)
	}
	ok := true
	for _, c := range []struct {
		name string
		fn   func(string) error
	}{{"ok", checkOK}, {"404", check404}, {"again, service worker", checkAgain(true, false)},
		{"again, no service worker", checkAgain(false, false)}, {"again, new download", checkAgain(true, true)}} {
		fmt.Printf("CHECK %s: start\n", c.name)
		if err := c.fn(*cdpURL); err != nil {
			fmt.Printf("CHECK %s: FAIL: %v\n", c.name, err)
			ok = false
			continue
		}
		fmt.Printf("CHECK %s: PASS\n", c.name)
	}
	if !ok {
		fmt.Println("LOADBAR FAIL")
		os.Exit(1)
	}
	fmt.Println("LOADBAR PASS")
}
