//go:build js

package main

import (
	"syscall/js"
	"time"

	"koto/clients/mygo/shell"
)

// locate asks the browser for the position, once and fresh: the browser asks
// the user, and nothing watches or keeps it.
func locate(done func(shell.Position, error)) {
	win := js.Global()
	refuse := func(e shell.LocateError) { go done(shell.Position{}, e) }
	if !win.Get("isSecureContext").Truthy() {
		refuse(shell.LocateInsecure)
		return
	}
	geo := win.Get("navigator").Get("geolocation")
	if !geo.Truthy() {
		refuse(shell.LocateUnavailable)
		return
	}
	var got, fail js.Func
	release := func() { got.Release(); fail.Release() }
	got = js.FuncOf(func(_ js.Value, args []js.Value) any {
		release()
		c := args[0].Get("coords")
		now := time.Now()
		at := time.UnixMilli(int64(args[0].Get("timestamp").Float()))
		if at.After(now) {
			at = now
		}
		done(shell.Position{Lat: c.Get("latitude").Float(), Lon: c.Get("longitude").Float(), Acc: c.Get("accuracy").Float(), At: at}, nil)
		return nil
	})
	fail = js.FuncOf(func(_ js.Value, args []js.Value) any {
		release()
		e := shell.LocateUnavailable
		switch args[0].Get("code").Int() {
		case 1:
			e = shell.LocateDenied
		case 3:
			e = shell.LocateTimeout
		}
		done(shell.Position{}, e)
		return nil
	})
	geo.Call("getCurrentPosition", got, fail, map[string]any{
		"enableHighAccuracy": true, "maximumAge": 0, "timeout": shell.LocateLimit.Milliseconds(),
	})
}
