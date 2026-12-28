package shell

import (
	"strings"
	"testing"

	"github.com/egoist/mygo/ui"

	"koto/clients/mygo/backend"
)

// On the desktop a goal's row in the list opens the goal.
func TestDesktopGoalRowOpensGoal(t *testing.T) {
	h := layoutHarness(t, 1440, 900)
	h.click("goal btc-signal")
	h.measure()
	if want := (Ref{"researcher", "goal-btc-signal"}); h.app.selected != want {
		t.Errorf("selected %v, want %v", h.app.selected, want)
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
