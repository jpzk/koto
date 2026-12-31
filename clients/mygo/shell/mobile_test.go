package shell

import (
	"fmt"
	"testing"
	"time"

	"koto/clients/mygo/backend"
)

// Below 900 DIPs the client shows one panel: the tree, then a session's
// chat with a back button, the message bar at the bottom with the usage
// line (context) under it, every tap target at least 44 DIPs tall.
func TestMobileLayout(t *testing.T) {
	h := newHarness(t, 0)
	if got := h.app.Layout(); got != "desktop" {
		t.Fatalf("1100 wide: layout %q", got)
	}
	h.tt.SetSize(390, 844)
	h.tt.Frame()
	if got := h.app.Layout(); got != "mobile-tree" {
		t.Fatalf("390 wide: layout %q", got)
	}
	all := h.app.Sessions()
	target := all[len(all)-1]

	h.app.showGroup(target.Group)
	h.tt.Frame()
	lbl := "goal mygo-web" // the last session is a goal's: its row
	h.tapTarget(lbl)
	h.click(lbl)
	h.tt.Frame()
	if got := h.app.Layout(); got != "mobile-chat" || h.app.selected != target {
		t.Fatalf("after tap: layout %q selected %v", got, h.app.selected)
	}
	h.drainUntil("ctx chip", func() bool { ch := h.app.current(); return ch != nil && ch.hasUse })
	ch := h.app.current()
	chip := fmt.Sprintf("%.0f%% context", ch.usage.CtxPct)
	r, ok := h.tt.Find(chip)
	if !ok {
		t.Fatalf("no ctx chip %q; texts %q", chip, h.tt.Texts())
	}
	// The message bar sits at the bottom, the usage strip under it.
	m, ok := h.tt.Find("Message")
	if !ok || m.Y+m.H < 844-100 {
		t.Errorf("message bar at %+v (found %v), want at the bottom", m, ok)
	}
	if r.Y < m.Y+m.H || r.Y+r.H > 844 {
		t.Errorf("ctx chip at %+v, want under the message bar %+v", r, m)
	}
	h.tapTarget("Back")
	h.tapTarget("Send")
	h.click("Back")
	h.tt.Frame()
	if got := h.app.Layout(); got != "mobile-tree" {
		t.Fatalf("after back: layout %q", got)
	}
	// Wide again: the desktop layout.
	h.tt.SetSize(1100, 720)
	h.tt.Frame()
	if got := h.app.Layout(); got != "desktop" {
		t.Errorf("wide again: layout %q", got)
	}
}

// tapTarget fails unless the element showing s is TouchTarget tall.
func (h *harness) tapTarget(s string) {
	h.t.Helper()
	r, ok := h.tt.Find(s)
	if !ok {
		h.t.Fatalf("no %q; texts %q", s, h.tt.Texts())
	}
	if r.H < TouchTarget {
		h.t.Errorf("%q is %v tall, want >= %v", s, r.H, TouchTarget)
	}
}

// A finger drag scrolls the mobile chat (the v0.7.4 web backend gives
// touch only as pointer events), a fling keeps it going after release,
// and once the fling ends the view asks for no more frames.
func TestMobileDragScroll(t *testing.T) {
	h := newHarness(t, 0)
	ch := h.app.current()
	for i := range 80 {
		h.app.apply(ch, backend.Event{T: backend.EvMsg, ID: fmt.Sprintf("long%d", i), Role: backend.RoleAssistant,
			Text: fmt.Sprintf("line %d of a long chat", i)})
	}
	h.tt.SetSize(390, 844)
	h.app.OpenChat()
	h.tt.Frame()
	h.tt.Frame()
	st := &h.app.chatScroll.st
	if st.MaxY <= 0 {
		t.Fatalf("chat does not overflow: MaxY %v", st.MaxY)
	}
	if st.Y < st.MaxY-1 {
		t.Fatalf("chat opened at y=%v, want its end %v", st.Y, st.MaxY)
	}
	end := st.Y
	// Drag the finger down 300 DIPs: the log scrolls back by as much.
	x, y := float32(195), float32(300)
	h.tt.Press(x, y)
	h.tt.Frame()
	for range 10 {
		y += 30
		h.tt.Advance(16 * time.Millisecond)
		h.tt.Move(x, y)
		h.tt.Frame()
	}
	dragged := st.Y
	if end-dragged < 250 {
		t.Fatalf("drag of 300 moved the log %v -> %v", end, dragged)
	}
	if h.app.chatScroll.follow && dragged >= st.MaxY-2 {
		t.Fatalf("still pinned to the end")
	}
	h.tt.Release(x, y)
	h.tt.Frame()
	if !h.app.chatScroll.moving() {
		t.Fatalf("no fling after a fast release")
	}
	if !h.tt.FramePending() {
		t.Fatalf("a fling asks for no frames")
	}
	h.tt.Advance(100 * time.Millisecond)
	if st.Y >= dragged {
		t.Errorf("fling did not keep scrolling: %v -> %v", dragged, st.Y)
	}
	h.tt.Advance(5 * time.Second)
	if h.app.chatScroll.moving() {
		t.Fatalf("fling still moving after 5s (vel %v)", h.app.chatScroll.vel)
	}
	if h.tt.FramePending() {
		t.Errorf("frames still requested once the fling ended")
	}
	rest := st.Y
	h.tt.Advance(time.Second)
	if st.Y != rest {
		t.Errorf("list moved at rest: %v -> %v", rest, st.Y)
	}
}

// The tree scrolls by drag too, and a tap (no movement) still selects.
func TestMobileTreeDrag(t *testing.T) {
	h := newHarness(t, 0)
	h.settleGoals()
	h.app.showGroup("main")
	h.tt.SetSize(390, 220)
	h.tt.Frame()
	st := &h.app.treeScroll.st
	if st.MaxY <= 0 {
		t.Fatalf("the group fits in 220 DIPs (MaxY %v)", st.MaxY)
	}
	// Inside the list: under the title, above the floating tab bar.
	x, y := float32(195), float32(130)
	h.tt.Press(x, y)
	h.tt.Frame()
	for range 5 {
		y -= 20
		h.tt.Advance(50 * time.Millisecond)
		h.tt.Move(x, y)
		h.tt.Frame()
	}
	h.tt.Advance(300 * time.Millisecond) // stop before letting go: no fling
	h.tt.Release(x, y)
	h.tt.Advance(5 * time.Second)
	if st.Y <= 0 {
		t.Errorf("tree did not scroll: y=%v", st.Y)
	}
	if h.app.Layout() != "mobile-tree" {
		t.Errorf("a drag opened the chat: %q", h.app.Layout())
	}
	if h.tt.FramePending() {
		t.Errorf("frames requested at rest")
	}
}

// Wheel scrolling keeps working on the desktop chat.
func TestDesktopWheel(t *testing.T) {
	h := newHarness(t, 0)
	ch := h.app.current()
	for i := range 80 {
		h.app.apply(ch, backend.Event{T: backend.EvMsg, ID: fmt.Sprintf("w%d", i), Role: backend.RoleAssistant,
			Text: fmt.Sprintf("wheel line %d", i)})
	}
	h.tt.Frame()
	_, had := h.tt.Find("wheel line 79")
	h.tt.Wheel(700, 300, 0, -100000)
	h.tt.Advance(2 * time.Second)
	if _, ok := h.tt.Find("wheel line 0"); !ok && had {
		t.Errorf("wheel up did not reach the start")
	}
	h.tt.Wheel(700, 300, 0, 100000)
	h.tt.Advance(2 * time.Second)
	if _, ok := h.tt.Find("wheel line 79"); !ok {
		t.Errorf("wheel down did not reach the end; texts %d", len(h.tt.Texts()))
	}
}
