package shell

// view_mobile.go: the phone layout, after T3 Code's: a list screen (big
// title, round search, a project filter pill, the Working / Settled
// buckets, a floating tab bar) and a thread screen (round back button,
// title over "group · session", a pill of actions, the chat and a pill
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

// Layout names the layout the last frame showed: "desktop", or on mobile
// "mobile-tree", "mobile-chat" or "mobile-viewer" (a file).
func (a *App) Layout() string {
	switch {
	case !a.mobile:
		return "desktop"
	case a.view != nil:
		return "mobile-viewer"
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

// Back returns the mobile layout from the chat to the list.
func (a *App) Back() { a.mobileChat, a.mSheet = false, false }

// mobileView is one screen at a time: a file, a session's thread, or the
// list screen with its tabs.
func (a *App) mobileView(c *ui.Context) {
	t := c.Theme()
	ui.Column(c).Fill().Background(t.Background).Children(func() {
		switch {
		case a.view != nil:
			a.mobileViewer(c)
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
	a.inboxModal(c)
	a.confirmModal(c)
}

// roundButton is a TouchTarget circle with an icon, T3's header buttons.
func roundButton(c *ui.Context, key, label, tip string, ic *ui.SVG, on bool) bool {
	t := c.Theme()
	b := ui.ButtonBase(c.Key(key)).Label(label).Tooltip(tip).Width(TouchTarget).Height(TouchTarget).
		Radius(TouchTarget/2).Border(1, t.Border).Justify(ui.Center).AlignItems(ui.Center).Children(func() {
		ui.Icon(c, ic).Width(18).Height(18).TextColor(t.Text)
	})
	if on {
		b.Background(t.SurfaceHover)
	} else {
		b.Background(t.Surface)
	}
	return b.Clicked()
}

// screenTitle is the list screens' big title with the right-hand buttons.
func screenTitle(c *ui.Context, title string, right func()) {
	ui.Row(c).MinHeight(TouchTarget).Padding(10, 16, 4, 16).Gap(8).AlignItems(ui.Center).Children(func() {
		ui.Text(c, title).FontSize(28).Bold().Grow(1).NoWrap()
		if right != nil {
			right()
		}
	})
}

// pill is a TouchTarget-tall rounded chip button.
func pill(c *ui.Context, key, text, label string, on bool) bool {
	t := c.Theme()
	b := ui.ButtonBase(c.Key(key)).Label(label).MinHeight(TouchTarget).PaddingX(14).Radius(TouchTarget/2).
		Border(1, t.Border).Gap(6).AlignItems(ui.Center).Children(func() {
		ui.Text(c, text).FontSize(13).NoWrap()
		ui.Icon(c, icChevDown).Width(12).Height(12).TextColor(t.TextMuted)
	})
	if on {
		b.Background(t.SurfaceHover)
	} else {
		b.Background(t.Surface)
	}
	return b.Clicked()
}

// mobileList is the chats tab: the sessions in their buckets.
func (a *App) mobileList(c *ui.Context) {
	t := c.Theme()
	screenTitle(c, "Sessions", func() {
		a.inboxButton(c, "m/inbox", TouchTarget)
		if roundButton(c, "m/searchbtn", "Search", "Search the sessions", icSearch, a.mSearch) {
			a.mSearch = !a.mSearch
			if !a.mSearch {
				a.search = ""
			}
		}
	})
	if a.mSearch {
		ui.Row(c).PaddingX(12).PaddingY(4).Children(func() {
			ui.SearchField(c.Key("m/search"), &a.search).Placeholder("Search").Label("Search sessions").Grow(1).MinHeight(TouchTarget)
		})
	}
	a.groupFilter(c, "m/", TouchTarget)
	a.treeScroll.before()
	sc := ui.Scroll(c.Key("m/tree")).Grow(1).PaddingX(8).PaddingY(6).Gap(2).AlignItems(ui.Stretch).Children(func() {
		if !a.loaded {
			ui.Text(c, "loading groups").TextColor(t.TextMuted).Padding(12)
			return
		}
		cards := a.cards()
		if len(cards) == 0 {
			ui.Text(c, "no sessions").TextColor(t.TextMuted).Padding(12)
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
	ui.Row(c).Justify(ui.Center).PaddingX(16).PaddingY(10).Children(func() {
		ui.Row(c.Key("m/tabs")).Gap(4).Padding(4).Radius(28).Background(t.Surface).Border(1, t.Border).Children(func() {
			tab := func(id, label string, ic *ui.SVG) {
				on := a.MobileTab() == id
				b := ui.ButtonBase(c.Key("tab/" + id)).Label(label).MinWidth(72).MinHeight(TouchTarget).Radius(22).
					Justify(ui.Center).AlignItems(ui.Center).Gap(6).Children(func() {
					col := t.TextMuted
					if on {
						col = t.Text
					}
					ui.Icon(c, ic).Width(18).Height(18).TextColor(col)
					if on {
						ui.Text(c, label).FontSize(12).Bold().NoWrap()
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
	ui.Scroll(c.Key("m/stats")).Grow(1).PaddingX(12).PaddingY(6).Gap(10).AlignItems(ui.Stretch).Children(func() {
		if len(refs) == 0 {
			ui.Text(c, "no stats yet: open a session").TextColor(t.TextMuted).Padding(12)
			return
		}
		ui.Column(c.Key("m/fleet")).Padding(14).Radius(14).Background(t.Surface).Border(1, t.Border).Gap(4).Children(func() {
			ui.Text(c, "Fleet").FontSize(12).TextColor(t.TextMuted)
			ui.Text(c, fmt.Sprintf("%.0f tok/s", fleet)).FontSize(22).Bold().Font(mono).TextColor(t.Warning)
		})
		for _, r := range refs {
			ch := a.chats[r]
			s := ch.stats
			ui.Column(c.Key("m/st/"+r.String())).Padding(12).Radius(14).Background(t.Surface).Border(1, t.Border).Gap(8).Children(func() {
				ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
					groupChip(c, r.Group, 16)
					ui.Text(c, r.String()).FontSize(13).Bold().NoWrap().Ellipsis("…").Shrink(1)
					ui.Spacer(c)
					ui.Text(c, fmt.Sprintf("%.0f tok/s", s.TokS)).FontSize(12).Font(mono).TextColor(t.Warning).NoWrap()
				})
				ui.Row(c).Gap(12).Wrap().AlignItems(ui.Center).Children(func() {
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
	ui.Column(c).Grow(1).PaddingX(12).PaddingY(6).Gap(10).Children(func() {
		ui.Column(c.Key("m/conn")).Padding(14).Radius(14).Background(t.Surface).Border(1, t.Border).Gap(10).Children(func() {
			ui.Text(c, "Connection").FontSize(12).TextColor(t.TextMuted)
			ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
				dot := t.Success
				if a.link != "bridge connected" && a.link != "mock backend" {
					dot = t.Warning
				}
				ui.Box(c).Width(8).Height(8).Radius(4).Background(dot)
				ui.Text(c, a.link).FontSize(14).NoWrap().Grow(1).Shrink(1)
			})
			if a.logout != nil && ui.Button(c.Key("menu/logout"), "Log out").Label("Log out").MinHeight(TouchTarget).Clicked() {
				a.logout()
			}
		})
		ui.Text(c, "Zoom: pinch, or ctrl + / ctrl - with a keyboard.").FontSize(12).TextColor(t.TextMuted).PaddingX(4)
	})
}

// header is a mobile title bar TouchTarget tall.
func header(c *ui.Context, fn func()) {
	ui.Row(c).MinHeight(TouchTarget).Padding(0, 8).Gap(8).AlignItems(ui.Center).
		Background(c.Theme().Surface).Children(fn)
}

// threadHeader is the thread screen's top: the round back button, the
// title over "group · session" (or the running phase), then fn.
func (a *App) threadHeader(c *ui.Context, back func(), right func()) {
	t := c.Theme()
	ui.Row(c).MinHeight(TouchTarget).Padding(6, 10, 6, 10).Gap(10).AlignItems(ui.Center).Children(func() {
		if roundButton(c, "m/back", "Back", "Back to the threads", icBack, false) {
			back()
		}
		ui.Column(c).Grow(1).Shrink(1).MinWidth(0).Gap(1).Children(func() {
			ui.Text(c, a.sessionTitle(a.selected)).FontSize(15).Bold().NoWrap().Ellipsis("…").Shrink(1)
			ui.Row(c).Gap(6).AlignItems(ui.Center).Children(func() {
				working := a.Working(a.selected.Group)
				spinner(c, "m/spin", 11, a.phaseColor(t, a.selected.Group), working)
				txt := a.selected.Group + " · " + sessionName(a.selected.Session)
				if working {
					txt += " · " + activityLabel(a.activity[a.selected.Group].phase)
				}
				ui.Text(c, txt).FontSize(11).TextColor(t.TextMuted).NoWrap().Ellipsis("…").Shrink(1)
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
		ui.Row(c.Key("m/actions")).Gap(0).Padding(0, 2).Radius(TouchTarget/2).Background(t.Surface).Border(1, t.Border).AlignItems(ui.Center).Children(func() {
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
		ui.Text(c, "error: "+a.errText).FontSize(12).TextColor(t.Danger).Padding(4, 12)
	}
	chat := func() {
		a.chatScroll.beforeLog(logSig(ch))
		sc := ui.Scroll(c.Key("m/chat")).Grow(1).PaddingX(14).PaddingY(12).Gap(14).Children(func() { a.turnLog(c, ch) })
		a.chatScroll.attach(c, sc)
		a.takeDrops(sc)
		ui.Column(c).PaddingX(10).PaddingY(8).Children(func() { a.composerCard(c); a.usageStrip(c) })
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
	ui.Scroll(c.Key("m/sheet")).Grow(1).PaddingX(14).PaddingY(10).Gap(14).AlignItems(ui.Stretch).Children(func() {
		a.contextCard(c)
		a.lineage(c)
	})
	if a.selected != sel {
		a.mSheet = false
	}
}

// groupFilter is T3's "All projects" pill, for koto's groups: it opens a
// row of "Only <group>" options that narrow the session list (desktop
// sidebar and phone list both, so the filter is never hidden state).
// Environments, Select and new-folder have no koto concept and are left out.
func (a *App) groupFilter(c *ui.Context, key string, min float32) {
	t := c.Theme()
	ui.Row(c).PaddingX(12).PaddingY(6).Gap(8).AlignItems(ui.Center).Children(func() {
		name := "All groups"
		if a.groupOnly != "" {
			name = a.groupOnly
		}
		if pill(c, key+"filter", name, "Group filter", a.filterMenu) {
			a.filterMenu = !a.filterMenu
		}
	})
	if !a.filterMenu {
		return
	}
	ui.Row(c.Key(key + "filters")).PaddingX(12).PaddingY(4).Gap(6).Wrap().Children(func() {
		opt := func(g, text string) {
			on := a.groupOnly == g
			b := ui.ButtonBase(c.Key(key + "f/" + g)).Label("Only " + text).MinHeight(min).PaddingX(12).
				Radius(10).AlignItems(ui.Center).Gap(6).Children(func() {
				if g != "" {
					groupChip(c, g, 16)
				}
				ui.Text(c, text).FontSize(13).NoWrap()
			})
			if on {
				b.Background(t.Selection)
			} else {
				b.Background(t.Surface)
			}
			if b.Clicked() {
				a.groupOnly, a.filterMenu = g, false
			}
		}
		opt("", "All groups")
		for _, g := range a.groups {
			opt(g.g.Name, g.g.Name)
		}
	})
}
