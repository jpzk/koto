package shell

import (
	"testing"

	"github.com/egoist/mygo/ui"
)

// zoomHarness is the shell over the mock with its zoom kept in store.
func zoomHarness(t *testing.T, store Store) *harness {
	t.Helper()
	h := newHarness(t, 0)
	h.app.SetZoom(NewZoom(store))
	h.tt.Frame()
	return h
}

func (h *harness) wantZoom(want float32) {
	h.t.Helper()
	h.tt.Frame()
	if got := h.app.Zoom().Value(); got != want {
		h.t.Fatalf("zoom %v, want %v", got, want)
	}
	if s := h.app.Snapshot(); s.Zoom != want {
		h.t.Fatalf("snapshot zoom %v, want %v", s.Zoom, want)
	}
}

// ctrl/cmd + = (and +, shift =) steps up, - steps down, through the
// browser's steps, clamped at 50% and 200%; 0 resets. A layout that types
// no US key there zooms by position (KeyAt: PhysicalKey only).
func TestZoomKeys(t *testing.T) {
	h := zoomHarness(t, nil)
	h.wantZoom(1)
	h.tt.Key(ui.Ctrl, ui.KeyEqual)
	h.wantZoom(1.1)
	h.tt.Key(ui.Ctrl|ui.Shift, ui.KeyEqual) // "+"
	h.wantZoom(1.25)
	h.tt.Key(ui.Super, ui.KeyEqual) // cmd on macOS
	h.wantZoom(1.5)
	h.tt.KeyAt(ui.Ctrl, ui.KeyEqual) // non-US layout, by position
	h.wantZoom(1.75)
	for range 5 {
		h.tt.Key(ui.Ctrl, ui.KeyEqual)
	}
	h.wantZoom(2) // clamped
	h.tt.Key(ui.Ctrl, ui.Key0)
	h.wantZoom(1)
	h.tt.Key(ui.Ctrl, ui.KeyMinus)
	h.wantZoom(0.9)
	h.tt.KeyAt(ui.Super, ui.KeyMinus)
	h.wantZoom(0.8)
	for range 6 {
		h.tt.Key(ui.Ctrl, ui.KeyMinus)
	}
	h.wantZoom(0.5) // clamped
	h.tt.KeyAt(ui.Ctrl, ui.Key0)
	h.wantZoom(1)
	// Without the modifier the keys type, they do not zoom.
	h.tt.Key(0, ui.KeyEqual)
	h.wantZoom(1)
	// The content is laid out at the zoomed size.
	h.tt.Key(ui.Ctrl, ui.KeyEqual)
	h.tt.Key(ui.Ctrl, ui.KeyEqual)
	h.wantZoom(1.25)
	if w := h.app.Snapshot().Width; w != 1100/1.25 {
		t.Errorf("content width %v at 125%%, want %v", w, 1100/1.25)
	}
}

// The browser's KeyboardEvent key and code: any layout's plus, the
// numpad, AZERTY and Cyrillic by position.
func TestZoomKeyAction(t *testing.T) {
	for _, c := range []struct {
		key, code       string
		ctrl, meta, alt bool
		want            ZoomAction
	}{
		{"=", "Equal", true, false, false, ZoomIn},
		{"+", "Equal", true, false, false, ZoomIn},        // shift = on US
		{"+", "BracketRight", true, false, false, ZoomIn}, // German
		{"+", "NumpadAdd", true, false, false, ZoomIn},
		{"=", "Slash", false, true, false, ZoomIn}, // AZERTY, cmd
		{"-", "Minus", true, false, false, ZoomOut},
		{"_", "Minus", true, false, false, ZoomOut},
		{"-", "Slash", true, false, false, ZoomOut}, // German
		{"-", "NumpadSubtract", false, true, false, ZoomOut},
		{"ß", "Minus", true, false, false, ZoomOut}, // position
		{"0", "Digit0", true, false, false, ZoomReset},
		{"0", "Numpad0", true, false, false, ZoomReset},
		{"à", "Digit0", true, false, false, ZoomReset}, // AZERTY
		{"=", "Equal", false, false, false, ZoomNone},  // typing
		{"=", "Equal", true, false, true, ZoomNone},    // alt: not ours
		{"o", "KeyO", true, false, false, ZoomNone},
		{"1", "Digit1", true, false, false, ZoomNone},
	} {
		if got := KeyAction(c.key, c.code, c.ctrl, c.meta, c.alt); got != c.want {
			t.Errorf("KeyAction(%q, %q, ctrl=%v meta=%v alt=%v) = %v, want %v", c.key, c.code, c.ctrl, c.meta, c.alt, got, c.want)
		}
	}
}

// A pinch (ctrl+wheel on a touchpad in the browser, Safari's gestures)
// zooms continuously, clamped to 50%..200%; buttons then step from there.
func TestZoomPointer(t *testing.T) {
	h := zoomHarness(t, nil)
	h.tt.Pinch(500, 300, 1.3)
	h.wantZoom(1.3)
	h.tt.Pinch(500, 300, 10)
	h.wantZoom(2)
	h.tt.Pinch(500, 300, 0.01)
	h.wantZoom(0.5)
	h.tt.Pinch(500, 300, 1.5)
	h.wantZoom(0.75)
	h.tt.Key(ui.Ctrl, ui.KeyEqual) // 75% -> next step up
	h.wantZoom(0.8)
	h.tt.Pinch(400, 200, 1/0.8)
	h.wantZoom(1)
}

// ctrl/cmd + a wheel's notch steps; a plain wheel scrolls.
func TestZoomWheel(t *testing.T) {
	z := NewZoom(nil)
	var anchored [4]float32
	anchor := func(x, y, from, to float32) { anchored = [4]float32{x, y, from, to} }
	if !z.Input(ui.InputEvent{Kind: ui.InputScroll, DY: -120, Mods: ui.Ctrl, X: 10, Y: 20}, anchor) || z.Value() != 1.1 {
		t.Fatalf("ctrl+wheel up: zoom %v", z.Value())
	}
	if anchored != [4]float32{10, 20, 1, 1.1} {
		t.Errorf("anchor %v", anchored)
	}
	if !z.Input(ui.InputEvent{Kind: ui.InputScroll, DY: 120, Mods: ui.Super}, nil) || z.Value() != 1 {
		t.Fatalf("cmd+wheel down: zoom %v", z.Value())
	}
	if z.Input(ui.InputEvent{Kind: ui.InputScroll, DY: 120}, nil) || z.Input(ui.InputEvent{Kind: ui.InputScroll, DY: 3, Precise: true, Mods: ui.Ctrl}, nil) {
		t.Fatal("plain wheel or precise scroll taken")
	}
	if z.Value() != 1 {
		t.Fatalf("zoom %v after scrolls", z.Value())
	}
}

// Zooming around the pointer keeps the content under it in place.
func TestZoomAnchor(t *testing.T) {
	// Pointer 150 content DIPs down at 100%, container top at 50,
	// scrolled 100: content 200 is under it. At 200% the pointer is at
	// content y 75, 25 into the container: scrolled 175 keeps 200 there.
	if got := anchorY(100, 50, 150, 1, 2); got != 175 {
		t.Errorf("anchorY = %v, want 175", got)
	}
	if got := anchorY(0, 50, 60, 2, 1); got != 0 {
		t.Errorf("anchorY near the top = %v, want 0 (clamped)", got)
	}
	d := dragScroll{rect: ui.Rect{X: 0, Y: 50, W: 400, H: 300}}
	d.st.Y, d.st.MaxY = 100, 1000
	d.zoomed(500, 150, 1, 2) // outside: unmoved
	if d.st.Y != 100 {
		t.Fatalf("outside the container: scrolled to %v", d.st.Y)
	}
	d.zoomed(100, 150, 1, 2)
	if d.st.Y != 175 {
		t.Fatalf("scrolled to %v, want 175", d.st.Y)
	}
	f := dragScroll{follow: true, rect: d.rect}
	f.st.Y, f.st.MaxY = 1000, 1000
	f.zoomed(100, 150, 1, 2)
	if f.st.Y != 1000 {
		t.Errorf("following log at its end moved to %v", f.st.Y)
	}
}

// There is no on-screen zoom control on either layout: zoom is driven by
// ctrl/cmd + - 0 and pinching only, and both still work with it gone.
func TestZoomNoControl(t *testing.T) {
	h := zoomHarness(t, nil)
	noControl := func(where string) {
		t.Helper()
		for _, s := range []string{"Zoom in", "Zoom out", "Reset zoom", "100%", "110%", "125%", "90%"} {
			if _, ok := h.tt.Find(s); ok {
				t.Errorf("%s: zoom control %q still on screen; texts %q", where, s, h.tt.Texts())
			}
		}
	}
	noControl("desktop")
	h.tt.Key(ui.Ctrl, ui.KeyEqual)
	h.wantZoom(1.1)
	noControl("desktop at 110%")
	h.tt.Key(ui.Ctrl, ui.KeyEqual)
	h.wantZoom(1.25)
	h.tt.Key(ui.Ctrl, ui.Key0)
	h.wantZoom(1)
	h.tt.Key(ui.Ctrl, ui.KeyMinus)
	h.wantZoom(0.9)
	h.tt.Pinch(500, 300, 1/0.9)
	h.wantZoom(1)
	h.tt.SetSize(390, 844)
	h.tt.Frame()
	h.tt.Frame()
	if got := h.app.Layout(); got == "desktop" {
		t.Fatalf("390 wide: layout %q", got)
	}
	noControl("mobile")
}

// The zoom is kept in the Store (localStorage koto.zoom in the browser)
// and read back; unreadable or out of range values do no harm.
func TestZoomPersist(t *testing.T) {
	store := MemStore{}
	h := zoomHarness(t, store)
	h.tt.Key(ui.Ctrl, ui.KeyEqual)
	h.tt.Key(ui.Ctrl, ui.KeyEqual)
	h.wantZoom(1.25)
	if got := store[ZoomKey]; got != "1.25" {
		t.Fatalf("stored %q under %q, want 1.25", got, ZoomKey)
	}
	h2 := zoomHarness(t, store) // a reload
	h2.wantZoom(1.25)
	if w := h2.app.Snapshot().Width; w != 1100/1.25 {
		t.Errorf("reloaded content width %v", w)
	}
	h2.tt.Key(ui.Ctrl, ui.Key0)
	h2.wantZoom(1)
	if got := store[ZoomKey]; got != "1" {
		t.Errorf("after reset stored %q", got)
	}
	for in, want := range map[string]float32{"": 1, "x": 1, "NaN": 1, "-1": 1, "0": 1, "9": 2, "0.1": 0.5, "1.5": 1.5, "Inf": 1} {
		if got := NewZoom(MemStore{ZoomKey: in}).Value(); got != want {
			t.Errorf("stored %q: zoom %v, want %v", in, got, want)
		}
	}
}

// The layout breakpoint is the content's width: 1000 wide is the desktop
// layout, at 200% its content is 500 wide, the mobile one.
func TestZoomMobileBreakpoint(t *testing.T) {
	h := zoomHarness(t, nil)
	h.tt.SetSize(1000, 720)
	h.tt.Frame()
	if got := h.app.Layout(); got != "desktop" {
		t.Fatalf("1000 wide at 100%%: layout %q", got)
	}
	h.app.Zoom().Set(2)
	h.tt.Frame()
	h.tt.Frame()
	if got, w := h.app.Layout(), h.app.Snapshot().Width; got != "mobile-tree" || w != 500 {
		t.Fatalf("1000 wide at 200%%: layout %q width %v", got, w)
	}
	// ctrl 0 (there is no on-screen control) brings the desktop back.
	h.wantNoLabel("Reset zoom")
	h.tt.Key(ui.Ctrl, ui.Key0)
	h.wantZoom(1)
	if got := h.app.Layout(); got != "desktop" {
		t.Errorf("after reset: layout %q", got)
	}
}
