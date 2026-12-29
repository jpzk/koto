//go:build js

package main

import (
	"context"
	"net/url"
	"strconv"
	"strings"
	"syscall/js"
	"time"

	"koto/clients/mygo/backend"
	"koto/clients/mygo/backend/mock"
	"koto/clients/mygo/backend/ws"
)

// bridgeLink talks to the koto-web bridge that served the page. Requests
// are same-origin, so the HttpOnly koto_web cookie rides along; the site adds
// the secret half of the login.
type bridgeLink struct {
	site  ws.Site
	mock  bool
	long  bool // ?inbox=long: the mock starts with mock.LongInbox (layout checks)
	list  bool // ?list=long: the mock starts with its layout sessions (layout checks)
	high  bool // ?usage=high: mock.Options.HighUsage
	pics  bool // ?images=1: mock.Options.Pictures
	links bool // ?links=1: mock.Options.Links
	chat  int  // ?long=5000: mock.Options.Long
	held  bool // ?turn=held: a turn runs until it is interrupted (mock.Options.Hold)
}

func newLink() link {
	loc := js.Global().Get("location")
	q, _ := url.ParseQuery(strings.TrimPrefix(loc.Get("search").String(), "?"))
	chat, _ := strconv.Atoi(q.Get("long"))
	site := ws.Site{Fetch: ws.BrowserFetch, Base: loc.Get("origin").String(), Secrets: ws.NewSecrets(secretCell{})}
	return bridgeLink{site: site, mock: q.Get("mock") == "1", long: q.Get("inbox") == "long", list: q.Get("list") == "long", high: q.Get("usage") == "high", pics: q.Get("images") == "1", links: q.Get("links") == "1", held: q.Get("turn") == "held", chat: min(chat, 20000)}
}

func (b bridgeLink) LoggedIn(ctx context.Context) (bool, error) {
	if b.mock {
		return true, nil
	}
	return b.site.LoggedIn(ctx)
}

func (b bridgeLink) Login(ctx context.Context, code string) error {
	return b.site.Login(ctx, code)
}

func (b bridgeLink) Logout(ctx context.Context) error {
	if b.mock {
		return nil
	}
	if err := b.site.Logout(ctx); err != nil {
		return err
	}
	// A fresh load drops the socket and the app state and lands on the
	// login screen (the cookie and the secret are gone).
	js.Global().Get("location").Call("reload")
	return nil
}

func (b bridgeLink) Backend(state func(string)) backend.Backend {
	if b.mock {
		state("mock backend")
		opt := mock.Options{Delay: 60 * time.Millisecond, LongInbox: b.long, Layout: b.list, HighUsage: b.high, StatsEvery: 3 * time.Second, Pictures: b.pics, Links: b.links, Long: b.chat}
		if b.held {
			opt.Hold = make(chan struct{})
		}
		return mock.New(opt)
	}
	state("connecting")
	go b.site.Keep(context.Background(), ws.KeepEvery, ws.KeepLook, newWake())
	return fileBackend{site: b.site, Client: ws.New(b.site.Dial(ws.BrowserDialer(ws.WSURL(b.site.Base))), ws.Options{OnState: func(up bool) {
		if up {
			state("bridge connected")
		} else {
			state("reconnecting")
		}
	}, OnLoggedOut: func() {
		// Logged out in another tab, or everywhere, or expired. The fresh load
		// asks once, is refused and shows the login screen.
		state("logged out")
		js.Global().Get("location").Call("reload")
	}, OnReload: func(string) {
		// A new web build landed (koto-web -watch-static): load it. The
		// login survives a page reload, unless the browser blocks localStorage.
		state("new build, reloading")
		js.Global().Get("location").Call("reload")
	}})}
}

// fileBackend adds GET /file to the ws backend for the file viewer. It embeds
// the client itself, not the Backend interface: that would hide every optional
// interface from the app, and with it the "+", Delete and Configure.
type fileBackend struct {
	*ws.Client
	site ws.Site
}

func (f fileBackend) ReadFile(ctx context.Context, group, path string) (backend.File, error) {
	return f.site.ReadFile(ctx, group, path)
}

// What the app asks its backend for with a type assertion.
var (
	_ backend.Backend        = fileBackend{}
	_ backend.FileReader     = fileBackend{}
	_ backend.ShellBackend   = fileBackend{}
	_ backend.InboxBackend   = fileBackend{}
	_ backend.SessionBackend = fileBackend{}
	_ backend.StatsBackend   = fileBackend{}
	_ backend.ConfigBackend  = fileBackend{}
)
