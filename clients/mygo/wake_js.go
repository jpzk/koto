//go:build js

package main

import "syscall/js"

// newWake gets a value when the browser comes online or the page is shown
// again: what waits for the network then need not wait longer. For one reader.
func newWake() <-chan struct{} {
	ch := make(chan struct{}, 1)
	doc := js.Global().Get("document")
	fn := js.FuncOf(func(js.Value, []js.Value) any {
		if !doc.Get("hidden").Truthy() {
			select {
			case ch <- struct{}{}:
			default:
			}
		}
		return nil
	})
	// It lives as long as the page.
	js.Global().Call("addEventListener", "online", fn)
	js.Global().Call("addEventListener", "pageshow", fn)
	doc.Call("addEventListener", "visibilitychange", fn)
	return ch
}
