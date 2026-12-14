// Command mygo is the koto MyGo client. Phase 1: UI shell over a mocked
// backend. Builds for desktops and, with GOOS=js GOARCH=wasm, for browsers
// (WebGL2).
package main

import (
	"context"
	"log"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"

	"koto/clients/mygo/backend/mock"
	"koto/clients/mygo/shell"
)

func main() {
	be := mock.New(mock.Options{Delay: 60 * time.Millisecond})
	mygo.App.WhenReady(func() {
		var win *mygo.Window
		ready := make(chan struct{})
		app := shell.New(be, func(fn func()) {
			<-ready
			win.Update(fn)
		})
		win = mygo.NewWindow(mygo.WindowOptions{
			Title:   "koto",
			Width:   1100,
			Height:  720,
			Content: ui.View(app.View),
		})
		close(ready)
		app.Start(context.Background())
	})
	if err := mygo.App.Run(); err != nil {
		log.Fatal(err)
	}
}
