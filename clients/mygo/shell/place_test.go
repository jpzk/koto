package shell

import (
	"errors"
	"math"
	"strings"
	"testing"
	"time"

	"koto/clients/mygo/backend"
	"koto/clients/mygo/backend/mock"
)

// device is a stand-in for the browser's geolocation: it counts what it is
// asked and answers when the test says so.
type device struct {
	h    *harness
	asks []func(Position, error)
}

func (h *harness) device() *device {
	d := &device{h: h}
	h.app.SetLocator(func(done func(Position, error)) { d.asks = append(d.asks, done) })
	h.tt.Frame()
	return d
}

// answer has the n-th question answered, and applies what that posts.
func (d *device) answer(n int, p Position, err error) {
	d.h.t.Helper()
	d.asks[n](p, err)
	for {
		select {
		case fn := <-d.h.q:
			fn()
			d.h.tt.Frame()
		default:
			d.h.tt.Frame()
			return
		}
	}
}

func (d *device) tap() {
	d.h.t.Helper()
	n := len(d.asks)
	d.h.click("Attach")
	d.h.tt.Frame()
	d.h.click("Location")
	d.h.tt.Frame()
	if len(d.asks) != n+1 {
		d.h.t.Fatalf("a tap on Location asked %d times, want 1", len(d.asks)-n)
	}
}

func (h *harness) placeIs(want string) {
	h.t.Helper()
	if got := h.app.Snapshot().Place; got != want {
		h.t.Errorf("place %q, want %q", got, want)
	}
}

// here is the test's position, read as the app's clock (now) runs.
var here = Position{Lat: 52.5200066, Lon: 13.404954, Acc: 12, At: time.Date(2026, 12, 28, 11, 30, 5, 0, time.UTC)}

func placeHarness(t *testing.T, mobile bool) (*harness, *device, chan sent) {
	t.Helper()
	h, got := imgHarness(t)
	h.app.clock = func() time.Time { return here.At.Add(10 * time.Second) }
	enterLayout(t, h, mobile)
	h.app.SetPicker(func(func(string, []byte, error)) { t.Error("the file picker opened") })
	if mobile {
		h.app.SetCamera(func(func(string, []byte, error)) { t.Error("the camera opened") })
	}
	return h, h.device(), got
}

func nothingSent(t *testing.T, got chan sent) {
	t.Helper()
	select {
	case s := <-got:
		t.Fatalf("sent %q before Send", s.text)
	case <-time.After(50 * time.Millisecond):
	}
}

// The device is asked by the tap on Location, not by the start, a frame, the
// menu, typing or Send; nothing goes out before Send; then one line does.
func TestPlaceOnlyAfterTap(t *testing.T) {
	for _, mobile := range []bool{false, true} {
		h, d, got := placeHarness(t, mobile)
		h.app.SetDraft("hello")
		h.tt.Frame()
		h.click("Attach")
		h.tt.Frame()
		h.want("Location")
		h.want("Photo or file")
		if h.tt.HasText("Camera") != mobile {
			t.Errorf("mobile %v: Camera in the menu %v", mobile, !mobile)
		}
		h.click("Attach")
		h.app.Submit()
		if s := <-got; s.text != "hello" {
			t.Fatalf("sent %q", s.text)
		}
		if len(d.asks) != 0 {
			t.Fatalf("mobile %v: the device was asked without a tap on Location", mobile)
		}
		h.drainUntil("idle", func() bool { return !h.app.running() })

		d.tap()
		h.placeIs("asking")
		h.want("Asking for your location")
		if h.app.canSubmit() {
			t.Error("Send is on with nothing to send yet")
		}
		d.answer(0, here, nil)
		h.placeIs("52.52001, 13.40495 ±12 m")
		h.want("52.52001, 13.40495 ±12 m")
		h.want("Exact")
		h.want("Approximate")
		if mobile {
			h.tapTarget("Exact")
			h.tapTarget("Approximate")
			h.tapTarget("Remove location")
		}
		nothingSent(t, got)
		h.app.SetDraft("I am here")
		h.tt.Frame()
		h.click("Send")
		if s := <-got; s.text != "I am here\n[location: 52.52001, 13.40495 ±12 m, 2026-12-28T11:30Z]" || s.img != nil {
			t.Errorf("sent %q", s.text)
		}
		h.placeIs("")
		if len(d.asks) != 1 {
			t.Errorf("the device was asked %d times for one tap", len(d.asks))
		}
	}
}

// Approximate is what the chip shows and all that goes; back to exact works.
func TestPlaceApproximate(t *testing.T) {
	h, d, got := placeHarness(t, true)
	d.tap()
	d.answer(0, here, nil)
	h.click("Approximate")
	h.placeIs("52.52, 13.40 ±1 km")
	h.want("52.52, 13.40 ±1 km")
	h.click("Exact")
	h.placeIs("52.52001, 13.40495 ±12 m")
	h.click("Approximate")
	h.click("Send") // alone, without text
	if s := <-got; s.text != "[location: 52.52, 13.40 ±1 km, 2026-12-28T11:30Z]" {
		t.Errorf("sent %q", s.text)
	}
}

func TestPlaceWithImage(t *testing.T) {
	h, d, got := placeHarness(t, false)
	if err := h.app.Attach("a.png", pngBytes(t, 8, 8)); err != nil {
		t.Fatal(err)
	}
	d.tap()
	d.answer(0, here, nil)
	h.app.SetDraft("both")
	h.app.Submit()
	if s := <-got; s.img == nil || !strings.HasPrefix(s.text, "both\n[location: 52.52001,") {
		t.Errorf("sent %q, image %v", s.text, s.img != nil)
	}
}

// Every way to no position says why; Try again asks once more, but not where
// it cannot help.
func TestPlaceRefused(t *testing.T) {
	for _, c := range []struct {
		name  string
		p     Position
		err   error
		state LocateError
		text  string
		retry bool
	}{
		{"denied", Position{}, LocateDenied, LocateDenied, "Allow it in the browser's site settings", true},
		{"unavailable", Position{}, LocateUnavailable, LocateUnavailable, "cannot tell where it is", true},
		{"timeout", Position{}, LocateTimeout, LocateTimeout, "No position in time", true},
		{"no secure page", Position{}, LocateInsecure, LocateInsecure, "needs a secure page", false},
		{"another error", Position{}, errors.New("x"), LocateUnavailable, "cannot tell", true},
		{"no number", Position{Lat: math.NaN(), At: here.At}, nil, LocateUnavailable, "cannot tell", true},
		{"not on earth", Position{Lat: 91, At: here.At}, nil, LocateUnavailable, "cannot tell", true},
		{"no accuracy", Position{Acc: math.Inf(1), At: here.At}, nil, LocateUnavailable, "cannot tell", true},
	} {
		t.Run(c.name, func(t *testing.T) {
			h, d, got := placeHarness(t, true)
			d.tap()
			d.answer(0, c.p, c.err)
			h.placeIs(string(c.state))
			if !strings.Contains(strings.Join(h.tt.Texts(), "\n"), c.text) {
				t.Errorf("no %q in %q", c.text, h.tt.Texts())
			}
			h.wantNot("Exact")
			if h.app.canSubmit() {
				t.Error("Send is on")
			}
			if h.tt.HasText("Try again") != c.retry {
				t.Errorf("Try again shows %v", !c.retry)
			}
			if c.retry {
				h.click("Try again")
				h.placeIs("asking")
				d.answer(1, here, nil)
				h.placeIs("52.52001, 13.40495 ±12 m")
				return
			}
			h.app.SetDraft("without")
			h.app.Submit()
			if s := <-got; s.text != "without" {
				t.Errorf("sent %q", s.text)
			}
			h.placeIs("")
		})
	}
}

// An answer that comes after its chip is gone changes nothing: not after
// Remove, Send, another session, a second question or a first answer.
func TestPlaceLateAnswer(t *testing.T) {
	other := Position{Lat: 1, Lon: 2, Acc: 3, At: here.At}
	for _, c := range []struct {
		name string
		do   func(h *harness, d *device, got chan sent)
		want string
	}{
		{"removed", func(h *harness, d *device, _ chan sent) { h.click("Remove location") }, ""},
		{"sent without it", func(h *harness, d *device, got chan sent) {
			h.app.SetDraft("go")
			h.app.Submit()
			if s := <-got; s.text != "go" {
				h.t.Errorf("sent %q", s.text)
			}
		}, ""},
		{"another session", func(h *harness, d *device, _ chan sent) { h.app.Select(Ref{"researcher", "btc-signal"}) }, ""},
		{"there and back", func(h *harness, d *device, _ chan sent) {
			back := h.app.selected
			h.app.Select(Ref{"researcher", "btc-signal"})
			h.app.Select(back)
		}, ""},
		{"asked again", func(h *harness, d *device, _ chan sent) { d.tap() }, "asking"},
		{"timed out", func(h *harness, d *device, _ chan sent) { d.answer(0, Position{}, LocateTimeout) }, "timeout"},
		{"answered", func(h *harness, d *device, _ chan sent) { d.answer(0, other, nil) }, "1.00000, 2.00000 ±3 m"},
		{"the same session", func(h *harness, d *device, _ chan sent) { h.app.Select(h.app.selected) }, "52.52001, 13.40495 ±12 m"},
	} {
		t.Run(c.name, func(t *testing.T) {
			h, d, got := placeHarness(t, false)
			d.tap()
			c.do(h, d, got)
			h.tt.Frame()
			d.answer(0, here, nil)
			h.placeIs(c.want)
		})
	}
}

// A place that is there does not follow into another session's message.
func TestPlaceStaysInItsSession(t *testing.T) {
	h, d, got := placeHarness(t, false)
	d.tap()
	d.answer(0, here, nil)
	h.app.SetDraft("over there")
	h.app.Select(Ref{"researcher", "btc-signal"})
	h.tt.Frame()
	h.placeIs("")
	h.app.Submit()
	if s := <-got; s.text != "over there" {
		t.Errorf("sent %q", s.text)
	}
}

// A position older than a minute says its age before it goes, without a tap
// or a key to draw it, and can be read again; the choice stays.
func TestPlaceOld(t *testing.T) {
	h, d, _ := placeHarness(t, false)
	d.tap()
	d.answer(0, here, nil)
	h.click("Approximate")
	h.wantNot("Read again")
	h.app.clock = func() time.Time { return here.At.Add(3*time.Minute + 5*time.Second) }
	h.tt.Advance(2 * time.Minute)
	h.want("Read 3 minutes ago")
	h.click("Read the location again")
	h.placeIs("asking")
	now := here
	now.At = here.At.Add(3 * time.Minute)
	d.answer(1, now, nil)
	h.placeIs("52.52, 13.40 ±1 km")
	h.wantNot("Read 3 minutes ago")
}

// A steer carries it too; a failed send gives it back.
func TestPlaceSteerAndUnsend(t *testing.T) {
	hold := make(chan struct{})
	h := newHarnessWith(t, mock.Options{Hold: hold})
	defer close(hold)
	h.app.clock = func() time.Time { return here.At }
	d := h.device()
	h.app.SetDraft("start")
	h.app.Submit()
	h.drainUntil("running", h.app.running)
	d.tap()
	d.answer(0, here, nil)
	h.app.Submit()
	h.drainUntil("the steer", func() bool {
		for _, it := range h.app.current().items {
			if strings.Contains(it.Text, "[location: 52.52001, 13.40495 ±12 m, 2026-12-28T11:30Z]") {
				return true
			}
		}
		return false
	})

	pl := &place{pos: here, approx: true}
	h.app.unsend(h.app.selected, "back", nil, pl)
	if h.app.draft != "back" || h.app.place != pl {
		t.Errorf("after a failed send: draft %q, place %v", h.app.draft, h.app.place)
	}
	h.app.draft = ""
	h.app.unsend(h.app.selected, "older", nil, nil)
	if h.app.draft != "" || h.app.place != pl {
		t.Error("a failed send replaced what was begun after it")
	}
}

// In the chat a user's place is a block that asks before it opens the map;
// the same text of an agent is text.
func TestPlaceBlock(t *testing.T) {
	const line = "[location: 52.52000, 13.40500 ±12 m, 2026-12-28T11:30Z]"
	for _, mobile := range []bool{false, true} {
		h, d, _ := placeHarness(t, mobile)
		var opened []string
		h.app.SetOpener(func(u string, _ bool) { opened = append(opened, u) })
		ch := h.app.current()
		h.app.apply(ch, backend.Event{T: backend.EvMsg, ID: "a-1", Role: backend.RoleAssistant, Text: "you said " + "\n\n" + line})
		h.tt.Frame()
		for _, l := range h.app.links {
			if strings.Contains(l.Target, "openstreetmap") {
				t.Fatal("an agent's text is a location block")
			}
		}
		h.want(line)
		h.app.apply(ch, backend.Event{T: backend.EvMsg, ID: "u-1", Role: backend.RoleUser, Text: "meet me\n" + line})
		h.app.chatScroll.toEnd()
		h.app.deskChat.toEnd()
		h.tt.Frame()
		h.tt.Frame()
		h.want("meet me")
		h.wantNot("meet me\n" + line)
		const label = "Location 52.52000, 13.40500 ±12 m"
		if mobile {
			h.tapTarget(label)
		}
		h.click(label)
		h.tt.Frame()
		const url = "https://www.openstreetmap.org/?mlat=52.52000&mlon=13.40500#map=16/52.52000/13.40500"
		if len(opened) != 0 || h.app.Snapshot().Confirm != url {
			t.Fatalf("opened %q, dialog %q; want the dialog first", opened, h.app.Snapshot().Confirm)
		}
		h.want("It tells openstreetmap.org this place.")
		h.click("Open")
		if len(opened) != 1 || opened[0] != url {
			t.Errorf("opened %q", opened)
		}
		if len(d.asks) != 0 {
			t.Error("the chat asked the device")
		}
	}
}
