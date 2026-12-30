package shell

import (
	"testing"

	"koto/clients/mygo/backend"
	"koto/clients/mygo/backend/mock"
)

const (
	toEndLabel = "To the end of the chat"
	toEndNews  = "New messages, to the end of the chat"
)

// The arrow is there only while the log is scrolled up, over the log and not
// over the message box, and is marked once something came in below. A tap goes
// to the end, and the log follows again.
func TestToEndArrow(t *testing.T) {
	layouts(t, func(t *testing.T, h *harness, ch *chat, d *dragScroll, mobile bool) {
		h.drainUntil("turn idle", func() bool { return ch.turn == backend.TurnIdle })
		none := func(when string) {
			t.Helper()
			h.tt.Frame()
			h.wantNot(toEndLabel)
			h.wantNot(toEndNews)
			if t.Failed() {
				t.Fatalf("%s: the arrow shows at the end, y=%v max=%v", when, d.st.Y, d.st.MaxY)
			}
		}
		fill(h, ch, "a", 80)
		none("full log")
		fill(h, ch, "b", 5)
		none("following")

		box := h.app.composerBox
		scrollUp(h, mobile)
		h.want(toEndLabel)
		h.wantNot(toEndNews)
		if h.app.composerBox != box {
			t.Errorf("the arrow moved the message box from %+v to %+v", box, h.app.composerBox)
		}
		r, _ := h.tt.Find(toEndLabel)
		if r.Y < d.rect.Y || r.Y+r.H > box.Y || r.X+r.W > d.rect.X+d.rect.W || r.X < d.rect.X+d.rect.W/2 {
			t.Errorf("the arrow at %+v, want it over the right of the log %+v and above the message box %+v", r, d.rect, box)
		}
		if mobile {
			h.tapTarget(toEndLabel)
		}

		// A reply that streams on below is news too.
		h.app.apply(ch, backend.Event{T: backend.EvDelta, ID: "a79", Text: "x"})
		h.app.apply(ch, backend.Event{T: backend.EvDelta, ID: "b4", Text: " and more"})
		h.tt.Frame()
		h.want(toEndNews)
		h.click(toEndNews)
		none("after the tap")
		if !atEnd(d) {
			t.Fatalf("the tap did not go to the end: y=%v max=%v", d.st.Y, d.st.MaxY)
		}
		fill(h, ch, "c", 5)
		none("following again")
		if !atEnd(d) {
			t.Fatalf("not following after the tap: y=%v max=%v", d.st.Y, d.st.MaxY)
		}

		scrollUp(h, mobile)
		h.want(toEndLabel) // what came while it followed is not news
		fill(h, ch, "d", 1)
		h.tt.Frame()
		h.want(toEndNews)
		d.st.Y = d.st.MaxY // scrolled back by hand
		none("scrolled back")
	})
}

// The tap leaves the keyboard open, and the text being typed.
func TestToEndKeepsKeyboard(t *testing.T) {
	h, ch := phone(t, mock.Options{})
	fill(h, ch, "k", 80)
	h.tt.Frame()
	h.typing("half a")
	h.app.chatScroll.st.Y -= 400
	h.tt.Frame()
	h.tt.Frame()
	h.keeps(toEndLabel)
	h.tt.Frame()
	if !atEnd(&h.app.chatScroll) || h.app.draft != "half a" {
		t.Errorf("y=%v max=%v draft %q, want the end and the draft kept", h.app.chatScroll.st.Y, h.app.chatScroll.st.MaxY, h.app.draft)
	}
}
