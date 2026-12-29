package shell

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"koto/clients/mygo/backend"
)

func groupNote(id, group string) backend.InboxItem {
	return backend.InboxItem{Kind: "note", ID: id, Group: group, Title: "note " + id, TS: 100}
}

func groupTool(id, group string) backend.InboxItem {
	it := tool(id, "s", 1)
	it.Group = group
	return it
}

// homeAndWork is two groups: home has a decision and three notes, work two
// decisions and two notes.
func homeAndWork() []backend.InboxItem {
	return []backend.InboxItem{groupTool("h1", "home"), groupTool("w1", "work"), groupTool("w2", "work"),
		groupNote("hn1", "home"), groupNote("wn1", "work"), groupNote("hn2", "home"), groupNote("wn2", "work"), groupNote("hn3", "home")}
}

// unfold opens the phone's severity and group filters.
func (h *harness) unfold() {
	h.t.Helper()
	if h.app.mobile && !h.app.inboxMore {
		h.chip("more")
	}
}

// chip taps one of the filter's controls where it was last drawn.
func (h *harness) chip(name string) {
	h.t.Helper()
	if _, ok := h.app.inboxChips[name]; !ok && strings.Contains(name, "/") {
		h.unfold()
	}
	r := h.app.inboxChips[name]
	if r.W <= 0 || r.H <= 0 {
		h.t.Fatalf("no %q: %v", name, h.app.inboxChips)
	}
	h.tt.ClickAt(r.X+r.W/2, r.Y+r.H/2)
	h.frames(3)
	h.tt.Advance(inboxSettle + time.Millisecond)
	h.frames(1)
}

// drawn is the ids of the cards the view shows.
func (h *harness) drawn() []string {
	var ids []string
	for _, it := range h.app.Snapshot().InboxItems {
		if it.Buttons["session"][3] > 0 {
			ids = append(ids, it.ID)
		}
	}
	return ids
}

func (h *harness) wantDrawn(what string, want ...string) {
	h.t.Helper()
	if got := h.drawn(); !slices.Equal(got, want) {
		h.t.Errorf("%s: cards %v, want %v", what, got, want)
	}
}

func TestInboxGroups(t *testing.T) {
	items := []backend.InboxItem{groupNote("1", "beta"), groupTool("2", "zeta"), groupNote("3", "alpha"),
		groupNote("4", "zeta"), {Kind: "plan", Group: "eta"}, {Kind: "ask", Group: "eta"}, groupNote("5", "")}
	want := []inboxGroup{{"eta", 2, 2}, {"zeta", 2, 1}, {"alpha", 1, 0}, {"beta", 1, 0}}
	if got := inboxGroups(items, ""); !slices.Equal(got, want) {
		t.Errorf("groups %v, want %v", got, want)
	}
	// The filtered group stays when it is empty.
	want = append(want, inboxGroup{"gone", 0, 0})
	if got := inboxGroups(items, "gone"); !slices.Equal(got, want) {
		t.Errorf("filtered: groups %v, want %v", got, want)
	}
}

func TestInboxFilter(t *testing.T) {
	for _, sz := range inboxSizes {
		h, _ := gateHarness(t, sz[0], sz[1])
		h.push(homeAndWork()[:1])
		if len(h.app.inboxChips) > 1 { // "clear" may be there
			t.Errorf("chips for a single group: %v", h.app.inboxChips)
		}
		h.push(homeAndWork())
		h.unfold()
		h.want("Inbox of home")
		all, home, work := h.app.inboxChips["group/"], h.app.inboxChips["group/home"], h.app.inboxChips["group/work"]
		if !(all.X < home.X && home.X < work.X && all.Y == home.Y && home.Y == work.Y) {
			t.Errorf("%v: chips at %+v %+v %+v, want one row: All, home, work", sz, all, home, work)
		}
		if a, ok := h.tt.Access("Inbox of home"); !ok || !strings.Contains(fmt.Sprintf("%+v", a), "home: 1 to decide, 4 in all") {
			t.Errorf("home's chip says %+v", a)
		}
		badge := func() [2]int { d, n := h.app.inboxCounts(); return [2]int{d, n} }
		before := badge()
		if before != [2]int{3, 5} {
			t.Errorf("counts %v", before)
		}
		h.wantNot("2 decisions in other groups")

		h.chip("group/home")
		h.wantDrawn("home", "h1", "hn1", "hn2", "hn3")
		h.want("2 decisions in other groups")
		h.want("3 to decide · 5 notes")
		if badge() != before {
			t.Errorf("the badge follows the filter: %v", badge())
		}
		h.chip("group/work")
		h.wantDrawn("work", "w1", "w2", "wn1", "wn2")
		h.want("1 decision in other groups")
		h.chip("elsewhere")
		h.wantDrawn("after the other-groups line", "h1", "w1", "w2", "hn1", "wn1", "hn2", "wn2", "hn3")
		h.chip("group/work")
		h.chip("group/")
		if h.app.inboxOnly != "" || len(h.drawn()) != 8 {
			t.Errorf("after All: filter %q, cards %v", h.app.inboxOnly, h.drawn())
		}
	}
}

// The badge itself, drawn, reads the same with and without the filter.
func TestInboxBadgeIgnoresFilter(t *testing.T) {
	h, _ := gateHarness(t, 1440, 900)
	h.app.MeasureLayout()
	h.push(homeAndWork())
	count := func() string {
		a, _ := h.tt.AccessByRole(ui.RoleButton, "Inbox")
		return fmt.Sprintf("%+v", a)
	}
	if !strings.Contains(count(), "Inbox: 3 to decide, 5 notes") {
		t.Fatalf("the button says %s", count())
	}
	h.chip("group/home")
	if !strings.Contains(count(), "Inbox: 3 to decide, 5 notes") {
		t.Errorf("filtered, the button says %s", count())
	}
	if h.app.rects["inbox/badge"][2] <= 0 {
		t.Error("filtered, no badge")
	}
}

// Clear while filtered sends the shown notes and nothing else: no note of
// another group, no decision of any.
func TestInboxClearStaysInGroup(t *testing.T) {
	for _, sz := range inboxSizes {
		h, g := gateHarness(t, sz[0], sz[1])
		h.push(homeAndWork())
		h.chip("group/home")
		h.want("Clear 3 in home")
		h.wantNot("Dismiss notes")
		h.chip("clear")
		h.chip("clear") // twice: still one act
		a := nextAct(t, g.acts)
		if a.Kind != "note" || a.ID != "" || !slices.Equal(a.IDs, []string{"hn1", "hn2", "hn3"}) {
			t.Fatalf("%v: Clear in home sent %+v", sz, a)
		}
		wantNoAct(t, "after Clear in home", g.acts)
		g.reply <- fmt.Errorf("offline")
		h.drainUntil("the failure", func() bool { return h.app.inboxNotice != "" })
		h.want("Failed: the notes were not cleared: offline")
		h.chip("group/")
		h.want("Dismiss notes")
		h.chip("clear")
		if a := nextAct(t, g.acts); !slices.Equal(a.IDs, []string{"hn1", "wn1", "hn2", "wn2", "hn3"}) {
			t.Errorf("%v: unfiltered, Dismiss notes sent %+v", sz, a)
		}
		g.reply <- nil
	}
}

// Items that come and go in other groups only change counts: the cards on
// screen stay where they are. The last one of the filtered group leaves an
// empty state, not another group's cards.
func TestInboxFilterLiveUpdates(t *testing.T) {
	for _, sz := range inboxSizes {
		h, g := gateHarness(t, sz[0], sz[1])
		h.push(homeAndWork())
		h.chip("group/home")
		h1 := homeAndWork()[0]
		y := h.button(h1, "allow").Y
		old := groupTool("w0", "work")
		old.TS = 0.5 // before everything shown
		h.push(append([]backend.InboxItem{old, groupNote("x1", "extra")}, homeAndWork()...))
		h.wantDrawn("work and extra grew", "h1", "hn1", "hn2", "hn3")
		h.want("3 decisions in other groups")
		if got := h.button(h1, "allow").Y; got != y {
			t.Errorf("%v: Allow of h1 went from %v to %v", sz, y, got)
		}
		// Nothing on screen moved, so its buttons work at once.
		h.app.apply(h.app.current(), backend.Event{T: backend.EvInbox, Items: homeAndWork()})
		h.frames(1)
		h.tap(h1, "allow")
		if got := nextAct(t, g.acts); got.ID != "h1" {
			t.Errorf("%v: sent %+v", sz, got)
		}
		g.reply <- nil
		h.push(homeAndWork()[1:3]) // home is done
		h.wantDrawn("home empty")
		h.want("Nothing in home")
		h.wantNot("Nothing waits for you.")
		h.want("Inbox of home")
		h.push(append(homeAndWork()[1:3], groupNote("hn9", "home")))
		h.wantDrawn("home again", "hn9")
		h.push(homeAndWork()[1:3])
		h.click("Show all")
		h.frames(3)
		h.wantDrawn("Show all", "w1", "w2")
		h.push(nil)
		h.want("Nothing waits for you.")
	}
}

// The filter lasts for the visit: opening the inbox starts at All, coming
// back from a session opened out of it does not.
func TestInboxFilterLifetime(t *testing.T) {
	for _, sz := range inboxSizes {
		h, _ := gateHarness(t, sz[0], sz[1])
		its := []backend.InboxItem{groupNote("m", "main"), groupNote("r", "researcher")}
		its[1].Session = "btc-signal"
		h.push(its)
		h.chip("group/researcher")
		h.app.CloseInbox()
		h.app.OpenInbox()
		h.frames(3)
		if h.app.inboxOnly != "" {
			t.Errorf("%v: reopened with filter %q", sz, h.app.inboxOnly)
		}
		h.chip("group/researcher")
		h.tap(its[1], "session")
		h.frames(2)
		if h.app.inboxOpen {
			t.Fatal("the session link did not leave the inbox")
		}
		h.app.OpenInbox()
		h.frames(3)
		if h.app.inboxOnly != "researcher" {
			t.Errorf("%v: back from the session, filter %q", sz, h.app.inboxOnly)
		}
		h.tap(its[1], "session")
		h.app.Select(Ref{"main", ""}) // went elsewhere since
		h.app.OpenInbox()
		if h.app.inboxOnly != "" {
			t.Errorf("%v: after another session, filter %q", sz, h.app.inboxOnly)
		}
	}
}

// A destroyed group takes its filter along; any other tree update does not,
// and a group the tree never had can be filtered by.
func TestInboxFilterGroupDestroyed(t *testing.T) {
	h, _ := gateHarness(t, 1440, 900)
	h.push([]backend.InboxItem{groupNote("m", "main"), groupNote("r", "researcher"), groupNote("o", "old")})
	var tree []backend.Group
	for _, g := range h.app.groups {
		tree = append(tree, g.g)
	}
	for _, only := range []string{"researcher", "old"} {
		h.chip("group/" + only)
		h.app.setGroups(tree)
		if h.app.inboxOnly != only {
			t.Errorf("a tree update dropped filter %q", only)
		}
	}
	h.chip("group/researcher")
	h.app.setGroups(slices.DeleteFunc(tree, func(g backend.Group) bool { return g.Name == "researcher" }))
	h.frames(2)
	if h.app.inboxOnly != "" {
		t.Errorf("filter %q after its group was destroyed", h.app.inboxOnly)
	}
}

// crowded is 12 groups with long names, each with a decision or a note, and
// decisions with the longest texts the daemon lets through.
func crowded() []backend.InboxItem {
	hash := strings.Repeat("9f86d081884c7d659a2feaa0c55ad015", 5)
	words := strings.Repeat("should the funding rate backtest run against the replayed order book ", 8)
	var items []backend.InboxItem
	for i := range 12 {
		g := fmt.Sprintf("group-%02d-with-a-really-long-name-for-a-chip", i)
		switch i % 4 {
		case 0:
			it := question(fmt.Sprintf("k%d", i), float64(i), words[:120], hash[:120], "short", "4", "5", "6", "7", "8")
			it.Group, it.Session, it.Title = g, "session-"+hash[:60], words[:500]
			items = append(items, it)
		case 1:
			it := groupTool(fmt.Sprintf("t%d", i), g)
			it.Body, it.Input, it.Deadline = hash[:120]+words[:136], `{"command":"`+hash+words+hash+`"}`, 4_000_000_000
			items = append(items, it)
		case 2:
			items = append(items, backend.InboxItem{Kind: "plan", ID: fmt.Sprintf("p%d", i), Group: g, Session: "goal-" + hash[:40], Title: words, Body: "1. " + hash + "\n2. " + words, TS: float64(i)})
		default:
			items = append(items, backend.InboxItem{Kind: "note", ID: fmt.Sprintf("n%d", i), Group: g, Title: hash, Body: words, TS: float64(i)})
		}
	}
	return items
}

func TestInboxNoOverflow(t *testing.T) {
	for _, sz := range [][2]int{{320, 640}, {390, 844}, {1440, 900}} {
		h, g := gateHarness(t, sz[0], sz[1])
		left := float32(0)
		if !h.app.mobile {
			left = sidebarWidth
		}
		h.push(crowded())
		h.unfold()
		var approval backend.InboxItem
		for _, it := range h.app.inbox {
			if it.Kind == "approval" && approval.ID == "" {
				approval = it
			}
		}
		check := func(what string) {
			t.Helper()
			h.wantInside(left, float32(sz[0]))
			for _, it := range h.app.inbox {
				for name, r := range h.app.inboxHits[inboxKey(it)] {
					if r.W <= 0 || r.X < left || r.X+r.W > float32(sz[0])+0.5 {
						t.Errorf("%v %s: %s of %s at %+v", sz, what, name, it.ID, r)
					}
					if h.app.mobile && name != "session" && r.H < TouchTarget {
						t.Errorf("%v %s: %s of %s is %v tall", sz, what, name, it.ID, r.H)
					}
				}
			}
			for name, r := range h.app.inboxChips {
				if h.app.mobile && name != "strip" && (r.H < TouchTarget || r.W < TouchTarget) {
					t.Errorf("%v %s: %s is %vx%v, too small to tap", sz, what, name, r.W, r.H)
				}
				if name == "clear" && (r.X < left || r.X+r.W > float32(sz[0])) {
					t.Errorf("%v %s: Clear at %+v", sz, what, r)
				}
			}
			for _, l := range []string{"Back", "Inbox"} {
				if r, ok := h.tt.Find(l); !ok || r.X < 0 || r.X+r.W > float32(sz[0]) {
					t.Errorf("%v %s: %s at %+v", sz, what, l, r)
				}
			}
		}
		check("all")
		if n := len(h.app.inboxChips); n < 14 {
			t.Errorf("%v: %d controls, want All, 12 groups and the strip", sz, n)
		}
		h.tap(approval, "input")
		h.frames(3)
		check("input open")
		// Every text of a decision is there whole: none is cut to one line.
		for _, it := range h.app.inbox {
			h.want(it.Title)
			for _, o := range it.Options {
				h.want(o)
			}
		}
		h.app.FilterInbox("group-03-with-a-really-long-name-for-a-chip")
		h.frames(3)
		check("filtered")
		wantNoAct(t, "looking", g.acts)
	}
}

// On the phone a finger drags the chips sideways, and where it lets go
// nothing is filtered.
func TestInboxChipsSwipe(t *testing.T) {
	h, _ := gateHarness(t, 390, 844)
	h.push(crowded())
	h.unfold()
	r := h.app.inboxChips["group/group-00-with-a-really-long-name-for-a-chip"]
	x, y := r.X+r.W/2, r.Y+r.H/2
	h.tt.Press(x, y)
	h.tt.Frame()
	for range 8 {
		x -= 20
		h.tt.Advance(16 * time.Millisecond)
		h.tt.Move(x, y)
		h.tt.Frame()
	}
	h.tt.Release(x, y)
	h.frames(2)
	if h.app.inboxChipX.X < 100 {
		t.Errorf("the swipe scrolled the chips to %v", h.app.inboxChipX.X)
	}
	if h.app.inboxOnly != "" {
		t.Errorf("the swipe filtered by %q", h.app.inboxOnly)
	}
	if h.app.inboxScroll.st.Y != 0 {
		t.Errorf("the list scrolled to %v", h.app.inboxScroll.st.Y)
	}
}

// The chips are reached with Tab and work with the keyboard.
func TestInboxChipsKeyboard(t *testing.T) {
	h, _ := gateHarness(t, 1440, 900)
	h.push(homeAndWork())
	for i := 0; !h.tt.Focused("Inbox of home"); i++ {
		if i > 80 {
			t.Fatal("Tab never reached home's chip")
		}
		h.tt.Key(0, ui.KeyTab)
	}
	h.tt.Key(0, ui.KeyEnter)
	h.frames(2)
	if h.app.inboxOnly != "home" {
		t.Errorf("Enter on the chip: filter %q", h.app.inboxOnly)
	}
	h.tt.Key(0, ui.KeyEscape)
	h.wantLayout("Escape", "desktop")
}
