package shell

import (
	"fmt"
	"math"
	"strconv"

	"github.com/egoist/mygo/ui"
)

// ZoomKey is where the zoom is kept in a Store (localStorage in the
// browser).
const ZoomKey = "koto.zoom"

// ZoomSteps are the zoom levels ctrl/cmd + and - and the status line's
// buttons go through, as a browser's page zoom does.
var ZoomSteps = []float32{0.5, 0.67, 0.8, 0.9, 1, 1.1, 1.25, 1.5, 1.75, 2}

// MinZoom and MaxZoom bound every zoom, a pinch's too.
var (
	MinZoom = ZoomSteps[0]
	MaxZoom = ZoomSteps[len(ZoomSteps)-1]
)

// Store keeps small settings between runs: localStorage in the browser,
// memory in native builds and tests.
type Store interface {
	Get(key string) (string, bool)
	Set(key, value string)
}

// MemStore is a Store in memory.
type MemStore map[string]string

// Get returns the value under key.
func (m MemStore) Get(key string) (string, bool) { v, ok := m[key]; return v, ok }

// Set keeps value under key.
func (m MemStore) Set(key, value string) { m[key] = value }

// Zoom is the app's content zoom (MyGo Context.SetZoom), kept in a Store.
// The browser's own page zoom never sees ctrl/cmd + and -: MyGo's web
// surface takes every key with the primary modifier and every ctrl+wheel
// and pinch, so the app zooms itself. UI thread only.
type Zoom struct {
	v     float32
	store Store
}

// NewZoom returns the zoom kept in store (nil: memory), 1 if none or
// unreadable.
func NewZoom(store Store) *Zoom {
	if store == nil {
		store = MemStore{}
	}
	z := &Zoom{v: 1, store: store}
	if s, ok := store.Get(ZoomKey); ok {
		if f, err := strconv.ParseFloat(s, 32); err == nil && !math.IsNaN(f) && !math.IsInf(f, 0) && f > 0 {
			z.v = clampZoom(float32(f))
		}
	}
	return z
}

func clampZoom(v float32) float32 { return min(max(v, MinZoom), MaxZoom) }

// Value is the zoom, 1 for none.
func (z *Zoom) Value() float32 { return z.v }

// Percent is the zoom as the status line shows it.
func (z *Zoom) Percent() string { return fmt.Sprintf("%d%%", int(math.Round(float64(z.v)*100))) }

// Set zooms to v, clamped to MinZoom..MaxZoom, and keeps it.
func (z *Zoom) Set(v float32) {
	if math.IsNaN(float64(v)) || v <= 0 {
		v = 1
	}
	v = clampZoom(v)
	if v == z.v {
		return
	}
	z.v = v
	z.store.Set(ZoomKey, strconv.FormatFloat(float64(v), 'g', 4, 32))
}

// In goes to the next step up, Out to the next step down; from between
// steps (after a pinch) they go to the nearest step that way.
func (z *Zoom) In() {
	for _, s := range ZoomSteps {
		if s > z.v+0.001 {
			z.Set(s)
			return
		}
	}
	z.Set(MaxZoom)
}

// Out goes to the next step down.
func (z *Zoom) Out() {
	for i := len(ZoomSteps) - 1; i >= 0; i-- {
		if s := ZoomSteps[i]; s < z.v-0.001 {
			z.Set(s)
			return
		}
	}
	z.Set(MinZoom)
}

// Reset goes back to 100%.
func (z *Zoom) Reset() { z.Set(1) }

// Scale zooms by f, as a pinch or ctrl+touchpad scroll does: continuous,
// clamped to the range.
func (z *Zoom) Scale(f float32) {
	if f <= 0 || math.IsNaN(float64(f)) {
		return
	}
	z.Set(z.v * f)
}

// ZoomAction is what a key with ctrl/cmd held does to the zoom.
type ZoomAction int

// Zoom actions.
const (
	ZoomNone ZoomAction = iota
	ZoomIn
	ZoomOut
	ZoomReset
)

// Do applies act.
func (z *Zoom) Do(act ZoomAction) {
	switch act {
	case ZoomIn:
		z.In()
	case ZoomOut:
		z.Out()
	case ZoomReset:
		z.Reset()
	}
}

// KeyAction maps a browser KeyboardEvent's key and code, with ctrl or
// meta held, to a zoom action: by the character typed first ("+" or "="
// in, "-" or "_" out, "0" reset), so that any layout's plus key zooms in,
// then by position (code) for the numpad and for layouts whose zoom keys
// type something else (AZERTY's "à" on Digit0, a Cyrillic layout).
func KeyAction(key, code string, ctrl, meta, alt bool) ZoomAction {
	if !ctrl && !meta || alt {
		return ZoomNone
	}
	switch key {
	case "+", "=":
		return ZoomIn
	case "-", "_":
		return ZoomOut
	case "0":
		return ZoomReset
	}
	switch code {
	case "NumpadAdd", "Equal":
		return ZoomIn
	case "NumpadSubtract", "Minus":
		return ZoomOut
	case "Numpad0", "Digit0":
		return ZoomReset
	}
	return ZoomNone
}

// zoomMods are the modifiers that zoom with + - 0: ctrl, and cmd (which
// a browser on macOS reports as Super).
var zoomMods = []ui.Modifiers{ui.Ctrl, ui.Super}

// Frame takes ctrl/cmd + = (or +), - and 0 and zooms the content. Call it
// first thing in every frame of the window's view: what is built after it
// is laid out at the zoomed size, so c.Size() is the content's.
//
// MyGo hands a key to a shortcut by what it types, or, where the layout
// types no US key there, by its position (PhysicalKey), so a Cyrillic
// layout zooms with the same keys. In the browser the window listener of
// zoom_js.go takes these keys first, by KeyboardEvent key and code.
func (z *Zoom) Frame(c *ui.Context) {
	for _, m := range zoomMods {
		if c.Shortcut(m, ui.KeyEqual) || c.Shortcut(m|ui.Shift, ui.KeyEqual) {
			z.In()
		}
		if c.Shortcut(m, ui.KeyMinus) || c.Shortcut(m|ui.Shift, ui.KeyMinus) {
			z.Out()
		}
		if c.Shortcut(m, ui.Key0) {
			z.Reset()
		}
	}
	c.SetZoom(z.v)
}

// Input takes a pinch (InputZoom) and ctrl/cmd + a wheel's notch on the
// element it handles the input of, zooming around the pointer (x, y, in
// the content's DIPs relative to the window). anchor, if not nil, is told
// the zoom before and after, to keep what is under the pointer there.
func (z *Zoom) Input(ev ui.InputEvent, anchor func(x, y, from, to float32)) bool {
	from := z.v
	switch {
	case ev.Kind == ui.InputZoom:
		z.Scale(ev.Scale)
	case ev.Kind == ui.InputScroll && !ev.Precise && ev.Mods&(ui.Ctrl|ui.Super) != 0 && ev.DY != 0:
		if ev.DY < 0 {
			z.In()
		} else {
			z.Out()
		}
	default:
		return false
	}
	if anchor != nil && z.v != from {
		anchor(ev.X, ev.Y, from, z.v)
	}
	return true
}

// anchorY returns the scroll offset that keeps the content under the
// pointer where it shows as the zoom goes from one to to: y is the
// pointer in content DIPs at zoom from, top the scroll container's top,
// cur its offset. Headers above it are in content DIPs, as the
// container's top is, so they keep their place in them; only the
// pointer's place in the content moves, y*from/to.
func anchorY(cur, top, y, from, to float32) float32 {
	at := cur + (y - top)    // content offset under the pointer
	shown := y*from/to - top // where the pointer is in the container after
	return max(0, at-shown)
}
