package shell

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"koto/clients/mygo/backend"
	"koto/clients/mygo/backend/mock"
)

func (h *harness) markRect(name string) ui.Rect {
	h.t.Helper()
	r, ok := h.app.rects[name]
	if !ok || r[2] == 0 {
		h.t.Fatalf("%s is not drawn; texts %q", name, h.tt.Texts())
	}
	return ui.Rect{X: r[0], Y: r[1], W: r[2], H: r[3]}
}

func (h *harness) tapMark(name string) {
	h.t.Helper()
	r := h.markRect(name)
	h.tt.ClickAt(r.X+r.W/2, r.Y+r.H/2)
	h.measure()
}

func (h *harness) menuIs(want ...string) {
	h.t.Helper()
	if got := h.app.Snapshot().GroupMenu; !slices.Equal(got, want) {
		h.t.Errorf("menu %q, want %q", got, want)
	}
}

func (h *harness) showsGroup(name string) {
	h.t.Helper()
	s := h.app.Snapshot()
	if s.Layout != "mobile-tree" || s.Group != name {
		h.t.Fatalf("%s shows %q, want the list of %q", s.Layout, s.Group, name)
	}
	for _, r := range s.Tree {
		if !strings.HasPrefix(r.Key[strings.IndexByte(r.Key, '/')+1:], name+"/") {
			h.t.Errorf("the list of %s has the row %s", name, r.Key)
		}
	}
	h.wantNoLabel("Fold " + name)
	if _, ok := h.tt.Find("Group " + name); !ok {
		h.t.Errorf("%s is not the title", name)
	}
}

// The menu's rows are the groups: pinned ones in the order of pinning, then by
// what happened last, those with a stopped VM last. A pinned group stays on
// top when its VM stops.
func TestGroupMenuOrder(t *testing.T) {
	const infra = "infrastructure-nightly-sweeps"
	h := layoutHarness(t, 390, 844)
	h.app.inbox = nil
	h.tapMark("m/group")
	h.menuIs("codex", "main", "researcher", infra, "builder")
	h.message(Ref{"researcher", "papers"}, h.app.now().Add(time.Minute))
	h.menuIs("researcher", "codex", "main", infra, "builder")
	h.message(Ref{"builder", "kernel"}, h.app.now().Add(2*time.Minute)) // stopped: stays last
	h.menuIs("researcher", "codex", "main", infra, "builder")
	h.app.setInbox([]backend.InboxItem{{Kind: "ask", ID: "1", Group: "main", Title: "which?", TS: float64(h.app.now().Add(3 * time.Minute).Unix())}})
	h.measure()
	h.menuIs("main", "researcher", "codex", infra, "builder")

	h.pin(Ref{Group: infra}, true, true)
	h.pin(Ref{Group: "builder"}, true, true)
	// (the mock's own list does not have the messages above)
	h.menuIs(infra, "builder", "main", "codex", "researcher")
	h.pin(Ref{Group: infra}, true, false)
	h.menuIs("builder", "main", "codex", "researcher", infra)
}

// The list is one group's. The title opens the menu, a tap on a group shows
// it and closes the menu, a tap beside it or back only closes it.
func TestGroupMenuPicks(t *testing.T) {
	for _, w := range []int{320, 390} {
		h := layoutHarness(t, w, 780)
		h.showsGroup("codex") // nothing kept: the first of the menu
		h.tapMark("m/group")
		h.tapMark("menu/researcher")
		h.showsGroup("researcher")
		h.menuIs()
		h.tapMark("m/group")
		if len(h.app.Snapshot().GroupMenu) != 5 {
			t.Fatal("the menu does not open")
		}
		h.app.Back()
		h.measure()
		h.showsGroup("researcher")
		h.menuIs()
		h.tapMark("m/group")
		h.tt.ClickAt(float32(w)/2, 690) // below the menu, above the tabs
		h.measure()
		h.showsGroup("researcher")
		h.menuIs()

		// "+" makes a session in the group that shows.
		h.tapMark("m/new")
		if !h.app.newSess.open || h.app.newSess.group != "researcher" {
			t.Errorf("+ opens %+v", h.app.newSess)
		}
	}
}

// Everything to tap is a finger high and nothing runs out of the screen, also
// with more groups than fit.
func TestGroupMenuFits(t *testing.T) {
	for _, sz := range []struct{ w, h int }{{320, 568}, {390, 780}} {
		h := layoutHarness(t, sz.w, sz.h)
		gs := h.app.rawGroups()
		for _, n := range []string{"ops", "design", "wallet", "papers", "games", "infra", "mail", "travel", "food"} {
			gs = append(gs, backend.Group{Name: n, Running: true, CanPin: true, Sessions: []backend.Session{{Name: "default", Unread: 120}}})
		}
		h.app.setGroups(gs)
		h.tapMark("m/group")
		menu := h.markRect("m/menu")
		if menu.X < listInset || menu.X+menu.W > float32(sz.w-listInset) || menu.Y+menu.H > float32(sz.h-60) {
			t.Errorf("%d: the menu is at %v", sz.w, menu)
		}
		n := 0
		for name, r := range h.app.rects {
			kind, _, _ := strings.Cut(name, "/")
			if kind != "menu" && kind != "more" && name != "m/new" && name != "m/group" {
				continue
			}
			n++
			if r[3] < TouchTarget || r[2] < TouchTarget || r[0] < 0 || r[0]+r[2] > float32(sz.w) {
				t.Errorf("%d: %s is %v", sz.w, name, r)
			}
		}
		if n != 2*14+2 {
			t.Errorf("%d: %d targets", sz.w, n)
		}
		if bad := h.layoutProblems(); len(bad) > 0 {
			t.Errorf("%d: %s", sz.w, strings.Join(bad, "\n"))
		}
		// A drag scrolls it and picks nothing.
		was := h.app.Snapshot().Group
		f := h.finger(h.markRect("menu/"+h.app.menu.order[4]), 0)
		f.move(0, -120)
		f.up()
		h.measure()
		if h.app.menu.scroll.st.Y < 80 || !h.app.menu.open || h.app.Snapshot().Group != was {
			t.Errorf("%d: dragged to %v, open %v", sz.w, h.app.menu.scroll.st.Y, h.app.menu.open)
		}
	}
}

// Holding a row, or its more button, opens the line that pins it. The hold is
// no tap, and while the line is open no row moves.
func TestGroupPinByHand(t *testing.T) {
	h := layoutHarness(t, 390, 780)
	h.app.inbox = nil
	h.tapMark("m/group")
	f := h.finger(h.markRect("menu/researcher"), 0)
	h.tt.Advance(pinHold + 50*time.Millisecond)
	h.tt.Frame()
	h.want("Pin")
	f.up()
	h.measure()
	if h.app.Snapshot().Group != "codex" || !h.app.menu.open {
		t.Fatal("letting go of a held row picks it")
	}
	h.message(Ref{"main", "notes"}, h.app.now().Add(time.Minute))
	h.menuIs("codex", "main", "researcher", "infrastructure-nightly-sweeps", "builder")
	h.tapTarget("Pin researcher")
	h.click("Pin researcher")
	h.drainUntil("the pin", func() bool { return !h.app.pins.busy && h.app.pinned(Ref{Group: "researcher"}, true) })
	h.measure()
	if m := h.app.Snapshot().GroupMenu; len(m) != 5 || m[0] != "researcher" || h.app.rects["pinned/menu/researcher"][2] == 0 {
		t.Errorf("pinned: menu %q", m)
	}

	h.tapMark("more/researcher")
	h.click("Unpin researcher")
	h.drainUntil("the unpin", func() bool { return !h.app.pins.busy && !h.app.pinned(Ref{Group: "researcher"}, true) })
	h.measure()
	if h.app.Snapshot().GroupMenu[0] == "researcher" || h.app.rects["pinned/menu/researcher"][2] != 0 {
		t.Error("still pinned")
	}
	// A short tap still picks.
	h.tapMark("menu/main")
	h.showsGroup("main")
	// A session's row works the same way.
	f = h.finger(h.markRect("row/main/notes"), 0)
	h.tt.Advance(pinHold + 50*time.Millisecond)
	h.tt.Frame()
	f.up()
	h.measure()
	h.showsGroup("main") // not opened
	h.tapMark("pinline/s/main/notes")
	h.drainUntil("the session's pin", func() bool { return !h.app.pins.busy && h.app.pinned(Ref{"main", "notes"}, false) })
	h.measure()
	if got := h.rowKeys(); got[0] != "s/main/notes" {
		t.Errorf("rows %q", got)
	}
}

// The dot is for a decision in another group: a tool call, a plan, or a
// question in the inbox. Not for the shown group's own, nor for unread ones.
func TestGroupDot(t *testing.T) {
	h := newHarnessWith(t, mock.Options{})
	h.app.MeasureLayout()
	h.tt.SetSize(390, 780)
	list := func(pending int) {
		h.app.setGroups([]backend.Group{
			{Name: "a", Running: true, Sessions: []backend.Session{{Name: "default"}}},
			{Name: "b", Running: true, Sessions: []backend.Session{{Name: "default", Pending: pending, Unread: 4}}}})
	}
	dot := func(what string, want bool) {
		t.Helper()
		h.measure()
		if got := h.app.rects["m/groupdot"][2] > 0; got != want {
			t.Errorf("%s: dot %v, want %v", what, got, want)
		}
	}
	h.app.setInbox(nil)
	list(0)
	h.app.showGroup("a")
	dot("unread only", false)
	list(1)
	dot("a tool call", true)
	h.app.showGroup("b")
	dot("its own", false)
	h.app.showGroup("a")
	list(0)
	h.app.setInbox([]backend.InboxItem{{Kind: "note", ID: "n", Group: "b"}})
	dot("a notice", false)
	h.app.setInbox([]backend.InboxItem{{Kind: "ask", ID: "q", Group: "b", Title: "which?"}})
	dot("a question", true)
}

// The group is kept over a reload; one that is gone gives the first of the
// menu.
func TestGroupKept(t *testing.T) {
	h := layoutHarness(t, 1440, 900)
	st := MemStore{}
	p := h.secondClient(390, 780, st)
	p.app.showGroup("builder")
	if st[GroupKey] != "builder" {
		t.Fatalf("stored %q", st[GroupKey])
	}
	p = h.secondClient(390, 780, st)
	p.showsGroup("builder")
	p.want("VM stopped") // there is no group row to say it
	for _, bad := range []string{"gone", "", strings.Repeat("x", 1000), "\x00"} {
		p = h.secondClient(390, 780, MemStore{GroupKey: bad})
		p.showsGroup(p.app.menuGroups()[0].name)
	}
	// Destroyed while it shows.
	p.app.showGroup("researcher")
	p.app.setGroups(slices.DeleteFunc(p.app.rawGroups(), func(g backend.Group) bool { return g.Name == "researcher" }))
	p.measure()
	p.showsGroup(p.app.menuGroups()[0].name)
	p.app.setGroups(nil)
	p.measure()
	p.want("no groups")
}

// The search is over all groups and each hit names its own; opening one, or a
// session from the inbox or by a link, has back lead to that group's list.
func TestOpenSwitchesGroup(t *testing.T) {
	h := layoutHarness(t, 390, 780)
	h.app.showGroup("main")
	h.app.mSearch, h.app.search = true, "certificates"
	h.measure()
	h.want("infrastructure-nightly-sweeps/certs")
	h.tapMark("row/infrastructure-nightly-sweeps/certs")
	if h.app.Layout() != "mobile-chat" {
		t.Fatal(h.app.Layout())
	}
	h.click("Back")
	h.app.mSearch, h.app.search = false, ""
	h.measure()
	h.showsGroup("infrastructure-nightly-sweeps")

	n := openTab(t, newFakeTab("/#/g/researcher/s/btc-signal"), 390, 844)
	if n.app.selected.Group != "researcher" {
		t.Fatalf("the link opens %v", n.app.selected)
	}
	n.back()
	n.showsGroup("researcher")
	n.app.showGroup("main")
	n.forward() // the session of another group
	n.app.Back()
	n.settleNav()
	n.showsGroup("researcher")

	// Out of the inbox.
	n.app.showGroup("main")
	n.app.OpenInbox()
	n.settleNav()
	n.app.Select(Ref{"researcher", "btc-signal"})
	n.app.inboxBack = true
	n.app.OpenChat()
	n.settleNav()
	for range 3 {
		if n.app.Layout() != "mobile-tree" {
			n.back()
		}
	}
	n.showsGroup("researcher")
}

// The desktop has no group menu, and its list has every group.
func TestDesktopHasNoGroupMenu(t *testing.T) {
	h := layoutHarness(t, 1440, 900)
	h.app.OpenGroupMenu()
	h.measure()
	if _, ok := h.app.rects["m/group"]; ok || h.app.Snapshot().GroupMenu != nil {
		t.Error("the desktop shows it")
	}
	n := 0
	for _, r := range h.app.Snapshot().Tree {
		if strings.HasPrefix(r.Key, "g/") {
			n++
		}
	}
	if n != 5 {
		t.Errorf("%d groups", n)
	}
}
