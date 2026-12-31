package shell

// groupmenu.go: the phone's list shows one group (#303). The group's name is
// the title, and a tap on it opens the menu of all groups. The desktop has
// the tree of all groups and none of this.

import (
	"cmp"
	"slices"
	"strings"

	"github.com/egoist/mygo/ui"
)

// GroupKey is where the group last open on this device is kept in a Store.
const GroupKey = "koto.group"

const (
	maxGroupName = 64 // bytes of a stored name
	menuRowH     = 56
)

// groupMenu is the menu's state.
type groupMenu struct {
	shown  string // the group the phone shows, "" until one is known
	open   bool
	scroll dragScroll
	order  []string // as last drawn, kept while a finger is on the menu
	held   bool
}

// menuGroup is one row of the menu.
type menuGroup struct {
	name     string
	pin      int64
	stopped  bool
	last     float64
	sessions int
	st       nodeStatus
}

// loadGroup takes the stored group. Whether it is still there shows later.
func (a *App) loadGroup(s Store) {
	if v, ok := s.Get(GroupKey); ok && len(v) <= maxGroupName {
		a.menu.shown = v
	}
}

// showGroup has the phone's list show group. UI thread.
func (a *App) showGroup(name string) {
	if name == a.menu.shown || a.groupNode(name) == nil {
		return
	}
	a.menu.shown = name
	a.treeScroll = dragScroll{}
	a.pins.open, a.pins.err = "", ""
	if a.store != nil && len(name) <= maxGroupName {
		a.store.Set(GroupKey, name)
	}
}

// shownGroup is the group the phone's list shows: the last one open on this
// device or, if that is gone, the first in the menu, which then stays. "" if
// there is no group.
func (a *App) shownGroup() string {
	if a.groupNode(a.menu.shown) == nil && len(a.groups) > 0 {
		a.showGroup(a.menuGroups()[0].name)
	}
	if a.groupNode(a.menu.shown) == nil {
		return ""
	}
	return a.menu.shown
}

// listGroup is the shown group's tree as the phone lists it, the pinned
// sessions first. Nil without a group.
func (a *App) listGroup() *treeNode {
	name := a.shownGroup()
	for _, n := range a.tree() {
		if n.group != name {
			continue
		}
		slices.SortStableFunc(n.kids, func(x, y *treeNode) int { return byPin(nodePin(x), nodePin(y)) })
		return n
	}
	return nil
}

func nodePin(n *treeNode) int64 {
	if n.kind != kindSession || n.sess == nil {
		return 0
	}
	return n.sess.s.Pin
}

// groupLast is when something last happened in g: a message in one of its
// sessions, a session created here, or something for the inbox.
func (a *App) groupLast(g *groupNode) (last float64) {
	for _, s := range g.sessions {
		last = max(last, a.sessionLast(s), a.born[s.ref])
	}
	for _, it := range a.inbox {
		if it.Group == g.g.Name {
			last = max(last, it.TS)
		}
	}
	return last
}

// groupStatus is the most urgent status in group n, folded or not. A question
// or a plan in the inbox is a decision here too; those the sessions count are
// in the inbox as well, so the larger number is all of them.
func (a *App) groupStatus(n *treeNode) nodeStatus {
	own := a.ownStatus(n)
	ask := 0
	for _, it := range a.inbox {
		if it.Group == n.group && it.Kind != "note" {
			ask++
		}
	}
	st := a.rollUp(n, own)
	if st.kind == "decision" {
		ask = max(ask, st.n)
	}
	if ask > 0 {
		return decisionStatus(ask)
	}
	return st
}

// menuGroups are the menu's rows: the pinned groups in the order in which
// they were pinned, then the running ones by what happened last, then those
// with a stopped VM, the same way. A pinned group stays on top when its VM
// stops. While a finger is on the menu no row moves.
func (a *App) menuGroups() []menuGroup {
	out := make([]menuGroup, 0, len(a.groups))
	for _, g := range a.groups {
		n := a.buildTree(g)
		mg := menuGroup{name: g.g.Name, pin: g.g.Pin, stopped: !g.g.Running, last: a.groupLast(g), st: a.groupStatus(n)}
		for _, k := range n.kids {
			if k.kind == kindSession {
				mg.sessions++
			}
		}
		out = append(out, mg)
	}
	slices.SortStableFunc(out, func(x, y menuGroup) int {
		switch {
		case x.pin > 0 || y.pin > 0:
			return byPin(x.pin, y.pin)
		case x.stopped != y.stopped:
			if x.stopped {
				return 1
			}
			return -1
		}
		return cmp.Compare(y.last, x.last)
	})
	if m := &a.menu; m.open && m.held {
		at := func(g menuGroup) int {
			if i := slices.Index(m.order, g.name); i >= 0 {
				return i
			}
			return len(m.order)
		}
		slices.SortStableFunc(out, func(x, y menuGroup) int { return at(x) - at(y) })
	}
	return out
}

// closeGroupMenu closes the menu and what is open in it.
func (a *App) closeGroupMenu() {
	a.menu.open, a.menu.held = false, false
	a.pins.open, a.pins.err = "", ""
}

// groupMenuShows: the menu is open and on the screen.
func (a *App) groupMenuShows() bool {
	return a.menu.open && a.mobile && !a.mobileChat && !a.inboxOpen && a.view == nil && a.MobileTab() == "chats"
}

// ---- drawing ----

// mobileList is the chats tab: the sessions of one group, under its name.
func (a *App) mobileList(c *ui.Context) {
	t := c.Theme()
	name := a.shownGroup()
	var rows []menuGroup
	if name != "" {
		rows = a.menuGroups()
	}
	a.groupHeader(c, name, rows)
	if a.mSearch {
		a.searchField(c, "m/search")
	}
	ui.Column(c.Key("m/body")).Grow(1).Shrink(1).MinHeight(0).AlignItems(ui.Stretch).Children(func() {
		a.treeScroll.before()
		sc := ui.Scroll(c.Key("m/tree")).Grow(1).PaddingX(listInset).PaddingBottom(sp2).AlignItems(ui.Stretch).Children(func() {
			if !a.loaded {
				ui.Text(c, "loading groups").FontSize(txtM).TextColor(t.TextMuted).Padding(sp3, rowPad)
				return
			}
			a.sessionList(c)
		})
		a.holdList(c, a.treeScroll.attach(c, sc))
		if a.groupMenuShows() {
			a.groupMenuView(c, name, rows)
		}
	})
}

// groupHeader is the title, the group's name that opens the menu, and the
// buttons. A dot by the name says that another group waits for a decision.
func (a *App) groupHeader(c *ui.Context, name string, rows []menuGroup) {
	t := c.Theme()
	other := slices.ContainsFunc(rows, func(g menuGroup) bool { return g.name != name && g.st.kind == "decision" })
	ui.Row(c).Height(64).PaddingStart(listInset).PaddingEnd(phoneIconEnd).AlignItems(ui.Center).Children(func() {
		if name == "" {
			ui.Text(c, "Sessions").FontSize(txtXL).Bold().Grow(1).NoWrap().PaddingX(rowPad)
		} else {
			b := ui.ButtonBase(c.Key("m/group")).Label("Group " + name).Expanded(a.menu.open).MinHeight(TouchTarget).PaddingX(rowPad).Radius(radM).
				Gap(sp2).AlignItems(ui.Center).Shrink(1).MinWidth(0).Children(func() {
				a.mark("m/grouptitle", ui.Text(c, name).FontSize(txtXL).Bold().SingleLine().Shrink(1).MinWidth(0))
				ic := icChevDown
				if a.menu.open {
					ic = icChevUp
				}
				ui.Icon(c, ic).Width(iconM).Height(iconM).TextColor(t.TextMuted).Shrink(0)
				if other {
					a.mark("m/groupdot", ui.Box(c).Label("Another group waits for a decision").Width(8).Height(8).Radius(4).Shrink(0).Background(t.Warning))
				}
			})
			a.mark("m/group", b)
			if a.menu.open {
				b.Background(t.Surface)
			}
			if b.Clicked() {
				if a.menu.open {
					a.closeGroupMenu()
				} else {
					a.OpenGroupMenu()
				}
			}
			ui.Spacer(c)
		}
		a.inboxButton(c, "m/inbox", TouchTarget)
		if iconButtonMin(c, "m/searchbtn", "Search", "Search the sessions of all groups", icSearch, a.mSearch, TouchTarget) {
			a.closeGroupMenu()
			a.mSearch = !a.mSearch
			if !a.mSearch {
				a.search = ""
			}
		}
		if name != "" && a.sessionBackend() != nil {
			b := iconButtonEl(c, "m/new", "New session in "+name, "New session in "+name, icPlus, false, TouchTarget)
			a.mark("m/new", b)
			if b.Clicked() {
				a.closeGroupMenu()
				a.NewSession(name)
			}
		}
	})
}

// OpenGroupMenu opens the phone's menu of groups. A search ends: it is over
// all groups, and picking one is to see that one. UI thread.
func (a *App) OpenGroupMenu() {
	a.closeGroupMenu()
	a.mSearch, a.search = false, ""
	a.menu.scroll = dragScroll{}
	a.menu.open = true
}

// groupMenuView is the menu over the list. A tap beside it closes it.
func (a *App) groupMenuView(c *ui.Context, name string, rows []menuGroup) {
	t, m := c.Theme(), &a.menu
	scrim := ui.ButtonBase(c.Key("m/scrim")).Label("Close the menu").Absolute().Left(0).Right(0).Top(0).Bottom(0).Background(t.Background.Alpha(0.72))
	if scrim.Clicked() {
		a.closeGroupMenu()
	}
	const bars = 64 + TouchTarget + 2*sp1 + 2*sp2 // the header and the tab bar
	_, h := c.Size()
	need := float32(len(rows)*menuRowH + 2*sp1)
	if a.pins.open != "" {
		need += TouchTarget
		if a.pins.err != "" {
			need += 40
		}
	}
	a.listPressed = false
	m.order = m.order[:0]
	m.scroll.before()
	sc := ui.Scroll(c.Key("m/menu")).Absolute().Left(listInset).Right(listInset).Top(0).Height(max(menuRowH, min(need, h-bars-sp2))).
		Padding(sp1).Radius(radL).Background(t.SurfacePressed).AlignItems(ui.Stretch).Children(func() {
		for _, g := range rows {
			m.order = append(m.order, g.name)
			a.groupMenuRow(c, g, g.name == name)
		}
	})
	a.mark("m/menu", sc)
	m.scroll.attach(c, sc)
	m.held = a.listPressed || m.scroll.moving() || m.scroll.justDragged(c) || a.pins.open != ""
}

// groupMenuRow is a group in the menu: its name over how many sessions it has,
// its status, a check on the one that shows, and the button that opens the pin
// line, as holding the row does.
func (a *App) groupMenuRow(c *ui.Context, g menuGroup, on bool) {
	t := c.Theme()
	key, can := "g/"+g.name, a.canPin(Ref{Group: g.name}, true)
	ui.Column(c.Key("menu/" + g.name)).AlignItems(ui.Stretch).Shrink(0).Children(func() {
		ui.Row(c).AlignItems(ui.Center).Children(func() {
			end := float32(rowPad)
			if can {
				end = 0
			}
			tip := []string{"Show " + g.name, plural(g.sessions, "session")}
			if g.pin > 0 {
				tip = append(tip, "pinned")
			}
			if g.st.txt != "" {
				tip = append(tip, g.st.txt)
			}
			b := ui.ButtonBase(c.Key("show")).Label(strings.Join(tip, ", ")).Selected(on).MinHeight(menuRowH).PaddingStart(rowPad).PaddingEnd(end).Radius(radM).
				Grow(1).Shrink(1).MinWidth(0).Gap(sp2).AlignItems(ui.Center).Children(func() {
				ui.Column(c).Shrink(1).MinWidth(0).Children(func() {
					a.mark("title/menu/"+g.name, ui.Text(c, g.name).FontSize(txtL).FontWeight(wtMedium).TextColor(t.Text).SingleLine())
					ui.Row(c).Gap(sp1).AlignItems(ui.Center).Children(func() {
						if g.pin > 0 {
							a.mark("pinned/menu/"+g.name, ui.Icon(c, icPin).Width(12).Height(12).TextColor(t.TextMuted).Shrink(0))
						}
						ui.Text(c, plural(g.sessions, "session")).FontSize(txtS).TextColor(t.TextMuted).SingleLine()
					})
				})
				ui.Spacer(c)
				a.statusSlot(c, "menu/"+g.name, g.st)
				ui.Row(c).Width(iconM).Shrink(0).Children(func() {
					if on {
						ui.Icon(c, icCheck).Width(iconM).Height(iconM).TextColor(t.Accent)
					}
				})
			})
			a.mark("menu/"+g.name, b)
			held := can && a.pinHeld(c, b, key)
			a.menu.scroll.grab(c, b)
			a.listPressed = a.listPressed || b.Pressed()
			if on {
				b.Background(t.SurfaceHover)
			}
			if b.Clicked() && !held && !a.menu.scroll.justDragged(c) {
				a.closeGroupMenu()
				a.showGroup(g.name)
			}
			if can {
				more := iconButtonEl(c, "more", "More for "+g.name, "Pin or unpin "+g.name, icMore, a.pins.open == key, TouchTarget)
				a.mark("more/"+g.name, more)
				if more.Clicked() {
					a.openPinLine(key)
				}
			}
		})
		if can {
			a.pinLine(c, key, g.name, Ref{Group: g.name}, true)
		}
	})
}

// groupList is the phone's list below the header: the shown group's sessions
// and what is under them.
func (a *App) groupList(c *ui.Context) {
	n := a.listGroup()
	if n == nil {
		ui.Text(c, "no groups").FontSize(a.metrics().sub).TextColor(c.Theme().TextMuted).Padding(sp3, rowPad)
		return
	}
	if st := a.ownStatus(n); st.kind != "" { // the VM is stopped: there is no group row to say so
		ui.Row(c.Key("m/vm")).PaddingX(rowPad).MinHeight(btnH).AlignItems(ui.Center).Children(func() { a.statusSlot(c, n.key, st) })
	}
	if !n.hasChildren() {
		ui.Text(c, "no sessions").FontSize(a.metrics().sub).TextColor(c.Theme().TextMuted).Padding(sp3, rowPad)
	}
	a.rowsUnder(c, n, -1)
}
