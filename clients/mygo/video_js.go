//go:build js

package main

import (
	"fmt"
	"math"
	"syscall/js"
	"time"

	"github.com/egoist/mygo/ui"

	"koto/clients/mygo/player"
	"koto/clients/mygo/shell"
)

// videoElement is the player.Element: a video element over the app's canvas.
// It takes no input, so taps, drags and the wheel reach the canvas below,
// which has the controls.
type videoElement struct {
	post func(func())
	el   js.Value // undefined while nothing is open
	off  []func() // takes the listeners off
}

func newVideo(l link, post func(func())) shell.VideoPlayer {
	b, ok := l.(bridgeLink)
	if !ok {
		return nil
	}
	return player.New(b.site, &videoElement{post: post}, post)
}

func (p *videoElement) Open(on func(player.Event)) {
	p.Close()
	el := js.Global().Get("document").Call("createElement", "video")
	p.el = el
	el.Set("preload", "auto")
	tell := func(name string, e player.Event) {
		p.on(name, func() {
			go p.post(func() {
				// Of a broken element only the break counts.
				if p.el.Equal(el) && (e == player.Broke || !el.Get("error").Truthy()) {
					on(e)
				}
			})
		})
	}
	for _, name := range []string{"durationchange", "play", "playing", "pause", "waiting", "timeupdate", "seeked", "ended", "volumechange"} {
		tell(name, player.Changed)
	}
	tell("loadedmetadata", player.Loaded)
	tell("error", player.Broke)
	overlay(el, "contain")
}

func (p *videoElement) Load(src string) {
	if p.open() {
		p.el.Set("src", src)
	}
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

func (p *videoElement) State() shell.VideoState {
	if !p.open() {
		return shell.VideoState{}
	}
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
		Pos: secs(el.Get("currentTime").Float()), Dur: secs(dur),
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
