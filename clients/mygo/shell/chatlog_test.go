package shell

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"koto/clients/mygo/backend"
)

// longLayouts runs fn on a chat of n entries, at rest at its end, in both
// layouts.
func longLayouts(t *testing.T, n int, fn func(t *testing.T, h *harness, ch *chat, d *dragScroll, mobile bool)) {
	layouts(t, func(t *testing.T, h *harness, ch *chat, d *dragScroll, mobile bool) {
		h.settleGoals()
		longChat(h.app, ch, n)
		h.app.apply(ch, backend.Event{T: backend.EvMsg, ID: "last", Role: backend.RoleAssistant, Text: "the end of the log", TS: 1797999999})
		h.frames(3)
		if !atEnd(d) {
			t.Fatalf("y %v of %v: not at the end", d.st.Y, d.st.MaxY)
		}
		h.textY("the end of the log")
		fn(t, h, ch, d, mobile)
	})
}

// notch moves the log by dy, up when negative, as a wheel or a finger does.
func (h *harness) notch(mobile bool, dy float32) {
	if mobile {
		h.tt.Press(6, 400) // beside the text: a fold takes the press
		h.tt.Move(6, 400-dy)
		h.tt.Frame()
		h.tt.Advance(time.Second) // held still: no fling
		h.tt.Move(6, 400-dy)
		h.tt.Frame()
		h.tt.Release(6, 400-dy)
	} else {
		h.tt.Wheel(700, 300, 0, dy)
	}
	h.tt.Advance(time.Second)
	h.tt.Frame()
}

// mark is the first paragraph or prompt of a message of mock.LongChat that is
// whole in the view, and where.
func (h *harness) mark() (string, float32) {
	h.t.Helper()
	v := h.app.chatLog().rect
	for _, s := range h.tt.Texts() {
		if !strings.HasPrefix(s, "prompt ") && !strings.HasPrefix(s, "reply ") {
			continue
		}
		if r, ok := h.tt.Find(s); ok && r.X >= v.X && r.Y > v.Y+1 && r.Y+r.H < v.Y+v.H-1 {
			return s, r.Y
		}
	}
	return "", 0
}

// A frame has the messages near the screen, not the others, wherever the
// log is scrolled to: as many texts with 2000 as with 100.
func TestLongChatBuildsOnlyWhatIsNear(t *testing.T) {
	texts := map[string]int{}
	for _, n := range []int{100, 2000} {
		longLayouts(t, n, func(t *testing.T, h *harness, ch *chat, d *dragScroll, mobile bool) {
			for _, to := range []float32{1, 0.5, 0} {
				d.pinned = false
				d.st.Y = d.st.MaxY * to
				h.frames(3)
				built := 0
				for _, s := range h.tt.Texts() {
					if strings.HasPrefix(s, "prompt ") || strings.Contains(s, "tool call") || strings.HasPrefix(s, "That is all") {
						built++
					}
				}
				if built == 0 || built > 30 {
					t.Errorf("%d entries, scrolled to %v: %d of them are built", n, to, built)
				}
				k := fmt.Sprint(mobile, to)
				if n == 100 {
					texts[k] = built
				} else if built > 2*texts[k]+4 {
					t.Errorf("%d built of %d entries, %d of 100", built, n, texts[k])
				}
			}
		})
	}
}

// A message is parsed when it first shows and when its text changes, not
// again in a later frame.
func TestLongChatParsesOnce(t *testing.T) {
	longLayouts(t, 300, func(t *testing.T, h *harness, ch *chat, d *dragScroll, mobile bool) {
		parses := func(what string, want int, do func()) {
			t.Helper()
			was := h.app.parses
			do()
			if got := h.app.parses - was; got != want {
				t.Errorf("%s: %d parses, want %d", what, got, want)
			}
		}
		if h.app.parses == 0 {
			t.Fatal("nothing was parsed")
		}
		parses("ten frames at rest", 0, func() { h.frames(10) })
		h.app.apply(ch, backend.Event{T: backend.EvTurn, State: backend.TurnRunning})
		h.app.apply(ch, backend.Event{T: backend.EvDelta, ID: "live", Text: "one"})
		h.frames(3)
		for i := range 5 {
			parses("a delta", 1, func() {
				h.app.apply(ch, backend.Event{T: backend.EvDelta, ID: "live", Text: fmt.Sprintf(" more%d", i)})
				h.frames(3)
			})
		}
		if !h.tt.HasText("more4") {
			t.Errorf("the last delta does not show: %q", h.tt.Texts())
		}
		parses("the reply is whole, its cursor goes", 1, func() {
			h.app.apply(ch, backend.Event{T: backend.EvTurn, State: backend.TurnIdle})
			h.frames(3)
		})
		parses("a text replaced", 1, func() {
			h.app.apply(ch, backend.Event{T: backend.EvMsg, ID: "last", Role: backend.RoleAssistant, Text: "another end"})
			h.frames(3)
		})
		h.textY("another end")
		h.notch(mobile, -300)
		h.notch(mobile, 300)
		parses("scrolled away and back", 0, func() {
			h.notch(mobile, -300)
			h.notch(mobile, 300)
		})
	})
}

// While a reply streams its last words stay in view, at the same place over
// the message box.
func TestLongChatSticksToEnd(t *testing.T) {
	longLayouts(t, 1000, func(t *testing.T, h *harness, ch *chat, d *dragScroll, mobile bool) {
		h.app.apply(ch, backend.Event{T: backend.EvTurn, State: backend.TurnRunning})
		h.tt.Frame()
		stop := h.textY("Stop")
		for i := range 40 {
			h.app.apply(ch, backend.Event{T: backend.EvDelta, ID: "live", Text: fmt.Sprintf("word %d and\n\n", i)})
			if i%9 == 8 {
				h.app.apply(ch, backend.Event{T: backend.EvTool, ID: fmt.Sprint("t", i), Name: "bash", Summary: "ls"})
			}
			h.tt.Frame()
			if y := h.textY("Stop"); !atEnd(d) || y != stop {
				t.Fatalf("delta %d: y %v of %v, the last line at %v, was at %v", i, d.st.Y, d.st.MaxY, y, stop)
			}
		}
	})
}

// Scrolled up, what is read stays: through rows that were never measured
// each step moves it by just that step, and what comes at the end or is
// opened does not move it.
func TestLongChatHoldsPlace(t *testing.T) {
	near := func(a, b float32) bool { return a-b < 1 && b-a < 1 }
	longLayouts(t, 1000, func(t *testing.T, h *harness, ch *chat, d *dragScroll, mobile bool) {
		steps := 0
		for i := range 60 {
			s, y := h.mark()
			room := d.rect.Y + d.rect.H - 1 - y - 100 // a paragraph is no higher
			if s == "" || room < 20 {
				h.notch(mobile, -300) // on to the next one
				continue
			}
			step := -min(120, room)
			h.notch(mobile, step)
			if got := h.textY(s); !near(got, y-step) {
				t.Fatalf("step %d of %v moved %q %v -> %v", i, -step, s, y, got)
			}
			steps++
		}
		if steps < 20 || atEnd(d) {
			t.Fatalf("%d steps up, y %v of %v", steps, d.st.Y, d.st.MaxY)
		}
		s, y := h.mark()
		for s == "" {
			h.notch(mobile, -100)
			s, y = h.mark()
		}
		same := func(what string) {
			t.Helper()
			h.frames(2)
			if got := h.textY(s); !near(got, y) {
				t.Errorf("%s moved %q %v -> %v", what, s, y, got)
			}
		}
		h.app.apply(ch, backend.Event{T: backend.EvTurn, State: backend.TurnRunning})
		for i := range 20 {
			h.app.apply(ch, backend.Event{T: backend.EvDelta, ID: "live", Text: fmt.Sprintf("word %d\n\n", i)})
			h.tt.Frame()
		}
		same("a reply that streams")
		newReplies(h.app, ch, 50)
		same("new messages")
		h.app.apply(ch, backend.Event{T: backend.EvTurn, State: backend.TurnIdle})
		same("the turn's end")
	})
}

// newReplies adds n replies that are not in the log yet.
func newReplies(a *App, ch *chat, n int) {
	for i := range n {
		a.apply(ch, backend.Event{T: backend.EvMsg, ID: fmt.Sprint("new", i), Role: backend.RoleAssistant, Text: strings.Repeat("new words ", 60)})
	}
}

// A fold that opens or closes leaves its line where the finger is, in the
// middle of the log and at its end.
func TestLongChatFoldKeepsPlace(t *testing.T) {
	longLayouts(t, 400, func(t *testing.T, h *harness, ch *chat, d *dragScroll, mobile bool) {
		fold := func(where, line string) {
			t.Helper()
			var y float32
			for i := range 2 {
				r, ok := h.tt.Find(line)
				if !ok {
					t.Fatalf("%s: no %q in %q", where, line, h.tt.Texts())
				}
				if i == 0 {
					y = r.Y
				}
				h.tt.ClickAt(r.X+20, r.Y+r.H/2)
				h.frames(3)
				if r, _ := h.tt.Find(line); r.Y != y {
					t.Errorf("%s, click %d: the line moved %v -> %v", where, i+1, y, r.Y)
				}
				if open := h.tt.HasText("ok  pkg"); open != (i == 0) {
					t.Errorf("%s, click %d: open %v", where, i+1, open)
				}
			}
		}
		for i := range 2 {
			h.app.apply(ch, backend.Event{T: backend.EvTool, ID: fmt.Sprint("own", i), Name: "bash", Summary: "own", Out: strings.Repeat("ok  pkg 1s\n", 40), TS: 1798000100})
		}
		h.app.apply(ch, backend.Event{T: backend.EvMsg, ID: "over", Role: backend.RoleAssistant, Text: "over and out", TS: 1798000161})
		h.frames(3)
		line := ""
		for _, s := range h.tt.Texts() {
			if strings.Contains(s, "2 tool calls") {
				line = s
			}
		}
		fold("at the end", line)
		h.frames(2)
		if !atEnd(d) || !d.pinned {
			t.Errorf("closed again: y %v of %v, pinned %v", d.st.Y, d.st.MaxY, d.pinned)
		}
		newReplies(h.app, ch, 1)
		h.frames(3)
		h.notch(mobile, -50)
		fold("scrolled up", line)
	})
}

// A link and a picture that were scrolled far away work when they are back.
func TestLongChatBackToLinkAndPicture(t *testing.T) {
	f := &files{data: map[string][]byte{"a/b.png": pngBytes(t, 300, 200)}}
	imageLayouts(t, f, func(t *testing.T, h *harness, ch *chat, d *dragScroll, mobile bool) {
		var opened []string
		h.app.SetOpener(func(u string, _ bool) { opened = append(opened, u) })
		longChat(h.app, ch, 300)
		it := h.agent("it", "see https://md.example/a\n\n![pic](a/b.png)\n\nthe words under it")
		h.loaded(it)
		h.frames(3)
		y := h.textY("the words under it")
		for _, to := range []float32{0, 0.4} {
			reads := f.count() // the viewer reads it too
			d.pinned = false
			d.st.Y = d.st.MaxY * to
			h.frames(3)
			if to == 0 && h.tt.HasText("the words under it") { // later its row has the focus, and stays
				t.Fatalf("scrolled to %v: the message is still built", to)
			}
			d.st.Y = d.st.MaxY
			h.frames(3)
			h.loaded(it)
			if got := h.textY("the words under it"); got != y || !d.pinned {
				t.Errorf("back at the end: %v, was at %v, pinned %v", got, y, d.pinned)
			}
			if f.count() != reads {
				t.Errorf("the picture was read again: %d -> %d", reads, f.count())
			}
			opened = nil
			x, ly := h.link("https://md.example/a")
			h.tt.ClickAt(x, ly)
			h.tt.Advance(time.Second)
			if len(opened) != 1 || opened[0] != "https://md.example/a" {
				t.Errorf("link: opened %q", opened)
			}
			r := it.slots[0].rect
			h.tt.ClickAt(r.X+20, r.Y+20)
			h.frames(2)
			if h.app.Snapshot().ViewerPath != "a/b.png" {
				t.Errorf("picture: viewer %q", h.app.Snapshot().ViewerPath)
			}
			h.app.CloseViewer()
			h.frames(2)
		}
	})
}

// Another session's log opens at its own end, and shows only its own.
func TestLongChatOtherSession(t *testing.T) {
	longLayouts(t, 500, func(t *testing.T, h *harness, ch *chat, d *dragScroll, mobile bool) {
		h.notch(mobile, -400)
		was := h.app.selected
		h.app.Select(Ref{"researcher", "btc-signal"})
		h.app.OpenChat()
		h.drainUntil("the other log", func() bool { c := h.app.current(); return c != nil && c.turn != "" })
		if h.tt.HasText("reply ") {
			t.Errorf("the long chat still shows: %q", h.tt.Texts())
		}
		h.app.Select(was)
		h.app.OpenChat()
		h.frames(4)
		if !atEnd(d) {
			t.Errorf("back: y %v of %v", d.st.Y, d.st.MaxY)
		}
		h.textY("the end of the log")
	})
}

// What is selected stays so as its message leaves the screen.
func TestLongChatKeepsSelection(t *testing.T) {
	h := newHarness(t, 0)
	h.settleGoals()
	ch := h.app.current()
	longChat(h.app, ch, 300)
	h.say(backend.RoleAssistant, "words to select")
	r, ok := h.tt.Find("words to select")
	if !ok {
		t.Fatal("no text to select")
	}
	h.tt.Press(r.X+1, r.Y+r.H/2)
	h.tt.Move(r.X+r.W-1, r.Y+r.H/2)
	h.tt.Release(r.X+r.W-1, r.Y+r.H/2)
	h.tt.Frame()
	for range 5 {
		h.notch(false, -800)
	}
	if r, ok := h.tt.Find("words to select"); ok && r.H > 0 && r.Y < h.app.deskChat.rect.Y+h.app.deskChat.rect.H-1 {
		t.Fatalf("still in view: %v", r)
	}
	h.tt.Key(ui.Cmd, ui.KeyC)
	if got := h.tt.Clipboard(); !strings.HasPrefix(got, "words to sel") {
		t.Errorf("copied %q", got)
	}
}
