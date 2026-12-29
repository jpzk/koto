package shell

// inbox_filter.go: the inbox by type, severity and group. The three combine,
// and each choice has the count a tap on it would show. The filter lives as
// long as the visit to the inbox; it hides cards, never that something waits:
// a line counts the hidden decisions, and the inbox button counts everything.

import (
	"cmp"
	"fmt"
	"slices"
	"time"

	"github.com/egoist/mygo/ui"

	"koto/clients/mygo/backend"
)

// inboxGroup is one group's share of the inbox.
type inboxGroup struct {
	name          string
	items, decide int
}

// inboxGroups counts the inbox by group: the groups with an open decision
// first, then by name. The filtered group is there even with nothing left.
// Items of no group show under All only.
func inboxGroups(items []backend.InboxItem, only string) []inboxGroup {
	by := map[string]*inboxGroup{}
	if only != "" {
		by[only] = &inboxGroup{name: only}
	}
	for _, it := range items {
		if it.Group == "" {
			continue
		}
		g := by[it.Group]
		if g == nil {
			g = &inboxGroup{name: it.Group}
			by[it.Group] = g
		}
		g.items++
		if it.Kind != "note" {
			g.decide++
		}
	}
	out := make([]inboxGroup, 0, len(by))
	for _, g := range by {
		out = append(out, *g)
	}
	slices.SortFunc(out, func(a, b inboxGroup) int {
		if (a.decide > 0) != (b.decide > 0) {
			if a.decide > 0 {
				return -1
			}
			return 1
		}
		return cmp.Compare(a.name, b.name)
	})
	return out
}

// inboxFilter is what the inbox shows; "" is all.
type inboxFilter struct {
	kind  string // kindDecide or kindNote
	sev   string // "high" or "normal": only notices have one
	group string
}

const (
	kindDecide = "decide"
	kindNote   = "note"
)

// severity is a notice's, "" for a decision. Whatever is not high is normal,
// as its card shows it.
func severity(it backend.InboxItem) string {
	switch {
	case it.Kind != "note":
		return ""
	case it.Severity == "high":
		return "high"
	}
	return "normal"
}

func (f inboxFilter) shows(it backend.InboxItem) bool {
	return (f.kind == "" || (f.kind == kindNote) == (it.Kind == "note")) &&
		(f.sev == "" || f.sev == severity(it)) &&
		(f.group == "" || f.group == it.Group)
}

// norm drops a severity where nothing can have one.
func (f inboxFilter) norm() inboxFilter {
	if f.kind == kindDecide {
		f.sev = ""
	}
	return f
}

// what names what f lets through: "high notices in home".
func (f inboxFilter) what(n int) string {
	s := "notice"
	switch {
	case f.kind == kindDecide:
		s = "decision"
	case f.sev != "":
		s = f.sev + " notice"
	case f.kind == "":
		s = "item"
	}
	if n != 1 {
		s += "s"
	}
	if f.group != "" {
		s += " in " + f.group
	}
	return s
}

func (a *App) inboxFilter() inboxFilter {
	return inboxFilter{a.inboxKind, a.inboxSev, a.inboxOnly}
}

// inboxShown reports whether it is on the list: the filter lets it through,
// and it was not just dismissed.
func (a *App) inboxShown(it backend.InboxItem) bool {
	return a.inboxFilter().shows(it) && !a.inboxAway(it)
}

// inboxCount is how many items f shows.
func (a *App) inboxCount(f inboxFilter) (n int) {
	for _, it := range a.inbox {
		if f.shows(it) && !a.inboxAway(it) {
			n++
		}
	}
	return
}

// setInboxFilter shows what f lets through. UI thread.
func (a *App) setInboxFilter(f inboxFilter) {
	f = f.norm()
	if f == a.inboxFilter() {
		return
	}
	a.inboxKind, a.inboxSev, a.inboxOnly = f.kind, f.sev, f.group
	// Another list: from its top, with nothing to hold in place.
	a.inboxScroll.st.Y, a.inboxScroll.vel = 0, 0
	a.inboxOrder, a.inboxAnchor = nil, ""
}

// FilterInbox shows only group's items, "" those of all groups; type and
// severity stay. UI thread.
func (a *App) FilterInbox(group string) {
	f := a.inboxFilter()
	f.group = group
	a.setInboxFilter(f)
}

// inboxFilterGone drops the group filter when its group was destroyed: in
// the tree before, not in it now. (A group that was never in the tree can
// still have notes to filter by.)
func (a *App) inboxFilterGone(before map[string]bool) {
	if a.inboxOnly != "" && before[a.inboxOnly] && a.groupNode(a.inboxOnly) == nil {
		a.FilterInbox("")
	}
}

// inboxFilterBar is the controls, and while filtered the count of hidden
// decisions. Nothing while there is nothing to choose: one group, one type,
// one severity. On the phone only the type stays visible, severity and group
// are behind a button that says how many of the two are on: three rows would
// push the list off a small screen.
func (a *App) inboxFilterBar(c *ui.Context, padX float32) {
	on := a.inboxFilter()
	groups := inboxGroups(a.inbox, on.group)
	same := func(f func(backend.InboxItem) string) bool {
		return !slices.ContainsFunc(a.inbox, func(it backend.InboxItem) bool { return f(it) != f(a.inbox[0]) })
	}
	if on == (inboxFilter{}) && len(groups) < 2 && same(severity) {
		return // same severity is same type too: decisions have none
	}
	m := a.metrics()
	h := max(m.ctl, a.touchMin())
	ui.Column(c.Key("inbox/filter")).MaxWidth(colW).FillWidth().AlignSelf(ui.Center).PaddingTop(sp2).Gap(sp1).Shrink(0).MinWidth(0).AlignItems(ui.Stretch).Children(func() {
		ui.Row(c.Key("inbox/types")).PaddingX(padX).Gap(sp1).AlignItems(ui.Center).Shrink(0).MinWidth(0).Children(func() {
			for _, k := range [][2]string{{"", "All"}, {kindDecide, "Decisions"}, {kindNote, "Notices"}} {
				f := on
				f.kind = k[0]
				a.filterChip(c, "type/"+k[0], k[1], "Inbox type "+k[1], "", f, h, false, false)
			}
			ui.Spacer(c)
			if !a.mobile {
				a.inboxSeverities(c, on, h)
				return
			}
			n := 0
			for _, s := range []string{on.sev, on.group} {
				if s != "" {
					n++
				}
			}
			label := "Filter by severity and group"
			if n > 0 {
				label += fmt.Sprintf(", %d on", n)
			}
			b := ui.ButtonBase(c.Key("inbox/more")).Label(label).Tooltip(label).Expanded(a.inboxMore).MinWidth(h).MinHeight(h).PaddingX(sp2).Gap(sp1).Radius(radS).Shrink(0).
				AlignItems(ui.Center).Justify(ui.Center).Children(func() {
				ui.Icon(c, icFilter).Width(iconM).Height(iconM).TextColor(c.Theme().TextMuted)
				if n > 0 {
					ui.Text(c, fmt.Sprint(n)).FontSize(m.sub).FontWeight(wtMedium).NoWrap()
				}
			})
			if a.inboxMore || n > 0 {
				b.Background(c.Theme().Selection)
			}
			a.chipHit("more", b)
			if b.Clicked() {
				a.inboxMore = !a.inboxMore
			}
		})
		if a.mobile && a.inboxMore {
			ui.Row(c.Key("inbox/sevs")).PaddingX(padX).Gap(sp1).AlignItems(ui.Center).Shrink(0).MinWidth(0).Children(func() {
				a.inboxSeverities(c, on, h)
			})
		}
		if (!a.mobile || a.inboxMore) && (len(groups) > 1 || on.group != "") {
			a.inboxGroupChips(c, on, groups, padX, h)
		}
		a.inboxElsewhere(c, padX, h)
	})
}

// filterChip is one choice: a tap on it shows f, and its count is how many
// items that is. tip is "" for just that count. off is a choice that cannot be
// made now: set before the click is read, so a tap on it does nothing.
func (a *App) filterChip(c *ui.Context, name, text, label, tip string, f inboxFilter, h float32, mark, off bool) ui.Element {
	t := c.Theme()
	m := a.metrics()
	f = f.norm()
	sel, n := f == a.inboxFilter(), a.inboxCount(f)
	pad := float32(rowPad)
	if a.mobile {
		pad = sp2
	}
	b := ui.ButtonBase(c.Key("chip/" + name)).Label(label).Tooltip(cmp.Or(tip, fmt.Sprintf("%d %s", n, f.what(n)))).Selected(sel).Disabled(off).MinHeight(h).MinWidth(a.touchMin()).PaddingX(pad).
		Radius(radS).Gap(sp2).AlignItems(ui.Center).Justify(ui.Center).Children(func() {
		if mark {
			ui.Box(c).Width(8).Height(8).Radius(4).Shrink(0).Background(t.Warning)
		}
		l := ui.Text(c, text).FontSize(m.sub).SingleLine().MaxWidth(chipMax).Shrink(1).MinWidth(0)
		if sel {
			l.TextColor(t.Text) // a selected button has dark text, for a lighter fill than this
		}
		num := ui.Text(c, fmt.Sprint(n)).FontSize(m.sub).TextColor(t.TextMuted).NoWrap().Shrink(0)
		if sel {
			num.TextColor(t.Text) // muted is too faint on this fill
		}
	})
	a.chipHit(name, b)
	switch {
	case sel:
		b.Background(t.Selection)
	case b.Hovered() && !a.mobile:
		b.Background(t.SurfaceHover)
	default:
		b.Background(t.Surface)
	}
	if b.Clicked() && !a.chipDragged(c) {
		a.setInboxFilter(f)
	}
	return b
}

// inboxSeverities is the choice of severity. Off for decisions, which have
// none.
func (a *App) inboxSeverities(c *ui.Context, on inboxFilter, h float32) {
	ui.Text(c, "Severity").FontSize(txtS).TextColor(c.Theme().TextMuted).NoWrap().Shrink(0).PaddingEnd(sp1)
	for _, s := range [][2]string{{"", "All"}, {"high", "High"}, {"normal", "Normal"}} {
		f := on
		f.sev = s[0]
		if on.kind == kindDecide {
			// Drawn as a choice among notices, which is what it would be.
			f.kind = kindNote
		}
		a.filterChip(c, "sev/"+s[0], s[1], "Severity "+s[1], "", f, h, false, on.kind == kindDecide)
	}
}

// inboxGroupChips is a row of chips that scrolls sideways, "All" and one per
// group that has items, whether or not the other filters show any of them.
func (a *App) inboxGroupChips(c *ui.Context, on inboxFilter, groups []inboxGroup, padX, h float32) {
	sc := ui.ScrollHorizontal(c.Key("inbox/chips")).PaddingX(padX).Gap(sp2).AlignItems(ui.Center).Shrink(0).MinWidth(0).TrackScroll(&a.inboxChipX)
	sc.Children(func() {
		chip := func(name, text string, g inboxGroup) {
			f := on
			f.group = name
			tip := fmt.Sprintf("%s: %d to decide, %d in all, %d shown", text, g.decide, g.items, a.inboxCount(f))
			a.chipDrag(c, a.filterChip(c, "group/"+name, text, "Inbox of "+text, tip, f, h, g.decide > 0 && name != "", false).Shrink(0))
		}
		dec, _ := a.inboxCounts()
		chip("", "All groups", inboxGroup{items: len(a.inbox), decide: dec})
		for _, g := range groups {
			chip(g.name, g.name, g)
		}
	})
	a.chipDrag(c, sc)
	a.chipHit("strip", sc)
}

// chipMax cuts a long group name in its chip.
const chipMax = 160

// inboxElsewhere is the line that says what the filter hides: decisions,
// whichever part of it hides them. A tap on it shows everything.
func (a *App) inboxElsewhere(c *ui.Context, padX, h float32) {
	on := a.inboxFilter()
	n := a.inboxCount(inboxFilter{kind: kindDecide})
	if on.sev == "" && on.kind != kindNote {
		n -= a.inboxCount(inboxFilter{kindDecide, "", on.group})
	}
	if n == 0 {
		return
	}
	t := c.Theme()
	m := a.metrics()
	txt := plural(n, "decision") + " hidden by the filter"
	if on.kind != kindNote && on.sev == "" {
		txt = plural(n, "decision") + " in other groups"
	}
	b := ui.ButtonBase(c.Key("inbox/elsewhere")).Label(txt).Tooltip("Show everything").MinHeight(h).PaddingX(padX).Gap(sp2).
		AlignItems(ui.Center).Children(func() {
		ui.Box(c).Width(8).Height(8).Radius(4).Shrink(0).Background(t.Warning)
		ui.Text(c, txt).FontSize(m.sub).TextColor(t.TextMuted).NoWrap()
	})
	a.chipHit("elsewhere", b)
	if b.Clicked() {
		a.setInboxFilter(inboxFilter{})
	}
}

// inboxNothing is the list with no cards in it: which filters are on, and
// the way out of them.
func (a *App) inboxNothing(c *ui.Context, hmin float32) {
	t := c.Theme()
	on := a.inboxFilter()
	if on == (inboxFilter{}) {
		ui.Text(c, "Nothing waits for you.").TextColor(t.TextMuted).Padding(sp4, rowPad)
		return
	}
	txt := "No " + on.what(0)
	if on.kind == "" && on.sev == "" {
		txt = "Nothing in " + on.group
	}
	ui.Column(c).Padding(sp4, rowPad).Gap(sp3).AlignItems(ui.Start).Children(func() {
		ui.Text(c, txt).TextColor(t.TextMuted).MinWidth(0)
		b := ui.Button(c.Key("inbox/all"), "Show all").Label("Show all").MinHeight(hmin)
		a.chipHit("reset", b)
		if b.Clicked() {
			a.setInboxFilter(inboxFilter{})
		}
	})
}

// chipDrag turns a drag on the chips into sideways scrolling: the web
// backend hands a finger to the app as pointer events only (dragScroll).
func (a *App) chipDrag(c *ui.Context, e ui.Element) {
	if dx, _, ok := e.Dragged(); ok && dx != 0 {
		st := &a.inboxChipX
		st.X = max(0, min(min(st.X, st.MaxX)-dx, st.MaxX))
		a.inboxChipAt = c.Now()
	}
}

// chipDragged reports whether the chips were dragged just now: the release
// that ends a drag is not a tap.
func (a *App) chipDragged(c *ui.Context) bool {
	return !a.inboxChipAt.IsZero() && c.Now().Sub(a.inboxChipAt) < 600*time.Millisecond
}

// chipHit notes where one of the filter's controls is (Snapshot); View
// clears them.
func (a *App) chipHit(name string, e ui.Element) {
	if a.inboxChips == nil {
		a.inboxChips = map[string]ui.Rect{}
	}
	a.inboxChips[name] = e.Bounds()
}
