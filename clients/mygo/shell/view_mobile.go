package shell

// view_mobile.go: the phone layout, after T3 Code's: a list screen (big
// title, search, the group filter, the Working / Settled
// buckets, a floating tab bar) and a thread screen (back, the
// title over "group · status", the actions, the chat and a pill
// composer). Only data the backend has shows (docs/t3-features.md).

import (
	"fmt"
	"sort"

	"github.com/egoist/mygo/ui"
)

// MobileWidth is the window width, in DIPs, below which the client shows
// the single-panel mobile layout.
const MobileWidth = 900

// TouchTarget is the minimum height of anything tappable on mobile, in
// DIPs (Apple HIG 44 pt).
const TouchTarget = 44

// Layout names the layout the last frame showed: "desktop" or
// "desktop-inbox", or on mobile "mobile-tree", "mobile-chat",
// "mobile-viewer" (a file) or "mobile-inbox".
func (a *App) Layout() string {
	switch {
	case !a.mobile && a.inboxOpen:
		return "desktop-inbox"
	case !a.mobile:
		return "desktop"
	case a.view != nil:
		return "mobile-viewer"
	case a.inboxOpen:
		return "mobile-inbox"
	case a.mobileChat && a.hasSel:
		return "mobile-chat"
	}
	return "mobile-tree"
}

// MobileTab is the list screen's tab: "chats", "stats" or "settings".
func (a *App) MobileTab() string {
	if a.mobileTab == "" {
		return "chats"
	}
	return a.mobileTab
}

// OpenChat switches the mobile layout to the selected session's chat.
func (a *App) OpenChat() {
	if a.hasSel {
		a.mobileChat = true
		a.mSheet = false
	}
}

// Back leaves the inbox for the screen it was opened from, else the chat
// for the list.
func (a *App) Back() {
	if a.inboxOpen {
		a.CloseInbox()
		return
	}
	a.mobileChat, a.mSheet = false, false
}

// mobileView is one screen at a time: a file, the inbox, a session's thread,
// or the list screen with its tabs.
func (a *App) mobileView(c *ui.Context) {
	t := c.Theme()
	ui.Column(c).Fill().Background(t.Background).Children(func() {
		switch {
		case a.view != nil:
			a.mobileViewer(c)
		case a.inboxOpen:
			a.mobileInbox(c)
		case a.mobileChat && a.hasSel && a.mSheet:
			a.mobileSheet(c)
		case a.mobileChat && a.hasSel:
			a.mobileChatPane(c)
		default:
			switch a.MobileTab() {
			case "stats":
				a.mobileStats(c)
			case "settings":
				a.mobileSettings(c)
			default:
				a.mobileList(c)
			}
			a.tabBar(c)
		}
	})
	a.confirmModal(c)
}

// phoneIconEnd is the room beside a TouchTarget icon button that puts its
// glyph on the list's edge.
const phoneIconEnd = edge - (TouchTarget-iconM)/2

// screenTitle is the list screens' big title with the right-hand buttons.
func screenTitle(c *ui.Context, title string, right func()) {
	ui.Row(c).Height(64).PaddingStart(edge).PaddingEnd(phoneIconEnd).AlignItems(ui.Center).Children(func() {
		ui.Text(c, title).FontSize(txtXL).Bold().Grow(1).NoWrap()
		if right != nil {
			right()
		}
	})
}

// mobileList is the chats tab: the sessions in their buckets.
func (a *App) mobileList(c *ui.Context) {
	t := c.Theme()
	screenTitle(c, "Sessions", func() {
		a.inboxButton(c, "m/inbox", TouchTarget)
		if iconButtonMin(c, "m/searchbtn", "Search", "Search the sessions", icSearch, a.mSearch, TouchTarget) {
			a.mSearch = !a.mSearch
			if !a.mSearch {
				a.search = ""
			}
		}
	})
	if a.mSearch {
		a.searchField(c, "m/search")
	}
	a.groupFilter(c, "m/")
	a.treeScroll.before()
	sc := ui.Scroll(c.Key("m/tree")).Grow(1).PaddingX(listInset).PaddingBottom(sp2).AlignItems(ui.Stretch).Children(func() {
		if !a.loaded {
			ui.Text(c, "loading groups").FontSize(txtM).TextColor(t.TextMuted).Padding(sp3, rowPad)
			return
		}
		cards := a.cards()
		if len(cards) == 0 {
			ui.Text(c, "no sessions").FontSize(txtM).TextColor(t.TextMuted).Padding(sp3, rowPad)
		}
		a.buckets(c, cards, true)
	})
	a.treeScroll.attach(c, sc)
}

// tabBar is T3's floating pill of tabs at the bottom of the list screens.
// T3 also has a round compose button: the backend cannot create a
// session, so there is none (docs/t3-features.md, conflict).
func (a *App) tabBar(c *ui.Context) {
	t := c.Theme()
	ui.Row(c).Justify(ui.Center).PaddingX(sp4).PaddingY(sp2).Children(func() {
		ui.Row(c.Key("m/tabs")).Gap(sp1).Padding(sp1).Radius(sp1 + TouchTarget/2).Background(t.Surface).Children(func() {
			tab := func(id, label string, ic *ui.SVG) {
				on := a.MobileTab() == id
				b := ui.ButtonBase(c.Key("tab/" + id)).Label(label).MinWidth(72).MinHeight(TouchTarget).Radius(TouchTarget / 2).
					Justify(ui.Center).AlignItems(ui.Center).Gap(sp2).Children(func() {
					col := t.TextMuted
					if on {
						col = t.Text
					}
					ui.Icon(c, ic).Width(iconM).Height(iconM).TextColor(col)
					if on {
						ui.Text(c, label).FontSize(txtS).Bold().NoWrap()
					}
				})
				if on {
					b.Background(t.SurfaceHover)
				}
				if b.Clicked() {
					a.mobileTab = id
					if id == "chats" {
						a.mobileTab = ""
					}
				}
			}
			tab("chats", "Chats", icChats)
			tab("stats", "Stats", icStats)
			tab("settings", "Settings", icSettings)
		})
	})
}

// mobileStats is the stats tab: the fleet's and each group's output
// tokens/s and the gauges the bridge last sent (EvStats), nothing made up.
func (a *App) mobileStats(c *ui.Context) {
	t := c.Theme()
	screenTitle(c, "Stats", nil)
	var refs []Ref
	fleet := -1.0
	for r, ch := range a.chats {
		if ch.hasStats {
			refs = append(refs, r)
			fleet = max(fleet, ch.stats.TokSAll)
		}
	}
	sort.Slice(refs, func(i, j int) bool { return refs[i].String() < refs[j].String() })
	ui.Scroll(c.Key("m/stats")).Grow(1).PaddingX(listInset).PaddingY(sp1).Gap(sp2).AlignItems(ui.Stretch).Children(func() {
		if len(refs) == 0 {
			ui.Text(c, "no stats yet: open a session").TextColor(t.TextMuted).Padding(sp3, rowPad)
			return
		}
		ui.Column(c.Key("m/fleet")).Padding(rowPad).Radius(radM).Background(t.Surface).Gap(sp1).Children(func() {
			ui.Text(c, "Fleet").FontSize(txtS).TextColor(t.TextMuted)
			ui.Text(c, fmt.Sprintf("%.0f tok/s", fleet)).FontSize(txtXL).Bold().Font(mono).TextColor(t.Success)
		})
		for _, r := range refs {
			ch := a.chats[r]
			s := ch.stats
			ui.Column(c.Key("m/st/" + r.String())).Padding(rowPad).Radius(radM).Background(t.Surface).Gap(sp2).Children(func() {
				ui.Row(c).Gap(sp2).AlignItems(ui.Center).Children(func() {
					ui.Text(c, r.String()).FontSize(txtM).Bold().SingleLine().Shrink(1)
					ui.Spacer(c)
					ui.Text(c, fmt.Sprintf("%.0f tok/s", s.TokS)).FontSize(txtS).Font(mono).TextColor(t.Success).NoWrap()
				})
				ui.Row(c).Gap(sp3).Wrap().AlignItems(ui.Center).Children(func() {
					a.meter(c, "cpu", s.CPU, false)
					a.meter(c, "mem", s.Mem, false)
					a.meter(c, "space", s.Space, false)
					a.meter(c, "ctx", s.Ctx, false)
					a.meter(c, "5h", s.RL5h, false)
					a.meter(c, "7d", s.RL7d, false)
				})
			})
		}
	})
}

// mobileSettings is the settings tab: the connection and log out.
func (a *App) mobileSettings(c *ui.Context) {
	t := c.Theme()
	screenTitle(c, "Settings", nil)
	ui.Column(c).Grow(1).PaddingX(listInset).PaddingY(sp1).Gap(sp2).Children(func() {
		ui.Column(c.Key("m/conn")).Padding(rowPad).Radius(radM).Background(t.Surface).Gap(sp3).Children(func() {
			ui.Text(c, "Connection").FontSize(txtS).TextColor(t.TextMuted)
			ui.Row(c).Gap(sp2).AlignItems(ui.Center).Children(func() {
				dot := t.Success
				if a.link != "bridge connected" && a.link != "mock backend" {
					dot = t.Warning
				}
				ui.Box(c).Width(8).Height(8).Radius(4).Background(dot)
				ui.Text(c, a.link).FontSize(txtM).NoWrap().Grow(1).Shrink(1)
			})
			if a.logout != nil && ui.Button(c.Key("menu/logout"), "Log out").Label("Log out").MinHeight(TouchTarget).Clicked() {
				a.logout()
			}
		})
		ui.Text(c, "Zoom: pinch, or ctrl + / ctrl - with a keyboard.").FontSize(txtS).TextColor(t.TextMuted).PaddingX(rowPad)
	})
}

// header is a mobile title bar TouchTarget tall.
func header(c *ui.Context, fn func()) {
	ui.Row(c).MinHeight(TouchTarget).Padding(0, sp2).Gap(sp2).AlignItems(ui.Center).
		Background(c.Theme().Surface).Children(fn)
}

// threadHeader is the thread screen's top: back, the title over one short
// muted line, "group · status", then the buttons of right.
func (a *App) threadHeader(c *ui.Context, back func(), right func()) {
	t := c.Theme()
	ui.Row(c).Height(56).PaddingX(phoneIconEnd).Gap(sp2).AlignItems(ui.Center).Children(func() {
		if iconButtonMin(c, "m/back", "Back", "Back to the sessions", icBack, false, TouchTarget) {
			back()
		}
		ui.Column(c).Grow(1).Shrink(1).MinWidth(0).Children(func() {
			a.mark("top/title", ui.Text(c, a.sessionTitle(a.selected)).FontSize(txtL).Bold().SingleLine().Shrink(1))
			kind, txt := a.statusText(a.selected, a.State(a.selected))
			ui.Row(c).AlignItems(ui.Center).Children(func() {
				ui.Text(c, a.selected.Group+" · ").FontSize(txtS).TextColor(t.TextMuted).SingleLine().Shrink(1).MinWidth(0).PreserveSpaces()
				ui.Text(c, txt).FontSize(txtS).TextColor(statusColor(t, kind)).NoWrap()
			})
		})
		if right != nil {
			right()
		}
	})
}

// mobileChatPane is the thread screen: the header with its action pill
// (terminal, inbox, context), the chat, the pill composer and the usage
// strip under it; the terminal splits in below the chat.
func (a *App) mobileChatPane(c *ui.Context) {
	t := c.Theme()
	ch := a.current()
	a.threadHeader(c, a.Back, func() {
		a.mark("m/actions", ui.Row(c.Key("m/actions")).Shrink(0).AlignItems(ui.Center)).Children(func() {
			if a.CanShell() && iconButtonMin(c, "m/term", "Terminal", "The shared terminal", icTerminal, a.termOpen, TouchTarget) {
				a.ToggleShell()
				a.termFocus = a.termOpen
			}
			a.inboxButton(c, "m/inbox2", TouchTarget)
			if iconButtonMin(c, "m/ctx", "Context", "The session's context and lineage", icInfo, false, TouchTarget) {
				a.mSheet = true
			}
		})
	})
	if a.errText != "" {
		ui.Text(c, "error: "+a.errText).FontSize(txtS).TextColor(t.Danger).Padding(sp1, sp4)
	}
	chat := func() {
		a.chatScroll.beforeLog(logSig(ch))
		sc := ui.Scroll(c.Key("m/chat")).Grow(1).PaddingX(sp4).PaddingY(sp3).Gap(sp4).Children(func() { a.turnLog(c, ch) })
		a.chatScroll.attach(c, sc)
		a.takeDrops(sc)
		ui.Column(c).PaddingX(sp2).PaddingY(sp2).Children(func() { a.composerCard(c); a.usageStrip(c) })
	}
	if !a.termOpen {
		chat()
		return
	}
	// Chat above, terminal below; the divider drags.
	ui.SplitVerticalPercent(c, &a.termSplitM,
		func() { ui.Column(c).Fill().Children(chat) },
		func() { ui.Column(c).Fill().Background(termBg).Children(func() { a.termView(c, true) }) }).Grow(1)
}

// mobileSheet is the desktop right panel's content full screen: the
// context card and the lineage. Back returns to the thread; opening a
// goal's session from the lineage shows that thread.
func (a *App) mobileSheet(c *ui.Context) {
	sel := a.selected
	a.threadHeader(c, func() { a.mSheet = false }, nil)
	ui.Scroll(c.Key("m/sheet")).Grow(1).PaddingX(listInset).PaddingY(sp2).Gap(sp4).AlignItems(ui.Stretch).Children(func() {
		a.contextCard(c)
		a.lineage(c)
	})
	if a.selected != sel {
		a.mSheet = false
	}
}
