package shell

import (
	"context"
	"errors"
	"sync"
	"testing"

	"github.com/egoist/mygo/ui"

	"koto/clients/mygo/backend"
	"koto/clients/mygo/backend/mock"
)

// The browser shows the touch keyboard while the window takes text
// (Tester.TextInputActive), so that is the keyboard in these tests.

const phoneW, phoneH, phoneKbH = 390, 844, 508 // the height left above an open keyboard

// phone opens the first session's chat on a phone.
func phone(t *testing.T, opt mock.Options) (*harness, *chat) {
	t.Helper()
	h := newHarnessWith(t, opt)
	ch := enterLayout(t, h, true)
	h.drainUntil("turn idle", func() bool { return ch.turn == backend.TurnIdle })
	return h, ch
}

func (h *harness) at(label string) (x, y float32) {
	h.t.Helper()
	r, ok := h.tt.Find(label)
	if !ok {
		h.t.Fatalf("no %q; texts %q", label, h.tt.Texts())
	}
	return r.X + r.W/2, r.Y + r.H/2
}

// kbTap taps label with a finger and returns whether the keyboard was open
// while the finger was down and after it.
func (h *harness) kbTap(label string) (down, up bool) {
	h.t.Helper()
	x, y := h.at(label)
	h.tt.FingerDown(x, y)
	h.tt.Frame()
	down, _ = h.tt.TextInputActive()
	h.tt.FingerUp(x, y)
	h.tt.Frame()
	up, _ = h.tt.TextInputActive()
	return down, up
}

// typing opens the keyboard on the message box and types s.
func (h *harness) typing(s string) {
	h.t.Helper()
	if _, up := h.kbTap("Message"); !up {
		h.t.Fatal("a tap on the message box does not open the keyboard")
	}
	h.tt.SetSize(phoneW, phoneKbH)
	h.tt.Frame()
	h.tt.Type(s)
	h.tt.Frame()
	if h.app.draft != s {
		h.t.Fatalf("draft %q, want %q", h.app.draft, s)
	}
}

// keeps taps label and fails if the keyboard closed at any point.
func (h *harness) keeps(label string) {
	h.t.Helper()
	if down, up := h.kbTap(label); !down || !up {
		h.t.Errorf("tap on %s: keyboard open while pressed %v, after %v; want both", label, down, up)
	}
	if !h.tt.Focused("Message") {
		h.t.Errorf("tap on %s took the focus from the message box", label)
	}
}

// A tap on Send, Steer or Interrupt leaves the keyboard open throughout;
// the next text goes into the emptied draft and the chat shows its end.
func TestTapKeepsKeyboard(t *testing.T) {
	hold := make(chan struct{})
	release := sync.OnceFunc(func() { close(hold) })
	t.Cleanup(release)
	h, ch := phone(t, mock.Options{Hold: hold})
	h.typing("first")
	h.keeps("Send")
	if h.app.draft != "" {
		t.Fatalf("draft %q after Send", h.app.draft)
	}
	h.drainUntil("running", func() bool { return ch.turn == backend.TurnRunning })
	h.tt.Frame()
	if st := h.app.chatScroll.st; st.MaxY <= 0 || st.Y < st.MaxY-2 {
		t.Errorf("chat at %v of %v after Send, want its end", st.Y, st.MaxY)
	}
	h.tt.Type("go left")
	h.tt.Frame()
	if h.app.draft != "go left" {
		t.Fatalf("draft %q typed right after Send", h.app.draft)
	}
	h.keeps("Steer")
	if h.app.draft != "" {
		t.Fatalf("draft %q after Steer", h.app.draft)
	}
	h.keeps("Steer") // nothing to send: disabled
	h.keeps("Interrupt")
	h.drainUntil("interrupted", func() bool { return ch.turn == backend.TurnIdle })
	h.keeps("Send") // disabled
}

// So do attach, its choice of file or camera, and removing the image.
func TestAttachKeepsKeyboard(t *testing.T) {
	h, _ := phone(t, mock.Options{})
	pick := func(done func(string, []byte, error)) { go done("pick.png", pngBytes(t, 12, 9), nil) }
	h.app.SetPicker(pick)
	h.app.SetCamera(pick)
	h.tt.Frame()
	h.typing("look")
	for _, from := range []string{"Photo or file", "Camera"} {
		h.keeps("Attach")
		h.keeps(from)
		h.drainUntil("picked", func() bool { return h.app.Attached() == "pick.png" && h.app.attach.bmp != nil })
		h.keeps("Remove image")
		if h.app.Attached() != "" {
			t.Fatal("the image is still attached")
		}
	}
	h.keeps("Attach")
	h.keeps("Attach") // closes the choice
}

// A closed keyboard stays closed, however it was closed; Send still sends.
func TestTapLeavesKeyboardClosed(t *testing.T) {
	for _, tc := range []struct {
		name  string
		shut  func(h *harness)
		quiet bool // closed until the finger is down
	}{
		{"tap on the chat", func(h *harness) {
			h.tt.FingerDown(195, 200)
			h.tt.FingerUp(195, 200)
		}, true},
		{"Done key, the page loses the focus", func(h *harness) { h.tt.SetFocused(false) }, true},
		{"Android back, the focus stays", func(h *harness) {}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, _ := phone(t, mock.Options{})
			h.typing("typed earlier")
			tc.shut(h)
			h.tt.SetSize(phoneW, phoneH)
			h.tt.Frame()
			h.tt.Frame()
			if open, _ := h.tt.TextInputActive(); tc.quiet && open {
				t.Fatal("the keyboard did not close")
			}
			x, y := h.at("Send")
			h.tt.SetFocused(true) // the page takes it back on every press
			h.tt.FingerDown(x, y)
			down, _ := h.tt.TextInputActive()
			h.tt.FingerUp(x, y)
			h.tt.Frame()
			up, _ := h.tt.TextInputActive()
			if down || up {
				t.Errorf("Send opened the keyboard: pressed %v, after %v", down, up)
			}
			if h.app.draft != "" {
				t.Errorf("draft %q, not sent", h.app.draft)
			}
			// The message box opens it again, and Send keeps it again.
			h.typing("next")
			h.keeps("Send")
		})
	}
}

// Taps outside the message box close the keyboard as before.
func TestTapOutsideClosesKeyboard(t *testing.T) {
	h, _ := phone(t, mock.Options{})
	h.typing("draft")
	h.tt.FingerDown(195, 200)
	h.tt.FingerUp(195, 200)
	h.tt.Frame()
	if open, _ := h.tt.TextInputActive(); open {
		t.Error("a tap on the chat left the keyboard open")
	}
	for _, label := range []string{"Context", "Back"} {
		h, _ := phone(t, mock.Options{})
		h.typing("draft")
		if _, up := h.kbTap(label); up {
			t.Errorf("%s left the keyboard open", label)
		}
	}
}

// noSend is a backend whose Send fails.
type noSend struct{ backend.Backend }

func (noSend) Send(context.Context, string, string, string, *backend.Image) error {
	return errors.New("no route")
}

// A send that fails keeps the keyboard and gives back the text and image,
// but not over something typed since.
func TestFailedSendKeepsDraft(t *testing.T) {
	h, ch := phone(t, mock.Options{})
	h.app.be = noSend{h.app.be}
	h.typing("precious")
	if err := h.app.Attach("a.png", pngBytes(t, 12, 9)); err != nil {
		t.Fatal(err)
	}
	h.tt.Frame()
	h.keeps("Send")
	h.drainUntil("the error", func() bool { return h.app.errText == "no route" })
	if h.app.draft != "precious" || h.app.Attached() != "a.png" || len(ch.sentImgs) != 0 {
		t.Fatalf("draft %q, image %q, %d images waiting for an echo", h.app.draft, h.app.Attached(), len(ch.sentImgs))
	}
	if open, _ := h.tt.TextInputActive(); !open || !h.tt.Focused("Message") {
		t.Error("the failure closed the keyboard")
	}
	h.tt.Type("!") // goes on behind the text given back
	h.tt.Frame()
	if h.app.draft != "precious!" {
		t.Errorf("draft %q after typing on", h.app.draft)
	}
	h.app.errText = ""
	h.keeps("Send")
	h.tt.Type("newer")
	h.tt.Frame()
	h.drainUntil("the error", func() bool { return h.app.errText == "no route" })
	if h.app.draft != "newer" {
		t.Errorf("draft %q, want what was typed since", h.app.draft)
	}
}

// On the desktop Tab goes from the message box to Send, and Enter and
// Space press it there.
func TestSendByKeyboard(t *testing.T) {
	for _, key := range []ui.Key{ui.KeyEnter, ui.KeySpace} {
		h := newHarness(t, 0)
		ch := h.app.current()
		h.drainUntil("turn idle", func() bool { return ch.turn == backend.TurnIdle })
		before := len(ch.items)
		h.click("Message")
		h.tt.Type("by key")
		h.tt.Frame()
		for i := 0; !h.tt.Focused("Send"); i++ {
			if i == 5 {
				t.Fatal("Tab does not reach Send")
			}
			h.tt.Key(0, ui.KeyTab)
			h.tt.Frame()
		}
		h.tt.Key(0, key)
		h.tt.Frame()
		if h.app.draft != "" {
			t.Fatalf("key %v on Send left the draft %q", key, h.app.draft)
		}
		if !h.tt.Focused("Send") {
			t.Errorf("key %v moved the focus off Send", key)
		}
		h.drainUntil("user echo", func() bool { return len(ch.items) > before })
	}
}

// The window's height tells a keyboard closed under a focused text box.
func TestTouchKeyboard(t *testing.T) {
	var k touchKeyboard
	for i, s := range []struct {
		w, h float32
		text bool
		shut bool
	}{
		{390, 844, false, false},
		{390, 844, true, false}, // focused, the keyboard is on its way
		{390, 508, true, false},
		{390, 548, true, false}, // the suggestion bar went
		{390, 844, true, true},  // Android back
		{390, 508, true, false}, // tapped again
		{844, 200, true, false}, // the phone turned
		{390, 508, true, false},
		{390, 844, false, false},
		{390, 844, true, true},  // the page has its focus back, the keyboard is still closed
		{390, 508, true, false}, // and opens
	} {
		if k.frame(s.w, s.h, s.text); k.shut != s.shut {
			t.Errorf("step %d %+v: shut %v", i, s, k.shut)
		}
	}
}
