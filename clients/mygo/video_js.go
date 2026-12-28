//go:build js

package main

import (
	"fmt"
	"math"
	"net/url"
	"syscall/js"
	"time"

	"github.com/egoist/mygo/ui"

	"koto/clients/mygo/shell"
)

// videoElement is a shell.VideoPlayer: a video element over the app's
// canvas, playing the bridge's GET /video. The element takes no input, so
// taps, drags and the wheel reach the canvas below, which has the controls.
type videoElement struct {
	base string
	post func(func())
	el   js.Value // undefined while nothing is open
	off  []func() // takes the listeners off
	fail string
}

func newVideo(post func(func())) shell.VideoPlayer {
	return &videoElement{base: js.Global().Get("location").Get("origin").String(), post: post}
}

func (p *videoElement) Open(group, path string, changed func(shell.VideoState)) {
	p.Close()
	doc := js.Global().Get("document")
	el := doc.Call("createElement", "video")
	p.el, p.fail = el, ""
	el.Set("preload", "auto")
	tell := func() {
		go p.post(func() {
			if p.el.Equal(el) {
				changed(p.state())
			}
		})
	}
	for _, name := range []string{"loadedmetadata", "durationchange", "play", "playing", "pause", "waiting", "timeupdate", "seeked", "ended", "volumechange"} {
		p.on(name, tell)
	}
	src := p.base + "/video?" + url.Values{"group": {group}, "path": {path}}.Encode()
	p.on("error", func() { p.explain(el, src, tell) })
	overlay(el, "contain")
	el.Set("src", src)
	p.Play()
}

// overlay puts a video element in the app's window, over its canvas and inside
// its clip, not shown yet (placeOver).
func overlay(el js.Value, fit string) {
	// iPhone: in the page, not full screen.
	el.Call("setAttribute", "playsinline", "")
	el.Call("setAttribute", "webkit-playsinline", "")
	el.Call("setAttribute", "aria-hidden", "true") // the canvas has the controls
	el.Set("tabIndex", -1)
	el.Set("controls", false)
	st := el.Get("style")
	for k, v := range map[string]string{"position": "absolute", "left": "0", "top": "0", "pointerEvents": "none", "objectFit": fit, "visibility": "hidden", "zIndex": "1"} {
		st.Set(k, v)
	}
	doc := js.Global().Get("document")
	at := doc.Call("querySelector", "#mygo > .mygo-window")
	if at.IsNull() {
		at = doc.Get("body")
	}
	at.Call("appendChild", el)
}

func (p *videoElement) on(name string, fn func()) {
	el := p.el
	f := js.FuncOf(func(js.Value, []js.Value) any { fn(); return nil })
	el.Call("addEventListener", name, f)
	p.off = append(p.off, func() {
		el.Call("removeEventListener", name, f)
		f.Release()
	})
}

// explain words an error of the element. It does not say what the server
// answered, so ask for the first byte.
func (p *videoElement) explain(el js.Value, src string, tell func()) {
	begun := el.Get("readyState").Int() > 0 || el.Get("currentTime").Float() > 0
	go func() {
		status, text := firstByte(src)
		p.post(func() {
			if p.el.Equal(el) {
				p.fail = shell.VideoFailure(status, text, begun)
				tell()
			}
		})
	}()
}

// firstByte is the bridge's status for src, and what it says if it refuses.
// 0 is no answer. It waits, so it is not for the UI thread.
func firstByte(src string) (status int, text string) {
	type answer struct {
		status int
		text   string
	}
	done := make(chan answer, 4)
	abort := js.Global().Get("AbortController").New()
	timer := time.AfterFunc(20*time.Second, func() { abort.Call("abort") })
	defer timer.Stop()
	var resp js.Value
	body := js.FuncOf(func(_ js.Value, a []js.Value) any {
		done <- answer{resp.Get("status").Int(), a[0].String()}
		return nil
	})
	defer body.Release()
	fail := js.FuncOf(func(js.Value, []js.Value) any { done <- answer{}; return nil })
	defer fail.Release()
	got := js.FuncOf(func(_ js.Value, a []js.Value) any {
		resp = a[0]
		if resp.Get("ok").Bool() {
			done <- answer{status: resp.Get("status").Int()}
			return nil
		}
		return resp.Call("text").Call("then", body, fail)
	})
	defer got.Release()
	js.Global().Call("fetch", src, map[string]any{"headers": map[string]any{"Range": "bytes=0-0"}, "cache": "no-store", "signal": abort.Get("signal")}).Call("then", got, fail)
	a := <-done
	abort.Call("abort") // a server that ignores Range would send it all
	return a.status, a.text
}

func (p *videoElement) state() shell.VideoState {
	el := p.el
	dur := el.Get("duration").Float()
	if math.IsNaN(dur) || math.IsInf(dur, 0) || dur < 0 {
		dur = 0
	}
	ready := el.Get("readyState").Int()
	playing := !el.Get("paused").Bool()
	return shell.VideoState{
		Ready: ready >= 1, Playing: playing, Waiting: playing && ready < 3, Seeking: el.Get("seeking").Bool(),
		Ended: el.Get("ended").Bool(), Muted: el.Get("muted").Bool(),
		Pos: secs(el.Get("currentTime").Float()), Dur: secs(dur), Failed: p.fail,
	}
}

func secs(s float64) time.Duration { return time.Duration(s * float64(time.Second)) }

func (p *videoElement) open() bool { return p.el.Truthy() }

func (p *videoElement) Play() {
	if !p.open() {
		return
	}
	// A refusal (no gesture, the source fails) leaves it paused; the events
	// tell. The promise's rejection must not reach the console.
	if pr := p.el.Call("play"); pr.Truthy() {
		pr.Call("catch", ignore)
	}
}

// ignore lives as long as the page.
var ignore = js.FuncOf(func(js.Value, []js.Value) any { return nil })

func (p *videoElement) Pause() {
	if p.open() {
		p.el.Call("pause")
	}
}

func (p *videoElement) Seek(to time.Duration) {
	if p.open() {
		p.el.Set("currentTime", to.Seconds())
	}
}

func (p *videoElement) Mute(on bool) {
	if p.open() {
		p.el.Set("muted", on)
	}
}

func (p *videoElement) Place(box, clip ui.Rect, zoom float32) {
	if p.open() {
		placeOver(p.el, box, clip, zoom)
	}
}

// placeOver shows an overlay in box, cut to clip, both in content DIPs.
func placeOver(el js.Value, box, clip ui.Rect, zoom float32) {
	st := el.Get("style")
	top, right := max(0, clip.Y-box.Y), max(0, box.X+box.W-clip.X-clip.W)
	bottom, left := max(0, box.Y+box.H-clip.Y-clip.H), max(0, clip.X-box.X)
	if top+bottom >= box.H || left+right >= box.W {
		st.Set("visibility", "hidden")
		return
	}
	px := func(v float32) string { return fmt.Sprintf("%.2fpx", v*zoom) }
	st.Set("width", px(box.W))
	st.Set("height", px(box.H))
	st.Set("transform", "translate("+px(box.X)+","+px(box.Y)+")")
	st.Set("clipPath", "inset("+px(top)+" "+px(right)+" "+px(bottom)+" "+px(left)+")")
	st.Set("visibility", "visible")
}

func (p *videoElement) Hide() {
	if p.open() {
		p.el.Get("style").Set("visibility", "hidden")
	}
}

// Close ends the download as well: an element without a source holds no
// connection.
func (p *videoElement) Close() {
	if !p.open() {
		return
	}
	for _, off := range p.off {
		off()
	}
	p.off = nil
	p.el.Call("pause")
	p.el.Call("removeAttribute", "src")
	p.el.Call("load")
	p.el.Call("remove")
	p.el = js.Undefined()
}
