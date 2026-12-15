package shell

import (
	"fmt"

	"github.com/egoist/mygo/ui"
)

// MobileWidth is the window width, in DIPs, below which the client shows
// the single-panel mobile layout.
const MobileWidth = 700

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

// OpenChat switches the mobile layout to the selected session's chat.
func (a *App) OpenChat() {
	if a.hasSel {
		a.mobileChat = true
	}
}

// Back returns the mobile layout from the chat to the tree.
func (a *App) Back() { a.mobileChat = false }

// mobileView is one panel at a time: the tree, or a session's chat with
// a back button, the ctx chip in its header and the message bar at the
// bottom.
func (a *App) mobileView(c *ui.Context) {
	t := c.Theme()
	ui.Column(c).Fill().Background(t.Background).Children(func() {
		if a.view != nil {
			a.mobileViewer(c)
			return
		}
		if a.mobileChat && a.hasSel {
			a.mobileChatPane(c)
			return
		}
		a.mobileList(c)
	})
	a.confirmModal(c)
}

// mobileList is the sessions as cards, as the desktop sidebar has them.
func (a *App) mobileList(c *ui.Context) {
	t := c.Theme()
	ui.Row(c).MinHeight(TouchTarget).PaddingX(14).Gap(8).AlignItems(ui.Center).Children(func() {
		ui.Text(c, "koto").FontSize(16).Bold()
		ui.Text(c, "web").FontSize(16).TextColor(t.TextMuted)
		ui.Spacer(c)
		if a.hasSel && ui.Button(c.Key("m/open"), "Chat").MinHeight(TouchTarget).MinWidth(TouchTarget).Clicked() {
			a.OpenChat()
		}
	})
	ui.Row(c).PaddingX(10).PaddingY(4).Children(func() {
		ui.SearchField(c.Key("m/search"), &a.search).Placeholder("Search").Label("Search sessions").Grow(1).MinHeight(TouchTarget)
	})
	a.treeScroll.before()
	sc := ui.Scroll(c.Key("m/tree")).Grow(1).PaddingX(6).PaddingY(6).Gap(2).AlignItems(ui.Stretch).Children(func() {
		if !a.loaded {
			ui.Text(c, "loading groups").TextColor(t.TextMuted).Padding(12)
			return
		}
		for _, cd := range a.cards() {
			a.sessionCard(c, cd, true)
		}
	})
	a.treeScroll.attach(c, sc)
	ui.Row(c).PaddingX(14).PaddingY(8).Gap(6).AlignItems(ui.Center).Children(func() {
		dot := t.Success
		if a.link != "bridge connected" && a.link != "mock backend" {
			dot = t.Warning
		}
		ui.Box(c).Width(7).Height(7).Radius(4).Background(dot)
		ui.Text(c, a.link).FontSize(11).TextColor(t.TextMuted).NoWrap().Grow(1).Shrink(1)
		a.zoomChips(c, TouchTarget)
		if a.logout != nil && ui.Button(c.Key("menu/logout"), "Log out").Label("Log out").MinHeight(TouchTarget).Clicked() {
			a.logout()
		}
	})
}

// header is a mobile title bar TouchTarget tall.
func header(c *ui.Context, fn func()) {
	ui.Row(c).MinHeight(TouchTarget).Padding(0, 8).Gap(8).AlignItems(ui.Center).
		Background(c.Theme().Surface).Children(fn)
}

func (a *App) mobileTree(c *ui.Context) {
	t := c.Theme()
	header(c, func() {
		ui.Text(c, "koto").Bold().Grow(1)
		if a.hasSel && ui.Button(c.Key("m/open"), "Chat").MinHeight(TouchTarget).MinWidth(TouchTarget).Clicked() {
			a.OpenChat()
		}
	})
	a.treeScroll.before()
	sc := ui.Scroll(c.Key("m/tree")).Grow(1).AlignItems(ui.Stretch).Children(func() {
		if !a.loaded {
			ui.Text(c, "loading groups").TextColor(t.TextMuted).Padding(12)
			return
		}
		root, peers := a.treeRoot()
		if root != nil {
			a.mobileGroup(c, root, 0, peers)
			return
		}
		for _, g := range peers {
			a.mobileGroup(c, g, 0, nil)
		}
	})
	a.treeScroll.attach(c, sc)
}

// row is a full-width tappable row TouchTarget tall, indented by depth.
func row(c *ui.Context, depth int, bg ui.Color, fn func()) ui.Element {
	return ui.Row(c).MinHeight(TouchTarget).Padding(0, 12, 0, 12+float32(depth)*20).Gap(8).
		AlignItems(ui.Center).Background(bg).Children(fn)
}

// mobileGroup is a group row at depth with its sessions; peers (main's)
// nest below them one level deeper, as in koto-tui.
func (a *App) mobileGroup(c *ui.Context, g *groupNode, depth int, peers []*groupNode) {
	t := c.Theme()
	chev := "▸"
	if g.open {
		chev = "▾"
	}
	label := g.g.Name
	if !g.g.Running {
		label += " (stopped)"
	}
	if b := a.treeBusy(g.g.Name); b != "" {
		label += "  " + b
	}
	gr := row(c.Key("mg/"+g.g.Name), depth, t.Background, func() {
		ui.Text(c, chev).TextColor(t.TextMuted)
		ui.Text(c, label).Bold()
		if a.Working(g.g.Name) {
			ui.Box(c).Grow(1)
			spinner(c, "mspin/"+g.g.Name, 16, a.phaseColor(t, g.g.Name), true)
		}
	}).Label(label)
	a.treeScroll.grab(c, gr)
	if gr.Clicked() {
		g.open = !g.open
	}
	if !g.open {
		return
	}
	for _, s := range g.sessions {
		bg := t.Background
		if a.hasSel && a.selected == s.ref {
			bg = t.Selection
		}
		lbl := SessionLabel(s.s)
		sr := row(c.Key("ms/"+s.ref.String()), depth+1, bg, func() {
			ui.Text(c, lbl).Grow(1)
		}).Label(lbl)
		a.treeScroll.grab(c, sr)
		if sr.Clicked() {
			a.Select(s.ref)
			a.OpenChat()
		}
		for _, gl := range s.s.Goals {
			row(c.Key("mgoal/"+s.ref.String()+"/"+gl.Name), depth+2, t.Background, func() {
				ui.Text(c, fmt.Sprintf("goal %s %d/%d %s", gl.Name, gl.Iteration, gl.Max, gl.Status)).FontSize(12).TextColor(t.TextMuted)
			})
		}
		for _, j := range s.s.Jobs {
			row(c.Key("mjob/"+s.ref.String()+"/"+j.ID), depth+2, t.Background, func() {
				ui.Text(c, fmt.Sprintf("job %s %s", j.ID, j.Status)).FontSize(12).TextColor(t.TextMuted)
			})
		}
	}
	for _, p := range peers {
		a.mobileGroup(c, p, depth+1, nil)
	}
}

func (a *App) mobileChatPane(c *ui.Context) {
	t := c.Theme()
	ch := a.current()
	ui.Row(c).MinHeight(TouchTarget).PaddingX(4).Gap(4).AlignItems(ui.Center).Children(func() {
		b := ui.ButtonBase(c.Key("m/back")).Label("Back").MinWidth(TouchTarget).MinHeight(TouchTarget).
			Justify(ui.Center).AlignItems(ui.Center).Children(func() {
			ui.Text(c, "‹").FontSize(22).TextColor(t.TextMuted)
		})
		if b.Clicked() {
			a.Back()
		}
		groupChip(c, a.selected.Group, 18)
		ui.Column(c).Grow(1).Shrink(1).Children(func() {
			ui.Text(c, a.sessionTitle(a.selected)).FontSize(14).Bold().NoWrap().Ellipsis("…")
			ui.Row(c).Gap(6).AlignItems(ui.Center).Children(func() {
				spinner(c, "m/spin", 11, a.phaseColor(t, a.selected.Group), a.Working(a.selected.Group))
				txt := a.selected.String() + " · idle"
				if a.Working(a.selected.Group) {
					txt = a.selected.String() + " · " + activityLabel(a.activity[a.selected.Group].phase)
				}
				ui.Text(c, txt).FontSize(11).TextColor(t.TextMuted).NoWrap().Ellipsis("…")
			})
		})
		if a.CanShell() && iconButtonMin(c, "m/term", "Terminal", "The shared terminal", icTerminal, a.termOpen, TouchTarget) {
			a.ToggleShell()
			a.termFocus = a.termOpen
		}
	})
	if a.errText != "" {
		ui.Text(c, "error: "+a.errText).FontSize(12).TextColor(t.Danger).Padding(4, 12)
	}
	if ch != nil && ch.hasUse {
		ui.Text(c, CtxChip(ch.usage)).FontSize(11).Font(mono).TextColor(t.TextMuted).PaddingX(14)
	}
	chat := func() {
		a.chatScroll.beforeLog(logSig(ch))
		sc := ui.Scroll(c.Key("m/chat")).Grow(1).PaddingX(14).PaddingY(12).Gap(14).Children(func() { a.turnLog(c, ch) })
		a.chatScroll.attach(c, sc)
		a.takeDrops(sc)
		ui.Column(c).PaddingX(10).PaddingY(8).Children(func() { a.composerCard(c) })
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
