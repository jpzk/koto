//go:build !js

package main

import (
	"fmt"
	"os"
	"strings"
	"syscall"
	"time"
)

const codeMark = "koto-web login code"

// bridgeCodes returns every code koto-web has printed to its stdout.
func bridgeCodes() ([]string, error) {
	b, err := os.ReadFile(*codes)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, l := range strings.SplitAfter(string(b), "\n") {
		if strings.HasPrefix(l, codeMark) && strings.HasSuffix(l, "\n") {
			out = append(out, strings.TrimSpace(l[strings.LastIndex(l, ": ")+2:]))
		}
	}
	return out, nil
}

// newCode has koto-web make a new code (SIGHUP) and returns it.
func newCode() (string, error) {
	old, err := bridgeCodes()
	if err != nil {
		return "", err
	}
	if err := syscall.Kill(*pid, syscall.SIGHUP); err != nil {
		return "", err
	}
	for range 100 {
		cs, err := bridgeCodes()
		if err != nil {
			return "", err
		}
		if len(cs) > len(old) {
			return cs[len(cs)-1], nil
		}
		time.Sleep(100 * time.Millisecond)
	}
	return "", fmt.Errorf("no new code after SIGHUP")
}

// typedLogin drops the session, makes a new code and logs in by clicking the
// field, typing the code as a person reads it and pressing Enter.
func (c *cdp) typedLogin(inApp func(state) bool) (state, error) {
	if _, err := c.call("Network.clearBrowserCookies", nil); err != nil {
		return state{}, err
	}
	code, err := newCode()
	if err != nil {
		return state{}, err
	}
	if len(code) != 6 {
		return state{}, fmt.Errorf("the code has %d characters, want 6", len(code))
	}
	if _, err := c.call("Page.navigate", map[string]any{"url": *appURL}); err != nil {
		return state{}, err
	}
	shown := func(s state) bool { return s.Screen == "login" && s.LoginField[2] > 0 }
	if _, err := c.until("the login screen", 120*time.Second, shown); err != nil {
		return state{}, err
	}
	if _, err := c.shot("desktop-login.png", 1500*time.Millisecond); err != nil {
		return state{}, err
	}
	if err := c.viewport(320, 640, 2, true); err != nil {
		return state{}, err
	}
	if _, err := c.shot("mobile-login.png", 1500*time.Millisecond); err != nil {
		return state{}, err
	}
	st, err := c.until("the login screen at 320", 10*time.Second, shown)
	if err != nil {
		return state{}, err
	}
	if r := st.LoginField; r[0] < 0 || r[0]+r[2] > 320 {
		return state{}, fmt.Errorf("the code field %v does not fit 320 px", r)
	}
	if err := c.viewport(1280, 800, 1, false); err != nil {
		return state{}, err
	}
	time.Sleep(time.Second)
	if st, err = c.until("the login screen at 1280", 10*time.Second, shown); err != nil {
		return state{}, err
	}
	r := st.LoginField
	if err := c.press(r[0]+r[2]/2, r[1]+r[3]/2, false); err != nil {
		return state{}, err
	}
	time.Sleep(300 * time.Millisecond)
	if err := c.typeText(code[:3] + " " + code[3:]); err != nil {
		return state{}, err
	}
	if err := c.enter(false); err != nil {
		return state{}, err
	}
	return c.until("the app after login", 30*time.Second, inApp)
}
