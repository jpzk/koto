package shell

import (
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
// says "idle" with its age even while another group works; a session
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
		if !strings.HasPrefix(txt, "idle") && txt != "VM stopped" {
			t.Errorf("status %q, want idle…", txt)
		}
		h.want(txt)
	}
	tri := Ref{"main", "triage"}
	if txt, _ := h.app.SessionStatus(tri); txt != "decision 1" {
		t.Errorf("triage status %q, want decision 1", txt)
	}
}

// Goal and job counts read as words, in the row's tooltip and not on the
// row (docs/DESIGN.md), never the old "2·" glyph.
func TestCountTags(t *testing.T) {
	h := newHarness(t, 0)
	h.tt.SetSize(1440, 900)
	h.tt.Frame()
	for _, txt := range h.tt.Texts() {
		if strings.HasSuffix(txt, "·") {
			t.Errorf("ambiguous count %q", txt)
		}
	}
	ref := Ref{"researcher", "btc-signal"}
	n := h.app.node(ref)
	if len(n.s.Goals) == 0 || len(n.s.Jobs) == 0 {
		t.Fatal("the mock's session has no goals or jobs")
	}
	lbl := plural(len(n.s.Goals), "goal") + ", " + plural(len(n.s.Jobs), "job")
	for _, cd := range h.app.cards() {
		if cd.s.ref == ref && !strings.Contains(h.app.rowTip(cd), lbl) {
			t.Errorf("tooltip %q lacks %q", h.app.rowTip(cd), lbl)
		}
	}
	if h.tt.HasText(lbl) {
		t.Errorf("the count %q is still on the row", lbl)
	}
}
