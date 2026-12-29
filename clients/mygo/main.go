// Command mygo is the koto MyGo client. In the browser (GOOS=js
// GOARCH=wasm, WebGL2) it talks to the koto-web bridge that served the
// page: login with the one-time code, then the WebSocket backend. Native
// builds and ?mock=1 run over the in-memory mock.
package main

import (
	"context"
	"log"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"

	"koto/clients/mygo/backend"
	"koto/clients/mygo/shell"
)

// root switches between the login screen and the shell.
type root struct {
	connect *shell.Connect // until koto has answered
	login   *shell.Login
	app     *shell.App
	zoom    *shell.Zoom // the app's content zoom, the login screen's too
}

func (r *root) View(c *ui.Context) {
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
	r.connect = shell.NewConnect(l.LoggedIn, post, wake, pair, func(in bool, pair string) {
		if in { // a pairing link is used up
			start()
			return
		}
		r.login = shell.NewLogin(l.Login, post, start)
		r.login.SetScanner(newCamera(), pageOrigin(), visit, r.zoom)
		if pair != "" { // opened from the pairing QR code: log in with it
			r.login.Pair(pair)
		}
	})
	go r.connect.Run(ctx)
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

func main() {
	l := newLink()
	store := newStore()
	r := &root{zoom: shell.NewZoom(store)}
	mygo.App.WhenReady(func() {
		var win *mygo.Window
		ready := make(chan struct{})
		post := func(fn func()) {
			<-ready
			win.Update(fn)
		}
		tab, pair := newHistory(post, r.pair)
		start := func() {

			be := l.Backend(func(s string) {
				post(func() {
					if r.app != nil {
						r.app.SetLink(s)
					}
				})
			})
			app := shell.New(be, post)
			app.SetZoom(r.zoom)
			app.SetStore(store)
			if tab != nil {
				app.SetHistory(tab)
			}
			app.SetPicker(pickImage)
			app.SetCamera(pickCamera)
			app.SetLocator(locate)
			app.SetOpener(newOpener())
			app.SetVideo(newVideo(l, post))
			app.SetLogout(func() {
				go func() {
					if err := l.Logout(context.Background()); err != nil {
						post(func() { app.SetLink("log out failed: " + err.Error()) })
					}
				}()
			})
			r.app, r.login = app, nil
			app.Start(context.Background())
		}
		r.check(context.Background(), l, newWake(), post, pair, start)
		win = mygo.NewWindow(mygo.WindowOptions{
			Title:   "koto",
			Width:   1100,
			Height:  720,
			Content: ui.View(r.View),
		})
		close(ready)
		zoomInput(r.zoom, r.pinch, post)
		exposeState(func() *shell.App { return r.app }, func() *shell.Login { return r.login }, r.zoom, post)
	})
	if err := mygo.App.Run(); err != nil {
		log.Fatal(err)
	}
}
