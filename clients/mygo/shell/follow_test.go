package shell

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"koto/clients/mygo/backend"
)

// atEnd reports whether a chat log shows its end.
func atEnd(d *dragScroll) bool { return d.st.MaxY > 0 && d.st.Y >= d.st.MaxY-2 }

// fill appends n assistant lines to ch so the log overflows.
func fill(h *harness, ch *chat, prefix string, n int) {
	for i := range n {
		h.app.apply(ch, backend.Event{T: backend.EvMsg, ID: fmt.Sprintf("%s%d", prefix, i), Role: backend.RoleAssistant,
			Text: fmt.Sprintf("%s line %d", prefix, i)})
	}
}

// layouts runs fn in the desktop layout and in the mobile chat.
func layouts(t *testing.T, fn func(t *testing.T, h *harness, ch *chat, d *dragScroll, mobile bool)) {
	for _, mobile := range []bool{false, true} {
		name := "desktop"
		if mobile {
			name = "mobile"
		}
		t.Run(name, func(t *testing.T) {
			h := newHarness(t, 0)
			ch := h.app.current()
			d := &h.app.deskChat
			if mobile {
				h.tt.SetSize(390, 844)
				h.app.OpenChat()
				d = &h.app.chatScroll
			}
			h.tt.Frame()
			fn(t, h, ch, d, mobile)
		})
	}
}

// scrollUp moves the log up as the user would: the wheel on desktop, a
// finger drag on mobile.
func scrollUp(h *harness, mobile bool) {
	if mobile {
		h.tt.Press(195, 300)
		for i := 1; i <= 10; i++ {
			h.tt.Move(195, 300+float32(i)*40)
			h.tt.Frame()
		}
		h.tt.Release(195, 700)
		h.tt.Advance(3 * time.Second)
		return
	}
	h.tt.Wheel(700, 300, 0, -600)
	h.tt.Advance(time.Second)
}

func TestChatFollowsNewMessages(t *testing.T) {
	layouts(t, func(t *testing.T, h *harness, ch *chat, d *dragScroll, mobile bool) {
		fill(h, ch, "a", 60)
		h.tt.Frame()
		if !atEnd(d) {
			t.Fatalf("after 60 msgs y=%v max=%v, want end", d.st.Y, d.st.MaxY)
		}
		fill(h, ch, "b", 5)
		h.tt.Frame()
		if !atEnd(d) {
			t.Fatalf("new msgs left the end: y=%v max=%v", d.st.Y, d.st.MaxY)
		}
		if _, ok := h.tt.Find("b line 4"); !ok {
			t.Fatalf("last message not on screen")
		}
	})
}

func TestChatFollowsStreamingDeltas(t *testing.T) {
	layouts(t, func(t *testing.T, h *harness, ch *chat, d *dragScroll, mobile bool) {
		fill(h, ch, "s", 40)
		h.app.apply(ch, backend.Event{T: backend.EvMsg, ID: "live", Role: backend.RoleAssistant, Text: "start"})
		h.tt.Frame()
		for i := range 200 {
			h.app.apply(ch, backend.Event{T: backend.EvDelta, ID: "live", Text: fmt.Sprintf(" word%d", i) + strings.Repeat(" pad", 3)})
			if i%10 == 9 {
				h.tt.Frame()
				if !atEnd(d) {
					t.Fatalf("delta %d: y=%v max=%v, not at end", i, d.st.Y, d.st.MaxY)
				}
			}
		}
	})
}

func TestChatNoYankWhenScrolledUp(t *testing.T) {
	layouts(t, func(t *testing.T, h *harness, ch *chat, d *dragScroll, mobile bool) {
		fill(h, ch, "r", 80)
		h.tt.Frame()
		scrollUp(h, mobile)
		if atEnd(d) {
			t.Fatalf("scroll up did not move: y=%v max=%v", d.st.Y, d.st.MaxY)
		}
		y := d.st.Y
		fill(h, ch, "n", 5)
		h.tt.Frame()
		if d.st.Y != y {
			t.Fatalf("new msgs yanked the reader: y %v -> %v", y, d.st.Y)
		}
		// Back to the end: following resumes.
		d.st.Y = d.st.MaxY
		h.tt.Frame()
		fill(h, ch, "m", 5)
		h.tt.Frame()
		if !atEnd(d) {
			t.Fatalf("did not resume following: y=%v max=%v", d.st.Y, d.st.MaxY)
		}
	})
}

func TestChatEndOnSend(t *testing.T) {
	layouts(t, func(t *testing.T, h *harness, ch *chat, d *dragScroll, mobile bool) {
		h.drainUntil("turn idle", func() bool { return ch.turn == backend.TurnIdle })
		fill(h, ch, "e", 80)
		h.tt.Frame()
		scrollUp(h, mobile)
		if atEnd(d) {
			t.Fatalf("scroll up did not move")
		}
		h.app.draft = "jump"
		h.app.submit()
		h.drainUntil("sent msg", func() bool {
			for _, it := range ch.items {
				if it.Text == "jump" {
					return true
				}
			}
			return false
		})
		h.tt.Frame()
		if !atEnd(d) {
			t.Fatalf("send did not show the end: y=%v max=%v", d.st.Y, d.st.MaxY)
		}
	})
}

func TestChatFollowAcrossZoomAndResize(t *testing.T) {
	h := newHarness(t, 0)
	h.settleGoals()
	ch := h.app.current()
	fill(h, ch, "z", 60)
	h.tt.Frame()
	h.app.zoom.Set(1.5)
	h.tt.Frame()
	h.tt.SetSize(900, 600)
	h.tt.Frame()
	fill(h, ch, "y", 3)
	h.tt.Frame()
	if !atEnd(&h.app.deskChat) {
		t.Fatalf("zoom+resize lost the end: y=%v max=%v", h.app.deskChat.st.Y, h.app.deskChat.st.MaxY)
	}
	if h.tt.FramePending() {
		t.Fatalf("frames pending at rest")
	}
}
