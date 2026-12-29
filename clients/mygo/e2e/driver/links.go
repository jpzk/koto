//go:build !js

package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"time"
)

// The link flows, over the mock's link sessions (?mock=1&links=1): raw
// mouse and touch input where the last frame drew the link, a page whose
// window.open is the browser's own, and the browser's list of tabs.

// snapLink is a link the last frame drew.
type snapLink struct {
	Text   string     `json:"text"`
	Target string     `json:"target"`
	Box    [4]float64 `json:"box"`
}

// openCall is one window.open of the page: in which event, and whether the
// browser counted the user as active then.
type openCall struct {
	URL    string `json:"url"`
	Event  string `json:"event"`
	Active bool   `json:"active"`
}

const watchOpen = `window.__calls = [];
{ const real = window.open;
  window.open = function (u, ...rest) {
    window.__calls.push({url: String(u), event: window.event ? window.event.type : "", active: navigator.userActivation.isActive});
    return real.call(window, u, ...rest);
  }; }`

type tab struct{ ID, Type, URL string }

func tabs() ([]tab, error) {
	resp, err := http.Get(*cdpBase + "/json/list")
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, err
	}
	var out []tab
	return out, json.Unmarshal(b, &out)
}

// takeTab waits for a tab at url, closes it and brings the page back.
func (c *cdp) takeTab(url string) error {
	for range 40 {
		ts, err := tabs()
		if err != nil {
			return err
		}
		for _, t := range ts {
			if t.Type == "page" && strings.HasPrefix(t.URL, url) {
				resp, err := http.Get(*cdpBase + "/json/close/" + t.ID)
				if err != nil {
					return err
				}
				resp.Body.Close()
				_, err = c.call("Page.bringToFront", nil)
				return err
			}
		}
		time.Sleep(100 * time.Millisecond)
	}
	ts, _ := tabs()
	return fmt.Errorf("no new tab at %s: %+v", url, ts)
}

// calls returns the page's window.open calls and forgets them.
func (c *cdp) calls() (out []openCall, err error) {
	v, err := c.eval(`JSON.stringify(window.__calls.splice(0))`)
	if err != nil {
		return nil, err
	}
	s, _ := v.(string)
	return out, json.Unmarshal([]byte(s), &out)
}

// linkAt waits until a link is drawn and still, and returns a point on it.
func (c *cdp) linkAt(text, target string) (x, y float64, err error) {
	var last [4]float64
	_, err = c.until("the link "+text, 20*time.Second, func(s state) bool {
		if s.App == nil {
			return false
		}
		for _, l := range s.App.Links {
			if l.Text == text && l.Target == target && l.Box[2] > 0 {
				still := l.Box == last
				last = l.Box
				return still
			}
		}
		return false
	})
	return last[0] + min(last[2]/2, 30), last[1] + min(last[3]/2, 10), err
}

// opens clicks or taps the link and wants its tab, by a call in the event.
func (c *cdp) opens(text, target string, touch bool) error {
	x, y, err := c.linkAt(text, target)
	if err != nil {
		return err
	}
	if err := c.press(x, y, touch); err != nil {
		return err
	}
	return c.opened(text, target)
}

func (c *cdp) opened(text, target string) error {
	if err := c.takeTab(target); err != nil {
		return fmt.Errorf("%s: %w", text, err)
	}
	time.Sleep(700 * time.Millisecond) // longer than the opener's fallback: no second call
	got, err := c.calls()
	if err != nil {
		return err
	}
	if len(got) != 1 || got[0].URL != target || got[0].Event != "click" || !got[0].Active {
		return fmt.Errorf("%s: window.open calls %+v, want one of %s inside the click event with the user active", text, got, target)
	}
	return nil
}

// quiet wants no window.open and no dialog for a while.
func (c *cdp) quiet(what string) error {
	time.Sleep(900 * time.Millisecond)
	got, err := c.calls()
	if err != nil {
		return err
	}
	st, err := c.state()
	if err != nil {
		return err
	}
	if len(got) > 0 || st.App.Confirm != "" || st.App.Viewer != "" {
		return fmt.Errorf("%s: opened %+v, dialog %q, viewer %q", what, got, st.App.Confirm, st.App.Viewer)
	}
	return nil
}

// drag moves the mouse or a finger from x, y over the given offsets.
func (c *cdp) drag(x, y float64, touch bool, path [][2]float64) error {
	send := func(kind string, x, y float64) error {
		if touch {
			points := []map[string]any{}
			if kind != "touchEnd" {
				points = append(points, map[string]any{"x": x, "y": y})
			}
			_, err := c.call("Input.dispatchTouchEvent", map[string]any{"type": kind, "touchPoints": points})
			return err
		}
		_, err := c.call("Input.dispatchMouseEvent", map[string]any{"type": kind, "x": x, "y": y, "button": "left", "buttons": 1, "clickCount": 1})
		return err
	}
	down, move, up := "mousePressed", "mouseMoved", "mouseReleased"
	if touch {
		down, move, up = "touchStart", "touchMove", "touchEnd"
	}
	if err := send(down, x, y); err != nil {
		return err
	}
	var dx, dy float64
	for _, p := range path {
		for i := 1; i <= 4; i++ {
			if err := send(move, x+dx+(p[0]-dx)*float64(i)/4, y+dy+(p[1]-dy)*float64(i)/4); err != nil {
				return err
			}
			time.Sleep(20 * time.Millisecond)
		}
		dx, dy = p[0], p[1]
	}
	return send(up, x+dx, y+dy)
}

func (c *cdp) openMock(query string, w, h int, touch bool) error {
	base, _, _ := strings.Cut(*appURL, "?")
	if err := c.viewport(w, h, 2, touch); err != nil {
		return err
	}
	if _, err := c.call("Page.navigate", map[string]any{"url": base + "?mock=1&" + query}); err != nil {
		return err
	}
	_, err := c.until(fmt.Sprintf("the mock at %d", w), 60*time.Second, func(s state) bool {
		return s.Screen == "app" && s.App != nil && s.App.Loaded && int(s.App.Width) == w && s.App.Link == "mock backend"
	})
	return err
}

// linkFlow is the whole of it at one size.
func linkFlow(w, h int, touch bool) (string, error) {
	c, err := newPage(*cdpBase)
	if err != nil {
		return "", err
	}
	defer func() { _, _ = c.call("Page.close", nil) }()
	for _, m := range []string{"Page.bringToFront", "Runtime.enable", "Page.enable"} {
		if _, err := c.call(m, nil); err != nil {
			return "", err
		}
	}
	if _, err := c.call("Page.addScriptToEvaluateOnNewDocument", map[string]any{"source": watchOpen}); err != nil {
		return "", err
	}
	if err := c.openMock("links=1", w, h, touch); err != nil {
		return "", err
	}
	pick := func(s string) error { return c.act(fmt.Sprintf(`window.__kotoE2E.select("main",%q)`, s)) }
	name := map[bool]string{true: "mobile", false: "desktop"}[touch]

	// A markdown link in a heading, one in bold in a list, a bare address,
	// the operator's own.
	if err := pick("links"); err != nil {
		return "", err
	}
	for _, l := range [][2]string{{"guide", "https://docs.example/guide"}, {"changelog", "https://docs.example/changes"},
		{"https://bare.example/page", "https://bare.example/page"}, {"www.koto.example", "https://www.koto.example"},
		{"https://code.example/a.tar.gz", "https://code.example/a.tar.gz"}, {"https://mine.example/list", "https://mine.example/list"}} {
		if err := c.opens(l[0], l[1], touch); err != nil {
			return "", err
		}
	}
	if _, err := c.shot("links-"+name+".png", time.Second); err != nil {
		return "", err
	}
	// A path, bare and as a markdown link, opens the viewer.
	for _, text := range []string{"notes/report.md", "report"} {
		x, y, err := c.linkAt(text, "notes/report.md")
		if err != nil {
			return "", err
		}
		if err := c.press(x, y, touch); err != nil {
			return "", err
		}
		if _, err := c.until("the viewer after "+text, 15*time.Second, func(s state) bool {
			return s.App.ViewerPath == "notes/report.md" && s.App.Viewer == "text"
		}); err != nil {
			return "", err
		}
		if err := c.act(`window.__kotoE2E.closeViewer()`); err != nil {
			return "", err
		}
	}
	// A drag along the link and a swipe that starts on it, out and back too.
	x, y, err := c.linkAt("guide", "https://docs.example/guide")
	if err != nil {
		return "", err
	}
	if err := c.drag(x, y, touch, [][2]float64{{70, 0}}); err != nil {
		return "", err
	}
	if err := c.quiet("a drag along a link"); err != nil {
		return "", err
	}
	if err := pick("links-scroll"); err != nil {
		return "", err
	}
	for what, path := range map[string][][2]float64{"a swipe": {{0, 160}}, "a swipe out and back": {{0, 120}, {0, 0}}} {
		x, y, err := c.linkAt("swipe me", "https://docs.example/swipe")
		if err != nil {
			return "", err
		}
		if err := c.drag(x, y, touch, path); err != nil {
			return "", err
		}
		if err := c.quiet(what); err != nil {
			return "", err
		}
		// Back to the end, where the link shows.
		if err := pick("links"); err != nil {
			return "", err
		}
		if err := pick("links-scroll"); err != nil {
			return "", err
		}
	}
	if !touch { // the wheel, over the link
		x, y, err := c.linkAt("swipe me", "https://docs.example/swipe")
		if err != nil {
			return "", err
		}
		if _, err := c.call("Input.dispatchMouseEvent", map[string]any{"type": "mouseWheel", "x": x, "y": y, "deltaX": 0, "deltaY": -120}); err != nil {
			return "", err
		}
		if err := c.quiet("the wheel over a link"); err != nil {
			return "", err
		}
	}
	// Links that hide where they go: the dialog, then the tab.
	if err := pick("links-hostile"); err != nil {
		return "", err
	}
	for _, l := range [][2]string{{"bank.example", "https://evil.example/login"}, {"plain page", "http://plain.example/"}} {
		x, y, err := c.linkAt(l[0], l[1])
		if err != nil {
			return "", err
		}
		if err := c.press(x, y, touch); err != nil {
			return "", err
		}
		st, err := c.until("the dialog for "+l[0], 10*time.Second, func(s state) bool { return s.App.Confirm == l[1] && s.App.ConfirmBtn[2] > 0 })
		if err != nil {
			return "", err
		}
		if got, err := c.calls(); err != nil || len(got) > 0 {
			return "", fmt.Errorf("%s opened before the answer: %+v %v", l[0], got, err)
		}
		if _, err := c.shot("links-ask-"+name+".png", time.Second); err != nil {
			return "", err
		}
		if st, err = c.state(); err != nil {
			return "", err
		}
		b := st.App.ConfirmBtn
		if err := c.press(b[0]+b[2]/2, b[1]+b[3]/2, touch); err != nil {
			return "", err
		}
		if err := c.opened(l[0], l[1]); err != nil {
			return "", err
		}
	}
	st, err := c.state()
	if err != nil {
		return "", err
	}
	if slices.ContainsFunc(st.App.Links, func(l snapLink) bool { return l.Text == "run me" }) {
		return "", fmt.Errorf("javascript: is a link")
	}
	// The inbox.
	if err := c.act(`window.__kotoE2E.inbox()`); err != nil {
		return "", err
	}
	if touch { // the phone has rows: a tap opens the card
		if err := c.unfoldInbox(); err != nil {
			return "", err
		}
	}
	if err := c.opens("pull request", "https://inbox.example/pull/7", touch); err != nil {
		return "", err
	}
	if err := c.opens("https://inbox.example/build/9", "https://inbox.example/build/9", touch); err != nil {
		return "", err
	}
	if _, err := c.shot("links-inbox-"+name+".png", time.Second); err != nil {
		return "", err
	}
	return fmt.Sprintf("%dx%d: heading, bold in list, bare, www, code, own message, inbox: each a tab from window.open inside the click event; path -> viewer; drag and swipe open nothing; bank.example and http ask first", w, h), nil
}

// linkFitFlow: addresses wider than the window stay inside it.
func (c *cdp) linkFitFlow() (string, error) {
	var done []string
	for _, v := range []struct {
		w, h  int
		touch bool
	}{{320, 700, true}, {390, 844, true}, {1440, 900, false}} {
		if err := c.openMock("links=1", v.w, v.h, v.touch); err != nil {
			return "", err
		}
		for _, view := range []struct {
			name, act string
			n         int
		}{{"chat", `window.__kotoE2E.select("main","links-long")`, 4}, {"inbox", `window.__kotoE2E.inbox()`, 1}} {
			if err := c.act(view.act); err != nil {
				return "", err
			}
			if v.touch && view.name == "inbox" {
				if err := c.unfoldInbox(); err != nil {
					return "", err
				}
			}
			long := func(s state) (out []snapLink) {
				for _, l := range s.App.Links {
					if strings.HasPrefix(l.Target, "https://long.example/") && l.Box[2] > 0 {
						out = append(out, l)
					}
				}
				return out
			}
			st, err := c.until(fmt.Sprintf("the long links of the %s at %d", view.name, v.w), 20*time.Second, func(s state) bool { return len(long(s)) == view.n })
			if err != nil {
				return "", err
			}
			for _, l := range long(st) {
				if l.Box[0] < 0 || l.Box[0]+l.Box[2] > float64(v.w)+0.5 {
					return "", fmt.Errorf("%s at %d: a link at %v leaves the window", view.name, v.w, l.Box)
				}
				if v.w < 1000 && l.Box[3] < 60 {
					return "", fmt.Errorf("%s at %d: a long link at %v does not wrap", view.name, v.w, l.Box)
				}
			}
			sw, err := c.eval(`document.documentElement.scrollWidth`)
			if err != nil {
				return "", err
			}
			if n, _ := sw.(float64); int(n) > v.w {
				return "", fmt.Errorf("the page is %v wide at %d", n, v.w)
			}
			if _, err := c.shot(fmt.Sprintf("links-long-%s-%d.png", view.name, v.w), time.Second); err != nil {
				return "", err
			}
		}
		done = append(done, fmt.Sprint(v.w))
	}
	return "chat and inbox links inside the window at " + strings.Join(done, ", "), nil
}
