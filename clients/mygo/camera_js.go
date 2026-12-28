//go:build js

package main

import (
	"syscall/js"
	"time"

	"github.com/egoist/mygo/ui"

	"koto/clients/mygo/qrscan"
	"koto/clients/mygo/shell"
)

const (
	frameSide = 480                    // pictures to decode are at most this square
	framePace = 200 * time.Millisecond // the least rest between two
)

// webcam is a shell.Camera: getUserMedia in a video element over the canvas.
// A picture goes from the element into a small canvas and into Go, where the
// next one overwrites it; none leaves the page. While the page is hidden the
// camera is off.
type webcam struct {
	open   bool
	run    int      // counts starts and stops: a stream or picture of an earlier one is late
	el     js.Value // the video element, while a stream shows
	stream js.Value
	asking bool // the browser has not answered yet
	look   func(pix []byte, w, h int)
	failed func(shell.CameraError)
}

func newCamera() shell.Camera {
	p := &webcam{}
	doc := js.Global().Get("document")
	hide := js.FuncOf(func(js.Value, []js.Value) any { p.stop(); return nil })
	show := js.FuncOf(func(js.Value, []js.Value) any {
		if doc.Get("hidden").Truthy() {
			p.stop()
		} else if p.open && !p.asking && !p.stream.Truthy() {
			p.start()
		}
		return nil
	})
	// They live as long as the page.
	doc.Call("addEventListener", "visibilitychange", show)
	js.Global().Call("addEventListener", "pageshow", show)
	js.Global().Call("addEventListener", "pagehide", hide)
	return p
}

func (p *webcam) Open(look func(pix []byte, w, h int), failed func(shell.CameraError)) {
	p.Close()
	p.open, p.look, p.failed = true, look, failed
	if !js.Global().Get("document").Get("hidden").Truthy() {
		p.start()
	}
}

func (p *webcam) Close() {
	p.open = false
	p.stop()
}

// fail ends run for the reason e.
func (p *webcam) fail(run int, e shell.CameraError) {
	if p.run == run {
		p.stop()
		go p.failed(e)
	}
}

func (p *webcam) start() {
	p.stop()
	run := p.run
	win := js.Global()
	if !win.Get("isSecureContext").Truthy() {
		p.fail(run, shell.CameraInsecure)
		return
	}
	media := win.Get("navigator").Get("mediaDevices")
	if !media.Truthy() || !media.Get("getUserMedia").Truthy() {
		p.fail(run, shell.CameraFailed)
		return
	}
	p.asking = true
	var got, no js.Func
	release := func() { got.Release(); no.Release() }
	got = js.FuncOf(func(_ js.Value, a []js.Value) any {
		release()
		if p.run != run { // closed or hidden while the browser asked
			stopTracks(a[0])
			return nil
		}
		p.asking = false
		p.show(run, a[0])
		return nil
	})
	no = js.FuncOf(func(_ js.Value, a []js.Value) any {
		release()
		p.fail(run, cameraError(a[0]))
		return nil
	})
	media.Call("getUserMedia", map[string]any{"audio": false, "video": map[string]any{
		"facingMode": map[string]any{"ideal": "environment"}, "width": map[string]any{"ideal": 1280}, "height": map[string]any{"ideal": 720},
	}}).Call("then", got, no)
}

func cameraError(err js.Value) shell.CameraError {
	if err.Type() != js.TypeObject {
		return shell.CameraFailed
	}
	switch err.Get("name").String() {
	case "NotAllowedError", "SecurityError":
		return shell.CameraDenied
	case "NotFoundError", "OverconstrainedError":
		return shell.CameraMissing
	case "NotReadableError", "AbortError":
		return shell.CameraBusy
	}
	return shell.CameraFailed
}

func stopTracks(stream js.Value) {
	tracks := stream.Call("getTracks")
	for i := range tracks.Length() {
		tracks.Index(i).Call("stop")
	}
}

// show puts the stream on the screen and reads it.
func (p *webcam) show(run int, stream js.Value) {
	p.stream = stream
	el := js.Global().Get("document").Call("createElement", "video")
	p.el = el
	el.Set("muted", true)
	el.Set("autoplay", true)
	overlay(el, "cover")
	el.Get("style").Set("opacity", "0") // until it has a picture
	var playing, ended js.Func
	playing = js.FuncOf(func(js.Value, []js.Value) any {
		playing.Release()
		el.Get("style").Set("opacity", "1")
		return nil
	})
	el.Call("addEventListener", "playing", playing, map[string]any{"once": true})
	// The device is gone, or the permission. Not fired by stop().
	ended = js.FuncOf(func(js.Value, []js.Value) any {
		ended.Release()
		p.fail(run, shell.CameraFailed)
		return nil
	})
	if t := stream.Call("getVideoTracks").Index(0); t.Truthy() {
		t.Call("addEventListener", "ended", ended, map[string]any{"once": true})
	}
	el.Set("srcObject", stream)
	if pr := el.Call("play"); pr.Truthy() {
		pr.Call("catch", ignore)
	}
	go p.read(run, el)
}

// read decodes the middle square of the picture, which is what shows, a few
// times a second. The page has one thread, so it rests three times as long as
// a picture took: a slow phone stays usable.
func (p *webcam) read(run int, el js.Value) {
	canvas := js.Global().Get("document").Call("createElement", "canvas")
	ctx := canvas.Call("getContext", "2d", map[string]any{"willReadFrequently": true})
	defer canvas.Set("width", 0)
	var rgba, gray []byte
	for rest := framePace; ; {
		time.Sleep(rest)
		if p.run != run {
			return
		}
		begun := time.Now()
		if side := grab(el, canvas, ctx, &rgba); side > 0 {
			gray = qrscan.Gray(gray, rgba)
			p.look(gray, side, side)
		}
		rest = max(framePace, 3*time.Since(begun))
	}
}

// grab copies the middle square into rgba and returns its side, 0 while there
// is no picture.
func grab(el, canvas, ctx js.Value, rgba *[]byte) (side int) {
	defer func() {
		if recover() != nil { // the browser threw: no picture this time
			side = 0
		}
	}()
	w, h := el.Get("videoWidth").Int(), el.Get("videoHeight").Int()
	from := min(w, h)
	if el.Get("readyState").Int() < 2 || from == 0 {
		return 0
	}
	side = min(from, frameSide)
	if canvas.Get("width").Int() != side || canvas.Get("height").Int() != side {
		canvas.Set("width", side)
		canvas.Set("height", side)
	}
	ctx.Call("drawImage", el, (w-from)/2, (h-from)/2, from, from, 0, 0, side, side)
	data := ctx.Call("getImageData", 0, 0, side, side).Get("data")
	if n := 4 * side * side; cap(*rgba) < n {
		*rgba = make([]byte, n)
	} else {
		*rgba = (*rgba)[:n]
	}
	js.CopyBytesToGo(*rgba, data)
	return side
}

// stop turns the camera off and takes its picture away.
func (p *webcam) stop() {
	p.run++
	p.asking = false
	if p.stream.Truthy() {
		stopTracks(p.stream)
		p.stream = js.Undefined()
	}
	if p.el.Truthy() {
		p.el.Set("srcObject", js.Null())
		p.el.Call("remove")
		p.el = js.Undefined()
	}
}

func (p *webcam) Place(box, clip ui.Rect, zoom float32) {
	if p.el.Truthy() {
		placeOver(p.el, box, clip, zoom)
	}
}

func (p *webcam) Hide() {
	if p.el.Truthy() {
		p.el.Get("style").Set("visibility", "hidden")
	}
}

// pageOrigin is this page's origin.
func pageOrigin() string { return js.Global().Get("location").Get("origin").String() }

// visit goes to another koto-web in this tab.
func visit(url string) { js.Global().Get("location").Call("assign", url) }
