package shell

import (
	"slices"
	"strings"
	"testing"

	"koto/clients/mygo/backend"
)

// A fresh browser lists the groups only, on the phone one group's sessions, each
// with the most urgent status of what it hides; the row the operator opens
// is still open after a reload, and a search finds what is folded.
func TestFreshShowsGroupsOnly(t *testing.T) {
	for _, sz := range layoutSizes {
		h := layoutHarness(t, sz.w, sz.h)
		a, store := h.app, MemStore{}
		a.SetStore(store)
		h.measure()
		if a.mobile {
			freshPhone(t, h, store, sz.w, sz.h)
			continue
		}
		groups := []string{}
		for _, g := range a.tree() {
			groups = append(groups, g.key)
		}
		if got := h.rowKeys(); len(got) != 5 || !slices.Equal(got, groups) {
			t.Fatalf("%d: a fresh browser shows %q, want the groups %q", sz.w, got, groups)
		}
		for name := range a.rects {
			if kind, _, _ := strings.Cut(name, "/"); slices.Contains([]string{"row", "line", "job", "tally"}, kind) {
				t.Errorf("%d: %s is drawn", sz.w, name)
			}
		}
		for g, want := range map[string]string{"main": "decision", "researcher": "decision", "builder": "vm"} {
			if _, ok := a.rects["slot/g/"+g+"/"+want]; !ok {
				t.Errorf("%d: the folded group %s does not show %s", sz.w, g, want)
			}
		}

		h.reveal("fold/g/researcher")
		h.click("Fold researcher")
		h.measure()
		reload := layoutHarness(t, sz.w, sz.h)
		reload.app.SetStore(store)
		reload.measure()
		for _, x := range []*harness{h, reload} {
			if !x.hasRow("s/researcher/btc-signal") || x.hasRow("o/researcher/btc-signal") || x.hasRow("s/main/triage") {
				t.Errorf("%d: with researcher open the rows are %q", sz.w, x.rowKeys())
			}
		}

		a.search = "triage"
		h.measure()
		if _, ok := a.rects["row/main/triage"]; !ok {
			t.Errorf("%d: the search does not find a session in a folded group", sz.w)
		}
	}
}

func freshPhone(t *testing.T, h *harness, store Store, w, hh int) {
	t.Helper()
	h.parts(func() {
		for _, r := range h.app.Snapshot().Tree {
			if !strings.HasPrefix(r.Key, "s/") || r.Depth != 0 {
				t.Errorf("%d: a fresh phone shows %+v", w, r)
			}
		}
	})
	h.app.showGroup("researcher")
	h.measure()
	if _, ok := h.app.rects["slot/researcher/btc-signal/decision"]; !ok {
		t.Errorf("%d: the folded session does not show the plan that waits in it", w)
	}
	h.click("Fold researcher/btc-signal")
	h.measure()
	reload := layoutHarness(t, w, hh)
	reload.app.SetStore(store)
	reload.measure()
	for _, x := range []*harness{h, reload} {
		if !x.hasRow("o/researcher/btc-signal") || x.hasRow("o/researcher/slippage-model") {
			t.Errorf("%d: with btc-signal open the rows are %q", w, x.rowKeys())
		}
	}
	h.app.search = "triage"
	h.measure()
	if _, ok := h.app.rects["row/main/triage"]; !ok {
		t.Errorf("%d: the search does not find a session of another group", w)
	}
}

// Running and finished jobs show nowhere: no row, count, text or status in the
// tree, the search, the right panel or the phone's sheet. With the one switch
// on, the same screens show them.
func TestNoJobAnywhere(t *testing.T) {
	groups := []backend.Group{{Name: "g", Running: true, Sessions: []backend.Session{
		{Name: "", Jobs: jobsOf("Run1", "Done1:done", "Lost1:orphaned")},
		{Name: "s", Goals: []backend.Goal{{Name: "x", Status: "paused"}}, Jobs: jobsOf("Run2")},
		{Name: "goal-x", Jobs: jobsOf("Run3", "Done3:done")},
		{Name: "goal-old", Gone: true, Jobs: jobsOf("Run4")},
	}}}
	screens := func(w, hh int) (traces []string) {
		h := layoutHarness(t, w, hh)
		a := h.app
		look := func(where string) {
			for _, ch := range a.chats {
				ch.items = nil // the words of a chat are not the UI's
			}
			h.measure()
			for _, s := range h.tt.Texts() {
				if l := strings.ToLower(s); strings.Contains(l, "job") || strings.Contains(l, "orphaned") || strings.Contains(l, "1 done") || l == "running" || l == "1 running" {
					traces = append(traces, where+" text "+s)
				}
			}
			for name := range a.rects {
				if strings.HasPrefix(name, "job/") || strings.HasPrefix(name, "tally/") || strings.HasPrefix(name, "panel/child/Run") || strings.HasPrefix(name, "chev/g/default") {
					traces = append(traces, where+" "+name)
				}
			}
		}
		a.setGroups(groups)
		a.activity = map[string]actInfo{}
		a.opened = nil
		look("folded")
		a.OpenAll()
		look("open")
		var walk func(n *treeNode)
		walk = func(n *treeNode) {
			if st := a.status(n); st.kind == "running" || a.active(n) {
				traces = append(traces, "status of "+n.key)
			}
			if n.kind == kindGoal && strings.Contains(a.lineTip(n), "job") {
				traces = append(traces, "tooltip of "+n.key)
			}
			for _, k := range n.kids {
				walk(k)
			}
		}
		for _, g := range a.tree() {
			walk(g)
		}
		for _, cd := range a.cards() {
			if strings.Contains(a.rowTip(cd), "job") {
				traces = append(traces, "tooltip of "+cd.s.ref.String())
			}
		}
		a.search = "g"
		look("search")
		a.search = ""
		for _, s := range []string{"", "s", "goal-x"} {
			a.Select(Ref{"g", s})
			a.panelOpen, a.mobileChat, a.mSheet = true, true, true
			look("panel of " + s)
		}
		return traces
	}
	for _, sz := range []struct{ w, h int }{{390, 844}, {1440, 900}} {
		if got := screens(sz.w, sz.h); len(got) > 0 {
			t.Errorf("%d: jobs show:\n%s", sz.w, strings.Join(got, "\n"))
		}
	}
	withJobs(t)
	for _, sz := range []struct{ w, h int }{{390, 844}, {1440, 900}} {
		got := strings.Join(screens(sz.w, sz.h), "\n")
		for _, want := range []string{"job/", "tally/", "panel/child/Run", "status of ", "tooltip of g/", "tooltip of o/", "text job Run1"} {
			if !strings.Contains(got, want) {
				t.Errorf("%d: with showJobs on there is no %q, so this test would miss it:\n%s", sz.w, want, got)
			}
		}
	}
}
