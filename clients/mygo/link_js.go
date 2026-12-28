//go:build js

package main

import (
	"context"
	"errors"
	"net/url"
	"strings"
	"syscall/js"
	"time"

	"koto/clients/mygo/backend"
	"koto/clients/mygo/backend/mock"
	"koto/clients/mygo/backend/ws"
)

// bridgeLink talks to the koto-web bridge that served the page. Requests
// are same-origin, so the HttpOnly koto_web cookie rides along.
type bridgeLink struct {
	base  string
	mock  bool
	long  bool // ?inbox=long: the mock starts with mock.LongInbox (layout checks)
	list  bool // ?list=long: the mock starts with its layout sessions (layout checks)
	high  bool // ?usage=high: mock.Options.HighUsage
	pics  bool // ?images=1: mock.Options.Pictures
	links bool // ?links=1: mock.Options.Links
	held  bool // ?turn=held: a turn runs until it is interrupted (mock.Options.Hold)
}

func newLink() link {
	loc := js.Global().Get("location")
	q, _ := url.ParseQuery(strings.TrimPrefix(loc.Get("search").String(), "?"))
	return bridgeLink{base: loc.Get("origin").String(), mock: q.Get("mock") == "1", long: q.Get("inbox") == "long", list: q.Get("list") == "long", high: q.Get("usage") == "high", pics: q.Get("images") == "1", links: q.Get("links") == "1", held: q.Get("turn") == "held"}
}

func (b bridgeLink) LoggedIn(ctx context.Context) (bool, error) {
	if b.mock {
		return true, nil
	}
	return ws.LoggedIn(ctx, ws.BrowserFetch, b.base)
}

func (b bridgeLink) Login(ctx context.Context, code string) error {
	return ws.Login(ctx, ws.BrowserFetch, b.base, code)
}

func (b bridgeLink) Logout(ctx context.Context) error {
	if b.mock {
		return nil
	}
	if err := ws.Logout(ctx, ws.BrowserFetch, b.base); err != nil {
		return err
	}
	// A fresh load drops the socket and the app state and lands on the
	// login screen (the cookie is gone).
	js.Global().Get("location").Call("reload")
	return nil
}

func (b bridgeLink) Backend(state func(string)) backend.Backend {
	if b.mock {
		state("mock backend")
		opt := mock.Options{Delay: 60 * time.Millisecond, LongInbox: b.long, Layout: b.list, HighUsage: b.high, Pictures: b.pics, Links: b.links}
		if b.held {
			opt.Hold = make(chan struct{})
		}
		return mock.New(opt)
	}
	state("connecting")
	return fileBackend{base: b.base, Backend: ws.New(ws.BrowserDialer(ws.WSURL(b.base)), ws.Options{OnState: func(up bool) {
		if up {
			state("bridge connected")
		} else {
			state("reconnecting")
		}
	}, OnReload: func(string) {
		// A new web build landed (koto-web -watch-static): load it. The
		// session cookie survives a page reload, so no new login.
		state("new build, reloading")
		js.Global().Get("location").Call("reload")
	}})}
}

// fileBackend adds GET /file to the ws backend for the file viewer.
type fileBackend struct {
	backend.Backend
	base string
}

func (f fileBackend) ReadFile(ctx context.Context, group, path string) (backend.File, error) {
	return ws.ReadFile(ctx, ws.BrowserFetch, f.base, group, path)
}

// Shell passes the shared terminal through: embedding the Backend
// interface alone would hide the ws client's Shell method.
func (f fileBackend) Shell(ctx context.Context, group, tmux string, cols, rows int) (backend.Shell, error) {
	sb, ok := f.Backend.(backend.ShellBackend)
	if !ok {
		return nil, errors.New("shell: not supported by this backend")
	}
	return sb.Shell(ctx, group, tmux, cols, rows)
}

var _ backend.ShellBackend = fileBackend{}

// InboxAct passes the inbox answers through (the embedded interface hides them).
func (f fileBackend) InboxAct(ctx context.Context, a backend.InboxAct) error {
	ib, ok := f.Backend.(backend.InboxBackend)
	if !ok {
		return errors.New("inbox: not supported by this backend")
	}
	return ib.InboxAct(ctx, a)
}

var _ backend.InboxBackend = fileBackend{}

// takePairCode returns the login code a pairing QR code carried in the
// address fragment (#pair=<code>) and strips it from the address bar and
// history, so it is neither reused nor left on screen.
func takePairCode() string {
	loc := js.Global().Get("location")
	h := strings.TrimPrefix(loc.Get("hash").String(), "#")
	q, err := url.ParseQuery(h)
	if err != nil || q.Get("pair") == "" {
		return ""
	}
	js.Global().Get("history").Call("replaceState", js.Null(), "", loc.Get("pathname").String()+loc.Get("search").String())
	return q.Get("pair")
}
