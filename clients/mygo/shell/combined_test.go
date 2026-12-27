package shell

import (
	"slices"
	"strings"
	"testing"

	"github.com/egoist/mygo/ui"

	"koto/clients/mygo/backend"
)

// On the phone a session's goals and jobs are 32 to 36 apart, and the whole
// block, row and children, is one target that opens the session: no target
// is under a finger high and none overlap. The chevron keeps its own.
func TestPhoneBlock(t *testing.T) {
	ref := Ref{"researcher", "btc-signal"}
	kids := []string{"btc-signal", "funding-rate-divergence-paper-review", "fees", "Kq2b9xLm"}
	h := layoutHarness(t, 390, 844)
	a := h.app
	block, row := a.rects["block/"+ref.String()], a.rects["row/"+ref.String()]
	var ys []float32
	for _, k := range kids {
		r, ok := a.rects["child/"+ref.String()+"/"+k]
		if !ok {
			t.Fatalf("no child %s", k)
		}
		if r[1] < block[1] || r[1]+r[3] > block[1]+block[3] {
			t.Errorf("child %s at %v is outside its block %v", k, r, block)
		}
		ys = append(ys, r[1])
	}
	for i := 1; i < len(ys); i++ {
		if d := ys[i] - ys[i-1]; d < 32 || d > 36 {
			t.Errorf("children %d and %d are %v apart, want 32 to 36", i-1, i, d)
		}
	}
	if ys[0] != row[1]+row[3] {
		t.Errorf("first child at %v, want under the row at %v", ys[0], row[1]+row[3])
	}
	// No two blocks overlap.
	var bs [][4]float32
	for name, r := range a.rects {
		if strings.HasPrefix(name, "block/") {
			bs = append(bs, r)
		}
	}
	slices.SortFunc(bs, func(x, y [4]float32) int { return int(x[1] - y[1]) })
	for i := 1; i < len(bs); i++ {
		if bs[i][1] < bs[i-1][1]+bs[i-1][3] {
			t.Errorf("block at %v overlaps the one at %v", bs[i], bs[i-1])
		}
	}
	// A tap on any child opens the session.
	for i, k := range kids {
		a.Select(Ref{"main", "notes"})
		a.Back()
		h.measure()
		r := a.rects["child/"+ref.String()+"/"+k]
		h.tt.ClickAt(r[0]+r[2]/2, r[1]+r[3]/2)
		h.measure()
		if a.selected != ref || a.Layout() != "mobile-chat" {
			t.Errorf("tap on child %d: selected %v, layout %s, want %v open", i, a.selected, a.Layout(), ref)
		}
	}
	// The goal's own session is one more tap away, on a finger high row.
	a.OpenSheet()
	h.measure()
	if r := a.rects["panel/child/btc-signal"]; r[3] < TouchTarget {
		t.Errorf("the goal's row in the sheet is %v high, want >= %v", r[3], TouchTarget)
	}
	h.click("goal btc-signal")
	h.measure()
	if want := (Ref{"researcher", "goal-btc-signal"}); a.selected != want {
		t.Errorf("the goal's row in the sheet opened %v, want %v", a.selected, want)
	}
}

// On the desktop a goal's row in the list opens the goal.
func TestDesktopGoalRowOpensGoal(t *testing.T) {
	h := layoutHarness(t, 1440, 900)
	h.click("goal btc-signal")
	h.measure()
	if want := (Ref{"researcher", "goal-btc-signal"}); h.app.selected != want {
		t.Errorf("selected %v, want %v", h.app.selected, want)
	}
}

// The mode ends at one x on every row, the status's above it, with a
// chevron on the row or without; the chevron sits before it.
func TestModeOneRightEdge(t *testing.T) {
	for _, sz := range layoutSizes {
		h := layoutHarness(t, sz.w, sz.h)
		a := h.app
		width := a.sidebarW
		if a.mobile {
			width = float32(sz.w)
		}
		with, without := 0, 0
		for _, cd := range a.cards() {
			ref := cd.s.ref.String()
			r, ok := a.rects["mode/"+ref]
			if want := cd.s.s.Mode == "plan" || cd.s.s.Mode == "confirm"; ok != want {
				t.Errorf("%d: %s mode %q shown %v", sz.w, ref, cd.s.s.Mode, ok)
			}
			kind, _ := a.rowStatus(cd)
			slot := a.rects["slot/"+ref+"/"+kind]
			if ok && (r[0]+r[2] != width-edge || r[0]+r[2] != slot[0]+slot[2]) {
				t.Errorf("%d: mode of %s ends at %v, its status at %v, want %v", sz.w, ref, r[0]+r[2], slot[0]+slot[2], width-edge)
			}
			ch, kids := a.rects["chev/"+ref]
			switch {
			case ok && kids:
				with++
				if d := r[0] - (ch[0] + ch[2]); d != sp2 {
					t.Errorf("%d: %s: %v between the chevron and the mode, want %v", sz.w, ref, d, sp2)
				}
			case ok:
				without++
			case kids && ch[0]+ch[2] != width-edge:
				t.Errorf("%d: %s: chevron ends at %v, want %v", sz.w, ref, ch[0]+ch[2], width-edge)
			}
		}
		if with == 0 || without == 0 {
			t.Errorf("%d: %d modes beside a chevron, %d without: need both", sz.w, with, without)
		}
	}
}

// A long title in the desktop header is capped and stays clear of the
// status, which is never cut, with the sidebar shown or hidden.
func TestHeaderTitleCapped(t *testing.T) {
	for _, w := range []int{900, 1000, 1440, 2200} {
		for _, hide := range []bool{false, true} {
			h := layoutHarness(t, w, 900)
			a := h.app
			a.hideSide = hide
			for _, name := range []string{"release-1.19.0-candidate-with-a-long-session-name", "triage"} {
				a.Select(Ref{"main", name})
				h.measure()
				ti, st := a.rects["top/title"], a.rects["top/status"]
				if ti[2] <= 0 || st[2] <= 0 {
					t.Fatalf("%d: %s: title %v, status %v not drawn", w, name, ti, st)
				}
				if bad := h.layoutProblems(); len(bad) > 0 {
					t.Errorf("%d, sidebar hidden %v, %s: %s", w, hide, name, strings.Join(bad, "\n"))
				}
				if w == 2200 && name != "triage" && ti[2] != titleMax {
					t.Errorf("%d: the long title is %v wide, want the cap %v", w, ti[2], titleMax)
				}
			}
		}
	}
}

// LayoutProblems catches a header without its gap and a cut status, a mode
// off the edge and a second line that runs into the chevron.
func TestLayoutProblemsCatchesCombined(t *testing.T) {
	good := func() Snapshot {
		return Snapshot{Width: 1440, Layout: "desktop", StatusNeed: 60, Rects: map[string][4]float32{
			"top/head": {320, 0, 900, 48}, "top/title": {320, 10, 560, 24}, "top/status": {896, 14, 60, 16},
			"sub/g/s": {20, 36, 150, 16}, "chev/g/s": {178, 36, 16, 16}, "mode/g/s": {252, 36, 28, 16},
		}}
	}
	if bad := LayoutProblems(good()); len(bad) > 0 {
		t.Fatalf("a good layout reports %q", bad)
	}
	for name, v := range map[string]struct {
		mark string
		r    [4]float32
	}{
		"title over the cap":  {"top/title", [4]float32{300, 10, 580, 24}},
		"title at the status": {"top/status", [4]float32{884, 14, 60, 16}},
		"status cut":          {"top/status", [4]float32{896, 14, 40, 16}},
		"status past the end": {"top/head", [4]float32{320, 0, 640, 48}},
		"mode off the edge":   {"mode/g/s", [4]float32{230, 36, 28, 16}},
		"sub in the chevron":  {"sub/g/s", [4]float32{20, 36, 156, 16}},
	} {
		s := good()
		s.Rects[v.mark] = v.r
		if len(LayoutProblems(s)) == 0 {
			t.Errorf("%s: not reported", name)
		}
	}
}

// What waits for a decision is told from a note by a heading and a lighter
// surface; an empty section has no heading.
func TestInboxDecisionsApart(t *testing.T) {
	for _, k := range []string{"approval", "ask", "plan"} {
		if inboxFill(k) == inboxFill("note") {
			t.Errorf("a card of kind %s has a note's surface", k)
		}
	}
	for _, sz := range [][2]int{{1440, 900}, {390, 844}} {
		h, _ := inboxHarness(t, sz[0], sz[1], false)
		a := h.app
		a.MeasureLayout()
		a.OpenInbox()
		appr := backend.InboxItem{Kind: "approval", ID: "p", Group: "g", Session: "s", Title: "bash", Body: "ls"}
		note := backend.InboxItem{Kind: "note", ID: "n", Group: "g", Title: "hi"}
		h.push([]backend.InboxItem{note, appr})
		dec, notes := a.rects["inbox/To decide"], a.rects["inbox/Notes"]
		allow, dismiss := a.inboxHits[inboxKey(appr)]["allow"], a.inboxHits[inboxKey(note)]["dismiss"]
		if !(dec[1] < allow.Y && allow.Y < notes[1] && notes[1] < dismiss.Y) {
			t.Errorf("%v: heads at %v and %v, Allow at %v, Dismiss at %v: want each head over its cards", sz, dec[1], notes[1], allow.Y, dismiss.Y)
		}
		h.push([]backend.InboxItem{note})
		h.wantNot("To decide")
		h.want("Notes")
		h.push([]backend.InboxItem{appr})
		h.want("To decide")
		h.wantNot("Notes")
	}
}

// layoutProblems is LayoutProblems over the last frame. Here a text can be
// drawn narrower than MeasureText says (without fonts, as in the build
// image, it is), so the status is held against the width it is drawn with
// where nothing limits it. The browser checks the measured one (e2e FLOW
// layout).
func (h *harness) layoutProblems() []string {
	s := h.app.Snapshot()
	s.StatusNeed = 0
	if s.Layout == "desktop" {
		_, txt := h.app.statusText(h.app.selected, h.app.State(h.app.selected))
		s.StatusNeed = drawnWidth(txt)
	}
	return LayoutProblems(s)
}

// drawnWidth is the width of txt at txtS drawn alone, in this machine's font.
func drawnWidth(txt string) (w float32) {
	tt := ui.NewTester(func(c *ui.Context) {
		ui.Row(c).Children(func() {
			w = ui.Text(c, txt).FontSize(txtS).NoWrap().Shrink(0).Bounds().W
		})
	}, 2000, 100)
	for range 3 {
		tt.Frame()
	}
	return w
}
