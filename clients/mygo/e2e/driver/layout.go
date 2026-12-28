//go:build !js

package main

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"
)

// layoutFlow checks the layout with real fonts: the mock's layout sessions
// (?mock=1&list=long: over 30 sessions, every row status, long titles) at 320, 390,
// 900 and 1440 wide. Every marked box must sit on its edges and no title
// may reach the status beside it (shell.LayoutProblems), in the list and
// with a thread and the panel open.
func (c *cdp) layoutFlow() (string, error) {
	base, _, _ := strings.Cut(*appURL, "?")
	var done []string
	for _, v := range []struct {
		w, h   int
		mobile bool
	}{{320, 640, true}, {390, 844, true}, {900, 800, false}, {1440, 900, false}} {
		if err := c.viewport(v.w, v.h, 2, v.mobile); err != nil {
			return "", err
		}
		if _, err := c.call("Page.navigate", map[string]any{"url": base + "?mock=1&list=long"}); err != nil {
			return "", err
		}
		if _, err := c.until(fmt.Sprintf("the layout mock at %d", v.w), 60*time.Second, func(s state) bool {
			return s.Screen == "app" && s.App != nil && s.App.Loaded && len(s.App.Cards) >= 15 && int(s.App.Width) == v.w
		}); err != nil {
			return "", err
		}
		if err := c.act(`window.__kotoE2E.measureLayout()`); err != nil {
			return "", err
		}
		if err := c.act(`window.__kotoE2E.openAll()`); err != nil { // a fresh browser has them folded
			return "", err
		}
		n, err := c.layoutOK("list", v.w, 40)
		if err != nil {
			return "", err
		}
		if err := c.act(`window.__kotoE2E.select("researcher","btc-signal")`); err != nil {
			return "", err
		}
		p, err := c.layoutOK("thread", v.w, 1)
		if err != nil {
			return "", err
		}
		open := `window.__kotoE2E.togglePanel()`
		if v.mobile {
			open = `window.__kotoE2E.openSheet()`
		}
		if err := c.act(open); err != nil {
			return "", err
		}
		q, err := c.layoutOK("panel", v.w, 6)
		if err != nil {
			return "", err
		}
		done = append(done, fmt.Sprintf("%d: %d+%d+%d boxes", v.w, n, p, q))
	}
	return "list, thread and panel fit with long titles at " + strings.Join(done, ", "), nil
}

// layoutOK waits for the frames that measure the screen, then fails on any
// problem; it returns how many boxes were measured (at least least).
func (c *cdp) layoutOK(screen string, w, least int) (int, error) {
	var v struct {
		Marks    int      `json:"marks"`
		Problems []string `json:"problems"`
	}
	for i := range 12 {
		// The render loop idles: a pointer move draws the next frame.
		if _, err := c.call("Input.dispatchMouseEvent", map[string]any{"type": "mouseMoved", "x": 2 + i%2, "y": 2}); err != nil {
			return 0, err
		}
		time.Sleep(150 * time.Millisecond)
	}
	r, err := c.eval(`window.__kotoE2E.layoutProblems()`)
	if err != nil {
		return 0, err
	}
	s, _ := r.(string)
	if err := json.Unmarshal([]byte(s), &v); err != nil {
		return 0, fmt.Errorf("layoutProblems: %v in %q", err, s)
	}
	if v.Marks < least {
		return 0, fmt.Errorf("%s at %d: %d boxes measured, want %d or more", screen, w, v.Marks, least)
	}
	if len(v.Problems) > 0 {
		return 0, fmt.Errorf("%s at %d: %s", screen, w, strings.Join(v.Problems, "; "))
	}
	return v.Marks, nil
}
