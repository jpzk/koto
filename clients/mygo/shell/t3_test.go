package shell

import (
	"fmt"
	"testing"

	"koto/clients/mygo/backend"
)

// The breakpoint is 900 DIPs: below it the phone layout, from it on the
// desktop's columns.
func TestBreakpoint900(t *testing.T) {
	h := newHarness(t, 0)
	for _, c := range []struct {
		w    int
		want string
	}{{899, "mobile-tree"}, {900, "desktop"}, {390, "mobile-tree"}, {1440, "desktop"}} {
		h.tt.SetSize(c.w, 800)
		h.tt.Frame()
		h.tt.Frame()
		if got := h.app.Layout(); got != c.want {
			t.Errorf("%d wide: layout %q, want %q", c.w, got, c.want)
		}
	}
}

// The right panel starts hidden; the top bar's panel icon shows the
// session's context card and its lineage (goals and jobs), and hides them.
func TestRightPanelToggle(t *testing.T) {
	h := newHarness(t, 0)
	h.tt.SetSize(1440, 900)
	h.tt.Frame()
	h.selectSession("btc-signal", Ref{"researcher", "btc-signal"})
	h.wantNot("Goals & jobs")
	h.click("Context panel")
	h.tt.Frame()
	for _, s := range []string{"Goals & jobs", "· 2 running", "job Kq2b9xLm", "claude-opus-5", "plan"} {
		h.want(s)
	}
	if !h.app.panelOpen {
		t.Fatal("panel not open")
	}
	h.click("Context panel")
	h.tt.Frame()
	h.wantNot("Goals & jobs")
}

// The sidebar groups the cards in "Working N" and "Settled N"; a bucket's
// head folds its cards away and back.
func TestBucketsFold(t *testing.T) {
	h := newHarness(t, 0)
	h.settleGoals()
	work, done := 0, 0
	for _, cd := range h.app.cards() {
		if cd.st.Working() {
			work++
		} else {
			done++
		}
	}
	if done == 0 {
		t.Fatal("mock has no settled session")
	}
	head := fmt.Sprintf("Settled %d", done)
	h.want("main/default")
	h.click(head)
	h.tt.Frame()
	if !h.app.foldDone {
		t.Fatal("Settled did not fold")
	}
	h.wantNot("main/default")
	h.click(head)
	h.tt.Frame()
	h.want("main/default")
}

// Pending decisions show as T3 style amber chip on the card, not a bare "!N".
func TestDecisionChip(t *testing.T) {
	h := newHarness(t, 0)
	h.want("Decision 1")
}

// The desktop shows the last backend error above the composer.
func TestDesktopErrorLine(t *testing.T) {
	h := newHarness(t, 0)
	h.app.errText = "boom"
	h.tt.Frame()
	h.want("error: boom")
}

// On the phone the list keeps the buckets too.
func TestMobileBuckets(t *testing.T) {
	h := newHarness(t, 0)
	h.tt.SetSize(390, 844)
	h.tt.Frame()
	h.tt.Frame()
	if h.app.Layout() != "mobile-tree" {
		t.Fatalf("layout %q", h.app.Layout())
	}
	h.want("Settled")
}

// phone puts the harness on a 390x844 phone screen.
func (h *harness) phone() {
	h.tt.SetSize(390, 844)
	h.tt.Frame()
	h.tt.Frame()
	if got := h.app.Layout(); got != "mobile-tree" {
		h.t.Fatalf("390 wide: layout %q", got)
	}
}

// The phone's floating tab bar switches chats / stats / settings; the
// settings tab holds the connection and log out, the list has neither.
func TestMobileTabs(t *testing.T) {
	h := newHarness(t, 0)
	calls := 0
	h.app.SetLogout(func() { calls++ })
	h.phone()
	h.want("Sessions")
	h.wantNoLabel("Log out")
	for _, s := range []string{"Chats", "Stats", "Settings"} {
		h.tapTarget(s)
	}
	h.click("Stats")
	h.tt.Frame()
	if h.app.MobileTab() != "stats" {
		t.Fatalf("tab %q", h.app.MobileTab())
	}
	h.app.current().hasStats = false // as before the first stats event
	h.tt.Frame()
	h.want("no stats yet")
	// Then some for the open session.
	ch := h.app.current()
	ch.stats, ch.hasStats = backend.Stats{TokS: 12, TokSAll: 40, CPU: 0.3, Mem: 0.5, Space: 0.2, Ctx: 0.4, Cache: 0.9, RL5h: 0.1, RL7d: 0.2}, true
	h.tt.Frame()
	h.want("Fleet")
	h.want("tok/s")
	h.click("Settings")
	h.tt.Frame()
	h.want("Connection")
	h.want("mock backend")
	h.tapTarget("Log out")
	h.click("Log out")
	if calls != 1 {
		t.Errorf("logout ran %d times", calls)
	}
	h.click("Chats")
	h.tt.Frame()
	if h.app.MobileTab() != "chats" || h.app.Layout() != "mobile-tree" {
		t.Errorf("tab %q layout %q", h.app.MobileTab(), h.app.Layout())
	}
}

// The round search button shows the search field and hides it again,
// clearing the query.
func TestMobileSearchToggle(t *testing.T) {
	h := newHarness(t, 0)
	h.phone()
	h.wantNoLabel("Search sessions")
	h.tapTarget("Search")
	h.click("Search")
	h.tt.Frame()
	if _, ok := h.tt.Find("Search sessions"); !ok {
		t.Fatalf("no search field; texts %q", h.tt.Texts())
	}
	h.app.search = "zzz-nothing"
	h.tt.Frame()
	h.want("no sessions")
	h.click("Search")
	h.tt.Frame()
	if h.app.search != "" {
		t.Errorf("search %q kept after closing", h.app.search)
	}
	h.wantNoLabel("Search sessions")
}

// The "All groups" pill filters the list to one group's sessions.
func TestMobileGroupFilter(t *testing.T) {
	h := newHarness(t, 0)
	h.phone()
	g := h.app.groups[len(h.app.groups)-1].g.Name
	h.tapTarget("Group filter")
	h.click("Group filter")
	h.tt.Frame()
	h.click("Only " + g)
	h.tt.Frame()
	if h.app.groupOnly != g {
		t.Fatalf("filter %q, want %q", h.app.groupOnly, g)
	}
	for _, cd := range h.app.cards() {
		if cd.s.ref.Group != g {
			t.Errorf("card %v shown under filter %q", cd.s.ref, g)
		}
	}
	h.want(g)
	h.click("Group filter")
	h.tt.Frame()
	h.click("Only All groups")
	h.tt.Frame()
	if h.app.groupOnly != "" {
		t.Errorf("filter %q after All groups", h.app.groupOnly)
	}
}

// The thread screen: round back button, "group · session" under the
// title, the action pill's context button opening the right panel's
// content as a sheet, the pill composer, a time under user messages.
func TestMobileThread(t *testing.T) {
	h := newHarness(t, 0)
	h.phone()
	all := h.app.Sessions()
	target := all[len(all)-1]
	lbl := SessionLabel(h.app.node(target).s)
	h.click(lbl)
	h.tt.Frame()
	if h.app.Layout() != "mobile-chat" {
		t.Fatalf("layout %q", h.app.Layout())
	}
	h.drainUntil("replay", func() bool { ch := h.app.current(); return ch != nil && len(ch.items) > 0 })
	h.want(target.Group + " · " + sessionName(target.Session))
	h.tapTarget("Back")
	h.tapTarget("Context")
	h.tapTarget("Message")
	var user *item
	for _, it := range h.app.current().items {
		if it.Role == "user" && it.TS > 0 {
			user = it
		}
	}
	if user != nil {
		h.want(msgClock(h.app.now(), user.TS))
	}
	h.click("Context")
	h.tt.Frame()
	h.want("Goals & jobs")
	if h.app.Layout() != "mobile-chat" {
		t.Errorf("sheet layout %q", h.app.Layout())
	}
	h.click("Back")
	h.tt.Frame()
	h.wantNot("Goals & jobs")
	if h.app.Layout() != "mobile-chat" {
		t.Fatalf("sheet back: layout %q", h.app.Layout())
	}
	h.click("Back")
	h.tt.Frame()
	if h.app.Layout() != "mobile-tree" {
		t.Errorf("thread back: layout %q", h.app.Layout())
	}
}

// The desktop sidebar has the same group filter, so a filter set on the
// phone is visible (and clearable) after the window grows past 900.
func TestDesktopGroupFilter(t *testing.T) {
	h := newHarness(t, 0)
	h.tt.SetSize(1440, 900)
	h.tt.Frame()
	g := h.app.groups[len(h.app.groups)-1].g.Name
	h.click("Group filter")
	h.tt.Frame()
	h.click("Only " + g)
	h.tt.Frame()
	if h.app.groupOnly != g {
		t.Fatalf("filter %q, want %q", h.app.groupOnly, g)
	}
	for _, cd := range h.app.cards() {
		if cd.s.ref.Group != g {
			t.Errorf("card %v shown under filter %q", cd.s.ref, g)
		}
	}
	h.click("Group filter")
	h.tt.Frame()
	h.click("Only All groups")
	h.tt.Frame()
	if h.app.groupOnly != "" {
		t.Errorf("filter %q after All groups", h.app.groupOnly)
	}
}
