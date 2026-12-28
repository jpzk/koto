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
	login *shell.Login
	app   *shell.App
	zoom  *shell.Zoom // the app's content zoom, the login screen's too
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
	ui.Column(c).Fill().Background(c.Theme().Background).Children(func() {
		ui.Text(c, "connecting to koto-web").TextColor(c.Theme().TextMuted)
	})
}

// link is how the app reaches koto (see link_js.go, link_native.go).
type link interface {
	// LoggedIn reports whether a session cookie is present.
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
		tab, pair := newHistory(post, func(code string) {
			if r.login != nil { // logged in already: the link is used up
				r.login.Pair(code)
			}
		})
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
		win = mygo.NewWindow(mygo.WindowOptions{
			Title:   "koto",
			Width:   1100,
			Height:  720,
			Content: ui.View(r.View),
		})
		close(ready)
		zoomInput(r.zoom, post)
		exposeState(func() *shell.App { return r.app }, func() *shell.Login { return r.login }, r.zoom, post)
		go func() {
			ok, err := l.LoggedIn(context.Background())
			if err != nil {
				log.Printf("login probe: %v", err)
			}
			post(func() {
				if ok {
					start()
					return
				}
				r.login = shell.NewLogin(l.Login, post, start)
				r.login.SetScanner(newCamera(), pageOrigin(), visit, r.zoom)
				if pair != "" { // opened from the pairing QR code: log in with it
					r.login.Pair(pair)
				}
			})
		}()
	})
	if err := mygo.App.Run(); err != nil {
		log.Fatal(err)
	}
}
