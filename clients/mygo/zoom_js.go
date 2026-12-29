//go:build js

package main

import (
	"math"
	"syscall/js"

	"koto/clients/mygo/shell"
)

// localStore is a shell.Store over window.localStorage. Where storage is
// unavailable or throws (private mode, blocked cookies) values stay in
// memory for the page's life.
type localStore struct{ mem shell.MemStore }

func newStore() shell.Store { return localStore{mem: shell.MemStore{}} }

// storage returns window.localStorage, or false where reading it throws.
func storage() (ls js.Value, ok bool) {
	defer func() {
		if recover() != nil {
			ok = false
		}
	}()
	ls = js.Global().Get("localStorage")
	return ls, ls.Truthy()
}

func (s localStore) Get(key string) (v string, ok bool) {
	if v, ok := s.mem[key]; ok {
		return v, true
	}
	ls, ok := storage()
	if !ok {
		return "", false
	}
	defer func() {
		if recover() != nil {
			v, ok = "", false
		}
	}()
	r := ls.Call("getItem", key)
	if r.Type() != js.TypeString {
		return "", false
	}
	return r.String(), true
}

func (s localStore) Set(key, value string) {
	s.mem[key] = value
	if ls, ok := storage(); ok {
		defer func() { _ = recover() }() // quota or blocked: memory only
		ls.Call("setItem", key, value)
	}
}

// zoomInput takes the browser's zoom gestures for the app's zoom, before
// MyGo's surface sees them:
//
//   - ctrl/cmd with + = - _ 0 or the numpad's + - 0, on any layout, by
//     KeyboardEvent key and code (shell.KeyAction), in a capturing window
//     listener, so the browser does not page-zoom and MyGo does not take
//     the key as well;
//   - a two-finger touch pinch, where the browser sends no gesture events
//     (Chrome and Firefox on Android: the canvas is touch-action none, so
//     the page does not zoom and MyGo only sees two pointers), given to
//     pinch: over an open picture it is not the app's. Safari's
//     gesture events, and ctrl+wheel and touchpad pinches everywhere, come
//     through MyGo as InputZoom (shell.Zoom.Input).
//
// The listeners live as long as the page.
func zoomInput(z *shell.Zoom, pinch func(f float32), post func(func())) {
	win := js.Global()
	keydown := js.FuncOf(func(_ js.Value, args []js.Value) any {
		e := args[0]
		act := shell.KeyAction(e.Get("key").String(), e.Get("code").String(),
			e.Get("ctrlKey").Bool(), e.Get("metaKey").Bool(), e.Get("altKey").Bool())
		if act == shell.ZoomNone {
			return nil
		}
		e.Call("preventDefault")
		e.Call("stopPropagation")
		go post(func() { z.Do(act) })
		return nil
	})
	win.Call("addEventListener", "keydown", keydown, map[string]any{"capture": true})

	if !win.Get("ongesturestart").IsUndefined() {
		return // Safari: gesture events, through MyGo
	}
	type pt struct{ x, y float64 }
	touches := map[int]pt{}
	var last float64 // distance between the two touches at the last move
	dist := func() float64 {
		if len(touches) != 2 {
			return 0
		}
		var p []pt
		for _, t := range touches {
			p = append(p, t)
		}
		return math.Hypot(p[0].x-p[1].x, p[0].y-p[1].y)
	}
	onPointer := func(fn func(e js.Value, id int)) js.Func {
		return js.FuncOf(func(_ js.Value, args []js.Value) any {
			e := args[0]
			if e.Get("pointerType").String() != "touch" {
				return nil
			}
			fn(e, e.Get("pointerId").Int())
			return nil
		})
	}
	down := onPointer(func(e js.Value, id int) {
		touches[id] = pt{e.Get("clientX").Float(), e.Get("clientY").Float()}
		last = dist()
	})
	move := onPointer(func(e js.Value, id int) {
		if _, ok := touches[id]; !ok {
			return
		}
		touches[id] = pt{e.Get("clientX").Float(), e.Get("clientY").Float()}
		d := dist()
		if last > 0 && d > 0 {
			if f := float32(d / last); f != 1 {
				go post(func() { pinch(f) })
			}
		}
		last = d
	})
	up := onPointer(func(_ js.Value, id int) {
		delete(touches, id)
		last = dist()
	})
	opt := map[string]any{"capture": true, "passive": true}
	win.Call("addEventListener", "pointerdown", down, opt)
	win.Call("addEventListener", "pointermove", move, opt)
	win.Call("addEventListener", "pointerup", up, opt)
	win.Call("addEventListener", "pointercancel", up, opt)
}
