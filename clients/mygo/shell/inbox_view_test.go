package shell

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"koto/clients/mygo/backend"
	"koto/clients/mygo/backend/mock"
)

// recBackend is the mock, keeping the inbox answers it was sent.
type recBackend struct {
	*mock.Mock
	acts chan backend.InboxAct
}

func (r recBackend) InboxAct(ctx context.Context, a backend.InboxAct) error {
	r.acts <- a
	return r.Mock.InboxAct(ctx, a)
}

// inboxHarness is a harness at w x h; long takes mock.LongInbox.
func inboxHarness(t *testing.T, w, h int, long bool) (*harness, chan backend.InboxAct) {
	t.Helper()
	hs := newHarnessWith(t, mock.Options{LongInbox: long})
	acts := make(chan backend.InboxAct, 16)
	hs.app.be = recBackend{hs.app.be.(*mock.Mock), acts}
	want := 3
	if long {
		want = 24
	}
	hs.drainUntil("the inbox", func() bool { return len(hs.app.inbox) == want })
	hs.tt.SetSize(w, h)
	hs.frames(2)
	return hs, acts
}

func (h *harness) frames(n int) {
	for range n { // Bounds are last frame's
		h.tt.Frame()
	}
}

// openInbox taps the inbox button, as the operator does.
func (h *harness) openInbox(layout string) {
	h.t.Helper()
	h.click("Inbox")
	h.frames(3)
	if got := h.app.Layout(); got != layout {
		h.t.Fatalf("after the inbox button: layout %q, want %q", got, layout)
	}
}

func (h *harness) wantLayout(what, layout string) {
	h.t.Helper()
	h.frames(2)
	if got := h.app.Layout(); got != layout {
		h.t.Fatalf("%s: layout %q, want %q", what, got, layout)
	}
}

// unfoldCards opens the rows of items to whole cards on the phone, where they
// are folded until they are tapped (inbox_swipe_test.go is about the rows).
func (h *harness) unfoldCards(items []backend.InboxItem) {
	for _, it := range items {
		if k := inboxKey(it); h.app.inboxFolded(k) {
			h.app.inboxUnfold(k, time.Unix(1, 0))
		}
	}
}

// push applies an inbox snapshot, as the bridge sends on every change, and
// shows its cards whole.
func (h *harness) push(items []backend.InboxItem) {
	h.app.apply(h.app.current(), backend.Event{T: backend.EvInbox, Items: items})
	h.unfoldCards(items)
	h.frames(3)
	h.tt.Advance(inboxSettle + time.Millisecond) // the cards moved: a tap now is meant for them
	h.frames(1)
}

// With long notices (unbroken paths, hashes and URLs, multi-paragraph
// bodies, 24 items) the inbox is a view: the whole phone screen, and on the
// desktop exactly the center column, next to a sidebar that stays. Its
// header is on screen, nothing runs past its edges, the list scrolls inside.
func TestInboxViewLongNotices(t *testing.T) {
	for _, v := range []struct {
		name   string
		w, h   int
		layout string
		box    [4]float32
	}{
		{"390x844", 390, 844, "mobile-inbox", [4]float32{0, 0, 390, 844}},
		{"1440x900", 1440, 900, "desktop-inbox", [4]float32{sidebarWidth, headerH, 1440 - sidebarWidth, 900 - headerH}},
	} {
		t.Run(v.name, func(t *testing.T) {
			h, _ := inboxHarness(t, v.w, v.h, true)
			h.openInbox(v.layout)
			s := h.app.Snapshot()
			if s.Inbox != v.box {
				t.Errorf("inbox view at %v, want %v", s.Inbox, v.box)
			}
			if s.Composer != ([4]float32{}) {
				t.Errorf("the message box still shows at %v", s.Composer)
			}
			for _, l := range []string{"Back", "Inbox", "Dismiss notes", h.app.inboxSummary()} {
				r, ok := h.tt.Find(l)
				if !ok || r.W < 0 || r.X < v.box[0] || r.X+r.W > float32(v.w) || r.Y < 0 || r.Y+r.H > 80 {
					t.Errorf("%q at %+v (found %v), want in the header", l, r, ok)
				}
			}
			if _, ok := h.tt.Find("Search sessions"); ok == h.app.mobile {
				t.Errorf("sidebar shown: %v, mobile %v", ok, h.app.mobile)
			}
			buttons := 0
			for _, it := range s.InboxItems {
				for name, r := range it.Buttons {
					buttons++
					if r[2] <= 0 || r[3] <= 0 || r[0] < v.box[0] || r[0]+r[2] > float32(v.w)+0.5 {
						t.Errorf("%s of %s at %v, outside the view", name, it.ID, r)
					}
				}
			}
			if buttons < 24 {
				t.Errorf("%d buttons drawn for 24 items", buttons)
			}
			h.wantInside(v.box[0], float32(v.w))
			if st := h.app.inboxScroll.st; st.MaxY <= 0 {
				t.Errorf("24 long items do not scroll: %+v", st)
			}
		})
	}
}

// Back returns the phone to the screen the inbox was opened from.
func TestInboxViewBackMobile(t *testing.T) {
	h, _ := inboxHarness(t, 390, 844, true)
	h.openInbox("mobile-inbox")
	h.tapTarget("Back")
	h.click("Back")
	h.wantLayout("back to the list", "mobile-tree")
	h.app.OpenChat()
	h.wantLayout("thread", "mobile-chat")
	sel := h.app.selected
	h.openInbox("mobile-inbox")
	h.click("Back")
	h.wantLayout("back to the thread", "mobile-chat")
	if h.app.selected != sel {
		t.Errorf("selected %v, was %v", h.app.selected, sel)
	}
	h.click("Back")
	h.wantLayout("back from the thread", "mobile-tree")
}

// On the desktop Back, Escape and the inbox button each return to the chat.
func TestInboxViewBackDesktop(t *testing.T) {
	h, _ := inboxHarness(t, 1440, 900, true)
	for name, leave := range map[string]func(){
		"back":   func() { h.click("Back") },
		"escape": func() { h.tt.Key(0, ui.KeyEscape) },
		"toggle": func() { h.app.ToggleInbox() },
	} {
		h.openInbox("desktop-inbox")
		leave()
		h.wantLayout(name, "desktop")
		if s := h.app.Snapshot(); s.Inbox != ([4]float32{}) || s.Composer[2] <= 0 {
			t.Errorf("%s: inbox %v composer %v, want the chat", name, s.Inbox, s.Composer)
		}
	}
}

// The sidebar is live next to the inbox: picking a session, the one already
// selected too, leaves the inbox. So does the session link on a card.
func TestInboxViewSelectSession(t *testing.T) {
	h, _ := inboxHarness(t, 1440, 900, false)
	cur := h.app.selected
	h.openInbox("desktop-inbox")
	h.click(SessionLabel(h.app.node(cur).s))
	h.wantLayout("the selected session again", "desktop")
	other := Ref{"researcher", "btc-signal"}
	h.openInbox("desktop-inbox")
	h.selectSession("btc-signal", other)
	h.wantLayout("another session", "desktop")
	for _, v := range []struct {
		w, h        int
		open, after string
	}{{1440, 900, "desktop-inbox", "desktop"}, {390, 844, "mobile-inbox", "mobile-chat"}} {
		h.app.Select(other)
		h.app.Back()
		h.tt.SetSize(v.w, v.h)
		h.frames(2)
		h.openInbox(v.open)
		h.app.inboxScroll.st.Y = 0
		h.frames(1)
		r := h.app.Snapshot().InboxItems[0].Buttons["session"]
		h.tt.ClickAt(r[0]+r[2]/2, r[1]+r[3]/2)
		h.wantLayout("card link", v.after)
		if want := (Ref{"main", "triage"}); h.app.selected != want {
			t.Errorf("card link selected %v, want %v", h.app.selected, want)
		}
	}
}

// An unsent draft survives opening and leaving the inbox, still typeable.
func TestInboxViewKeepsDraft(t *testing.T) {
	for _, mobile := range []bool{false, true} {
		w, hh, open := 1440, 900, "desktop-inbox"
		if mobile {
			w, hh, open = 390, 844, "mobile-inbox"
		}
		h, _ := inboxHarness(t, w, hh, true)
		h.app.OpenChat()
		h.frames(2)
		h.click("Message")
		h.tt.Type("half a thought")
		h.openInbox(open)
		h.click("Back")
		h.frames(2)
		if got := h.app.Snapshot().Draft; got != "half a thought" {
			t.Fatalf("mobile %v: draft %q after the inbox", mobile, got)
		}
		h.click("Message")
		h.tt.Key(0, ui.KeyEnd)
		h.tt.Type(", finished")
		h.frames(1)
		if got := h.app.Snapshot().Draft; got != "half a thought, finished" {
			t.Errorf("mobile %v: draft %q after typing on", mobile, got)
		}
	}
}

// Snapshots that add or drop items while an answer is half typed keep its
// text and the keyboard in its field.
func TestInboxViewLiveUpdateKeepsReply(t *testing.T) {
	h, acts := inboxHarness(t, 1440, 900, false)
	h.openInbox("desktop-inbox")
	h.click("Answer") // the field, before the button
	h.tt.Type("use the ")
	items := slices.Clone(h.app.inbox)
	ask := items[1]
	h.push(items[1:]) // the approval above it goes
	h.tt.Type("staging ")
	extra := backend.InboxItem{Kind: "approval", ID: "new", Group: "builder", Title: "bash", Body: "ls"}
	h.push(append([]backend.InboxItem{extra}, items[1:]...)) // another comes
	h.tt.Type("mirror")
	h.frames(1)
	if got := *h.app.askDraft(ask); got != "use the staging mirror" {
		t.Fatalf("half-typed answer %q", got)
	}
	h.click("Back")
	h.openInbox("desktop-inbox")
	if got := *h.app.askDraft(ask); got != "use the staging mirror" {
		t.Fatalf("answer after leaving and coming back %q", got)
	}
	h.click("Answer")
	h.tt.Key(0, ui.KeyEnter)
	if a := nextAct(t, acts); a.ID != ask.ID || !a.Allow || a.Text != "use the staging mirror" {
		t.Errorf("answer sent %+v", a)
	}
}

func nextAct(t *testing.T, acts chan backend.InboxAct) backend.InboxAct {
	t.Helper()
	select {
	case a := <-acts:
		return a
	case <-time.After(5 * time.Second):
		t.Fatal("no answer reached the backend")
	}
	return backend.InboxAct{}
}

// Items that come or go above what the operator reads do not move it, and
// the place in the list is kept over leaving the view.
func TestInboxViewLiveUpdateKeepsScroll(t *testing.T) {
	for _, sz := range [][2]int{{1440, 900}, {390, 844}} {
		h, _ := inboxHarness(t, sz[0], sz[1], true)
		h.app.OpenInbox()
		h.unfoldCards(h.app.inbox)
		h.frames(3)
		h.app.inboxScroll.st.Y = 1500
		h.frames(3)
		items := slices.Clone(h.app.inbox)
		at := func(id string) float32 {
			for _, it := range h.app.Snapshot().InboxItems {
				if it.ID == id {
					return it.Buttons["session"][1]
				}
			}
			t.Fatalf("no item %s", id)
			return 0
		}
		// The first note whose head is on screen.
		id := ""
		for _, it := range items[4:] {
			if y := at(it.ID); y > 100 && y < float32(sz[1]) {
				id = it.ID
				break
			}
		}
		if id == "" {
			t.Fatal("no note on screen at y=1500")
		}
		y := at(id)
		check := func(what string) {
			t.Helper()
			if d := at(id) - y; d < -1 || d > 1 {
				t.Errorf("%v %s: %s moved by %v", sz, what, id, d)
			}
		}
		h.push(items[1:])
		check("item above gone")
		h.push(items)
		check("item above added")
		h.push(append(slices.Clone(items), backend.InboxItem{Kind: "note", ID: "tail", Group: "g", Title: "later"}))
		check("item below added")
		h.app.CloseInbox()
		h.frames(3)
		h.app.OpenInbox()
		h.frames(3)
		check("left and reopened")
	}
}

// Every answer the inbox has, clicked in the view, reaches the backend.
func TestInboxViewActions(t *testing.T) {
	ask := backend.InboxItem{Kind: "ask", ID: "k", Group: "g", Session: "s", Title: "which?", Options: []string{"one", "two"}}
	appr := backend.InboxItem{Kind: "approval", ID: "p", Group: "g", Session: "s", Title: "bash", Body: "ls"}
	plan := backend.InboxItem{Kind: "plan", ID: "gl", Group: "g", Session: "goal-gl", Title: "plan"}
	note := backend.InboxItem{Kind: "note", ID: "n", Group: "g", Title: "hi"}
	for _, sz := range [][2]int{{1440, 900}, {390, 844}} {
		h, acts := inboxHarness(t, sz[0], sz[1], false)
		h.app.OpenInbox()
		for _, v := range []struct {
			it    backend.InboxItem
			click string
			want  backend.InboxAct
		}{
			{appr, "Allow", backend.InboxAct{Allow: true}},
			{appr, "Deny", backend.InboxAct{}},
			{ask, "two", backend.InboxAct{Allow: true, Option: 2}},
			{ask, "Decline", backend.InboxAct{}},
			{plan, "Approve plan", backend.InboxAct{Allow: true}},
			{plan, "Re-plan", backend.InboxAct{Text: "re-plan requested from koto web"}},
			{note, "Dismiss", backend.InboxAct{}},
		} {
			h.push(nil) // the last answer's item goes
			h.push([]backend.InboxItem{v.it})
			h.click(v.click)
			if h.app.mobile && v.click == "Dismiss" {
				h.tt.Advance(inboxUndo + time.Millisecond) // until then it can be undone
				h.frames(1)
			}
			got := nextAct(t, acts)
			w := v.want
			w.Kind, w.ID, w.Group, w.Session = v.it.Kind, v.it.ID, v.it.Group, v.it.Session
			if got.Kind != w.Kind || got.ID != w.ID || got.Group != w.Group || got.Session != w.Session ||
				got.Allow != w.Allow || got.Option != w.Option || got.Text != w.Text {
				t.Errorf("%v %s: sent %+v, want %+v", sz, v.click, got, w)
			}
		}
		h.push(nil) // the dismissed note goes, as the others did
		n2 := note
		n2.ID = "n2"
		h.push([]backend.InboxItem{appr, note, n2})
		h.click("Dismiss notes")
		if got := nextAct(t, acts); got.Kind != "note" || !slices.Equal(got.IDs, []string{"n", "n2"}) {
			t.Errorf("%v dismiss notes sent %+v", sz, got)
		}
		h.push(nil)
		h.want("Nothing waits for you.")
	}
}

// On the phone a swipe that starts and ends on a button scrolls the list
// and answers nothing.
func TestInboxViewSwipeOnButton(t *testing.T) {
	h, acts := inboxHarness(t, 390, 844, true)
	h.openInbox("mobile-inbox")
	h.unfoldCards(h.app.inbox)
	h.frames(3)
	r := h.app.Snapshot().InboxItems[0].Buttons["allow"]
	x, y := r[0]+r[2]/2, r[1]+r[3]/2
	h.tt.Press(x, y)
	h.tt.Frame()
	for range 5 {
		y -= 20
		h.tt.Advance(16 * time.Millisecond)
		h.tt.Move(x, y)
		h.tt.Frame()
	}
	h.tt.Release(x, y)
	h.tt.Frame()
	h.tt.Advance(3 * time.Second)
	if h.app.inboxScroll.st.Y < 60 {
		t.Errorf("the swipe scrolled to %v", h.app.inboxScroll.st.Y)
	}
	select {
	case a := <-acts:
		t.Fatalf("a swipe answered: %+v", a)
	case <-time.After(200 * time.Millisecond):
	}
}

// wantInside fails for every text drawn past the inbox's edges. The chips
// scroll inside their strip, so there the strip has to fit.
func (h *harness) wantInside(left, right float32) {
	h.t.Helper()
	strip := h.app.inboxChips["strip"]
	if strip.W > 0 && (strip.X < left-0.5 || strip.X+strip.W > right+0.5) {
		h.t.Errorf("the chips' strip %+v is outside %v to %v", strip, left, right)
	}
	n := 0
	for _, l := range h.tt.Texts() {
		r, ok := h.tt.Find(l)
		if !ok || (strip.H > 0 && r.Y >= strip.Y && r.Y+r.H <= strip.Y+strip.H) {
			continue
		}
		n++
		if r.X+r.W > right+0.5 {
			h.t.Errorf("text %.60q ends at x=%.0f, past %.0f", l, r.X+r.W, right)
		}
	}
	if n == 0 {
		h.t.Error("no text checked")
	}
}
