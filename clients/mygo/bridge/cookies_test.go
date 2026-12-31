package main

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"golang.org/x/net/websocket"
)

// withCookies sends a request with these koto_web values, in this order.
func (o *openSite) withCookies(values []string, secret, method, path, body string) (int, string) {
	o.t.Helper()
	r, _ := http.NewRequest(method, "http://"+o.host+path, strings.NewReader(body))
	r.Header.Set("Origin", "http://"+o.host)
	r.Header.Set("Sec-Fetch-Site", "same-origin")
	r.Header.Set("Cookie", cookieHeader(values))
	if secret != "" {
		r.Header.Set(secretHeader, secret)
	}
	resp, err := http.DefaultClient.Do(r)
	if err != nil {
		o.t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

func cookieHeader(values []string) string {
	return cookieName + "=" + strings.Join(values, "; "+cookieName+"=")
}

// wsWithCookies reports whether a socket with these cookies gets "ready".
func (o *openSite) wsWithCookies(values []string, secret string) bool {
	o.t.Helper()
	cfg, _ := websocket.NewConfig("ws://"+o.host+"/ws", "http://"+o.host)
	cfg.Header = http.Header{"Sec-Fetch-Site": {"same-origin"}, "Cookie": {cookieHeader(values)}}
	ws, err := websocket.DialConfig(cfg)
	if err != nil {
		return false
	}
	defer ws.Close()
	return prove(ws, secret)
}

// A cookie that a page on another port of this hostname has set does not shut a
// login out, whatever its value and place.
func TestForeignCookieDoesNotShutOut(t *testing.T) {
	defer func(d time.Duration) { authWait = d }(authWait)
	authWait = 300 * time.Millisecond
	o, _ := secretSite(t)
	a, other := o.session(), o.session() // other is the login of another browser
	ticketBody := `{"group":"g","path":"a.mp4"}`
	for name, values := range map[string][]string{
		"alone":                       {a.cookie},
		"foreign first":               {"x", a.cookie},
		"foreign last":                {a.cookie, "x"},
		"many first":                  append(strings.Split(strings.Repeat("x,y,", 10), ","), a.cookie),
		"another browser's first":     {other.cookie, a.cookie},
		"both, and a foreign between": {other.cookie, "x", a.cookie},
	} {
		t.Run(name, func(t *testing.T) {
			o := &openSite{t, o.auth, o.srv, o.host}
			if code, _ := o.withCookies(values, a.secret, "GET", filePath, ""); code != 200 {
				t.Errorf("/file: %d", code)
			}
			code, body := o.withCookies(values, a.secret, "POST", "/video/ticket", ticketBody)
			var tk struct{ Ticket string }
			if code != 200 || json.Unmarshal([]byte(body), &tk) != nil {
				t.Fatalf("/video/ticket: %d", code)
			}
			if code, _ := o.withCookies(values, "", "GET", videoPath+"&ticket="+tk.Ticket, ""); code != 200 {
				t.Errorf("/video: %d", code)
			}
			if !o.wsWithCookies(values, a.secret) {
				t.Error("/ws: refused")
			}
		})
	}
	// Several cookies open no more than one does.
	for name, c := range map[string]struct {
		values []string
		secret string
	}{
		"foreign only":     {[]string{"x", "y"}, a.secret},
		"no secret":        {[]string{a.cookie, other.cookie}, ""},
		"a wrong secret":   {[]string{a.cookie, other.cookie}, "x"},
		"cookie as secret": {[]string{a.cookie, other.cookie}, a.cookie},
	} {
		if code, _ := o.withCookies(c.values, c.secret, "GET", filePath, ""); code != 401 {
			t.Errorf("%s: /file %d, want 401", name, code)
		}
		if code, _ := o.withCookies(c.values, "", "GET", videoPath+"&ticket="+c.secret, ""); code != 401 {
			t.Errorf("%s: /video %d, want 401", name, code)
		}
		if o.wsWithCookies(c.values, c.secret) {
			t.Errorf("%s: /ws opened", name)
		}
	}
	// Logging out ends the login that asked, not the other one.
	if code, _ := o.withCookies([]string{other.cookie, a.cookie}, a.secret, "POST", "/logout", ""); code != 204 {
		t.Errorf("/logout: %d", code)
	}
	if o.auth.valid(a) || !o.auth.valid(other) {
		t.Error("/logout ended the wrong login")
	}
}
