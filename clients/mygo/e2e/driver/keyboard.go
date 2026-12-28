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

// A phone shows its keyboard for the page's hidden textarea while that has
// the focus and its inputmode is not "none". Headless Chromium has no
// keyboard, so these are what the flow watches: every focus, blur and
// inputmode change, also those undone within one event, which would close
// and reopen a real one. The window is made as low as a keyboard leaves it.

const (
	kbW, kbH = 390, 844
	kbOpenH  = 508
)

// watchKeyboard records the textarea's changes in window.__kb.
const watchKeyboard = `(() => {
  const ta = document.querySelector("#mygo textarea") || document.querySelector("textarea");
  if (!ta) return "no textarea";
  window.__kb = [];
  const note = (s) => window.__kb.push(s + " inputmode=" + ta.getAttribute("inputmode"));
  ta.addEventListener("focus", () => note("focus"), true);
  ta.addEventListener("blur", () => note("blur"), true);
  new MutationObserver((l) => l.forEach((m) => note("was " + m.oldValue))).observe(ta, { attributes: true, attributeOldValue: true, attributeFilter: ["inputmode", "readonly", "disabled"] });
  window.__kbOpen = () => { let a = document.activeElement; while (a && a.shadowRoot) a = a.shadowRoot.activeElement; return a === ta && ta.getAttribute("inputmode") !== "none"; };
  window.__kbBlur = () => { ta.blur(); return window.__kbOpen() ? "still open" : "ok"; };
  return "ok";
})()`

// keyboardState returns whether the keyboard is open and the changes since
// the last call.
func (c *cdp) keyboardState() (open bool, changes []string, err error) {
	v, err := c.eval(`JSON.stringify({open: window.__kbOpen(), log: window.__kb.splice(0)})`)
	if err != nil {
		return false, nil, err
	}
	var st struct {
		Open bool     `json:"open"`
		Log  []string `json:"log"`
	}
	s, _ := v.(string)
	err = json.Unmarshal([]byte(s), &st)
	return st.Open, st.Log, err
}

// button waits until the message box's button name holds still and returns
// its middle.
func (c *cdp) button(name string) (x, y float64, err error) {
	var last [4]float64
	_, err = c.until("a still "+name+" button", 15*time.Second, func(s state) bool {
		if s.App == nil {
			return false
		}
		r := s.App.Rects["composer/"+name]
		still := r == last && r[2] > 0
		last = r
		return still
	})
	return last[0] + last[2]/2, last[1] + last[3]/2, err
}

// tapWatched taps x, y, the finger down for a while as a real one is, and
// returns the keyboard before, while the finger is down and after, with
// every change over the tap.
func (c *cdp) tapWatched(x, y float64) (before, down, after bool, changes []string, err error) {
	if before, _, err = c.keyboardState(); err != nil {
		return
	}
	if _, err = c.call("Input.dispatchTouchEvent", map[string]any{"type": "touchStart", "touchPoints": []map[string]any{{"x": x, "y": y}}}); err != nil {
		return
	}
	time.Sleep(150 * time.Millisecond)
	var a, b []string
	if down, a, err = c.keyboardState(); err != nil {
		return
	}
	if _, err = c.call("Input.dispatchTouchEvent", map[string]any{"type": "touchEnd", "touchPoints": []map[string]any{}}); err != nil {
		return
	}
	time.Sleep(500 * time.Millisecond)
	after, b, err = c.keyboardState()
	return before, down, after, append(a, b...), err
}

// tapKeeps taps the button and fails if the open keyboard changed at all.
func (c *cdp) tapKeeps(name string) error {
	x, y, err := c.button(name)
	if err != nil {
		return err
	}
	before, down, after, changes, err := c.tapWatched(x, y)
	if err != nil {
		return err
	}
	logf("tap on %s: keyboard before %v, pressed %v, after %v, changes %q", name, before, down, after, changes)
	if !before || !down || !after || len(changes) > 0 {
		return fmt.Errorf("tap on %s: keyboard open before %v, pressed %v, after %v, changes %q; want open and none", name, before, down, after, changes)
	}
	return nil
}

// unchanged fails if the keyboard is closed or changed since the last look.
func (c *cdp) unchanged() error {
	open, changes, err := c.keyboardState()
	if err == nil && (!open || len(changes) > 0) {
		err = fmt.Errorf("keyboard open %v, changes %q; want open and none", open, changes)
	}
	return err
}

// openKeyboard taps the message box, which must open the keyboard.
func (c *cdp) openKeyboard() error {
	if err := c.focusComposer(true); err != nil {
		return err
	}
	if open, _, err := c.keyboardState(); err != nil || !open {
		return fmt.Errorf("a tap on the message box: keyboard open %v (%v)", open, err)
	}
	return c.viewport(kbW, kbOpenH, 2, true)
}

func (c *cdp) draftIs(want string) error {
	_, err := c.until(fmt.Sprintf("draft %q", want), 10*time.Second, func(s state) bool { return s.App.Draft == want })
	return err
}

// keyboardFlow taps the message box's buttons on a 390x844 touch screen,
// over the mock with turns that run until interrupted.
func (c *cdp) keyboardFlow() (string, error) {
	base, _, _ := strings.Cut(*appURL, "?")
	if err := c.viewport(kbW, kbH, 2, true); err != nil {
		return "", err
	}
	if _, err := c.call("Page.navigate", map[string]any{"url": base + "?mock=1&turn=held"}); err != nil {
		return "", err
	}
	if _, err := c.until("the mock at 390", 60*time.Second, func(s state) bool {
		return s.Screen == "app" && s.App != nil && s.App.Loaded && len(s.App.Cards) > 0 && s.App.Width == kbW
	}); err != nil {
		return "", err
	}
	for _, js := range []string{`window.__kotoE2E.measureLayout()`, `window.__kotoE2E.select("main","")`, watchKeyboard} {
		if err := c.act(js); err != nil {
			return "", err
		}
	}
	steps := []func() error{
		c.openKeyboard,
		// The mock knows no session "", so this send fails: the draft comes back
		// under the error line, the keyboard stays.
		func() error { return c.typeText("lost") },
		func() error { return c.draftIs("lost") },
		func() error { return c.tapKeeps("send") },
		func() error {
			_, err := c.until("the failed send to give the draft back", 15*time.Second, func(s state) bool {
				return strings.Contains(s.raw, "mock: unknown session") && s.App.Draft == "lost"
			})
			return err
		},
		c.unchanged,
		func() error { return c.typeText(" not") },
		func() error { return c.draftIs("lost not") },
		func() error { return c.act(`window.__kotoE2E.select("main","default")`) },
		func() error { return c.act(`window.__kotoE2E.setDraft("")`) },
		func() error { return c.draftIs("") },
		c.openKeyboard,
		func() error { return c.tapKeeps("send") }, // nothing to send: disabled
		func() error { return c.typeText("first") },
		func() error { return c.draftIs("first") },
		func() error { return c.tapKeeps("send") },
		// At once, without a tap on the message box.
		func() error { return c.typeText("go left") },
		func() error {
			_, err := c.until("the sent message, the running turn and the next draft", 15*time.Second, func(s state) bool {
				return userCount(s, "first") == 1 && s.App.Running && s.App.Draft == "go left"
			})
			return err
		},
		func() error { return c.tapKeeps("send") }, // Steer
		func() error {
			_, err := c.until("the steer", 15*time.Second, func(s state) bool {
				return strings.Contains(s.raw, "steer: go left") && userCount(s, "go left") == 0 && s.App.Draft == ""
			})
			return err
		},
		func() error { return c.tapKeeps("interrupt") },
		func() error {
			_, err := c.until("the turn to stop", 15*time.Second, func(s state) bool { return !s.App.Running })
			return err
		},
		func() error { return c.tapKeeps("attach") }, // opens the choice of file or camera
		func() error { return c.tapKeeps("attach") },
		// A tap outside closes it, and Send leaves it closed.
		func() error { return c.typeText("later") },
		func() error { return c.draftIs("later") },
		func() error {
			_, _, after, _, err := c.tapWatched(kbW/2, 200)
			if err == nil && after {
				err = fmt.Errorf("a tap on the chat left the keyboard open")
			}
			return err
		},
		func() error { return c.viewport(kbW, kbH, 2, true) },
		func() error { return c.sendStaysClosed("later") },
		// Closed by Android's back gesture: the textarea keeps the focus and
		// only the window grows back.
		c.openKeyboard,
		func() error { return c.tapKeeps("interrupt") },
		func() error {
			_, err := c.until("the turn to stop", 15*time.Second, func(s state) bool { return !s.App.Running })
			return err
		},
		func() error { return c.typeText("back") },
		func() error { return c.draftIs("back") },
		func() error { return c.viewport(kbW, kbH, 2, true) },
		func() error { return c.sendStaysClosed("back") },
		// Closed by the iPhone's Done key: the textarea loses the focus until
		// the next press, which gives it back.
		c.openKeyboard,
		func() error { return c.tapKeeps("interrupt") },
		func() error {
			_, err := c.until("the turn to stop", 15*time.Second, func(s state) bool { return !s.App.Running })
			return err
		},
		func() error { return c.typeText("done") },
		func() error { return c.draftIs("done") },
		func() error { return c.act(`window.__kbBlur()`) },
		func() error { return c.viewport(kbW, kbH, 2, true) },
		func() error { return c.sendStaysClosed("done") },
	}
	for i, step := range steps {
		if err := step(); err != nil {
			_, _ = c.shot("fail-keyboard.png", 0)
			return "", fmt.Errorf("step %d: %w", i+1, err)
		}
	}
	return "390x844 touch: Send, Steer, Interrupt, attach, a disabled and a failed Send change neither focus nor inputmode; closed by a tap, Back or Done stays closed on Send; a tap on the chat closes it", nil
}

// sendStaysClosed taps Send with the keyboard closed: the draft goes and
// the keyboard is closed while the finger is down and after.
func (c *cdp) sendStaysClosed(draft string) error {
	x, y, err := c.button("send")
	if err != nil {
		return err
	}
	_, down, after, changes, err := c.tapWatched(x, y)
	if err != nil {
		return err
	}
	logf("Send with the keyboard closed: pressed %v, after %v, changes %q", down, after, changes)
	if down || after {
		return fmt.Errorf("Send with the keyboard closed: open while pressed %v, after %v, changes %q", down, after, changes)
	}
	_, err = c.until("the message "+draft, 15*time.Second, func(s state) bool { return userCount(s, draft) == 1 && s.App.Draft == "" })
	return err
}

// keyboardOnly runs keyboardFlow alone on the e2e build in dir.
func keyboardOnly(dir string) error {
	srv := httptest.NewServer(http.FileServer(http.Dir(dir)))
	defer srv.Close()
	*appURL = srv.URL + "/"
	c, err := newPage(*cdpBase)
	if err != nil {
		return err
	}
	for _, m := range []string{"Page.bringToFront", "Runtime.enable", "Page.enable"} {
		if _, err := c.call(m, nil); err != nil {
			return err
		}
	}
	detail, err := c.keyboardFlow()
	flow("keyboard", err, detail)
	return nil
}
