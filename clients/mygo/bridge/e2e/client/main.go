// Command client is the Go WebSocket test client of e2e.sh. It logs in with
// the bridge's one-time code, checks the auth gate (the cookie alone must open
// nothing), then drives the contract: list (groups must contain -group),
// sub + send (msg user, delta, msg assistant with the deltas' id, turn
// running/idle, usage). Prints
// CLIENT PASS and exits 0, or prints FAIL lines and exits 1.
package main

import (
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"net/http"
	"os"
	"strings"
	"time"

	"golang.org/x/net/websocket"
)

type frame map[string]any

func (f frame) s(k string) string { v, _ := f[k].(string); return v }

func main() {
	base := flag.String("base", "http://127.0.0.1:7414", "bridge base URL")
	code := flag.String("code", "", "one-time login code")
	group := flag.String("group", "tg", "test group")
	session := flag.String("session", "web", "test session")
	want := flag.String("want", "PONG from the e2e guest", "assistant reply the daemon half plays")
	flag.Parse()
	bad := 0
	fail := func(f string, a ...any) { bad++; fmt.Printf("FAIL: "+f+"\n", a...) }
	ok := func(f string, a ...any) { fmt.Printf("ok   "+f+"\n", a...) }
	die := func(f string, a ...any) { fmt.Printf("FAIL: "+f+"\n", a...); os.Exit(1) }
	check := func(c bool, what string) {
		if c {
			ok("%s", what)
		} else {
			fail("%s", what)
		}
	}
	hc := &http.Client{Timeout: 10 * time.Second}
	wsURL := "ws" + strings.TrimPrefix(*base, "http") + "/ws"

	// ---- auth gate ---------------------------------------------------------
	if r, err := hc.Get(*base + "/file?group=x&path=y"); err != nil || r.StatusCode != 401 {
		fail("/file without cookie: %v %v, want 401", status(r), err)
	} else {
		r.Body.Close()
		ok("/file without cookie -> 401")
	}
	if _, err := dial(wsURL, *base, "", ""); err == nil {
		fail("/ws without cookie was accepted")
	} else {
		ok("/ws without cookie refused (%v)", err)
	}
	cookie, secret := login(hc, *base, *code)
	if cookie == "" || secret == "" {
		die("login with the one-time code failed")
	}
	ok("POST /auth -> koto_web cookie and secret")
	if c, s := login(hc, *base, *code); c != "" || s != "" {
		fail("the one-time code worked twice")
	} else {
		ok("the one-time code is single use")
	}
	if _, err := dial(wsURL, "http://evil.example", cookie, secret); err == nil {
		fail("/ws with a foreign Origin was accepted")
	} else {
		ok("/ws with a foreign Origin refused")
	}
	if _, err := dial(wsURL, *base, cookie, strings.Repeat("0", len(secret))); err == nil {
		fail("/ws with the cookie and a wrong secret was accepted")
	} else {
		ok("/ws with the cookie and a wrong secret refused (%v)", err)
	}
	for s, want := range map[string]int{"": 401, secret: 400} { // 400: logged in, no path given
		got := fileStatus(hc, *base, cookie, s)
		check(got == want, fmt.Sprintf("/file with the cookie, secret %v -> %d, want %d", s != "", got, want))
	}
	ws, err := dial(wsURL, *base, cookie, secret)
	if err != nil {
		die("dial /ws: %v", err)
	}
	defer ws.Close()
	frames := make(chan frame, 256)
	go func() {
		defer close(frames)
		for {
			var raw string
			if err := websocket.Message.Receive(ws, &raw); err != nil {
				return
			}
			var f frame
			if json.Unmarshal([]byte(raw), &f) != nil {
				fmt.Printf("bad json frame: %.200s\n", raw)
				continue
			}
			fmt.Printf("  <- %.240s\n", raw)
			frames <- f
		}
	}()
	tx := func(v frame) {
		b, _ := json.Marshal(v)
		fmt.Printf("  -> %s\n", b)
		if err := websocket.Message.Send(ws, string(b)); err != nil {
			die("ws send: %v", err)
		}
	}
	next := func(d time.Duration) (frame, bool) {
		select {
		case f, open := <-frames:
			return f, open
		case <-time.After(d):
			return nil, false
		}
	}

	// ---- unknown frame ignored, then list -----------------------------------
	tx(frame{"t": "e2e-unknown-kind", "x": 1})
	tx(frame{"t": "list"})
	found := false
	for dl := time.Now().Add(15 * time.Second); time.Now().Before(dl) && !found; {
		f, open := next(time.Until(dl))
		if !open {
			break
		}
		switch f.s("t") {
		case "groups":
			gs, _ := f["groups"].([]any)
			for _, g := range gs {
				if m, _ := g.(map[string]any); m != nil && m["name"] == *group {
					found = true
				}
			}
		case "err":
			fail("err frame after list: %s", f.s("msg"))
		}
	}
	if found {
		ok("list -> groups contains %q (unknown frame was ignored)", *group)
	} else {
		fail("list: no groups frame containing %q", *group)
	}

	// ---- sub + send -----------------------------------------------------------
	tx(frame{"t": "sub", "group": *group, "session": *session})
	time.Sleep(500 * time.Millisecond)
	prompt := "ping from the koto-web e2e client"
	tx(frame{"t": "send", "group": *group, "session": *session, "text": prompt})
	var (
		userMsg, running, idle, usage bool
		deltas                        int
		deltaID, deltaText, asstID    string
		asstText                      string
	)
	for dl := time.Now().Add(60 * time.Second); time.Now().Before(dl) && !usage; {
		f, open := next(time.Until(dl))
		if !open {
			break
		}
		if t := f.s("t"); t != "groups" && t != "inbox" && t != "err" && (f.s("group") != *group || f.s("session") != *session) {
			fail("frame for the wrong group/session: %v", f)
			continue
		}
		switch f.s("t") {
		case "turn":
			if f.s("state") == "running" {
				running = true
			} else if f.s("state") == "idle" {
				idle = true
			}
		case "msg":
			switch f.s("role") {
			case "user":
				userMsg = userMsg || strings.Contains(f.s("text"), prompt)
			case "assistant":
				asstID, asstText = f.s("id"), f.s("text")
			}
		case "delta":
			deltas++
			if deltaID == "" {
				deltaID = f.s("id")
			}
			if f.s("id") == deltaID {
				deltaText += f.s("text")
			}
		case "usage":
			usage = true
			if in, _ := f["tokens_in"].(float64); in != 20000 {
				fail("usage tokens_in=%v, want 20000", f["tokens_in"])
			}
			if out, _ := f["tokens_out"].(float64); out != 42 {
				fail("usage tokens_out=%v, want 42", f["tokens_out"])
			}
		case "err":
			fail("err frame: %s", f.s("msg"))
		}
	}
	check(userMsg, "msg role=user echoes the prompt")
	check(running, "turn running")
	check(deltas >= 1, fmt.Sprintf("delta frames while streaming (%d, text %q)", deltas, deltaText))
	check(asstText == *want, fmt.Sprintf("msg role=assistant text %q", asstText))
	check(asstID != "" && asstID == deltaID, fmt.Sprintf("assistant msg id %q == delta id %q", asstID, deltaID))
	check(deltaText != "" && strings.HasPrefix(*want, deltaText), "concatenated deltas are a prefix of the reply")
	check(idle, "turn idle")
	check(usage, "usage frame present")

	// ---- history (same session, replayed from the daemon) -------------------
	tx(frame{"t": "history", "group": *group, "session": *session})
	hist := false
	for dl := time.Now().Add(10 * time.Second); time.Now().Before(dl) && !hist; {
		f, open := next(time.Until(dl))
		if !open {
			break
		}
		hist = f.s("t") == "msg" && f.s("role") == "assistant" && f.s("text") == *want
	}
	check(hist, "history replays the assistant msg")

	if bad > 0 {
		fmt.Printf("CLIENT FAIL (%d)\n", bad)
		os.Exit(1)
	}
	fmt.Println("CLIENT PASS")
}

func status(r *http.Response) any {
	if r == nil {
		return nil
	}
	r.Body.Close()
	return r.StatusCode
}

// fileStatus is what GET /file without a path answers: 401 is no login.
func fileStatus(hc *http.Client, base, cookie, secret string) int {
	req, _ := http.NewRequest(http.MethodGet, base+"/file", nil)
	req.Header.Set("Cookie", cookie)
	if secret != "" {
		req.Header.Set("X-Koto-Secret", secret)
	}
	r, err := hc.Do(req)
	if err != nil {
		return 0
	}
	r.Body.Close()
	return r.StatusCode
}

// login posts the code; returns "koto_web=<v>" and the secret of the answer,
// or "" for both on any failure.
func login(hc *http.Client, base, code string) (cookie, secret string) {
	body, _ := json.Marshal(map[string]string{"code": code})
	req, _ := http.NewRequest(http.MethodPost, base+"/auth", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Origin", base)
	r, err := hc.Do(req)
	if err != nil {
		return "", ""
	}
	defer r.Body.Close()
	var a struct{ Secret string }
	if r.StatusCode != http.StatusOK || json.NewDecoder(r.Body).Decode(&a) != nil {
		return "", ""
	}
	for _, c := range r.Cookies() {
		if c.Name == "koto_web" && c.HttpOnly && c.Secure && c.SameSite == http.SameSiteStrictMode {
			return c.Name + "=" + c.Value, a.Secret
		}
	}
	return "", ""
}

// dial opens a socket and proves the secret; the bridge answers "ready".
func dial(wsURL, origin, cookie, secret string) (*websocket.Conn, error) {
	cfg, err := websocket.NewConfig(wsURL, origin)
	if err != nil {
		return nil, err
	}
	if cookie != "" {
		cfg.Header.Set("Cookie", cookie)
	}
	ws, err := websocket.DialConfig(cfg)
	if err != nil {
		return nil, err
	}
	var f frame
	_ = ws.SetDeadline(time.Now().Add(10 * time.Second))
	if err = websocket.JSON.Send(ws, frame{"t": "auth", "secret": secret}); err == nil {
		err = websocket.JSON.Receive(ws, &f)
	}
	if err == nil && f.s("t") != "ready" {
		err = fmt.Errorf("the first frame is %q, want ready", f.s("t"))
	}
	if err != nil {
		ws.Close()
		return nil, err
	}
	return ws, ws.SetDeadline(time.Time{})
}
