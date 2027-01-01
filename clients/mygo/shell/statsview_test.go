package shell

import (
	"fmt"
	"image/png"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"koto/clients/mygo/backend"
	"koto/clients/mygo/backend/mock"
)

// unknown are the stats of a group whose VM says nothing.
var unknown = backend.Stats{CPU: -1, Mem: -1, Space: -1, Ctx: -1, Cache: -1, RL5h: -1, RL7d: -1}

// full are stats with every number.
func full() backend.Stats {
	s := unknown
	s.TokS, s.CPU, s.Mem, s.Space = 84, 0.61, 0.43, 0.72
	s.VM = &backend.VMStats{VCPUs: 4, MemUsed: gbytes(1.7), MemTotal: gbytes(4), DiskUsed: gbytes(17.3), DiskTotal: gbytes(24),
		Root: 0.34, RootUsed: gbytes(1.3), RootTotal: gbytes(3.9), Growth: gbytes(0.4), GrowthSpan: 600, Alloc: gbytes(19.1), RSS: gbytes(3.9)}
	s.Info = &backend.GroupStats{Running: true, Provider: "claudesdk", Network: "wan", Allow: 3}
	return s
}

func gbytes(n float64) int64 { return int64(n * (1 << 30)) }

// viewHarness is the Stats tab over gs, with no number but what the test
// sends.
func viewHarness(t *testing.T, gs ...backend.Group) (*harness, *statsSpy, *time.Time) {
	t.Helper()
	h, spy, now := statsHarness(t)
	h.app.MeasureLayout()
	h.app.groupStats, h.app.fleet, h.app.limits, h.app.host = nil, fleet{}, limits{}, host{}
	h.app.setGroups(gs)
	h.click("Stats")
	h.measure()
	return h, spy, now
}

// tick is a fleet frame of the bridge with s for each of groups.
func (h *harness) tick(host *backend.HostStats, groups map[string]backend.Stats) {
	h.t.Helper()
	ev := backend.Event{T: backend.EvFleet, Host: host}
	for _, name := range h.app.statsNames() {
		if s, ok := groups[name]; ok {
			ev.TokS += s.TokS
			ev.Cards = append(ev.Cards, backend.SessionStats{SessionRef: backend.SessionRef{Group: name}, Stats: s})
		}
	}
	h.app.apply(h.app.current(), ev)
	h.app.rects = map[string][4]float32{}
	h.measure()
}

// wantRows checks that each label is drawn once, with its value next.
func (h *harness) wantRows(rows ...[2]string) {
	h.t.Helper()
	all := h.tt.Texts()
	for _, r := range rows {
		i := slices.Index(all, r[0])
		if i < 0 || i+1 == len(all) || all[i+1] != r[1] {
			h.t.Errorf("no row %q %q; texts %q", r[0], r[1], all)
		} else if slices.Contains(all[i+1:], r[0]) {
			h.t.Errorf("%q is there twice", r[0])
		}
	}
}

// statsCards are the names that the cards of groups were drawn under.
func (h *harness) statsCards() (names []string) {
	for name, r := range h.app.rects {
		if g, ok := strings.CutPrefix(name, "stats/card/"); ok && r[2] > 0 {
			names = append(names, g)
		}
	}
	slices.Sort(names)
	return names
}

func manySessions(name string) backend.Group {
	return backend.Group{Name: name, Running: true, Model: "claude-opus-5", Effort: "high", Sessions: []backend.Session{
		{Name: "first-session", Queued: 1, Pending: 1, Goals: []backend.Goal{{Name: "a", Status: "running"}, {Name: "b", Status: "met"}}},
		{Name: "", Jobs: jobsOf("J1", "J2:done")},
		{Name: "third-session", Queued: 2, Goals: []backend.Goal{{Name: "c", Status: "planning"}}, Jobs: jobsOf("J3")},
		{Name: "goal-old", Gone: true, Jobs: jobsOf("J4")},
	}}
}

// A group with many sessions has one card, whichever of them sent numbers,
// and the limits are there once, not in each card.
func TestStatsOneCardEach(t *testing.T) {
	h, spy, _ := viewHarness(t, manySessions("main"), manySessions("builder"))
	for _, g := range []string{"main", "builder"} { // as opening each chat does
		for _, s := range []string{"", "first-session", "third-session"} {
			st := full()
			st.RL5h, st.RL7d = 0.28, 0.67
			h.app.apply(h.app.chatOf(Ref{g, s}), backend.Event{T: backend.EvStats, Group: g, Session: s, Stats: &st})
		}
	}
	h.measure()
	if got := h.statsCards(); !slices.Equal(got, []string{"builder", "main"}) {
		t.Errorf("cards %q, want one for each group", got)
	}
	h.wantRows([2]string{"5h limit", "28%"}, [2]string{"7d limit", "67%"})
	n := 0
	for _, s := range h.tt.Texts() {
		if s == "rootfs" {
			n++
		}
		if strings.Contains(s, "session") || s == "filled" || s == "cache hit" {
			t.Errorf("%q is about a session", s)
		}
	}
	if n != 2 {
		t.Errorf("%d root filesystem rows, want one in each card", n)
	}
	want := []backend.SessionRef{{Group: "builder"}, {Group: "main"}} // the default one, though not the first
	if got := spy.asked[len(spy.asked)-1]; !slices.Equal(got, want) {
		t.Errorf("asked for %v, want %v", got, want)
	}
}

// More groups than the bridge answers for: each has its card and its row in
// the menu, and the picked one has numbers wherever it stands.
func TestStatsManyGroups(t *testing.T) {
	var gs []backend.Group
	for i := range 40 {
		gs = append(gs, manySessions(fmt.Sprintf("g%02d", i)))
	}
	h, spy, _ := viewHarness(t, gs...)
	if n := len(h.statsCards()); n != 40 {
		t.Errorf("%d cards, want 40", n)
	}
	h.tapMark("stats/show")
	h.tt.Wheel(160, 400, 0, 5000)
	h.tt.Advance(time.Second)
	h.measure()
	h.tapMark("stats/pick/g39")
	asked := spy.asked[len(spy.asked)-1]
	if len(asked) != backend.MaxWatched || !slices.Contains(asked, backend.SessionRef{Group: "g39"}) || !slices.Contains(asked, backend.SessionRef{Group: "g00"}) {
		t.Errorf("asked for %v", asked)
	}
	if h.app.statsScroll.st.Y != 0 {
		t.Errorf("the detail opens scrolled to %v", h.app.statsScroll.st.Y)
	}
}

// The menu: a row for all groups and each one with its speed, all of a
// finger's size. A pick shows that group in full, All groups the cards.
func TestStatsMenu(t *testing.T) {
	h, _, _ := viewHarness(t, manySessions("main"), manySessions("builder"), manySessions("codex"))
	h.tick(nil, map[string]backend.Stats{"builder": full(), "main": {TokS: 12, RL5h: -1, RL7d: -1}})
	h.tapMark("stats/show")
	h.wantRows([2]string{"builder", "84 tok/s"}, [2]string{"main", "12 tok/s"}, [2]string{"codex", "Show main, 12 tok/s"}) // codex sent none
	for name, r := range h.app.rects {
		if strings.HasPrefix(name, "stats/pick/") && (r[3] < TouchTarget || r[0] < 0 || r[0]+r[2] > 390) {
			t.Errorf("%s at %v is too small for a finger or out of the screen", name, r)
		}
	}
	h.tapMark("stats/show")
	if h.app.statsMenu {
		t.Error("a second tap left the menu open")
	}
	h.tapMark("stats/show")
	h.app.rects = map[string][4]float32{}
	h.tapMark2("stats/pick/builder")
	if got := h.statsCards(); len(got) != 0 || h.app.statsMenu {
		t.Errorf("picked one: cards %q, menu open %v", got, h.app.statsMenu)
	}
	h.markRect("stats/detail")
	h.want("Show: builder")
	h.want(allGroups) // the top card stays
	h.click("Chats")
	h.measure()
	h.click("Stats")
	h.measure()
	h.want("Show: builder")
	h.tapMark("stats/show")
	h.app.rects = map[string][4]float32{}
	h.tapMark2("stats/pick/")
	if got := h.statsCards(); len(got) != 3 {
		t.Errorf("all groups: cards %q", got)
	}
}

// tapMark2 is tapMark once the marks are drawn again, and leaves only those
// drawn after the tap.
func (h *harness) tapMark2(name string) {
	h.t.Helper()
	h.measure()
	h.tapMark(name)
	h.app.rects = map[string][4]float32{}
	h.measure()
}

// The detail has every number of the group, its work over all sessions.
func TestStatsDetail(t *testing.T) {
	h, _, _ := viewHarness(t, manySessions("main"), manySessions("builder"))
	h.app.pickStats("builder")
	h.tick(&backend.HostStats{DiskFree: gbytes(210), DiskTotal: gbytes(500), MemCommitted: gbytes(16), MemCap: gbytes(32), Groups: 5, Running: 3},
		map[string]backend.Stats{"builder": full()})
	h.wantRows([2]string{"host disk", "58%"}, [2]string{"58%", "210 GB free"}, [2]string{"VM memory", "50%"}, [2]string{"50%", "16 of 32 GB committed"},
		[2]string{"groups running", "3 of 5"}, [2]string{"running", "84 tok/s"},
		[2]string{"cpu", "61%"}, [2]string{"61%", "of 4 vCPUs"}, [2]string{"memory", "43%"}, [2]string{"43%", "1.7 of 4 GB"},
		[2]string{"/workspace", "72%"}, [2]string{"72%", "17.3 of 24 GB"}, [2]string{"growth", "+0.4 GB/h"},
		[2]string{"rootfs", "34%"}, [2]string{"34%", "1.3 of 3.9 GB"},
		[2]string{"disk allocated", "19.1 GB"}, [2]string{"VM process memory, peak", "3.9 GB"},
		[2]string{"provider", "claudesdk"}, [2]string{"model", "claude-opus-5"}, [2]string{"effort", "high"},
		[2]string{"network", "wan"}, [2]string{"allowlist", "3 entries"}, [2]string{"sudo", "no"},
		[2]string{"goals running", "2"}, [2]string{"jobs running", "3"}, [2]string{"prompts waiting", "3"}, [2]string{"approvals waiting", "1"})
	s := full()
	s.Info.Stalled = true
	h.tick(nil, map[string]backend.Stats{"builder": s})
	h.wantRows([2]string{"stalled", "84 tok/s"})
}

// What is not known has no row and is never a 0: for a VM that says nothing,
// an older bridge, and a group without any numbers.
func TestStatsUnknownHidden(t *testing.T) {
	stopped := manySessions("builder")
	stopped.Running = false
	rows := []string{"cpu", "memory", "disk", "/workspace", "growth", "rootfs", "VM", "Host cost", "disk allocated", "VM process memory, peak",
		"provider", "network", "allowlist", "sudo", "5h limit", "5h resets in", "7d limit", "host disk", "VM memory", "groups running", "0%", "-100%", "0 MB"}
	none := func(h *harness, what string) {
		t.Helper()
		for _, s := range h.tt.Texts() {
			if slices.Contains(rows, s) {
				t.Errorf("%s: %q shown though unknown", what, s)
			}
		}
	}
	h, _, _ := viewHarness(t, stopped, backend.Group{Name: "empty", Running: true})
	none(h, "no numbers yet")
	h.want("no data yet")
	h.tick(nil, map[string]backend.Stats{"builder": unknown})
	none(h, "cards")
	h.app.pickStats("builder")
	h.measure()
	none(h, "detail")
	h.want("stopped")
	h.wantRows([2]string{"goals running", "0"}, [2]string{"jobs running", "0"}) // nothing runs there, which is known
	h.app.pickStats("empty")
	h.measure()
	none(h, "detail without numbers")

	old := full() // a bridge from before the sizes
	old.VM, old.Info = nil, nil
	h.app.pickStats("builder")
	h.tick(&backend.HostStats{DiskFree: gbytes(1), DiskTotal: gbytes(4)}, map[string]backend.Stats{"builder": old})
	h.wantRows([2]string{"cpu", "61%"}, [2]string{"61%", "memory"}, [2]string{"memory", "43%"}, [2]string{"host disk", "75%"})
	for _, s := range []string{"rootfs", "network", "sudo", "groups running", "VM memory"} {
		if slices.Contains(h.tt.Texts(), s) {
			t.Errorf("an older bridge: %q shown", s)
		}
	}
}

// The picked group goes away: all groups show again, also if it does so behind
// the open menu or another tab, and it is not picked when it comes back.
func TestStatsPickedGone(t *testing.T) {
	for _, c := range []struct {
		name string
		do   func(h *harness)
	}{
		{"the detail shows", func(*harness) {}},
		{"the menu is open", func(h *harness) { h.tapMark("stats/show") }},
		{"another tab shows", func(h *harness) { h.click("Chats"); h.measure() }},
	} {
		t.Run(c.name, func(t *testing.T) {
			h, spy, _ := viewHarness(t, manySessions("main"), manySessions("builder"))
			h.tick(nil, map[string]backend.Stats{"builder": full()})
			h.app.pickStats("builder")
			h.measure()
			h.markRect("stats/detail")
			c.do(h)
			h.app.setGroups([]backend.Group{manySessions("main")})
			h.app.MobileTabSet("stats")
			h.app.statsMenu = false
			h.app.rects = map[string][4]float32{}
			h.measure()
			h.want("Show: " + allGroups)
			if got := h.statsCards(); !slices.Equal(got, []string{"main"}) {
				t.Errorf("cards %q, want main", got)
			}
			if got := spy.asked[len(spy.asked)-1]; !slices.Equal(got, []backend.SessionRef{{Group: "main"}}) {
				t.Errorf("asks for %v", got)
			}
			h.app.setGroups([]backend.Group{manySessions("main"), manySessions("builder")})
			h.measure()
			h.want("Show: " + allGroups)
			if h.app.groupStats["builder"] != nil {
				t.Error("the numbers of the group before are still there")
			}
		})
	}
}

// The limits are the newest reading of any group: one without does not blank
// them, one from before the window's reset is gone, and a lost connection
// marks them old with the rest.
func TestStatsLimitsNewest(t *testing.T) {
	h, _, now := viewHarness(t, manySessions("main"), manySessions("builder"))
	s := full()
	s.RL5h, s.RL7d, s.RL5hEnds = 0.28, 0.67, now.Add(72*time.Minute).Unix()
	h.tick(nil, map[string]backend.Stats{"builder": s, "main": unknown})
	h.wantRows([2]string{"5h limit", "28%"}, [2]string{"5h resets in", "1h 12m"}, [2]string{"7d limit", "67%"})
	n := s
	n.RL5h = 0.31
	h.tick(nil, map[string]backend.Stats{"builder": unknown, "main": n})
	h.wantRows([2]string{"5h limit", "31%"})
	if h.olds() != 0 {
		t.Errorf("%d marks on live numbers", h.olds())
	}
	*now = now.Add(statsOld)
	h.tick(nil, map[string]backend.Stats{"builder": unknown, "main": unknown})
	h.wantRows([2]string{"5h limit", "31%"}, [2]string{"limits", "old"})
	*now = now.Add(2 * time.Hour)
	h.tick(nil, map[string]backend.Stats{"builder": unknown, "main": unknown})
	h.wantNot("5h limit")
	h.wantRows([2]string{"7d limit", "67%"})
	h.app.SetLink(linkLost)
	h.measure()
	if h.olds() != 3 { // once on the top card, and on each group's
		t.Errorf("%d marks with the connection lost, want 3", h.olds())
	}
}

func TestStatsNumbers(t *testing.T) {
	for n, want := range map[int64]string{0: "0 MB", 50 << 20: "50 MB", gbytes(0.4): "0.4 GB", gbytes(4): "4 GB", gbytes(17.3): "17.3 GB", gbytes(210.4): "210 GB"} {
		if got := bytesText(n); got != want {
			t.Errorf("%d: %q, want %q", n, got, want)
		}
	}
	for n, want := range map[int64]string{0: "none", 9000: "none", -9000: "none", gbytes(0.4): "+0.4 GB/h", -gbytes(1.5): "-1.5 GB/h", 30 << 20: "+30 MB/h"} {
		if got := growthText(n); got != want {
			t.Errorf("growth %d: %q, want %q", n, got, want)
		}
	}
}

// TestStatsShots draws the Stats view over mock data to $KOTO_SHOTS, for eyes.
// Skipped without KOTO_SHOTS.
func TestStatsShots(t *testing.T) {
	dir := os.Getenv("KOTO_SHOTS")
	if dir == "" {
		t.Skip("KOTO_SHOTS not set")
	}
	for _, sz := range []struct{ w, h int }{{320, 568}, {390, 844}, {1440, 900}} {
		h := newHarnessWith(t, mock.Options{Layout: true, StatsEvery: 20 * time.Millisecond})
		at := time.Date(2026, 12, 14, 20, 0, 0, 0, time.UTC)
		h.app.clock = func() time.Time { return at }
		h.app.MeasureLayout()
		save := func(name string, height int) {
			t.Helper()
			h.tt.SetSize(sz.w, height)
			h.measure()
			f, err := os.Create(filepath.Join(dir, fmt.Sprintf("stats-%d-%s.png", sz.w, name)))
			if err != nil {
				t.Fatal(err)
			}
			defer f.Close()
			if err := png.Encode(f, h.tt.Image()); err != nil {
				t.Fatal(err)
			}
		}
		h.tt = ui.NewTester(h.app.View, sz.w, sz.h)
		h.tt.SetScale(2)
		h.tt.SetDark(true)
		hist := func() { // a speed that moved
			for name, g := range h.app.groupStats {
				g.hist = nil
				for i := range 40 {
					g.hist = append(g.hist, g.s.TokS*(0.6+0.4*float64((i*i+len(name)*i)%7)/6))
				}
			}
			for _, ch := range h.app.chats {
				ch.tokHist = h.app.groupStats["researcher"].hist
			}
		}
		if sz.w == 1440 {
			h.app.Select(Ref{"researcher", "btc-signal"})
			h.app.panelOpen = true
			h.measure()
			h.drainUntil("stats", func() bool { return h.app.current().hasStats && h.app.current().stats.VM != nil })
			hist()
			save("panel", sz.h)
			continue
		}
		h.app.Back()
		h.app.MobileTabSet("stats")
		h.measure()
		h.drainUntil("the numbers of all groups", func() bool { return len(h.app.groupStats) == 5 && h.app.host.has })
		hist()
		save("1-list", sz.h)
		save("2-list-whole", 1160)
		h.tt.SetSize(sz.w, sz.h)
		h.measure()
		h.tapMark("stats/show")
		save("3-menu", sz.h)
		h.app.pickStats("researcher")
		save("4-detail", sz.h)
		save("5-detail-whole", 1160)
		h.app.pickStats("builder")
		save("6-stopped", sz.h)
		h.app.SetLink(linkLost)
		h.app.pickStats("researcher")
		save("7-old", sz.h)
	}
}
