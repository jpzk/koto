package shell

import (
	"fmt"
	"strings"
	"testing"
)

const longTitle = "backtest the funding-rate signal on 2024-2026 data"

// A long title ends in an ellipsis inside its column: the sidebar card
// stays within the sidebar, the phone thread title keeps a gap to the
// action pill.
func TestLongTitleEllipsis(t *testing.T) {
	h := newHarness(t, 0)
	h.tt.SetSize(1440, 900)
	h.tt.Frame()
	ref := Ref{"researcher", "btc-signal"}
	h.selectSession("btc-signal", ref)
	if got := h.app.sessionTitle(ref); got != longTitle {
		t.Fatalf("title %q", got)
	}
	for i := 0; i < 3; i++ {
		h.tt.Frame()
	}
	// The card title and the breadcrumb both show it; every copy inside
	// the sidebar must end before its edge.
	r, ok := h.tt.Find(longTitle)
	if !ok {
		t.Fatalf("no %q; texts %q", longTitle, h.tt.Texts())
	}
	if r.W == 0 {
		// No text system here (no pango in the build image): text has no
		// width to overflow with, so only the browser shots can tell.
		t.Skip("text is not measured on this host; covered by e2e/t3shots")
	}
	if r.X < h.app.sidebarW && r.X+r.W > h.app.sidebarW-8 {
		t.Errorf("sidebar title %v runs past the sidebar (%v)", r, h.app.sidebarW)
	}

	h.phone()
	h.app.OpenChat()
	h.tt.Frame()
	h.tt.Frame()
	tr, ok := h.tt.Find(longTitle)
	if !ok {
		t.Fatalf("no thread title; texts %q", h.tt.Texts())
	}
	term, ok := h.tt.Find("Terminal")
	if !ok {
		t.Fatalf("no action pill")
	}
	if tr.X+tr.W > term.X-8 {
		t.Errorf("thread title %v reaches the action pill %v", tr, term)
	}
}

// The header's status is the selected session's state: a settled session
// says "settled" with its age even while another group works; a session
// with an open decision says so.
func TestHeaderSessionStatus(t *testing.T) {
	h := newHarness(t, 0)
	h.tt.SetSize(1440, 900)
	h.tt.Frame()
	sel := h.app.selected
	txt, working := h.app.SessionStatus(sel)
	if working != h.app.sessionWorking(sel) {
		t.Errorf("working %v, sessionWorking %v", working, h.app.sessionWorking(sel))
	}
	if !working {
		if !strings.HasPrefix(txt, "turn idle") && txt != "VM stopped" {
			t.Errorf("status %q, want turn idle…", txt)
		}
		h.want(txt)
	}
	tri := Ref{"main", "triage"}
	if txt, _ := h.app.SessionStatus(tri); txt != "decision 1" {
		t.Errorf("triage status %q, want decision 1", txt)
	}
}

// Every card has a right column: decision, running clock, goal running,
// age or new.
func TestRowRightColumn(t *testing.T) {
	h := newHarness(t, 0)
	h.phone()
	seen := map[string]bool{}
	for _, cd := range h.app.cards() {
		kind, txt := h.app.rowStatus(cd)
		if txt == "" {
			t.Errorf("%s: empty right column (%s)", cd.s.ref, kind)
		}
		if cd.kids && !cd.working && cd.s.s.Pending == 0 && kind != "goal" {
			t.Errorf("%s: kind %q, want goal", cd.s.ref, kind)
		}
		seen[kind] = true
		h.want(txt)
	}
	if !seen["decision"] {
		t.Errorf("no decision chip; kinds %v", seen)
	}
}

// Goal and job counts read as such (icon and number, labelled), never the
// old "2·" glyph.
func TestCountTags(t *testing.T) {
	h := newHarness(t, 0)
	h.tt.SetSize(1440, 900)
	h.tt.Frame()
	for _, txt := range h.tt.Texts() {
		if strings.HasSuffix(txt, "·") {
			t.Errorf("ambiguous count %q", txt)
		}
	}
	n := h.app.node(Ref{"researcher", "btc-signal"})
	if g := len(n.s.Goals); g > 0 {
		lbl := fmt.Sprintf("%d goal", g)
		if g != 1 {
			lbl += "s"
		}
		if _, ok := h.tt.Find(lbl); !ok {
			t.Errorf("no %q count; texts %q", lbl, h.tt.Texts())
		}
	}
}

// Bucket heads are T3's: the label at the left, count and chevron at the
// right; the goal fold row likewise.
func TestBucketHeadLeft(t *testing.T) {
	h := newHarness(t, 0)
	h.tt.SetSize(1440, 900)
	h.tt.Frame()
	head, ok := h.tt.Find("Working")
	if !ok {
		t.Fatalf("no Working head; texts %q", h.tt.Texts())
	}
	if head.X > 40 {
		t.Errorf("Working label at x=%v, want left-aligned", head.X)
	}
	g, ok := h.tt.Find("Goals")
	if !ok {
		t.Fatalf("no goal fold row")
	}
	if g.X > 60 {
		t.Errorf("Goals label at x=%v, want left-aligned", g.X)
	}
}
