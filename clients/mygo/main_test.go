//go:build !js

package main

import (
	"context"
	"fmt"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"koto/clients/mygo/backend"
	"koto/clients/mygo/backend/ws"
	"koto/clients/mygo/shell"
)

// proxy is what the page reaches: koto-web, or what is in its way.
type proxy struct {
	mu    sync.Mutex
	does  string // "gone", "502", "200", "hangs", "yes", "no"
	asked int
}

func (p *proxy) set(does string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.does = does
}

func (p *proxy) count() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.asked
}

func (p *proxy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	p.mu.Lock()
	does := p.does
	p.asked++
	p.mu.Unlock()
	switch does {
	case "gone":
		panic(http.ErrAbortHandler) // the connection breaks
	case "hangs":
		<-r.Context().Done()
	case "502":
		http.Error(w, "bad gateway", 502)
	case "200": // the page of a captive portal
		w.Write([]byte("<html>welcome</html>"))
	case "yes":
		if r.Header.Get("X-Koto-Secret") != "SECRET" {
			http.Error(w, "unauthorized", 401)
			return
		}
		http.Error(w, "group and path are required", 400)
	case "no":
		http.Error(w, "unauthorized", 401)
	}
}

type cell struct {
	mu sync.Mutex
	v  string
}

func (c *cell) Get() (string, error) { c.mu.Lock(); defer c.mu.Unlock(); return c.v, nil }
func (c *cell) Set(v string) error   { c.mu.Lock(); defer c.mu.Unlock(); c.v = v; return nil }
func (c *cell) Remove() error        { return c.Set("") }

type fetcher struct{ hc *http.Client }

func (f fetcher) Fetch(ctx context.Context, r ws.Request) (*ws.Response, error) {
	req, err := http.NewRequestWithContext(ctx, r.Method, r.URL, strings.NewReader(string(r.Body)))
	if err != nil {
		return nil, err
	}
	req.Header.Set("X-Koto-Secret", r.Secret)
	resp, err := f.hc.Do(req)
	if err != nil {
		return nil, err
	}
	return &ws.Response{StatusCode: resp.StatusCode, ContentLength: resp.ContentLength, Body: resp.Body}, nil
}

// siteLink is the browser's link over the real ws.Site.
type siteLink struct {
	ws.Site
	mu    sync.Mutex
	codes []string
}

func (l *siteLink) Login(_ context.Context, code string) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.codes = append(l.codes, code)
	return nil
}
func (l *siteLink) Backend(func(string)) backend.Backend { return nil }

// page is the freshly loaded app of a browser with a stored secret.
type page struct {
	t       *testing.T
	root    *root
	tt      *ui.Tester
	q       chan func()
	wake    chan struct{}
	proxy   *proxy
	cell    *cell
	link    *siteLink
	started int
	typed   []string // in the login fields; not for a log
}

func load(t *testing.T, does, pair string) *page {
	x := &page{t: t, q: make(chan func(), 64), wake: make(chan struct{}, 1), proxy: &proxy{does: does}, cell: &cell{v: "SECRET"}}
	srv := httptest.NewServer(x.proxy)
	jar, _ := cookiejar.New(nil)
	x.link = &siteLink{Site: ws.Site{Fetch: fetcher{&http.Client{Jar: jar}}, Base: srv.URL, Secrets: ws.NewSecrets(x.cell)}}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(func() { cancel(); srv.CloseClientConnections(); srv.Close() })
	x.root = &root{zoom: shell.NewZoom(shell.MemStore{})}
	x.root.check(ctx, x.link, x.wake, func(fn func()) { x.q <- fn }, pair, func() { x.started++ })
	x.tt = ui.NewTester(x.root.View, 390, 844)
	x.tt.Frame()
	return x
}

// until runs the UI thread until ok, for at most d.
func (x *page) until(what string, d time.Duration, ok func() bool) {
	x.t.Helper()
	end := time.After(d)
	for !ok() {
		select {
		case fn := <-x.q:
			fn()
			x.tt.Frame()
		case <-end:
			screen := fmt.Sprintf("%q", x.tt.Texts())
			for _, s := range x.typed {
				screen = strings.ReplaceAll(screen, s, "(typed)")
			}
			x.t.Fatalf("%s: not within %v; screen %s", what, d, screen)
		case <-time.After(5 * time.Millisecond):
		}
	}
}

func (x *page) shows(part string) bool {
	return slices.ContainsFunc(x.tt.Texts(), func(s string) bool { return strings.Contains(s, part) })
}

const retrying = "Can't reach koto, retrying"

// No answer is no logout: the screen says so, asks again by itself, and the app
// starts without a login when koto answers.
func TestNoAnswerKeepsTheLogin(t *testing.T) {
	for _, does := range []string{"gone", "502", "200"} {
		t.Run(does, func(t *testing.T) {
			t.Parallel()
			x := load(t, does, "")
			x.until("the retrying screen", 3*time.Second, func() bool { return x.shows(retrying) })
			x.until("the next try", 3*time.Second, func() bool { return x.proxy.count() >= 2 })
			if x.root.login != nil || x.started != 0 || x.cell.v != "SECRET" {
				t.Fatalf("login screen %v, started %d, secret %q", x.root.login != nil, x.started, x.cell.v)
			}
			x.proxy.set("yes")
			x.until("the app", 5*time.Second, func() bool { return x.started == 1 })
			if x.root.login != nil || x.cell.v != "SECRET" {
				t.Errorf("login screen %v, secret %q", x.root.login != nil, x.cell.v)
			}
		})
	}
}

func TestOnlyANoShowsTheLogin(t *testing.T) {
	x := load(t, "502", "a3f9c1")
	x.until("the retrying screen", 3*time.Second, func() bool { return x.shows(retrying) })
	if len(x.link.codes) != 0 || !x.shows("pairing link") {
		t.Errorf("codes sent %q, screen %q", x.link.codes, x.tt.Texts())
	}
	x.root.pair("b4a0d2") // a newer link, opened in the waiting page
	x.proxy.set("no")
	x.until("the login screen", 5*time.Second, func() bool { return x.root.login != nil })
	x.until("the pairing link's login", 3*time.Second, func() bool { return x.started == 1 })
	if !slices.Equal(x.link.codes, []string{"b4a0d2"}) {
		t.Errorf("codes sent %q", x.link.codes)
	}
	if x.cell.v != "" {
		t.Errorf("a refused secret is kept: %q", x.cell.v)
	}
}

func TestNoWithoutALinkWaitsForACode(t *testing.T) {
	x := load(t, "no", "")
	x.until("the login screen", 3*time.Second, func() bool { return x.root.login != nil })
	x.tt.Frame()
	if x.shows(retrying) || x.started != 0 || !x.shows("koto web pair") {
		t.Errorf("started %d, screen %q", x.started, x.tt.Texts())
	}
}

// The browser comes online, or the page is shown: a hanging try, or the wait
// for the next, is cut.
func TestWakeAsksAtOnce(t *testing.T) {
	x := load(t, "hangs", "")
	x.until("the first try", 3*time.Second, func() bool { return x.proxy.count() == 1 })
	x.proxy.set("502")
	x.wake <- struct{}{}
	x.until("the try after the hanging one", 500*time.Millisecond, func() bool { return x.shows(retrying) })
	x.proxy.set("yes")
	x.wake <- struct{}{}
	x.until("the app", 500*time.Millisecond, func() bool { return x.started == 1 })
}
