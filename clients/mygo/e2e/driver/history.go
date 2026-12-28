//go:build !js

package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"time"
)

// The history flows: the browser's own back and forward, over the mock. The
// model has its tables in shell/nav_test.go; this is what only a browser
// shows: popstate, the address bar, a reload, and that the page is left.

// steps moves n steps in the browser's history as its buttons do.
func (c *cdp) steps(n int) error {
	r, err := c.call("Page.getNavigationHistory", nil)
	if err != nil {
		return err
	}
	var h struct {
		CurrentIndex int
		Entries      []struct{ ID int }
	}
	if err := json.Unmarshal(r, &h); err != nil {
		return err
	}
	to := h.CurrentIndex + n
	if to < 0 || to >= len(h.Entries) {
		return fmt.Errorf("the browser has no step %d of %d", to, len(h.Entries))
	}
	_, err = c.call("Page.navigateToHistoryEntry", map[string]any{"entryId": h.Entries[to].ID})
	return err
}

// urls are the addresses of the browser's history.
func (c *cdp) urls() (out []string, err error) {
	r, err := c.call("Page.getNavigationHistory", nil)
	if err != nil {
		return nil, err
	}
	var h struct{ Entries []struct{ URL string } }
	if err := json.Unmarshal(r, &h); err != nil {
		return nil, err
	}
	for _, e := range h.Entries {
		out = append(out, e.URL)
	}
	return out, nil
}

// escape presses Escape as a keyboard does.
func (c *cdp) escape() error {
	for _, typ := range []string{"rawKeyDown", "keyUp"} {
		if _, err := c.call("Input.dispatchKeyEvent", map[string]any{"type": typ, "key": "Escape", "code": "Escape", "windowsVirtualKeyCode": 27, "nativeVirtualKeyCode": 27}); err != nil {
			return err
		}
	}
	return nil
}

// place is one screen of the walk. ref "" is not looked at.
type place struct {
	layout, ref, hash string
	viewer, confirm   bool
	note              bool // an address led nowhere
}

func (c *cdp) at(what string, p place) error {
	st, err := c.until(what, 20*time.Second, func(s state) bool {
		return s.App != nil && s.App.Loaded && s.App.Layout == p.layout && (p.ref == "" || s.App.Selected == p.ref) &&
			(s.App.Viewer != "") == p.viewer && (s.App.Confirm != "") == p.confirm && (s.App.NavNote != "") == p.note
	})
	if err != nil {
		return err
	}
	// The address follows with the same frame, or the browser's answer to it.
	var hash any
	for end := time.Now().Add(15 * time.Second); time.Now().Before(end); time.Sleep(250 * time.Millisecond) {
		if hash, err = c.eval("location.hash"); err == nil && hash == p.hash {
			return nil
		}
	}
	return fmt.Errorf("%s: the address has %q, want %q (%v; %s)", what, hash, p.hash, err, st.App.Layout)
}

func historyFlow(w, h int, touch bool) (string, error) {
	c, err := newPage(*cdpBase) // about:blank is the page before koto
	if err != nil {
		return "", err
	}
	defer func() { _, _ = c.call("Page.close", nil) }()
	for _, m := range []string{"Page.bringToFront", "Runtime.enable", "Page.enable"} {
		if _, err := c.call(m, nil); err != nil {
			return "", err
		}
	}
	if _, err := c.call("Page.addScriptToEvaluateOnNewDocument", map[string]any{"source": `window.__opened = [];
window.open = function (u) { window.__opened.push(String(u)); return null; };`}); err != nil {
		return "", err
	}
	const sig, sigHash, draft = "researcher/btc-signal", "#/g/researcher/s/btc-signal", "half a thought"
	first := place{layout: "desktop", ref: "main/default"}
	chat := place{layout: "desktop", ref: sig, hash: sigHash}
	inbox := place{layout: "desktop-inbox", hash: "#/inbox"}
	name := "desktop"
	if touch {
		name = "mobile"
		first = place{layout: "mobile-tree"}
		chat.layout, inbox.layout = "mobile-chat", "mobile-inbox"
	}
	viewer, ask, lost := chat, chat, first
	viewer.viewer, ask.confirm, lost.note = true, true, true
	if touch {
		viewer.layout = "mobile-viewer"
	}

	act := func(js string) func() error { return func() error { return c.act(js) } }
	js := func(src string) func() error { return func() error { _, err := c.eval(src); return err } }
	at := func(what string, p place) func() error { return func() error { return c.at(what, p) } }
	back := func() error { return c.steps(-1) }
	forward := func() error { return c.steps(1) }
	appBack := act(`window.__kotoE2E.back()`)
	pick := act(`window.__kotoE2E.select("researcher","btc-signal")`)
	file := act(`window.__kotoE2E.click("notes/plan.md")`)
	reload := func() error {
		if _, err := c.eval("window.__before = 1"); err != nil {
			return err
		}
		if _, err := c.call("Page.reload", nil); err != nil {
			return err
		}
		// The old page answers until the new one is there.
		for end := time.Now().Add(60 * time.Second); time.Now().Before(end); time.Sleep(250 * time.Millisecond) {
			if v, err := c.eval("typeof window.__before"); err == nil && v == "undefined" {
				return nil
			}
		}
		return fmt.Errorf("the page does not reload")
	}
	sessions := func(s state) string { b, _ := json.Marshal(s.App.Groups); return string(b) }
	var before string

	steps := []func() error{
		func() error { return c.openMock("", w, h, touch) },
		at("the first screen", first),
		func() error {
			st, err := c.state()
			if err == nil {
				before = sessions(st)
			}
			return err
		},
		// Down, up by the browser, and down again by its forward.
		pick, at("the session", chat),
		act(fmt.Sprintf("window.__kotoE2E.setDraft(%q)", draft)),
		file, at("the file", viewer),
		back, at("back from the file", chat),
		back, at("back from the session", first),
		forward, at("forward", chat),
		forward, at("forward to the file", viewer),
		// The same steps by Escape and by the app's own Back.
		c.escape, at("Escape on the file", chat),
		act(`window.__kotoE2E.inbox()`), at("the inbox", inbox),
		c.escape, at("Escape in the inbox", chat),
		act(`window.__kotoE2E.inbox()`), at("the inbox again", inbox),
		appBack, at("Back in the inbox", chat),
		// Back on a question is No.
		act(`window.__kotoE2E.click("http://example.com/")`), at("the question", ask),
		back, at("back on the question", chat),
		func() error {
			opened, err := c.strList("window.__opened")
			if err == nil && len(opened) > 0 {
				err = fmt.Errorf("back on the question opened %q", opened)
			}
			if err != nil {
				return err
			}
			st, err := c.state()
			if err == nil && st.App.Draft != draft {
				err = fmt.Errorf("the draft is %q after all that, want %q", st.App.Draft, draft)
			}
			return err
		},
		// A reload in each view, and on from there.
		reload, at("the session after a reload", chat),
		file, at("the file", viewer),
		reload, at("the file's session after a reload", chat),
		act(`window.__kotoE2E.inbox()`), at("the inbox", inbox),
		reload, at("the inbox after a reload", inbox),
		back, at("back from the reloaded inbox", chat),
		back, at("back to the first screen", first),
		// A stranger's address, in the open page and as the page loads.
		js(`location.hash = "/g/main/s/no-such-session"`), at("an unknown session", lost),
		pick, at("the session after it", chat),
		back, at("back from the session", first),
		js(`location.hash = "/delete/main/triage"`), at("no address of koto", lost),
		func() error {
			st, err := c.state()
			if err == nil && sessions(st) != before {
				err = fmt.Errorf("the sessions changed: %s, were %s", sessions(st), before)
			}
			return err
		},
		js(`history.replaceState(null, "", "#/g/main/s/%3Cscript%3E")`), reload, at("a hostile address at the start", lost),
		// A pairing link followed in the open page: its code goes at once.
		js(`location.hash = "pair=c0de42"`),
		func() error {
			time.Sleep(time.Second)
			if err := c.at("after the pairing link", first); err != nil {
				return err
			}
			urls, err := c.urls()
			if s := strings.Join(urls, " "); err == nil && (strings.Contains(s, "pair") || strings.Contains(s, "c0de42")) {
				err = fmt.Errorf("the pairing code is in the history: %q", urls)
			}
			return err
		},
	}
	for i, step := range steps {
		if err := step(); err != nil {
			_, _ = c.shot("fail-history-"+name+".png", 0)
			return "", fmt.Errorf("step %d: %w", i+1, err)
		}
	}

	// From the first screen the browser leaves koto, with no step in between.
	if err := c.openMock("again=1", w, h, touch); err != nil {
		return "", err
	}
	for _, step := range []func() error{at("the first screen", first), pick, at("the session", chat), back, at("back", first), back} {
		if err := step(); err != nil {
			return "", fmt.Errorf("leaving: %w", err)
		}
	}
	var query any
	for end := time.Now().Add(20 * time.Second); time.Now().Before(end); time.Sleep(250 * time.Millisecond) {
		// The page before is the first one of this flow, without again=1.
		if query, err = c.eval("location.search"); err == nil && !strings.Contains(fmt.Sprint(query), "again=1") {
			return fmt.Sprintf("%dx%d: back walks file > session > first screen > out, forward down again, Escape and Back the same step, back on a question is No, the draft kept; a reload keeps the session and the inbox; strange addresses show the list; no pairing code in the history", w, h), nil
		}
	}
	return "", fmt.Errorf("back on the first screen did not leave the page: %v (%v)", query, err)
}

func historyFlows() {
	detail, err := historyFlow(1440, 900, false)
	flow("history-desktop", err, detail)
	detail, err = historyFlow(390, 844, true)
	flow("history-mobile", err, detail)
}

// historyOnly runs the flows alone on the e2e build in dir.
func historyOnly(dir string) error {
	srv := httptest.NewServer(http.FileServer(http.Dir(dir)))
	defer srv.Close()
	*appURL = srv.URL + "/"
	historyFlows()
	return nil
}
