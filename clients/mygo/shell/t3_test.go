package shell

import (
	"fmt"
	"testing"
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
	h.wantNot("Lineage")
	h.click("Context panel")
	h.tt.Frame()
	for _, s := range []string{"Lineage", "· 2 running", "job Kq2b9xLm", "claude-opus-5", "plan"} {
		h.want(s)
	}
	if !h.app.panelOpen {
		t.Fatal("panel not open")
	}
	h.click("Context panel")
	h.tt.Frame()
	h.wantNot("Lineage")
}

// The sidebar groups the cards in "Working N" and "Settled N"; a bucket's
// head folds its cards away and back.
func TestBucketsFold(t *testing.T) {
	h := newHarness(t, 0)
	h.settleGoals()
	work, done := 0, 0
	for _, cd := range h.app.cards() {
		if cd.working || cd.kids {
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

// Approvals show as T3's amber chip on the card, not a bare "!N".
func TestApprovalChip(t *testing.T) {
	h := newHarness(t, 0)
	h.want("Approval 1")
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
