//go:build js

package main

import (
	"context"
	"syscall/js"
)

const isApp = false

func platform() string { return js.Global().Get("navigator").Get("userAgent").String() }

func (b bridgeLink) Mock() bool { return b.mock }

func (b bridgeLink) Report(ctx context.Context, body []byte) (int, bool, error) {
	return b.site.Report(ctx, body)
}

// eventKeep is localStorage, for the events of a crash (telemetry.Keep).
type eventKeep struct{}

func (eventKeep) Get(key string) (v string, ok bool) {
	_ = secretCell{}.with(func(ls js.Value) {
		if r := ls.Call("getItem", key); r.Type() == js.TypeString {
			v, ok = r.String(), true
		}
	})
	return v, ok
}

func (eventKeep) Set(key, value string) {
	_ = secretCell{}.with(func(ls js.Value) {
		if value == "" {
			ls.Call("removeItem", key)
			return
		}
		ls.Call("setItem", key, value)
	})
}
