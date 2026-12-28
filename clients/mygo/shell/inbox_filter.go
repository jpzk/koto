package shell

// inbox_filter.go: the inbox by group. A row of chips, "All" and one per
// group that has items. The filter lives as long as the visit to the inbox;
// it hides cards, never that something waits: chips are marked, a line
// counts the decisions elsewhere, and the inbox button counts everything.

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

// inboxShown reports whether the filter lets it through.
func (a *App) inboxShown(it backend.InboxItem) bool {
	return a.inboxOnly == "" || it.Group == a.inboxOnly
}

// FilterInbox shows only group's items, "" all. UI thread.
func (a *App) FilterInbox(group string) {
	if a.inboxOnly == group {
		return
	}
	a.inboxOnly = group
	// Another list: from its top, with nothing to hold in place.
	a.inboxScroll.st.Y, a.inboxScroll.vel = 0, 0
	a.inboxOrder, a.inboxAnchor = nil, ""
}

// inboxFilterGone drops the filter when its group was destroyed: in the tree
// before, not in it now. (A group that was never in the tree can still have
// notes to filter by.)
func (a *App) inboxFilterGone(before map[string]bool) {
	if a.inboxOnly != "" && before[a.inboxOnly] && a.groupNode(a.inboxOnly) == nil {
		a.FilterInbox("")
	}
}

// inboxFilterBar is the chips, and while filtered the count of decisions in
// other groups. Nothing while only one group has items.
func (a *App) inboxFilterBar(c *ui.Context, padX float32) {
	groups := inboxGroups(a.inbox, a.inboxOnly)
	if len(groups) < 2 && a.inboxOnly == "" {
		return
	}
	t := c.Theme()
	m := a.metrics()
	h := max(m.ctl, a.touchMin())
	ui.Column(c.Key("inbox/filter")).MaxWidth(colW).FillWidth().AlignSelf(ui.Center).PaddingTop(sp2).Shrink(0).MinWidth(0).AlignItems(ui.Stretch).Children(func() {
		sc := ui.ScrollHorizontal(c.Key("inbox/chips")).PaddingX(padX).Gap(sp2).AlignItems(ui.Center).Shrink(0).MinWidth(0).TrackScroll(&a.inboxChipX)
		sc.Children(func() {
			chip := func(name, text string, g inboxGroup) {
				tip := fmt.Sprintf("%s: %d to decide, %d in all", text, g.decide, g.items)
				b := ui.ButtonBase(c.Key("chip/" + name)).Label("Inbox of " + text).Tooltip(tip).MinHeight(h).MinWidth(a.touchMin()).PaddingX(rowPad).
					Radius(radS).Shrink(0).Gap(sp2).AlignItems(ui.Center).Justify(ui.Center).Children(func() {
					if g.decide > 0 && name != "" {
						ui.Box(c).Width(8).Height(8).Radius(4).Shrink(0).Background(t.Warning)
					}
					ui.Text(c, text).FontSize(m.sub).SingleLine().MaxWidth(chipMax)
					ui.Text(c, fmt.Sprint(g.items)).FontSize(m.sub).TextColor(t.TextMuted).NoWrap().Shrink(0)
				})
				a.chipHit("group/"+name, b)
				switch {
				case a.inboxOnly == name:
					b.Background(t.Selection)
				case b.Hovered() && !a.mobile:
					b.Background(t.SurfaceHover)
				default:
					b.Background(t.Surface)
				}
				a.chipDrag(c, b)
				if b.Clicked() && !a.chipDragged(c) {
					a.FilterInbox(name)
				}
			}
			dec, _ := a.inboxCounts()
			chip("", "All", inboxGroup{items: len(a.inbox), decide: dec})
			for _, g := range groups {
				chip(g.name, g.name, g)
			}
		})
		a.chipDrag(c, sc)
		a.chipHit("strip", sc)
		a.inboxElsewhere(c, padX, h)
	})
}

// chipMax cuts a long group name in its chip.
const chipMax = 160

// inboxElsewhere is the line that says what the filter hides: decisions of
// other groups. A tap on it shows them.
func (a *App) inboxElsewhere(c *ui.Context, padX, h float32) {
	n := 0
	for _, it := range a.inbox {
		if it.Kind != "note" && !a.inboxShown(it) {
			n++
		}
	}
	if n == 0 {
		return
	}
	t := c.Theme()
	m := a.metrics()
	txt := plural(n, "decision") + " in other groups"
	b := ui.ButtonBase(c.Key("inbox/elsewhere")).Label(txt).Tooltip("Show all groups").MinHeight(h).PaddingX(padX).Gap(sp2).
		AlignItems(ui.Center).Children(func() {
		ui.Box(c).Width(8).Height(8).Radius(4).Shrink(0).Background(t.Warning)
		ui.Text(c, txt).FontSize(m.sub).TextColor(t.TextMuted).NoWrap()
	})
	a.chipHit("elsewhere", b)
	if b.Clicked() {
		a.FilterInbox("")
	}
}

// inboxNothing is the list with no cards in it.
func (a *App) inboxNothing(c *ui.Context, hmin float32) {
	t := c.Theme()
	if a.inboxOnly == "" {
		ui.Text(c, "Nothing waits for you.").TextColor(t.TextMuted).Padding(sp4, rowPad)
		return
	}
	ui.Column(c).Padding(sp4, rowPad).Gap(sp3).AlignItems(ui.Start).Children(func() {
		ui.Text(c, "Nothing in "+a.inboxOnly).TextColor(t.TextMuted).MinWidth(0)
		if ui.Button(c.Key("inbox/all"), "Show all").Label("Show all").MinHeight(hmin).Clicked() {
			a.FilterInbox("")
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
