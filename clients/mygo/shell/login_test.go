package shell

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"koto/clients/mygo/qrscan/qrtest"
)

const (
	hereOrigin = "https://koto.example:8444"
	hereLink   = hereOrigin + "/#pair=a3f9c1" // the good code
	staleLink  = hereOrigin + "/#pair=000000"
	otherLink  = "https://other.example/#pair=a3f9c1"
	badLink    = "https://koto.example:8444/?next=x#pair=a3f9c1"
)

// fakeCamera is a Camera that is shown QR codes.
type fakeCamera struct {
	on, shown bool
	opens     int
	box       ui.Rect
	look      func(pix []byte, w, h int)
	failed    func(CameraError)
}

func (f *fakeCamera) Open(look func(pix []byte, w, h int), failed func(CameraError)) {
	f.on, f.look, f.failed = true, look, failed
	f.opens++
}
func (f *fakeCamera) Place(box, _ ui.Rect, _ float32) { f.box, f.shown = box, f.on }
func (f *fakeCamera) Hide()                           { f.shown = false }
func (f *fakeCamera) Close()                          { f.on, f.shown = false, false }

// scanHarness is the login screen on its scanner.
type scanHarness struct {
	*loginHarness
	cam    *fakeCamera
	went   []string
	camOn  []bool // whether the camera was on when the page was left
	clock  time.Time
	doneOn bool // whether it was on when the app started
}

func newScanHarness(t *testing.T, w, h int) *scanHarness {
	x := &scanHarness{loginHarness: newLoginHarness(t, "a3f9c1", w, h), cam: &fakeCamera{}, clock: time.Now()}
	x.now = func() time.Time { return x.clock }
	x.SetScanner(x.cam, hereOrigin, func(u string) { x.went, x.camOn = append(x.went, u), append(x.camOn, x.cam.on) }, NewZoom(nil))
	done := x.Login.done
	x.Login.done = func() { x.doneOn = x.cam.on; done() }
	x.settle()
	return x
}

// settle runs what was posted until nothing is under way.
func (x *scanHarness) settle() {
	x.t.Helper()
	for {
		select {
		case fn := <-x.q:
			fn()
		default:
			x.drain()
			x.tt.Frame() // Field is of the frame before
			if len(x.q) == 0 {
				return
			}
		}
	}
}

// see holds the QR code of text into the camera for a few pictures.
func (x *scanHarness) see(text string) {
	x.t.Helper()
	pix := qrtest.Get(text).Picture(qrtest.View{Side: 480, Module: 6, Turn: 7, Noise: 8})
	for range 3 {
		if x.cam.on {
			x.cam.look(pix, 480, 480)
		}
		x.settle()
	}
}

func (x *scanHarness) click(label string) {
	x.t.Helper()
	if err := x.tt.Click(label); err != nil {
		x.t.Fatal(err)
	}
	x.settle()
}

func (x *scanHarness) has(want bool, part string) {
	x.t.Helper()
	if got := slices.ContainsFunc(x.tt.Texts(), func(s string) bool { return strings.Contains(s, part) }); got != want {
		x.t.Errorf("%q on the screen: %v, want %v in %q", part, got, want, x.tt.Texts())
	}
}

func scanSizes(t *testing.T, fn func(t *testing.T, x *scanHarness)) {
	for name, s := range map[string][2]int{"phone": {390, 844}, "small phone": {320, 568}, "desktop": {1280, 800}} {
		t.Run(name, func(t *testing.T) { fn(t, newScanHarness(t, s[0], s[1])) })
	}
}

func TestScanLogsIn(t *testing.T) {
	scanSizes(t, func(t *testing.T, x *scanHarness) {
		if !x.cam.on || !x.cam.shown || x.cam.opens != 1 {
			t.Fatalf("camera %+v, want it on and shown at once", x.cam)
		}
		x.has(true, "Scan the QR code from koto web pair.")
		w, h := x.tt.Image().Bounds().Dx(), x.tt.Image().Bounds().Dy()
		if b := x.cam.box; b.W < 120 || b.W != b.H || b.X < 0 || b.Y < 0 || int(b.X+b.W) > w || int(b.Y+b.H) > h {
			t.Errorf("picture at %v", b)
		}
		x.see(hereLink)
		if x.done != 1 || !slices.Equal(x.got, []string{"a3f9c1"}) || len(x.went) != 0 {
			t.Fatalf("done %d, sent %q, went %q", x.done, x.got, x.went)
		}
		if x.cam.on || x.doneOn {
			t.Error("the camera is on after the login")
		}
	})
}

func TestScanOtherOriginAsks(t *testing.T) {
	scanSizes(t, func(t *testing.T, x *scanHarness) {
		x.see(otherLink)
		if len(x.got) != 0 || len(x.went) != 0 || x.cam.shown {
			t.Fatalf("sent %q, went %q, picture over the question %v", x.got, x.went, x.cam.shown)
		}
		x.has(true, "This code is for another koto:")
		x.has(true, "other.example")

		// No: it scans on, and does not ask again while the code is in view.
		x.click("Cancel")
		x.see(otherLink)
		x.has(false, "This code is for another koto:")
		if !x.cam.on || !x.cam.shown {
			t.Error("not scanning after Cancel")
		}
		x.clock = x.clock.Add(passedFor)
		x.see(otherLink)
		x.has(true, "This code is for another koto:")
		x.tt.Key(0, ui.KeyEscape)
		x.settle()
		x.has(false, "This code is for another koto:")

		x.clock = x.clock.Add(passedFor)
		x.see(otherLink)
		x.click("Open")
		if !slices.Equal(x.went, []string{otherLink}) || x.camOn[0] || x.cam.on || len(x.got) != 0 {
			t.Errorf("went %q with the camera on %v, now %v, sent %q", x.went, x.camOn, x.cam.on, x.got)
		}
		x.has(true, "Opening other.example")
		x.click("Back")
		if !x.cam.on {
			t.Error("Back does not scan")
		}
	})
}

func TestScanBadAndRefusedCodes(t *testing.T) {
	x := newScanHarness(t, 390, 844)
	x.see(badLink)
	x.has(true, "That is not a koto pairing code.")
	if len(x.got) != 0 || len(x.went) != 0 || !x.cam.on {
		t.Fatalf("sent %q, went %q, scanning %v", x.got, x.went, x.cam.on)
	}
	// A refused code goes once, however long it is in view.
	x.see(staleLink)
	x.clock = x.clock.Add(time.Hour)
	x.see(staleLink)
	if !slices.Equal(x.got, []string{"000000"}) || !x.cam.on {
		t.Fatalf("sent %q, scanning %v", x.got, x.cam.on)
	}
	x.has(true, "code refused")
	x.has(true, "Make a new code with koto web pair and scan that.")
	x.see(hereLink)
	if x.done != 1 || x.cam.on {
		t.Errorf("done %d, camera on %v", x.done, x.cam.on)
	}
}

func TestScanSwitch(t *testing.T) {
	scanSizes(t, func(t *testing.T, x *scanHarness) {
		look := x.cam.look
		x.click("Enter address and code")
		if x.cam.on || x.Field().H < TouchTarget {
			t.Fatalf("camera on %v, code field %v", x.cam.on, x.Field())
		}
		if x.address != hereOrigin {
			t.Errorf("address %q", x.address)
		}
		// A picture that was still being read is too late.
		look(qrtest.Get(hereLink).Picture(qrtest.View{Side: 480, Module: 6}), 480, 480)
		x.settle()
		if len(x.got) != 0 {
			t.Fatalf("a late picture sent %q", x.got)
		}
		x.tt.Key(0, ui.KeyEscape)
		x.settle()
		if !x.cam.on || x.cam.opens != 2 {
			t.Errorf("after Escape: %+v", x.cam)
		}
		x.click("Enter address and code")
		x.click("Scan the QR code")
		if !x.cam.on || !x.cam.shown {
			t.Errorf("after the button: %+v", x.cam)
		}
		x.click("Enter address and code")
		x.focus()
		x.tt.Type("a3f 9c1")
		x.tt.Key(0, ui.KeyEnter)
		x.settle()
		if x.done != 1 || x.cam.on {
			t.Errorf("typed: done %d, err %q, camera on %v", x.done, x.Err(), x.cam.on)
		}
	})
}

func TestCameraFallback(t *testing.T) {
	for _, e := range []CameraError{CameraDenied, CameraMissing, CameraBusy, CameraInsecure, CameraFailed} {
		scanSizes(t, func(t *testing.T, x *scanHarness) {
			x.cam.failed(e)
			x.settle()
			if x.cam.on || x.Field().W == 0 {
				t.Fatalf("%s: camera on %v, code field %v", e, x.cam.on, x.Field())
			}
			x.has(true, e.Error())
			x.has(e != CameraInsecure, "Try the camera again")
			if e != CameraInsecure {
				x.click("Try the camera again")
				if !x.cam.on || x.cam.opens != 2 {
					t.Errorf("%s: not tried again: %+v", e, x.cam)
				}
			}
		})
	}
	// None at all: a native build.
	x := newLoginHarness(t, "a3f9c1", 390, 844)
	x.SetScanner(nil, "", nil, NewZoom(nil))
	x.tt.Frame()
	if !contains(x.tt.Texts(), "No camera here.") || x.tt.HasText("Try the camera again") || x.Field().W == 0 {
		t.Errorf("without a camera: %q", x.tt.Texts())
	}
}

func TestLoginAddress(t *testing.T) {
	for _, c := range []struct{ address, went, err string }{
		{address: hereOrigin},
		{address: "koto.example:8444/"},
		{address: "https://other.example/", went: "https://other.example/#pair=a3f9c1"},
		{address: "http://other.example", err: errNoHTTPS.Error()},
		{address: "https://me@other.example", err: errAddress.Error()},
		{address: "", err: errAddress.Error()},
	} {
		x := newScanHarness(t, 390, 844)
		x.click("Enter address and code")
		x.address, x.code = c.address, "A3F-9C1"
		x.click("Log in")
		went := strings.Join(x.went, " ")
		if own := c.went == "" && c.err == ""; went != c.went || x.Err() != c.err || (x.done == 1) != own || (len(x.got) == 1) != own {
			t.Errorf("%q: went %q, err %q, sent %q, done %d", c.address, went, x.Err(), x.got, x.done)
		}
	}
	// A page on http has no camera, but its own address is still good.
	x := newLoginHarness(t, "a3f9c1", 390, 844)
	x.SetScanner(nil, "http://100.64.0.7:7414", nil, NewZoom(nil))
	x.SetCode("a3f9c1")
	x.Submit()
	x.drain()
	if x.done != 1 {
		t.Errorf("own http address: %q", x.Err())
	}
}

// The pairing link the page was opened with: the camera waits for its answer.
func TestPairLinkBeforeCamera(t *testing.T) {
	for code, want := range map[string]int{"a3f9c1": 1, "000000": 0} {
		cam := &fakeCamera{}
		x := newLoginHarness(t, "a3f9c1", 390, 844)
		x.SetScanner(cam, hereOrigin, nil, NewZoom(nil))
		x.Pair(code)
		x.tt.Frame()
		if cam.opens != 0 {
			t.Errorf("%s: the camera started before the answer", code)
		}
		x.drain()
		if x.done != want || cam.on != (want == 0) {
			t.Errorf("%s: done %d, camera on %v", code, x.done, cam.on)
		}
	}
}

// Everything fits, and what is tapped is large enough for a finger.
func TestLoginLayout(t *testing.T) {
	scanSizes(t, func(t *testing.T, x *scanHarness) {
		w, h := float32(x.tt.Image().Bounds().Dx()), float32(x.tt.Image().Bounds().Dy())
		check := func(what string) {
			t.Helper()
			for _, s := range x.tt.Texts() {
				if r, ok := x.tt.Find(s); ok && (r.X < 0 || r.X+r.W > w || r.Y < 0 || r.Y+r.H > h) {
					t.Errorf("%s: %q at %v is off the %vx%v screen", what, s, r, w, h)
				}
			}
		}
		// The upper and the lower edge of a finger's target.
		edges := func(label string, back func()) {
			t.Helper()
			for _, dy := range []float32{1 - TouchTarget/2, TouchTarget/2 - 1} {
				r, ok := x.tt.Find(label)
				if !ok {
					t.Fatalf("no %q in %q", label, x.tt.Texts())
				}
				x.tt.ClickAt(r.X+r.W/2, r.Y+r.H/2+dy)
				x.settle()
				if contains(x.tt.Texts(), label) {
					t.Errorf("%q does not take a tap %v from its middle", label, dy)
				}
				back()
			}
		}
		ask := func() {
			x.clock = x.clock.Add(passedFor)
			x.see(otherLink)
		}
		check("scanner")
		edges("Enter address and code", func() { x.click("Scan the QR code") })
		x.see(badLink)
		check("bad code")
		x.see(otherLink)
		check("question")
		edges("Cancel", ask)
		edges("Open", func() { x.click("Back"); ask() })
		x.click("Open")
		check("leaving")
		edges("Back", func() { ask(); x.click("Open") })
		x.click("Back")
		x.click("Enter address and code")
		check("fields")
		edges("Scan the QR code", func() { x.click("Enter address and code") })
	})
}
