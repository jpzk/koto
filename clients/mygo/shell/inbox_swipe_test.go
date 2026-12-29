package shell

// inbox_swipe_test.go: the phone's compact rows and what a finger does to
// them. The cards they open to are inbox_decide_test.go's.

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"koto/clients/mygo/backend"
)

// rows is an open inbox of folded rows on a phone.
func rowsHarness(t *testing.T, items []backend.InboxItem) (*harness, gateBackend) {
	t.Helper()
	h, g := gateHarness(t, 390, 844)
	h.update(items)
	h.settle()
	return h, g
}

// update applies a snapshot and does not wait for the moved rows to settle.
func (h *harness) update(items []backend.InboxItem) {
	h.app.apply(h.app.current(), backend.Event{T: backend.EvInbox, Items: items})
	h.frames(2)
}

func (h *harness) settle() {
	h.frames(1)
	h.tt.Advance(inboxSettle + time.Millisecond)
	h.frames(1)
}

// finger is a touch: down at the middle of r, or off it by ox.
type finger struct {
	h    *harness
	x, y float32
}

func (h *harness) finger(r ui.Rect, ox float32) *finger {
	f := &finger{h, r.X + r.W/2 + ox, r.Y + r.H/2}
	h.tt.Press(f.x, f.y)
	h.tt.Frame()
	return f
}

func (f *finger) move(dx, dy float32) *finger {
	const n = 8
	for range n {
		f.x, f.y = f.x+dx/n, f.y+dy/n
		f.h.tt.Advance(16 * time.Millisecond)
		f.h.tt.Move(f.x, f.y)
		f.h.tt.Frame()
	}
	return f
}

func (f *finger) up() {
	f.h.tt.Release(f.x, f.y)
	f.h.frames(3)
}

// row is where the row of it is drawn, moved by a swipe or not.
func (h *harness) row(it backend.InboxItem) ui.Rect { h.t.Helper(); return h.button(it, "row") }

// later lets time pass with frames.
func (h *harness) later(d time.Duration) {
	h.tt.Advance(d)
	h.frames(2)
}

func TestSwipeDismiss(t *testing.T) {
	items := homeAndWork()
	hn1 := items[3]
	h, g := rowsHarness(t, items)
	x := h.row(hn1).X
	f := h.finger(h.row(hn1), 0).move(-60, 0)
	if d := h.row(hn1).X - x; d > -50 || d < -70 {
		t.Errorf("the row followed the finger by %v, want -60", d)
	}
	h.want("Dismiss")
	f.move(-100, 4).up()
	h.wantDrawn("swiped away", "h1", "w1", "w2", "wn1", "hn2", "wn2", "hn3")
	h.want("Dismissed: note hn1")
	h.later(inboxUndo - time.Second)
	wantNoAct(t, "before the undo time is over", g.acts)
	h.later(time.Second)
	if a := nextAct(t, g.acts); a.Kind != "note" || a.ID != "hn1" || a.Group != "home" || len(a.IDs) != 0 {
		t.Errorf("sent %+v", a)
	}
	h.wantDrawn("on its way", "h1", "w1", "w2", "wn1", "hn2", "wn2", "hn3")
	h.wantNot("Undo")
	g.reply <- nil
	h.settle()
	h.update(slices.Delete(slices.Clone(items), 3, 4))
	h.settle()
	h.wantDrawn("gone", "h1", "w1", "w2", "wn1", "hn2", "wn2", "hn3")
	h.later(time.Minute)
	wantNoAct(t, "once is enough", g.acts)
}

func TestSwipeSpringsBack(t *testing.T) {
	items := homeAndWork()
	h, g := rowsHarness(t, items)
	for _, dx := range []float32{-100, 100} {
		x := h.row(items[3]).X
		h.finger(h.row(items[3]), 0).move(dx, 0).up()
		h.later(swipeBack)
		if got := h.row(items[3]).X; got != x {
			t.Errorf("%v: the row is at %v, was at %v", dx, got, x)
		}
		h.wantDrawn("below the threshold", "h1", "w1", "w2", "hn1", "wn1", "hn2", "wn2", "hn3")
		if !h.app.inboxOpen || !h.app.inboxFolded(inboxKey(items[3])) {
			t.Errorf("%v: it opened something", dx)
		}
		h.later(time.Minute)
		wantNoAct(t, "below the threshold", g.acts)
	}
	// Past the threshold and back again is no swipe either.
	h.finger(h.row(items[3]), 0).move(-180, 0).move(170, 0).up()
	// Nor is one the system took.
	h.finger(h.row(items[3]), 0).move(-180, 0)
	h.tt.CancelPress()
	h.frames(3)
	h.later(time.Minute)
	h.wantDrawn("taken back", "h1", "w1", "w2", "hn1", "wn1", "hn2", "wn2", "hn3")
	wantNoAct(t, "taken back", g.acts)
}

func TestSwipeUndo(t *testing.T) {
	items := homeAndWork()
	h, g := rowsHarness(t, items)
	h.finger(h.row(items[3]), 0).move(-200, 0).up()
	h.want("3 to decide · 4 notes") // the header is right at once, not when koto has it
	h.chip("undo")
	h.want("3 to decide · 5 notes")
	h.wantDrawn("undone", "h1", "w1", "w2", "hn1", "wn1", "hn2", "wn2", "hn3")
	h.later(time.Minute)
	wantNoAct(t, "undone", g.acts)

	// Two of them: one Undo has both.
	h.finger(h.row(items[3]), 0).move(-200, 0).up()
	h.later(3 * time.Second)
	h.finger(h.row(items[5]), 0).move(-200, 0).up()
	h.later(3 * time.Second)
	h.want("Dismissed 2 notes")
	wantNoAct(t, "the second starts the time again", g.acts)
	h.chip("undo")
	h.wantDrawn("both undone", "h1", "w1", "w2", "hn1", "wn1", "hn2", "wn2", "hn3")
	h.later(time.Minute)
	wantNoAct(t, "both undone", g.acts)
}

func TestSwipeRightOpensSession(t *testing.T) {
	n, gone := groupNote("r", "researcher"), groupNote("x", "main")
	n.Session, gone.Session = "btc-signal", "no-such"
	h, g := rowsHarness(t, []backend.InboxItem{n, gone})
	h.finger(h.row(gone), 0).move(200, 0).up() // its session was deleted
	if !h.app.inboxOpen {
		t.Fatal("a deleted session opened")
	}
	h.later(time.Second)
	f := h.finger(h.row(n), 0).move(80, 0)
	h.want("Open session")
	f.move(100, 0).up()
	if want := (Ref{"researcher", "btc-signal"}); h.app.inboxOpen || h.app.selected != want {
		t.Fatalf("inbox open %v, selected %v, want %v", h.app.inboxOpen, h.app.selected, want)
	}
	h.app.Back()
	h.frames(3)
	h.wantLayout("back", "mobile-inbox")
	h.later(time.Minute)
	wantNoAct(t, "opening a session", g.acts)
}

// many is enough notes to scroll.
func many() []backend.InboxItem {
	items := []backend.InboxItem{groupTool("a", "home")}
	for i := range 24 {
		items = append(items, groupNote(fmt.Sprintf("n%02d", i), "home"))
	}
	return items
}

// A mostly vertical drag scrolls. That is decided once: what the finger does
// sideways after it moves no row, and a row that moves does not scroll.
func TestSwipeVerticalScrolls(t *testing.T) {
	items := many()
	h, g := rowsHarness(t, items)
	f := h.finger(h.row(items[5]), 0).move(-15, -80)
	y := h.app.inboxScroll.st.Y
	if y < 60 {
		t.Errorf("scrolled to %v", y)
	}
	x := h.row(items[5]).X
	f.move(-250, 0)
	if got := h.row(items[5]).X; got != x {
		t.Errorf("the scrolling finger moved the row by %v", got-x)
	}
	f.up()
	h.later(3 * time.Second)
	y = h.app.inboxScroll.st.Y
	h.finger(h.row(items[8]), 0).move(-60, 0).move(0, -200).up()
	if got := h.app.inboxScroll.st.Y; got != y {
		t.Errorf("a row swipe scrolled by %v", got-y)
	}
	// The list still flings.
	y = h.app.inboxScroll.st.Y
	h.later(time.Second)
	h.finger(h.row(items[8]), 0).move(0, -80).up()
	for range 30 {
		h.later(16 * time.Millisecond)
	}
	if got := h.app.inboxScroll.st.Y; got < y+100 {
		t.Errorf("no fling: from %v to %v", y, got)
	}
	h.later(time.Minute)
	wantNoAct(t, "scrolling", g.acts)
	if n := len(h.drawn()); n != len(items) {
		t.Errorf("%d rows of %d after scrolling", n, len(items))
	}
}

// The browser's back swipe starts at the edge: rows leave it alone.
func TestSwipeNotFromEdge(t *testing.T) {
	items := homeAndWork()
	h, g := rowsHarness(t, items)
	r := h.row(items[3])
	for _, v := range []struct{ at, dx float32 }{{12, 250}, {390 - 12, -250}} {
		x := h.row(items[3]).X
		f := h.finger(r, v.at-r.X-r.W/2).move(v.dx, 0)
		if got := h.row(items[3]).X; got != x {
			t.Errorf("from the edge at %v the row moved by %v", v.at, got-x)
		}
		f.up()
		h.later(time.Minute)
	}
	if !h.app.inboxOpen || len(h.drawn()) != 8 {
		t.Errorf("open %v, rows %v", h.app.inboxOpen, h.drawn())
	}
	wantNoAct(t, "from the edge", g.acts)
}

// Items that come and go in mid-swipe wait for the finger: in no frame does
// the row under it move. It acts on the row that was swiped, and the rows
// that moved then ignore taps and swipes for a moment.
func TestSwipeItemArrives(t *testing.T) {
	items := homeAndWork()
	hn1 := items[3]
	h, g := rowsHarness(t, items)
	r := h.row(hn1)
	old := groupTool("old", "work")
	old.TS = 0.5
	next := append([]backend.InboxItem{old}, items[1:]...) // one comes, h1 goes
	next = append(next, groupNote("late", "home"))
	f := h.finger(r, 0).move(-40, 0)
	h.app.apply(h.app.current(), backend.Event{T: backend.EvInbox, Items: next})
	for range 8 {
		f.move(-15, 0)
		if got := h.row(hn1); got.Y != r.Y || got.H != r.H {
			t.Fatalf("under the finger the row went from %+v to %+v", r, got)
		}
	}
	h.wantDrawn("the finger is down", "h1", "w1", "w2", "hn1", "wn1", "hn2", "wn2", "hn3")
	f.up()
	want := []string{"old", "w1", "w2", "wn1", "hn2", "wn2", "hn3", "late"}
	h.wantDrawn("the finger is up", want...)

	// wn1 slid into another place: neither a tap nor a swipe is for it.
	h.tap(items[4], "dismiss")
	h.finger(h.row(items[4]), 0).move(-200, 0).up()
	h.wantDrawn("too soon", want...)
	h.later(inboxUndo)
	if a := nextAct(t, g.acts); a.ID != "hn1" {
		t.Errorf("sent %+v", a)
	}
	wantNoAct(t, "only hn1", g.acts)
	g.reply <- nil
}

// A dismissal that fails brings the row back with the reason, but not under a
// finger that is on the list.
func TestSwipeDismissFails(t *testing.T) {
	items := homeAndWork()
	h, g := rowsHarness(t, items)
	h.finger(h.row(items[3]), 0).move(-200, 0).up()
	h.later(inboxUndo)
	nextAct(t, g.acts)
	r := h.row(items[4])
	f := h.finger(r, 0).move(-50, 0)
	g.reply <- errors.New("offline")
	h.drainUntil("the failure", func() bool { return h.app.inboxSent[inboxKey(items[3])].err != "" })
	h.frames(3)
	if got := h.row(items[4]); got.Y != r.Y || got.X != r.X-50 {
		t.Errorf("the failure moved the row under the finger from %+v to %+v", r, got)
	}
	f.move(50, 0).up()
	h.wantDrawn("failed", "h1", "w1", "w2", "hn1", "wn1", "hn2", "wn2", "hn3")
	h.want("Failed: offline")
	h.later(time.Minute)
	wantNoAct(t, "nothing is resent by itself", g.acts)
	h.finger(h.row(items[3]), 0).move(-200, 0).up()
	h.later(inboxUndo)
	if a := nextAct(t, g.acts); a.ID != "hn1" {
		t.Errorf("sent %+v", a)
	}
	g.reply <- nil
}

// Leaving the inbox is not undo: the dismissal goes out when its time is
// over, on whatever screen that is. Until then nothing was sent, so a page
// that closes loses the dismissal and not the note.
func TestSwipeUndoTimeOutsideInbox(t *testing.T) {
	items := homeAndWork()
	h, g := rowsHarness(t, items)
	h.finger(h.row(items[3]), 0).move(-200, 0).up()
	h.app.CloseInbox()
	h.frames(2)
	wantNoAct(t, "leaving", g.acts)
	h.app.OpenInbox()
	h.frames(3)
	h.want("Undo")
	h.app.CloseInbox()
	h.later(inboxUndo)
	if a := nextAct(t, g.acts); a.ID != "hn1" {
		t.Errorf("sent %+v", a)
	}
	g.reply <- nil
	// Dismissed elsewhere in the meantime: nothing is left to send.
	h, g = rowsHarness(t, items)
	h.finger(h.row(items[3]), 0).move(-200, 0).up()
	h.update(slices.Delete(slices.Clone(items), 3, 4))
	h.wantNot("Undo")
	h.later(time.Minute)
	wantNoAct(t, "gone elsewhere", g.acts)
}

// Clear leaves out the note that waits for its undo, which is sent once.
func TestSwipeThenClear(t *testing.T) {
	items := homeAndWork()
	h, g := rowsHarness(t, items)
	h.finger(h.row(items[3]), 0).move(-200, 0).up()
	h.settle()
	if n := h.app.inboxCount(inboxFilter{kind: kindNote}); n != 4 {
		t.Errorf("the filter counts %d notes, 4 show", n)
	}
	h.chip("clear")
	if a := nextAct(t, g.acts); !slices.Equal(a.IDs, []string{"wn1", "hn2", "wn2", "hn3"}) {
		t.Errorf("Clear sent %+v", a)
	}
	g.reply <- nil
	h.later(inboxUndo)
	if a := nextAct(t, g.acts); a.ID != "hn1" || len(a.IDs) != 0 {
		t.Errorf("sent %+v", a)
	}
	g.reply <- nil
	h.later(time.Second)
	wantNoAct(t, "each once", g.acts)
}

// The rule of the inbox: a swipe never answers a decision. Whatever is
// swiped, however far, and wherever on a row or on a button of an open card
// it starts and ends, it only uncovers the buttons; these ignore a tap that
// comes at once, and the answer is a tap after it.
func TestSwipeNeverAnswers(t *testing.T) {
	plan := backend.InboxItem{Kind: "plan", ID: "gl", Group: "g", Session: "goal-gl", Title: "plan", TS: 1}
	for _, v := range []struct {
		it      backend.InboxItem
		buttons []string
	}{
		{tool("p", "s", 1), []string{"allow", "deny"}},
		{question("k", 1, "one", "two"), []string{"opt/1", "opt/2", "decline"}},
		{plan, []string{"approve", "replan"}},
	} {
		k := inboxKey(v.it)
		for _, dx := range []float32{-300, -200, -60, 60, 200, 300} {
			h, g := rowsHarness(t, []backend.InboxItem{v.it, groupNote("n", "home")})
			f := h.finger(h.row(v.it), -dx/2).move(dx, 0)
			h.want("Show answers")
			f.up()
			wantNoAct(t, fmt.Sprintf("the finger lifted, %s swiped by %v", v.it.Kind, dx), g.acts)
			far := dx > 140 || dx < -140
			if h.app.inboxFolded(k) == far {
				t.Errorf("%s swiped by %v: folded %v", v.it.Kind, dx, !far)
			}
			if far {
				for _, b := range v.buttons {
					h.tap(v.it, b) // too soon to be meant
				}
			}
			h.later(time.Minute)
			wantNoAct(t, fmt.Sprintf("%s swiped by %v", v.it.Kind, dx), g.acts)
			if len(h.drawn()) != 2 {
				t.Errorf("%s swiped by %v: rows %v", v.it.Kind, dx, h.drawn())
			}
		}
		// On the open card's own buttons, with and without a rest before the
		// finger lifts.
		h, g := rowsHarness(t, []backend.InboxItem{v.it})
		h.tap(v.it, "answers")
		h.settle()
		for _, b := range v.buttons {
			r := h.button(v.it, b)
			for _, dx := range []float32{-r.W / 2, r.W / 2} {
				for _, rest := range []time.Duration{0, 2 * time.Second} {
					f := h.finger(r, -dx/2).move(dx*0.9, 0)
					h.tt.Advance(rest)
					f.up()
					h.later(time.Second)
					wantNoAct(t, fmt.Sprintf("%s: swiped over %s by %v, rest %v", v.it.Kind, b, dx, rest), g.acts)
				}
			}
		}
		h.tap(v.it, v.buttons[0])
		if a := nextAct(t, g.acts); a.ID != v.it.ID || !a.Allow {
			t.Errorf("a tap after all that sent %+v", a)
		}
		g.reply <- nil
	}
}

// What a swipe does, a control on the row does too, with a name for a screen
// reader, and so do the buttons of the open card.
func TestSwipeActionsHaveControls(t *testing.T) {
	n := groupNote("r", "researcher")
	n.Session, n.Body = "btc-signal", "the whole text of the note"
	ap := tool("p", "s", 1)
	h, g := rowsHarness(t, []backend.InboxItem{ap, n})
	for _, l := range []string{"Dismiss", "Show the answers", "researcher/btc-signal"} {
		h.want(l)
	}
	for _, it := range []struct {
		it backend.InboxItem
		b  string
	}{{ap, "answers"}, {n, "dismiss"}, {n, "row"}, {ap, "row"}} {
		if r := h.button(it.it, it.b); r.H < TouchTarget || r.W < TouchTarget || r.X+r.W > 390 {
			t.Errorf("%s at %+v", it.b, r)
		}
	}
	h.tap(n, "dismiss")
	h.frames(2)
	h.wantDrawn("the row's button", "p")
	h.chip("undo")
	h.tap(ap, "answers")
	h.settle()
	h.button(ap, "allow")
	h.tap(ap, "fold")
	h.settle()
	if !h.app.inboxFolded(inboxKey(ap)) {
		t.Error("Fold does not fold")
	}
	h.tap(n, "row") // a tap opens the whole text
	h.settle()
	h.want("Open session")
	h.tap(n, "dismiss")
	h.frames(2)
	h.wantDrawn("the card's button", "p")
	h.chip("undo")
	h.tap(n, "visit")
	h.frames(2)
	if h.app.inboxOpen || h.app.selected != (Ref{"researcher", "btc-signal"}) {
		t.Errorf("Open session: inbox open %v, selected %v", h.app.inboxOpen, h.app.selected)
	}
	h.later(time.Minute)
	wantNoAct(t, "all undone", g.acts)
}

// Rows are compact whatever the text, and nothing runs past the edges.
func TestRowsCompact(t *testing.T) {
	for _, w := range []int{320, 390} {
		h, _ := gateHarness(t, w, 844)
		items := crowded()
		items = append(items, backend.InboxItem{Kind: "note", ID: "long", Group: "home", Session: "default", Severity: "high", Source: "daemon", TS: 1,
			Title: "a title", Body: strings.Repeat("many words\n\n", 5000)})
		h.update(items)
		h.settle()
		h.wantInside(0, float32(w))
		for _, it := range h.app.inbox {
			if r := h.row(it); r.H < TouchTarget || r.H > 110 {
				t.Errorf("%d: the row of %s %s is %v high", w, it.Kind, it.ID, r.H)
			}
			for name, r := range h.app.inboxHits[inboxKey(it)] {
				if r.X < 0 || r.X+r.W > float32(w) {
					t.Errorf("%d: %s of %s at %+v", w, name, it.ID, r)
				}
			}
		}
	}
}
