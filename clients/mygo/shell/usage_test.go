package shell

import (
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"koto/clients/mygo/backend"
	"koto/clients/mygo/backend/mock"
)

var calm = backend.Stats{TokS: 24, TokSAll: 78, CPU: 0.12, Mem: 0.38, Space: 0.72, Ctx: 0.41, Cache: 0.94, RL5h: 0.42, RL7d: 0.14,
	VM: &backend.VMStats{Root: 0.34, RootTotal: 4 << 30}, Info: &backend.GroupStats{Running: true}}

// usageHarness is the open session's chat at w, its context at ctx percent
// and its stats s with the 5h window resetting in 1h 12m.
func usageHarness(t *testing.T, w int, ctx float64, s backend.Stats) *harness {
	t.Helper()
	h := newHarness(t, 0)
	now := time.Date(2026, 12, 14, 20, 0, 0, 0, time.UTC)
	h.app.clock = func() time.Time { return now }
	s.RL5hEnds = now.Add(72*time.Minute + 5*time.Second).Unix()
	ch := h.app.current()
	ch.usage.CtxPct, ch.stats, ch.hasStats, ch.ctxStats = ctx, s, true, false
	size := map[int]int{390: 844, 1440: 900}
	h.tt.SetSize(w, size[w])
	h.app.OpenChat()
	h.tt.Frame()
	h.tt.Frame()
	return h
}

// usageTexts are the texts of the usage line, drawn last: what follows its
// label, without the dots between.
func (h *harness) usageTexts() (out []string, rects []ui.Rect) {
	all := h.tt.Texts()
	i := slices.IndexFunc(all, func(s string) bool { return strings.HasPrefix(s, "Usage: ") })
	for _, s := range all[i+1:] {
		if s != "·" {
			r, _ := h.tt.Find(s)
			out, rects = append(out, s), append(rects, r)
		}
	}
	return out, rects
}

// longNames undoes the short names of a full line on the phone: when they
// are needed depends on the font.
func longNames(texts []string) (out []string) {
	for _, s := range texts {
		out = append(out, strings.NewReplacer("% ctx", "% context", "mem ", "memory ").Replace(s))
	}
	return out
}

// Under the message box: the context and nothing else, unless a metric is
// at 80 percent or more; then at most two, the worst first. One line that
// neither wraps nor is cut, at both widths. The phone has the VM's numbers
// too, and gives up the reset time, then long names, then a plain number,
// when there is no room.
func TestUsageLine(t *testing.T) {
	with := func(f func(*backend.Stats)) backend.Stats { s := calm; f(&s); return s }
	cases := []struct {
		name  string
		ctx   float64
		s     backend.Stats
		want  []string
		phone []string // with the VM's numbers, which only its line has
	}{
		{"calm", 76, calm, []string{"76% context"}, []string{"76% context", "cpu 12%", "memory 38%", "disk 72%"}},
		{"cpu and cache never warn", 20, with(func(s *backend.Stats) { s.CPU, s.Cache = 1, 0 }), []string{"20% context"},
			[]string{"20% context", "cpu 100%", "memory 38%", "disk 72%"}},
		{"just below the mark", 79.4, with(func(s *backend.Stats) { s.RL5h, s.Mem = 0.794, 0.79 }), []string{"79% context"},
			[]string{"79% context", "cpu 12%", "memory 79%", "disk 72%"}},
		{"5h with its reset", 76, with(func(s *backend.Stats) { s.RL5h = 0.86 }), []string{"76% context", "5h limit 86%, resets in 1h 12m"},
			[]string{"76% context", "cpu 12%", "memory 38%", "disk 72%", "5h limit 86%"}},
		{"two of four, worst first", 76, with(func(s *backend.Stats) { s.RL5h, s.RL7d, s.Mem, s.Space = 0.81, 0.88, 0.97, 0.83 }),
			[]string{"76% context", "memory 97%", "7d limit 88%"}, []string{"76% context", "cpu 12%", "memory 97%", "disk 83%", "7d limit 88%"}},
		{"context is one of the two", 91, with(func(s *backend.Stats) { s.RL7d, s.Mem = 0.88, 0.85 }), []string{"91% context", "7d limit 88%"},
			[]string{"91% context", "cpu 12%", "memory 85%", "disk 72%", "7d limit 88%"}},
		{"unknown is not shown", 5, backend.Stats{CPU: -1, Mem: -1, Space: -1, Ctx: -1, Cache: -1, RL5h: -1, RL7d: -1}, []string{"5% context"},
			[]string{"5% context"}},
		{"the widest", 99, with(func(s *backend.Stats) { s.RL5h, s.RL7d = 1, 1 }),
			[]string{"99% context", "5h limit 100%, resets in 1h 12m", "7d limit 100%"},
			[]string{"99% context", "5h limit 100%", "7d limit 100%"}},
	}
	for _, w := range []int{390, 1440} {
		for _, c := range cases {
			t.Run(fmt.Sprintf("%d/%s", w, c.name), func(t *testing.T) {
				h := usageHarness(t, w, c.ctx, c.s)
				got, rects := h.usageTexts()
				drawn := slices.Clone(got)
				want := slices.Clone(c.want)
				if w == 390 {
					want, got = slices.Clone(c.phone), longNames(got)
				}
				if w == 390 && c.name == "the widest" { // how many plain ones go is up to the font
					for len(got) > 3 {
						got, drawn, rects = slices.Delete(got, 1, 2), slices.Delete(drawn, 1, 2), slices.Delete(rects, 1, 2)
					}
				}
				if !reflect.DeepEqual(got, want) {
					t.Fatalf("line %q, want %q", got, want)
				}
				for i, r := range rects {
					if r.Y < h.app.composerBox.Y+h.app.composerBox.H || r.Y != rects[0].Y || r.H > 20 {
						t.Errorf("%q at %+v is not on the one line under the message box %+v", got[i], r, rects[0])
					}
					if r.X+r.W > float32(w)-10 {
						t.Errorf("%q ends at %v, past the edge of %d", got[i], r.X+r.W, w)
					}
					if i > 0 && r.X < rects[i-1].X+rects[i-1].W {
						t.Errorf("%q overlaps %q", got[i], got[i-1])
					}
					// Without a system font a character is half its size
					// wide; a text drawn narrower than that is cut.
					if need := float32(6 * len([]rune(drawn[i]))); r.W < need {
						t.Errorf("%q is %v wide of the %v it needs", got[i], r.W, need)
					}
				}
			})
		}
	}
}

func TestUsageColors(t *testing.T) {
	th := koTheme()
	for pct, want := range map[int]ui.Color{0: colMuted, 79: colMuted, 80: colAmber, 94: colAmber, 95: colCoral, 120: colCoral} {
		if got := usageColor(th, pct, th.TextMuted); got != want {
			t.Errorf("%d%%: color %v, want %v", pct, got, want)
		}
	}
	h := usageHarness(t, 1440, 96, calm)
	if p := h.app.usageParts(h.app.current()); len(p) != 1 || p[0].pct != 96 {
		t.Errorf("parts %+v, want the context as its own warning", p)
	}
}

// The line keeps its height before any data and with warnings, so the
// message box stays where it is.
func TestUsageLineKeepsComposer(t *testing.T) {
	for _, w := range []int{390, 1440} {
		h := usageHarness(t, w, 76, calm)
		ch, want := h.app.current(), h.app.composerBox
		check := func(what string) {
			t.Helper()
			h.tt.Frame()
			h.tt.Frame()
			if got := h.app.composerBox; got != want {
				t.Errorf("%d wide, %s: message box %+v, was %+v", w, what, got, want)
			}
		}
		ch.stats.Mem, ch.stats.RL5h = 0.99, 0.9
		check("two warnings")
		ch.hasStats, ch.hasUse = false, false
		check("no data")
	}
}

// wantCard checks that the usage card shows every number of the stats and
// the usage event.
func wantCard(h *harness) {
	h.t.Helper()
	// One row per field: a new Stats field fails here until it has one.
	rows := map[string][2]string{
		"TokS": {"this group", "24 tok/s"}, "TokSAll": {"all groups", "78 tok/s"},
		"Ctx": {"filled", "76%"}, "Cache": {"cache hit", "94%"},
		"RL5h": {"5h limit", "42%"}, "RL5hEnds": {"5h resets in", "1h 12m"}, "RL7d": {"7d limit", "14%"},
		"CPU": {"cpu", "12%"}, "Mem": {"memory", "38%"}, "Space": {"disk", "72%"}, "VM": {"rootfs", "34%"},
		"Info": {"cpu", "12%"}, // the setup is the Stats view's, no row here
	}
	ty := reflect.TypeOf(backend.Stats{})
	for i := range ty.NumField() {
		if _, ok := rows[ty.Field(i).Name]; !ok {
			h.t.Errorf("Stats.%s has no row in the usage card", ty.Field(i).Name)
		}
	}
	rows["TokensIn"] = [2]string{"tokens in", "41.2k"}
	rows["TokensOut"] = [2]string{"tokens out", "3.1k"}
	// A row draws its label, then its value.
	all := h.tt.Texts()
	for f, r := range rows {
		i := slices.Index(all, r[0])
		if i < 0 || i+1 == len(all) || all[i+1] != r[1] {
			h.t.Errorf("%s: no row %q %q; texts %q", f, r[0], r[1], all)
		}
	}
}

// Every Stats field is in the usage card: the desktop panel and the
// phone's context sheet, both opened by the line, and the Stats tab.
func TestUsageCardShowsAllStats(t *testing.T) {
	const line = "Usage: 76% context"
	h := usageHarness(t, 1440, 76, calm)
	h.wantNot("cache hit")
	h.click(line)
	h.tt.Frame()
	h.want("Goals")
	wantCard(h)
	h.wantNot("| in ") // the context card's old ctx row
	h.click(line)
	h.tt.Frame()
	if !h.app.panelOpen {
		t.Error("a second click on the line closed the panel")
	}

	h = usageHarness(t, 390, 76, calm)
	h.wantNot("cache hit")
	const phoneLine = line + ", cpu 12%, memory 38%, disk 72%"
	h.tapTarget(phoneLine)
	h.click(phoneLine)
	h.tt.Frame()
	h.want("Goals")
	wantCard(h)

	h = usageHarness(t, 390, 76, calm)
	h.click("Back")
	h.tt.Frame()
	h.click("Stats")
	h.tt.Frame()
	h.want("Fleet")
	wantCard(h)
}

// Unknown numbers have no row, and a stopped VM no group.
func TestUsageCardUnknown(t *testing.T) {
	h := usageHarness(t, 1440, 76, backend.Stats{CPU: -1, Mem: -1, Space: -1, Ctx: -1, Cache: -1, RL5h: -1, RL7d: 0.14})
	h.app.panelOpen = true
	h.tt.Frame()
	h.want("7d limit")
	for _, s := range []string{"cpu", "memory", "disk", "cache hit", "5h limit", "5h resets in", "VM", "-100%"} {
		if _, ok := h.tt.Find(s); ok {
			t.Errorf("%q shown though unknown", s)
		}
	}
}

func TestResetsIn(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	a := &App{clock: func() time.Time { return now }}
	for d, want := range map[time.Duration]string{-time.Minute: "", 30 * time.Second: "under 1m", 12 * time.Minute: "12m",
		65 * time.Minute: "1h 05m", 72 * time.Minute: "1h 12m"} {
		if got := a.resetsIn(backend.Stats{RL5h: 0.5, RL5hEnds: now.Add(d).Unix()}); got != want {
			t.Errorf("%v: %q, want %q", d, got, want)
		}
	}
	if got := a.resetsIn(backend.Stats{RL5h: 0.5}); got != "" {
		t.Errorf("no reset time: %q", got)
	}
}

// The mock sends every field, so the screenshots show the whole card.
func TestMockStats(t *testing.T) {
	h := newHarnessWith(t, mock.Options{HighUsage: true})
	ch := h.app.current()
	if !ch.hasStats {
		t.Fatal("the mock sent no stats")
	}
	v := reflect.ValueOf(ch.stats)
	for i := range v.NumField() {
		if v.Field(i).IsZero() {
			t.Errorf("Stats.%s is zero", v.Type().Field(i).Name)
		}
	}
	n := 0
	for _, p := range h.app.usageParts(ch) {
		if p.pct >= usageWarn {
			n++
		}
	}
	if n != usageMaxWarn {
		t.Errorf("%d warnings with HighUsage, want %d", n, usageMaxWarn)
	}
}

// What gives way when the line does not fit: the note, the plain context,
// the second warning; never a number, and never the worst one.
func TestFitUsage(t *testing.T) {
	width := func(s string) float32 { return float32(10 * len(s)) }
	ctx, mem := usagePart{text: "76% context"}, usagePart{text: "memory 96%", pct: 96}
	lim := usagePart{"5h limit 86%", ", resets in 1h 12m", 86}
	hot := usagePart{text: "91% context", pct: 91}
	tie := usagePart{text: "7d limit 96%", pct: 96}
	for _, c := range []struct {
		parts []usagePart
		room  float32
		want  string
	}{
		{[]usagePart{ctx, mem, lim}, 511, "76% context|memory 96%|5h limit 86%, resets in 1h 12m"},
		{[]usagePart{ctx, mem, lim}, 510, "76% context|memory 96%|5h limit 86%"},
		{[]usagePart{ctx, mem, lim}, 330, "memory 96%|5h limit 86%"},
		{[]usagePart{ctx, mem, lim}, 220, "memory 96%"},
		{[]usagePart{ctx, mem, lim}, 0, "memory 96%"},
		{[]usagePart{hot, lim}, 200, "91% context"},
		{[]usagePart{mem, tie}, 200, "memory 96%"},
		{[]usagePart{ctx}, 0, "76% context"},
	} {
		var got []string
		for _, p := range fitUsage(c.parts, c.room, 0, width) {
			got = append(got, p.text+p.note)
		}
		if s := strings.Join(got, "|"); s != c.want {
			t.Errorf("room %v: %q, want %q", c.room, s, c.want)
		}
	}
}
