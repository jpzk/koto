package main

import (
	"fmt"
	"os"
	"strings"
)

const (
	voiceText  = "Run the tests again and tell me which ones fail." // the mock's engine (link_js.go)
	voiceDraft = "half a thought"
)

// voiceScenes speak voice messages into the mock (?mock=1&voice=N) with
// Chromium's fake microphone, which beeps, by real mouse and touch input: held,
// let go, sent once, slid away, taken away, locked, refused. After each the
// microphone has to be off.
func voiceScenes(base, url string) {
	origin := strings.SplitAfterN(url, "/", 4)
	site := strings.TrimSuffix(strings.Join(origin[:3], ""), "/")
	for _, v := range []struct {
		name   string
		w, h   int
		mobile bool
	}{{"phone", 390, 844, true}, {"desktop", 1440, 900, false}} {
		if only := os.Getenv("VOICE_VIEW"); only != "" && only != v.name {
			continue
		}
		p := page(base, url+"&voice=15000", v.w, v.h, v.mobile)
		if !v.mobile {
			// Drawn by the CPU at twice the size, the page kept the browser's
			// microphone waiting for longer than the app does (micWait).
			p.scale = 1
			if _, err := p.call("Emulation.setDeviceMetricsOverride", map[string]any{"width": v.w, "height": v.h, "deviceScaleFactor": 1, "mobile": false}); err != nil {
				fail("metrics: %v", err)
			}
		}
		p.permission(site, "granted")
		// Every stream the page gets, to see that its tracks are stopped, and what
		// happened when, to tell a lost microphone from a slow one.
		if _, err := p.eval(`(() => { const m = navigator.mediaDevices, g = m.getUserMedia.bind(m); window.__mics = []; window.__micLog = [];
			const log = (s) => { window.__micLog.push(Math.round(performance.now()) + " " + s); };
			document.addEventListener("visibilitychange", () => log("page " + document.visibilityState));
			const AC = window.AudioContext;
			window.AudioContext = class extends AC { constructor(...a) { super(...a); log("audio " + this.state);
				this.addEventListener("statechange", () => log("audio " + this.state)); } };
			m.getUserMedia = async (c) => { log("asked"); try { const s = await g(c); log("given"); window.__mics.push(s);
				s.getTracks().forEach((t) => t.addEventListener("ended", () => log("track ended"))); return s;
				} catch (e) { log("refused " + e.name); throw e; } } })()`); err != nil {
			fail("getUserMedia: %v", err)
		}
		p.act(`select("main","default")`)
		p.act(`measureLayout()`)
		st := p.until("the send button and an engine", func(s snap) bool {
			return s.App.Voice != nil && s.App.Rects["composer/send"][2] > 0 && !s.App.Running
		})
		b := st.App.Rects["composer/send"]
		x, y := b[0]+b[2]/2, b[1]+b[3]/2
		// The mock's own turn and picture come first in the log: at its end.
		p.shot("voice-"+v.name+"-idle.png", v.w, v.h)

		hold := func(seconds float64) {
			p.press("Start", x, y, v.mobile)
			p.until("a microphone that hears", func(s snap) bool {
				if h := s.App.Voice.Hint; h != "" {
					why, _ := p.eval(`"now " + Math.round(performance.now()) + ": " + window.__micLog.join(", ")`)
					fmt.Printf("%s: the microphone, in ms: %v\n", v.name, why)
					fail("%s: no recording: %s", v.name, h)
				}
				return s.App.Voice.Seconds >= seconds
			})
		}
		off := func(after string) {
			got, err := p.eval(`JSON.stringify([window.__mics.length, window.__mics.flatMap((s) => s.getTracks()).filter((t) => t.readyState === "live").length])`)
			fmt.Printf("%s: %s: microphones [opened,live] %v %v\n", v.name, after, got, err)
			if err != nil || !strings.HasSuffix(fmt.Sprint(got), ",0]") {
				fail("%s: the microphone is on after %s", v.name, after)
			}
		}
		said := func(s snap) (n int) {
			for _, m := range s.App.Messages {
				if m.Role == "user" && m.Text == voiceText {
					n++
				}
			}
			return n
		}
		quiet := func(s snap) bool { return !s.App.Voice.Recording && len(s.App.Voice.Notes) == 0 }

		// Slid to the left, and taken away by the system: nothing.
		p.act(fmt.Sprintf("setDraft(%q)", voiceDraft))
		hold(0.5)
		p.press("Move", x-120, y, v.mobile)
		p.until("slid away", quiet)
		p.press("End", x-120, y, v.mobile)
		off("sliding left")
		if v.mobile {
			hold(0.5)
			p.press("Cancel", x, y, true)
			p.until("pointercancel", quiet)
			off("pointercancel")
		}

		// Held and let go.
		hold(3)
		p.shot("voice-"+v.name+"-recording.png", v.w, v.h)
		if s := p.state(); !s.App.Voice.Recording {
			fail("%s: the picture took longer than a recording: %+v", v.name, s.App.Voice)
		}
		p.press("End", x, y, v.mobile)
		p.until("turning into text", func(s snap) bool { return len(s.App.Voice.Notes) == 1 && s.App.Voice.Notes[0] == "turning" })
		off("letting go")
		p.shot("voice-"+v.name+"-turning.png", v.w, v.h)
		if s := p.state(); len(s.App.Voice.Notes) != 1 {
			fail("%s: the picture came after the text: %+v", v.name, s.App.Voice)
		}
		p.until("the message", func(s snap) bool { return quiet(s) && said(s) == 1 && !s.App.Running })
		p.shot("voice-"+v.name+"-sent.png", v.w, v.h)
		if s := p.state(); said(s) != 1 || s.App.Draft != voiceDraft {
			fail("%s: sent %d times, draft %q", v.name, said(s), s.App.Draft)
		}

		// Locked, then sent by the round button.
		hold(0.5)
		p.press("Move", x, y-90, v.mobile)
		p.until("locked", func(s snap) bool { return s.App.Voice.Locked })
		p.press("End", x, y-90, v.mobile)
		p.shot("voice-"+v.name+"-locked.png", v.w, v.h)
		if s := p.state(); !s.App.Voice.Recording {
			fail("%s: letting go ended a locked recording: %+v", v.name, s.App.Voice)
		}
		p.press("Start", x, y, v.mobile)
		p.press("End", x, y, v.mobile)
		p.until("the second message", func(s snap) bool { return quiet(s) && said(s) == 2 })
		off("the lock")

		// The browser runs with a flag that says yes for the user, whatever the
		// permission is. So the page itself gives the answer of a user who says no.
		if _, err := p.call("Runtime.evaluate", map[string]any{"expression": `navigator.mediaDevices.getUserMedia = () => Promise.reject(new DOMException("no", "NotAllowedError"))`}); err != nil {
			fail("%v", err)
		}
		p.press("Start", x, y, v.mobile)
		p.until("the refusal", func(s snap) bool { return strings.Contains(s.App.Voice.Hint, "blocked") })
		p.press("End", x, y, v.mobile)
		off("a refusal")
		if s := p.state(); said(s) != 2 || s.App.Draft != voiceDraft {
			fail("%s: in the end sent %d times, draft %q", v.name, said(s), s.App.Draft)
		}
		_, _ = p.call("Page.close", nil)
	}
}

func (c *cdp) permission(origin, setting string) {
	if _, err := c.call("Browser.setPermission", map[string]any{"origin": origin, "setting": setting, "permission": map[string]any{"name": "microphone"}}); err != nil {
		fail("%v", err)
	}
}

// press is one step of a press at x, y: Start, Move, End or Cancel.
func (c *cdp) press(step string, x, y float64, touch bool) {
	method, params := "Input.dispatchTouchEvent", map[string]any{"type": "touch" + step, "touchPoints": []any{}}
	switch {
	case !touch:
		method = "Input.dispatchMouseEvent"
		kind := map[string]string{"Start": "mousePressed", "Move": "mouseMoved", "End": "mouseReleased"}[step]
		params = map[string]any{"type": kind, "x": x, "y": y, "button": "left", "buttons": 1, "clickCount": 1}
	case step == "Start" || step == "Move":
		params["touchPoints"] = []any{map[string]any{"x": x, "y": y, "id": 1}}
	}
	if _, err := c.call(method, params); err != nil {
		fail("%v", err)
	}
	c.state() // draws a frame
}
