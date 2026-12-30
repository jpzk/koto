package shell

import (
	"slices"
	"testing"
	"time"

	"koto/clients/mygo/backend"
	"koto/clients/mygo/backend/mock"
)

// statsSpy is a mock whose WatchStats only notes what is asked.
type statsSpy struct {
	*mock.Mock
	asked [][]backend.SessionRef
}

func (s *statsSpy) WatchStats(refs []backend.SessionRef) { s.asked = append(s.asked, refs) }

// statsHarness is the phone's list screen over a statsSpy, with a clock the
// test sets.
func statsHarness(t *testing.T) (h *harness, spy *statsSpy, now *time.Time) {
	t.Helper()
	h = newHarness(t, 0)
	spy = &statsSpy{Mock: h.app.be.(*mock.Mock)}
	at := time.Date(2026, 12, 14, 20, 0, 0, 0, time.UTC)
	now = &at
	h.app.be, h.app.clock = spy, func() time.Time { return at }
	h.app.loseStats() // the harness's came by the real clock
	h.phone()
	h.app.Back()
	h.tt.Frame()
	return h, spy, now
}

// send is a tick of the bridge: the fleet's speed and builder's cpu. No
// session of builder was ever opened.
func (h *harness) sendFleet(tokS, cpu float64) {
	st := backend.Stats{TokS: 1, TokSAll: tokS, CPU: cpu, Mem: -1, Space: -1, Ctx: -1, Cache: -1, RL5h: -1, RL7d: -1}
	h.app.apply(h.app.current(), backend.Event{T: backend.EvFleet, TokS: tokS,
		Cards: []backend.SessionStats{{SessionRef: backend.SessionRef{Group: "builder", Session: h.app.groupNode("builder").sessions[0].ref.Session}, Stats: st}}})
	h.tt.Frame()
}

func (h *harness) olds() (n int) {
	for _, s := range h.tt.Texts() {
		if s == "old" {
			n++
		}
	}
	return n
}

// While the Stats view is on screen the bridge is asked, once, for every
// group; the Fleet number is the last one sent, up and down; the card of a
// group never opened moves; and nothing is asked for once the view is left
// or the window hidden.
func TestStatsViewLive(t *testing.T) {
	h, spy, _ := statsHarness(t)
	if len(spy.asked) != 0 {
		t.Fatalf("asked for %v before the view is open", spy.asked)
	}
	h.click("Stats")
	h.tt.Frame()
	h.tt.Frame()
	if len(spy.asked) != 1 {
		t.Fatalf("asked %d times, want once: %v", len(spy.asked), spy.asked)
	}
	for _, g := range []string{"main", "researcher", "builder"} {
		if !slices.ContainsFunc(spy.asked[0], func(r backend.SessionRef) bool { return r.Group == g }) {
			t.Errorf("did not ask for %s: %v", g, spy.asked[0])
		}
	}
	h.want("no data yet") // builder's card
	h.sendFleet(40, 0.11)
	h.want("40 tok/s")
	h.want("11%")
	h.sendFleet(90, 0.22)
	h.want("90 tok/s")
	h.want("22%")
	h.sendFleet(0, 0.33)
	h.want("0 tok/s")
	h.want("33%")
	h.wantNot("90 tok/s")

	leave := func(what string, out, back func()) {
		t.Helper()
		out()
		h.tt.Frame()
		h.tt.Frame()
		if got := spy.asked[len(spy.asked)-1]; len(got) != 0 {
			t.Errorf("%s: still asks for %v", what, got)
		}
		back()
		h.tt.Frame()
		h.tt.Frame()
		if got := spy.asked[len(spy.asked)-1]; len(got) == 0 {
			t.Errorf("%s: back, and nothing is asked for", what)
		}
	}
	leave("chats tab", func() { h.click("Chats") }, func() { h.click("Stats") })
	leave("hidden window", func() { h.tt.SetWindowHidden(true) }, func() { h.tt.SetWindowHidden(false) })
	leave("inbox", func() { h.app.inboxOpen = true }, func() { h.app.inboxOpen = false })
}

// Without a new value for statsOld, or with the connection lost, the Fleet
// number, the cards and the line under the message box say old, until the
// next value.
func TestStatsOld(t *testing.T) {
	h, _, now := statsHarness(t)
	h.click("Stats")
	h.sendFleet(40, 0.11)
	fresh := h.olds() // the open session's card, which gets nothing here
	*now = now.Add(statsOld - time.Second)
	h.tt.Frame()
	if n := h.olds(); n != fresh {
		t.Errorf("%d marks before statsOld, want %d", n, fresh)
	}
	*now = now.Add(time.Second)
	h.tt.Advance(statsOld) // no event comes: the window draws by itself
	if n := h.olds(); n != fresh+2 {
		t.Errorf("%d marks after statsOld, want %d (Fleet, builder)", n, fresh+2)
	}
	h.sendFleet(41, 0.11)
	if n := h.olds(); n != fresh {
		t.Errorf("%d marks after a new value, want %d", n, fresh)
	}
	h.app.SetLink("reconnecting")
	h.sendFleet(41, 0.11) // was under way when it dropped
	h.tt.Frame()
	if n := h.olds(); n != fresh+2 {
		t.Errorf("%d marks with the connection lost, want %d", n, fresh+2)
	}

	for _, w := range []int{390, 1440} {
		h := usageHarness(t, w, 76, calm)
		h.app.panelOpen = true
		h.tt.Frame()
		if n := h.olds(); n != 0 {
			t.Errorf("%d: %d marks on live numbers", w, n)
		}
		h.app.SetLink("reconnecting")
		h.tt.Frame()
		h.want(map[int]string{390: "Usage: 76% context, cpu 12%, memory 38%, disk 72%, old", 1440: "Usage: 76% context, old"}[w])
		if want := map[int]int{390: 1, 1440: 2}[w]; h.olds() != want { // the line, on the desktop also the card
			t.Errorf("%d: %d marks, want %d", w, h.olds(), want)
		}
	}
}

// The context fill is the newer one of a turn's usage event and the stats.
func TestContextNewest(t *testing.T) {
	a := New(nil, nil)
	ch := a.chatOf(Ref{"g", ""})
	usage := func(p float64) { a.apply(ch, backend.Event{T: backend.EvUsage, CtxPct: p}) }
	stats := func(f float64) { a.apply(ch, backend.Event{T: backend.EvStats, Stats: &backend.Stats{Ctx: f}}) }
	for i, s := range []struct {
		do   func()
		want int
	}{{func() { usage(20) }, 20}, {func() { stats(0.35) }, 35}, {func() { usage(50) }, 50}, {func() { stats(-1) }, 50}, {func() { stats(0.1) }, 10}} {
		if s.do(); ch.ctxPercent() != s.want {
			t.Errorf("step %d: %d%%, want %d%%", i, ch.ctxPercent(), s.want)
		}
	}
}

// Many sessions: every group has its card before a second session has one,
// and no more are asked for than the bridge answers.
func TestStatsCardsBounded(t *testing.T) {
	a := New(nil, nil)
	var gs []backend.Group
	for i := range 20 {
		gs = append(gs, backend.Group{Name: string(rune('a' + i)), Sessions: []backend.Session{{Name: "x"}, {Name: ""}, {Name: "y", Gone: true}}})
	}
	a.setGroups(gs)
	for _, g := range gs {
		a.setStats(a.chatOf(Ref{g.Name, "x"}), backend.Stats{})
	}
	refs, more := a.statsCards()
	n := 0
	for _, r := range refs {
		if r.Session == "" {
			n++
		}
	}
	if len(refs) != backend.MaxWatched || more != 8 || n != 20 {
		t.Errorf("%d cards, %d left out, %d groups; want %d, 8, 20", len(refs), more, n, backend.MaxWatched)
	}
}
