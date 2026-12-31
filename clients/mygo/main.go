// Command mygo is the koto MyGo client. In the browser (GOOS=js
// GOARCH=wasm, WebGL2) it talks to the koto-web bridge that served the
// page: login with the one-time code, then the WebSocket backend. Native builds
// ask for the address too and keep the login in the platform's protected store
// (link_native.go). ?mock=1, natively -mock, runs over the in-memory mock.
package main

import (
	"context"
	"log"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"

	"koto/clients/mygo/backend"
	"koto/clients/mygo/shell"
	"koto/clients/mygo/telemetry"
)

// root switches between the login screen and the shell.
type root struct {
	connect *shell.Connect // until koto has answered
	login   *shell.Login
	app     *shell.App
	zoom    *shell.Zoom // the app's content zoom, the login screen's too
	stop    func()      // ends the app's calls

	// What the app is made of.
	link  link
	store shell.Store
	post  func(func())
	tab   shell.History        // the browser's, or nil
	tel   *telemetry.Collector // or nil
}

func (r *root) View(c *ui.Context) {
	defer r.tel.Catch()
	if r.app != nil {
		// The shell zooms itself (Zoom.Frame).
		r.app.View(c)
		return
	}
	r.zoom.Frame(c)
	if r.login != nil {
		r.login.View(c)
		return
	}
	r.connect.View(c)
}

// check asks koto whether this browser is logged in, for as long as that
// takes: a yes starts the app, only a no shows the login screen. pair is the
// code of the pairing link the page was opened with. UI thread only.
func (r *root) check(ctx context.Context, l link, wake <-chan struct{}, post func(func()), pair string, start func()) {
	ctx, cancel := context.WithCancel(ctx)
	r.connect = shell.NewConnect(l.LoggedIn, post, wake, pair, func(in bool, pair string) {
		if ctx.Err() != nil { // the user has gone on without the answer
			return
		}
		cancel()
		if in { // a pairing link is used up
			start()
			return
		}
		r.login = shell.NewLogin(l.Login, post, start)
		if p, ok := l.(pairer); ok {
			address, kept := p.Server()
			r.login.SetServer(address, kept, p.Pair, nil)
			return
		}
		r.login.SetScanner(newCamera(), pageOrigin(), visit, r.zoom)
		if pair != "" { // opened from the pairing QR code: log in with it
			r.login.Pair(pair)
		}
	})
	if p, ok := l.(pairer); ok {
		r.connect.SetOther(func() {
			cancel()
			address, kept := p.Server()
			r.login = shell.NewLogin(l.Login, post, start)
			r.login.SetServer(address, kept, p.Pair, func() {
				r.login = nil
				r.check(context.Background(), l, wake, post, "", start)
			})
		})
	}
	go r.connect.Run(ctx)
}

// start shows the app over the link's backend. UI thread only.
func (r *root) start() {
	var app *shell.App
	be := r.link.Backend(func(s string) {
		if s == "logged out" { // a browser loads a new page now
			r.tel.Event(telemetry.LoggedOut)
			r.tel.Save()
		}
		r.post(func() {
			if app != nil && r.app == app { // not one that is over
				app.SetLink(s)
			}
		})
	})
	app = shell.New(be, r.post)
	app.SetZoom(r.zoom)
	app.SetStore(r.store)
	if r.login != nil { // the time to type a code is not the client's
		began = time.Time{}
	}
	app.SetTelemetry(r.tel, began)
	began = time.Time{}
	if r.tab != nil {
		app.SetHistory(r.tab)
	}
	app.SetPicker(pickImage)
	app.SetCamera(pickCamera)
	app.SetMicrophone(newMicrophone())
	app.SetVoiceCoder(newVoiceCoder())
	app.SetVideoKit(newVideoKit())
	app.SetLocator(locate)
	app.SetOpener(newOpener())
	app.SetVideo(newVideo(r.link, r.post))
	app.SetLogout(func() {
		go func() {
			if err := r.link.Logout(context.Background()); err != nil {
				r.post(func() { app.SetLink("log out failed: " + err.Error()) })
			}
		}()
	})
	ctx, stop := context.WithCancel(context.Background())
	r.app, r.login, r.stop = app, nil, stop
	app.Start(ctx)
	go r.tel.Run(ctx)
}

// run asks for the login and goes on from there; again after a logout that
// loads no new page. UI thread only.
func (r *root) run(pair string) {
	if r.stop != nil {
		r.stop()
	}
	r.app, r.login, r.stop = nil, nil, nil
	r.check(context.Background(), r.link, newWake(), r.post, pair, r.start)
}

// pair takes the code of a pairing link opened in the running page.
func (r *root) pair(code string) {
	switch {
	case r.app != nil: // logged in already: the link is used up
	case r.login != nil:
		r.login.Pair(code)
	default:
		r.connect.Pair(code)
	}
}

// pinch zooms by f as two fingers on the canvas do. UI thread only.
func (r *root) pinch(f float32) {
	if r.app != nil {
		r.app.Pinch(f)
		return
	}
	r.zoom.Scale(f)
}

// link is how the app reaches koto (see link_js.go, link_native.go).
type link interface {
	// LoggedIn asks koto whether this browser is logged in. An error is no
	// answer: neither a yes nor a no. It gives up by itself.
	LoggedIn(ctx context.Context) (bool, error)
	// Login posts the one-time code.
	Login(ctx context.Context, code string) error
	// Logout ends the session (POST /logout) and reloads to the login
	// screen. Only returns on failure, or where there is no bridge.
	Logout(ctx context.Context) error
	// Backend starts the backend; state reports connection changes.
	Backend(state func(string)) backend.Backend
}

// pairer is the link of an app, which no koto-web has served: the user says
// which one it talks to.
type pairer interface {
	link
	// Server is the address of the last login, "" for none, and whether a new
	// login outlasts the app.
	Server() (origin string, kept bool)
	// Pair logs in at origin with the one-time code.
	Pair(ctx context.Context, origin, code string) error
	// OnEnd has fn called after a login has ended. Not on the UI thread.
	OnEnd(fn func())
}

func main() {
	store := newStore()
	r := &root{link: newLink(), store: store, zoom: shell.NewZoom(store)}
	r.tel = newTelemetry(r.link)
	defer r.tel.Catch()
	mygo.App.WhenReady(func() {
		var win *mygo.Window
		ready := make(chan struct{})
		post := func(fn func()) {
			<-ready
			win.Update(func() {
				defer r.tel.Catch()
				fn()
			})
		}
		r.post = post
		tab, pair := newHistory(post, r.pair)
		r.tab = tab
		if p, ok := r.link.(pairer); ok {
			p.OnEnd(func() { post(func() { r.run("") }) })
		}
		r.run(pair)
		win = mygo.NewWindow(mygo.WindowOptions{
			Title:   "koto",
			Width:   1100,
			Height:  720,
			Content: ui.View(r.View),
		})
		close(ready)
		zoomInput(r.zoom, r.pinch, post)
		dropInput(func() *shell.App { return r.app }, post)
		exposeState(func() *shell.App { return r.app }, func() *shell.Login { return r.login }, r.zoom, post)
	})
	if err := mygo.App.Run(); err != nil {
		log.Fatal(err)
	}
}
