package shell

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
	"testing"

	"koto/clients/mygo/backend"
)

// mixed is homeAndWork with severities: hn1 and wn1 are high.
func mixed() []backend.InboxItem {
	items := homeAndWork()
	for i := range items {
		switch items[i].ID {
		case "hn1", "wn1":
			items[i].Severity = "high"
		case "hn2":
			items[i].Severity = "normal" // the others have none: normal too
		}
	}
	return items
}

// count is the number a filter's chip draws, as its tooltip has it.
func (h *harness) count(label string) string {
	h.t.Helper()
	a, ok := h.tt.Access(label)
	if !ok {
		h.t.Fatalf("no chip %q", label)
	}
	return regexp.MustCompile(`\d+ (?:shown|items?|decisions?|(?:high |normal )?notices?)\b`).FindString(fmt.Sprintf("%+v", a))
}

func TestInboxFiltersCombine(t *testing.T) {
	all := []string{"h1", "w1", "w2", "hn1", "wn1", "hn2", "wn2", "hn3"}
	for _, sz := range inboxSizes {
		h, g := gateHarness(t, sz[0], sz[1])
		h.push(mixed())
		if _, ok := h.app.inboxChips["sev/high"]; ok == h.app.mobile {
			t.Errorf("%v: severity shown %v before the filter button", sz, ok)
		}
		h.unfold()
		for _, v := range []struct {
			tap    []string // chips, one after the other from All
			cards  []string
			hidden string // the line about hidden decisions
			clear  string
			counts string // Decisions, Notices, High, Normal, home, work
		}{
			{nil, all, "", "Dismiss notes", "3 5 2 3 4 4"},
			{[]string{"type/decide"}, all[:3], "", "", "3 5 2 3 1 2"},
			{[]string{"type/note"}, all[3:], "3 decisions hidden by the filter", "Clear 5 notices", "3 5 2 3 3 2"},
			{[]string{"sev/high"}, []string{"hn1", "wn1"}, "3 decisions hidden by the filter", "Clear 2 high", "3 2 2 3 1 1"},
			{[]string{"sev/normal"}, []string{"hn2", "wn2", "hn3"}, "3 decisions hidden by the filter", "Clear 3 normal", "3 3 2 3 2 1"},
			{[]string{"group/home", "sev/high"}, []string{"hn1"}, "3 decisions hidden by the filter", "Clear 1 high in home", "1 1 1 2 1 1"},
			{[]string{"group/work", "type/decide"}, []string{"w1", "w2"}, "1 decision in other groups", "", "2 2 1 1 1 2"},
			{[]string{"type/note", "sev/normal", "group/home"}, []string{"hn2", "hn3"}, "3 decisions hidden by the filter", "Clear 2 normal in home", "1 2 1 2 2 1"},
			// Decisions have no severity: choosing them drops it.
			{[]string{"sev/high", "type/decide"}, all[:3], "", "", "3 5 2 3 1 2"},
		} {
			h.app.setInboxFilter(inboxFilter{})
			h.frames(3)
			for _, name := range v.tap {
				h.chip(name)
			}
			what := fmt.Sprintf("%v %v", sz, v.tap)
			h.wantDrawn(what, v.cards...)
			var counts []string
			for _, l := range []string{"Inbox type Decisions", "Inbox type Notices", "Severity High", "Severity Normal", "Inbox of home", "Inbox of work"} {
				n, _, _ := strings.Cut(h.count(l), " ")
				counts = append(counts, n)
			}
			if got := strings.Join(counts, " "); got != v.counts {
				t.Errorf("%s: counts %s, want %s", what, got, v.counts)
			}
			line := ""
			for _, s := range h.tt.Texts() {
				if strings.Contains(s, "hidden by") || strings.Contains(s, "in other groups") {
					line = s
				}
			}
			if line != v.hidden {
				t.Errorf("%s: says %q, want %q", what, line, v.hidden)
			}
			if _, ok := h.app.inboxChips["clear"]; ok != (v.clear != "") {
				t.Errorf("%s: Clear shown %v", what, ok)
			} else if ok {
				h.want(v.clear)
			}
			if d, n := h.app.inboxCounts(); d != 3 || n != 5 {
				t.Errorf("%s: the badge counts %d and %d", what, d, n)
			}
			// Off while Decisions is chosen.
			if h.app.inboxKind == kindDecide {
				h.chip("sev/high")
				h.wantDrawn(what+", severity is off", v.cards...)
			}
			if v.hidden != "" {
				h.chip("elsewhere")
				h.wantDrawn(what+", the hidden line tapped", all...)
			}
		}

		// Clear takes the notes all filters show, and nothing else.
		h.chip("type/note")
		h.chip("sev/normal")
		h.chip("group/home")
		h.chip("clear")
		if a := nextAct(t, g.acts); a.Kind != "note" || a.ID != "" || !slices.Equal(a.IDs, []string{"hn2", "hn3"}) {
			t.Errorf("%v: Clear sent %+v", sz, a)
		}
		wantNoAct(t, "after Clear", g.acts)
		g.reply <- nil

		// Nothing left: it says which filters are on, and resets them.
		h.push(slices.DeleteFunc(mixed(), func(it backend.InboxItem) bool { return it.ID == "hn2" || it.ID == "hn3" }))
		h.wantDrawn("cleared")
		h.want("No normal notices in home")
		h.want("3 decisions hidden by the filter")
		h.chip("reset")
		h.wantDrawn("reset", "h1", "w1", "w2", "hn1", "wn1", "wn2")
	}
}

// All three filters last over a session opened out of the inbox and back,
// and no longer than the visit.
func TestInboxFiltersKeptOverSession(t *testing.T) {
	for _, sz := range inboxSizes {
		h, _ := gateHarness(t, sz[0], sz[1])
		n := groupNote("r", "researcher")
		n.Session, n.Severity = "btc-signal", "high"
		h.push(append(mixed(), n))
		h.chip("type/note")
		h.chip("sev/high")
		h.chip("group/researcher")
		h.tap(n, "session")
		h.frames(2)
		if h.app.inboxOpen {
			t.Fatal("the session link did not leave the inbox")
		}
		h.app.Back()
		h.frames(3)
		if got, want := h.app.inboxFilter(), (inboxFilter{kindNote, "high", "researcher"}); got != want || !h.app.inboxOpen {
			t.Errorf("%v: back from the session: open %v, filter %+v", sz, h.app.inboxOpen, got)
		}
		h.wantDrawn("back", "r")
		h.app.CloseInbox()
		h.app.OpenInbox()
		h.frames(3)
		if got := h.app.inboxFilter(); got != (inboxFilter{}) {
			t.Errorf("%v: opened again with %+v", sz, got)
		}
	}
}

// On the phone one row of filters shows, and its button has how many of the
// ones behind it are on.
func TestInboxFilterButton(t *testing.T) {
	for _, w := range []int{320, 390} {
		h, _ := gateHarness(t, w, 844)
		h.push(mixed())
		h.want("Filter by severity and group")
		h.unfold()
		h.wantInside(0, float32(w))
		h.chip("type/note") // visible itself, so not counted
		h.chip("sev/high")
		h.want("Filter by severity and group, 1 on")
		h.chip("group/home")
		h.want("Filter by severity and group, 2 on")
		h.wantInside(0, float32(w))
		h.chip("more")
		for _, n := range []string{"sev/high", "group/home"} {
			if _, ok := h.app.inboxChips[n]; ok {
				t.Errorf("%d: %s shows with the filters folded", w, n)
			}
		}
		h.want("Filter by severity and group, 2 on")
		h.wantDrawn("folded", "hn1")
	}
}

func TestInboxFilterWords(t *testing.T) {
	for _, v := range []struct {
		f    inboxFilter
		n    int
		want string
	}{
		{inboxFilter{}, 1, "item"},
		{inboxFilter{kind: kindDecide}, 1, "decision"},
		{inboxFilter{kind: kindNote}, 1, "notice"},
		{inboxFilter{kind: kindNote}, 0, "notices"},
		{inboxFilter{sev: "high", group: "home"}, 1, "high notice in home"},
		{inboxFilter{sev: "high", group: "home"}, 2, "high notices in home"},
	} {
		if got := v.f.what(v.n); got != v.want {
			t.Errorf("%+v, %d: %q, want %q", v.f, v.n, got, v.want)
		}
	}
	// The chosen chip: its text and its count are both in the text colour.
	if r := contrast(theme.Text, over(theme.Selection, colBg)); r < 4.5 {
		t.Errorf("text on a chosen filter: %.2f:1", r)
	}
}
