//go:build !js

package ws

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/net/websocket"
)

// authBridge is koto-web's side of a login, as bridge/secret.go has it: cookie
// and secret of one session or 401, and "ready" after the first frame.
type authBridge struct {
	srv *httptest.Server

	mu       sync.Mutex
	n        int
	sessions map[string]string // cookie -> secret
	socks    map[*websocket.Conn]string
	seen     []string // URLs asked for
	dials    int
	mute     bool // take sockets and never answer
}

func newAuthBridge(t *testing.T) *authBridge {
	b := &authBridge{sessions: map[string]string{}, socks: map[*websocket.Conn]string{}}
	cookie := func(r *http.Request) string {
		if c, err := r.Cookie("koto_web"); err == nil {
			return c.Value
		}
		return ""
	}
	whole := func(r *http.Request) bool {
		b.mu.Lock()
		defer b.mu.Unlock()
		s := b.sessions[cookie(r)]
		return s != "" && s == r.Header.Get("X-Koto-Secret")
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/auth", func(w http.ResponseWriter, r *http.Request) {
		var q struct{ Code string }
		if json.NewDecoder(r.Body).Decode(&q); q.Code != "good" {
			http.Error(w, "unauthorized", 401)
			return
		}
		b.mu.Lock()
		b.n++
		c, s := fmt.Sprintf("cookie%d", b.n), fmt.Sprintf("SECRET%d", b.n)
		b.sessions[c] = s
		b.mu.Unlock()
		http.SetCookie(w, &http.Cookie{Name: "koto_web", Value: c, Path: "/"})
		fmt.Fprintf(w, `{"secret":%q}`, s)
	})
	mux.HandleFunc("/file", func(w http.ResponseWriter, r *http.Request) {
		if !whole(r) {
			http.Error(w, "unauthorized", 401)
			return
		}
		http.Error(w, "group and path are required", 400)
	})
	mux.HandleFunc("/logout", func(w http.ResponseWriter, r *http.Request) {
		if !whole(r) {
			http.Error(w, "unauthorized", 401)
			return
		}
		b.end(cookie(r))
		w.WriteHeader(204)
	})
	mux.HandleFunc("/ws", func(w http.ResponseWriter, r *http.Request) {
		c := cookie(r)
		b.mu.Lock()
		b.dials++
		want, mute := b.sessions[c], b.mute
		b.mu.Unlock()
		if want == "" {
			http.Error(w, "unauthorized", 401)
			return
		}
		websocket.Server{Handler: func(ws *websocket.Conn) {
			var f struct{ T, Secret string }
			if websocket.JSON.Receive(ws, &f) != nil || mute || f.T != "auth" || f.Secret != want {
				return
			}
			b.mu.Lock()
			b.socks[ws] = c
			b.mu.Unlock()
			_ = websocket.Message.Send(ws, `{"t":"ready"}`)
			for websocket.JSON.Receive(ws, &f) == nil {
				if f.T == "list" {
					_ = websocket.Message.Send(ws, groupsFrame)
				}
			}
		}}.ServeHTTP(w, r)
	})
	b.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b.mu.Lock()
		b.seen = append(b.seen, r.URL.String())
		b.mu.Unlock()
		mux.ServeHTTP(w, r)
	}))
	t.Cleanup(func() { b.srv.CloseClientConnections(); b.srv.Close() })
	return b
}

// end deletes a session and closes its sockets; "" is all of them.
func (b *authBridge) end(cookie string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for c := range b.sessions {
		if cookie == "" || c == cookie {
			delete(b.sessions, c)
		}
	}
	for ws, c := range b.socks {
		if cookie == "" || c == cookie {
			_ = ws.Close()
			delete(b.socks, ws)
		}
	}
}

// memCell is a localStorage; blocked, every call fails.
type memCell struct {
	mu      sync.Mutex
	v       string
	blocked bool
}

var errBlocked = errors.New("blocked")

func (c *memCell) Get() (string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.blocked {
		return "", errBlocked
	}
	return c.v, nil
}

func (c *memCell) Set(v string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.blocked {
		return errBlocked
	}
	c.v = v
	return nil
}

func (c *memCell) Remove() error { return c.Set("") }

// browser is one browser: the cookies and the storage its tabs share.
type browser struct {
	t    *testing.T
	b    *authBridge
	jar  http.CookieJar
	cell *memCell
}

func newBrowser(t *testing.T, b *authBridge) *browser {
	jar, _ := cookiejar.New(nil)
	return &browser{t: t, b: b, jar: jar, cell: &memCell{}}
}

// load is a fresh page: nothing of an earlier one's memory is left.
func (br *browser) load() Site {
	return Site{Fetch: HTTPFetcher(&http.Client{Jar: br.jar}), Base: br.b.srv.URL, Secrets: NewSecrets(br.cell)}
}

func (br *browser) loggedIn(s Site, want bool) {
	br.t.Helper()
	if in, err := s.LoggedIn(context.Background()); err != nil || in != want {
		br.t.Fatalf("logged in %v (%v), want %v", in, err, want)
	}
}

func (br *browser) login(s Site) {
	br.t.Helper()
	if err := s.Login(context.Background(), "good"); err != nil {
		br.t.Fatal(err)
	}
	br.loggedIn(s, true)
}

// open runs the app of a page. out gets one value when it is logged out.
func (br *browser) open(s Site) (c *Client, out chan struct{}) {
	br.t.Helper()
	out = make(chan struct{}, 8)
	u, _ := url.Parse(s.Base)
	d := func(ctx context.Context) (Conn, error) {
		h := http.Header{}
		for _, k := range br.jar.Cookies(u) {
			h.Add("Cookie", k.String())
		}
		return NativeDialer(WSURL(s.Base), s.Base, h)(ctx)
	}
	c = New(s.Dial(d), Options{MinBackoff: time.Millisecond, MaxBackoff: 5 * time.Millisecond, OnLoggedOut: func() { out <- struct{}{} }})
	br.t.Cleanup(func() { _ = c.Close() })
	return c, out
}

func (br *browser) works(c *Client) {
	br.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if g, err := c.Groups(ctx); err != nil || len(g) != 1 {
		br.t.Fatalf("groups %v, %v", g, err)
	}
}

// ends waits for the login screen's cue, and that the page dials no more.
func (br *browser) ends(c *Client, out chan struct{}) {
	br.t.Helper()
	select {
	case <-out:
	case <-time.After(5 * time.Second):
		br.t.Fatal("not told that it is logged out")
	}
	br.b.mu.Lock()
	n := br.b.dials
	br.b.mu.Unlock()
	time.Sleep(50 * time.Millisecond)
	br.b.mu.Lock()
	defer br.b.mu.Unlock()
	if br.b.dials != n || len(out) != 0 {
		br.t.Errorf("%d more dials and %d more cues after the end", br.b.dials-n, len(out))
	}
	if _, err := c.Groups(context.Background()); !errors.Is(err, ErrClosed) {
		br.t.Errorf("Groups after the end: %v", err)
	}
}

// A login lasts over a reload and in a second tab; a logout in one tab ends
// both and leaves no secret.
func TestLoginTabsLogout(t *testing.T) {
	var logs bytes.Buffer
	was := log.Writer()
	log.SetOutput(&logs)
	defer log.SetOutput(was)
	b := newAuthBridge(t)
	br := newBrowser(t, b)
	one := br.load()
	br.loggedIn(one, false)
	if err := one.Login(context.Background(), "bad"); !errors.Is(err, ErrBadCode) || br.cell.v != "" {
		t.Fatalf("bad code: %v, stored %q", err, br.cell.v)
	}
	br.login(one)
	one = br.load() // reload
	br.loggedIn(one, true)
	two := br.load()
	br.loggedIn(two, true)
	c1, out1 := br.open(one)
	c2, out2 := br.open(two)
	br.works(c1)
	br.works(c2)
	if err := two.Logout(context.Background()); err != nil {
		t.Fatal(err)
	}
	for _, out := range []chan struct{}{out1, out2} { // ends counts the dials of both
		select {
		case v := <-out:
			out <- v
		case <-time.After(5 * time.Second):
			t.Fatal("a tab is not told that it is logged out")
		}
	}
	br.ends(c1, out1)
	br.ends(c2, out2)
	if br.cell.v != "" {
		t.Errorf("still stored: %q", br.cell.v)
	}
	br.loggedIn(br.load(), false)
	b.mu.Lock()
	defer b.mu.Unlock()
	if s := strings.Join(b.seen, "\n") + logs.String(); strings.Contains(s, "SECRET") {
		t.Errorf("the secret is in a URL or the log:\n%s", s)
	}
}

// A secret the bridge does not know, after "log out everywhere" or an update:
// dropped, and the login screen instead of dialling for ever.
func TestStaleSecret(t *testing.T) {
	b := newAuthBridge(t)
	br := newBrowser(t, b)
	s := br.load()
	br.login(s)
	c, out := br.open(s)
	br.works(c)
	b.end("")
	br.ends(c, out)
	if br.cell.v != "" {
		t.Errorf("still stored: %q", br.cell.v)
	}
	// The cookie is replaced by another server on the host: the same.
	s = br.load()
	br.login(s)
	u, _ := url.Parse(s.Base)
	br.jar.SetCookies(u, []*http.Cookie{{Name: "koto_web", Value: "planted", Path: "/"}})
	br.loggedIn(br.load(), false)
}

// Another tab logged in again: its secret is not dropped with the stale one,
// and this tab goes on with it.
func TestStaleSecretOfOneTab(t *testing.T) {
	b := newAuthBridge(t)
	br := newBrowser(t, b)
	old := br.load()
	br.cell.blocked = true // this tab could not store its secret
	br.login(old)
	br.cell.blocked = false
	fresh := br.load()
	br.login(fresh)
	br.loggedIn(old, true)
	if old.Secrets.Load() != fresh.Secrets.Load() || br.cell.v == "" {
		t.Error("the tabs do not share the new login")
	}
	fresh.Secrets.Drop("SECRET1")
	br.loggedIn(fresh, true)
}

// Without localStorage the login lasts until the reload.
func TestBlockedStorage(t *testing.T) {
	b := newAuthBridge(t)
	br := newBrowser(t, b)
	br.cell.blocked = true
	s := br.load()
	br.loggedIn(s, false)
	br.login(s)
	c, out := br.open(s)
	br.works(c)
	br.loggedIn(br.load(), false) // the reload, or a second tab
	br.loggedIn(s, true)
	if err := s.Logout(context.Background()); err != nil {
		t.Fatal(err)
	}
	br.ends(c, out)
	br.loggedIn(s, false)
}

// A lost connection is no logout: the secret stays and the client dials on.
func TestDropIsNoLogout(t *testing.T) {
	b := newAuthBridge(t)
	br := newBrowser(t, b)
	s := br.load()
	br.login(s)
	b.mu.Lock()
	b.mute = true
	b.mu.Unlock()
	c, out := br.open(s)
	time.Sleep(50 * time.Millisecond)
	b.mu.Lock()
	n := b.dials
	b.mute = false
	b.mu.Unlock()
	br.works(c)
	if n < 2 || len(out) != 0 || br.cell.v == "" {
		t.Errorf("%d dials, %d cues, stored %q", n, len(out), br.cell.v)
	}
}
