//go:build js

package main

import (
	"syscall/js"
	"time"

	"koto/clients/mygo/shell"
)

// newOpener returns what opens web addresses in a new tab, for
// shell.App.SetOpener. The browser wants window.open inside the user's
// gesture, and the event every browser counts as one is the click that
// follows the pointerup of a click or a tap: the pointerup only says which
// address (shell.linkTap decides it), the click opens it. Should no click
// come, it opens a moment later, which browsers that count the time since
// the gesture still allow.
func newOpener() func(url string, gesture bool) {
	win := js.Global()
	pending := ""
	open := func(url string) {
		if shell.CanOpen(url) {
			win.Call("open", url, "_blank", "noopener,noreferrer")
		}
	}
	// It runs in the event, on the page's one thread, as every other
	// callback does. It lives as long as the page.
	click := js.FuncOf(func(js.Value, []js.Value) any {
		if url := pending; url != "" {
			pending = ""
			open(url)
		}
		return nil
	})
	win.Call("addEventListener", "click", click, map[string]any{"capture": true})
	return func(url string, gesture bool) {
		if !gesture {
			open(url)
			return
		}
		pending = url
		time.AfterFunc(clickWait, func() {
			if pending == url {
				pending = ""
				open(url)
			}
		})
	}
}

// clickWait is how long the click after a pointerup may take.
const clickWait = 600 * time.Millisecond
