//go:build !js

package main

import (
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// The voice flows (E2E_ONLY=voice of run.sh): a real clip of speech goes in at
// Chromium's microphone, and what comes out is a prompt in the daemon. Between
// them are the client, koto-web, the daemon, and koto-voice in its jail with the
// real model. On a phone's screen with touch input.
var (
	voiceFrom = flag.String("voice-from", "", "directory with the helper and the model")
	voiceTo   = flag.String("voice-to", "", "directory where the daemon looks for them, empty at first")
	voiceSecs = flag.Float64("voice-seconds", 0, "how long to talk: the length of the clip")
	voiceWant = flag.String("voice-want", "", "what the clip says, lower case, without punctuation")
)

// micSpy counts the microphones the page opens and those still on.
const micSpy = `(() => { const m = navigator.mediaDevices; if (!m) return; const g = m.getUserMedia.bind(m); window.__mics = [];
m.getUserMedia = async (c) => { const s = await g(c); window.__mics.push(s); return s; }; })();`

func (c *cdp) mics() (string, error) {
	v, err := c.eval(`window.__mics.length + " opened, " + window.__mics.flatMap((s) => s.getTracks()).filter((t) => t.readyState === "live").length + " on"`)
	return fmt.Sprint(v), err
}

func (c *cdp) finger(typ string, x, y float64) error {
	points := []map[string]any{}
	if typ == "touchStart" {
		points = append(points, map[string]any{"x": x, "y": y, "id": 1})
	}
	_, err := c.call("Input.dispatchTouchEvent", map[string]any{"type": typ, "touchPoints": points})
	return err
}

// words leaves what was said: commas and capitals are the model's choice.
func words(s string) string {
	return strings.Join(strings.FieldsFunc(strings.ToLower(s), func(r rune) bool { return r != '\'' && (r < 'a' || r > 'z') }), " ")
}

func loadavg() string {
	b, _ := os.ReadFile("/proc/loadavg")
	return strings.Join(strings.Fields(string(b))[:3], " ")
}

func voiceFlows(c *cdp, ref, sess string) error {
	// The user said yes to this page's microphone before. Without that the first
	// hold is the browser's question, which records nothing (shell/voice.go).
	site, err := c.eval(`location.origin`)
	if err == nil {
		_, err = c.call("Browser.setPermission", map[string]any{"origin": site, "setting": "granted", "permission": map[string]any{"name": "microphone"}})
	}
	if err != nil {
		return err
	}
	if _, err := c.call("Page.addScriptToEvaluateOnNewDocument", map[string]any{"source": micSpy}); err != nil {
		return err
	}
	if err := c.viewport(390, 844, 2, true); err != nil {
		return err
	}
	send := func() (x, y float64, err error) { // a page as a user opens it, and its send button
		if err = c.reloadTo(ref, sess); err == nil {
			err = c.act("window.__kotoE2E.measureLayout()")
		}
		if err == nil {
			x, y, err = c.button("send")
		}
		return
	}

	err = func() error {
		x, y, err := send()
		if err != nil {
			return err
		}
		if err := c.finger("touchStart", x, y); err != nil {
			return err
		}
		time.Sleep(2 * time.Second)
		st, err := c.state()
		if err != nil {
			return err
		}
		if err := c.finger("touchEnd", x, y); err != nil {
			return err
		}
		mics, err := c.mics()
		if err != nil || st.App.Voice != nil || mics != "0 opened, 0 on" {
			return fmt.Errorf("without an engine: voice %+v, microphones %s, %v", st.App.Voice, mics, err)
		}
		_, err = c.shot("voice-none.png", time.Second)
		return err
	}()
	flow("voice-none", err, "no helper and no model: holding the button 2 s records nothing, no microphone was opened")

	err = func() error {
		// What `koto voice install` leaves. Nothing restarts.
		for name, mode := range map[string]os.FileMode{"koto-voice": 0o755, "ggml-base.en-q5_1.bin": 0o644} {
			b, err := os.ReadFile(filepath.Join(*voiceFrom, name))
			if err != nil {
				return err
			}
			to := filepath.Join(*voiceTo, name)
			if err := os.WriteFile(to, b, mode); err != nil {
				return err
			}
			if err := os.Chmod(to, mode); err != nil { // whatever the umask is
				return err
			}
		}
		x, y, err := send()
		if err != nil {
			return err
		}
		if _, err = c.until("an engine", 20*time.Second, func(s state) bool { return s.App.Voice != nil }); err != nil {
			return err
		}
		logf("voice: finger down, load %s", loadavg())
		if err := c.finger("touchStart", x, y); err != nil {
			return err
		}
		st, err := c.until("a recording of the clip", 60*time.Second, func(s state) bool {
			return s.App.Voice.Seconds >= *voiceSecs || s.App.Voice.Hint != ""
		})
		if err != nil || !st.App.Voice.Recording {
			return fmt.Errorf("no recording: %+v, %v", st.App.Voice, err)
		}
		if _, err := c.shot("voice-recording.png", 0); err != nil {
			return err
		}
		up, was := time.Now(), loadavg()
		if err := c.finger("touchEnd", x, y); err != nil {
			return err
		}
		logf("voice: finger up after %.1f s of recording", st.App.Voice.Seconds)
		said := func(s state) (all []string) {
			for _, m := range s.App.Messages {
				if m.Role == "user" {
					all = append(all, m.Text)
				}
			}
			return all
		}
		st, err = c.until("the message", 100*time.Second, func(s state) bool {
			return len(said(s)) > 0 || (!s.App.Voice.Recording && s.App.Voice.Hint != "")
		})
		took := time.Since(up)
		if err != nil {
			return err
		}
		if len(said(st)) == 0 {
			return fmt.Errorf("nothing was sent: %+v", st.App.Voice)
		}
		got, err := waitReceived("prompt", "", 1)
		if err != nil {
			return err
		}
		logf("voice: finger up to message %.1f s, load %s before and %s after", took.Seconds(), was, loadavg())
		logf("voice: the daemon got %q for %s/%s", got.Got, got.Group, got.Session)
		if words(got.Got) != *voiceWant {
			return fmt.Errorf("the prompt has other words than the clip:\n got %s\nwant %s", words(got.Got), *voiceWant)
		}
		st, err = c.until("the reply", 60*time.Second, func(s state) bool {
			return !s.App.Running && strings.Contains(s.raw, *reply1)
		})
		if err != nil {
			return err
		}
		if all := said(st); len(all) != 1 || all[0] != got.Got {
			return fmt.Errorf("the chat shows %q, the daemon got %q", all, got.Got)
		}
		mics, err := c.mics()
		if err != nil || mics != "1 opened, 0 on" {
			return fmt.Errorf("microphones in the end: %s, %v", mics, err)
		}
		if _, err := waitReceived("prompt", "", 1); err != nil {
			return err
		}
		_, err = c.shot("voice-sent.png", time.Second)
		return err
	}()
	flow("voice", err, "files put there, page loaded again: the clip held and let go is one prompt in the daemon with the clip's words, the agent replied, the microphone is off")
	return nil
}
