package shell

import (
	"fmt"
	"strings"

	"github.com/egoist/mygo/ui"

	"koto/clients/mygo/backend"
)

// Cursor marks the assistant message streaming in the running turn.
const Cursor = " ▍"

const mono = "ui-monospace, SF Mono, Menlo, monospace"

// View builds the window. Give it to ui.View, or to ui.NewTester.
func (a *App) View(c *ui.Context) {
	c.SetTheme(theme)
	t := c.Theme()
	// The zoom first: what follows is laid out at the content's size, so
	// a high zoom on a narrow window switches to the mobile layout.
	a.zoom.Frame(c)
	c.Root().HandleInput(func(ev ui.InputEvent) bool { return a.zoom.Input(ev, a.zoomAnchor) })
	// ctrl+o walks to the next session, as in koto-tui.
	// Not while the terminal shows: Ctrl+O is the guest's there.
	if !a.termOpen && c.Shortcut(ui.Ctrl, ui.KeyO) {
		a.NextSession()
	}
	w, _ := c.Size()
	a.width = w
	a.runPending(c)
	a.tick(c)
	a.mobile = w < MobileWidth
	if a.mobile {
		a.mobileView(c)
		return
	}
	_ = t
	a.deskView(c)
	a.viewerModal(c)
	a.confirmModal(c)
}

func (a *App) tree(c *ui.Context) {
	t := c.Theme()
	ui.Scroll(c).Fill().Padding(8).Background(t.Surface).Children(func() {
		ui.Text(c, "koto").Bold().FontSize(13).TextColor(t.TextMuted)
		if !a.loaded {
			ui.Text(c, "loading groups").TextColor(t.TextMuted)
			return
		}
		ui.Tree(c, func() {
			root, peers := a.treeRoot()
			if root != nil {
				a.groupItem(c, root, peers)
				return
			}
			for _, g := range peers {
				a.groupItem(c, g, nil)
			}
		})
	})
}

// groupItem is a group row with its sessions; peers (main's) nest below
// them, as in koto-tui.
func (a *App) groupItem(c *ui.Context, g *groupNode, peers []*groupNode) {
	label := g.g.Name
	if !g.g.Running {
		label += " (stopped)"
	}
	if b := a.treeBusy(g.g.Name); b != "" {
		label += "  " + b
	}
	el := ui.TreeItem(c.Key("g/"+g.g.Name), label, &g.open, func() {
		for _, s := range g.sessions {
			a.sessionItem(c, s)
		}
		for _, p := range peers {
			a.groupItem(c, p, nil)
		}
	})
	if a.Working(g.g.Name) {
		// A pulsing dot at the end of the group's own row (the element
		// spans its open children too).
		col := a.phaseColor(c.Theme(), g.g.Name)
		el.DrawOver(func(p *ui.Painter, r ui.Rect) { pulseDot(p, r.X+r.W-12, r.Y+min(r.H, 28)/2, 3.5, col) })
	}
	if el.Clicked() {
		g.open = !g.open
	}
}

// SessionLabel is a session's tree label, with its unread count.
func SessionLabel(s backend.Session) string {
	if s.Unread > 0 {
		return fmt.Sprintf("%s [%d]", sessionName(s.Name), s.Unread)
	}
	return sessionName(s.Name)
}

func (a *App) sessionItem(c *ui.Context, s *sessionNode) {
	var open *bool
	var children func()
	if len(s.s.Goals)+len(s.s.Jobs) > 0 {
		open = &s.open
		children = func() {
			for _, gl := range s.s.Goals {
				ui.TreeItem(c.Key("goal/"+gl.Name), fmt.Sprintf("goal %s %d/%d %s", gl.Name, gl.Iteration, gl.Max, gl.Status), nil, nil)
			}
			for _, j := range s.s.Jobs {
				ui.TreeItem(c.Key("job/"+j.ID), fmt.Sprintf("job %s %s", j.ID, j.Status), nil, nil).Tooltip(j.Cmd)
			}
		}
	}
	sel := a.hasSel && a.selected == s.ref
	if ui.TreeItem(c.Key("s/"+s.ref.String()), SessionLabel(s.s), open, children).Selected(sel).Clicked() {
		a.Select(s.ref)
	}
}

func (a *App) chatPane(c *ui.Context) {
	ch := a.current()
	col := ui.Column(c).Fill().Children(func() {
		// Header: session title and the ctx chip.
		ui.Row(c).Padding(8, 12).Gap(8).AlignItems(ui.Center).Children(func() {
			title := "no session"
			if a.hasSel {
				title = a.selected.String()
			}
			ui.Text(c, title).Bold().Grow(1).Shrink(1).NoWrap()
			a.headerStatus(c, ch, false)
			if ch != nil && ch.hasUse {
				ui.Badge(c, CtxChip(ch.usage))
			}
			a.shellToggle(c, 0)
		})
		chat := func() {
			a.deskChat.beforeLog(logSig(ch))
			a.deskChat.track(ui.Scroll(c.Key("chat")).Grow(1).Padding(12).Gap(10).Children(func() { a.chatLog(c, ch) }))
			a.composer(c, false)
		}
		if !a.termOpen {
			chat()
			return
		}
		// Chat and terminal side by side; the divider drags.
		ui.SplitPercent(c, &a.termSplit,
			func() { ui.Column(c).Fill().Children(chat) },
			func() { ui.Column(c).Fill().Children(func() { a.termView(c, false) }) }).Grow(1)
	})
	// Image files dropped anywhere on the chat attach to the composer.
	a.takeDrops(col)
}

// chatLog is the selected session's messages and tool calls.
func (a *App) chatLog(c *ui.Context, ch *chat) {
	if ch == nil {
		ui.Text(c, "select a session").TextColor(c.Theme().TextMuted)
		return
	}
	for _, it := range ch.items {
		a.entry(c.Key(it.ID), it, it.ID == ch.streamID)
	}
}

// composer is the message bar. While a turn runs, sending steers it.
// In both layouts Enter sends (or steers) and Shift+Enter breaks the line;
// a blank draft sends nothing. Keys an input method composes with are its
// own: MyGo drops them (isComposing, keyCode 229) before OnTextKey, so only
// a committed Enter with no modifiers sends. The button sends too, and on
// touch every button is at least TouchTarget tall.
func (a *App) composer(c *ui.Context, touch bool) {
	running := a.running()
	var hmin float32
	if touch {
		hmin = TouchTarget
	}
	a.attachChip(c, touch)
	ui.Row(c).Padding(8, 12).Gap(8).AlignItems(ui.Center).Background(c.Theme().Surface).Children(func() {
		if a.picker != nil && ui.Button(c.Key("attach"), "Attach").Label("Attach image").MinHeight(hmin).MinWidth(hmin).
			Disabled(!a.hasSel).Clicked() {
			a.pick()
		}
		ph := "Message"
		if running {
			ph = "Steer the running turn"
		}
		ta := ui.TextArea(c.Key("draft"), &a.draft).Placeholder(ph).Label("Message").Grow(1).
			MaxHeight(160).Disabled(!a.hasSel)
		if touch {
			ta.MinHeight(TouchTarget)
		}
		a.composerBox = ta.Bounds()
		ta.OnTextKey(func(k ui.TextKey) bool {
			if k.Key != ui.KeyEnter || k.Mods != 0 {
				return false
			}
			if a.submitText(k.Text()) {
				k.SetText("")
				a.draft = ""
			}
			return true
		})
		btn := "Send"
		if running {
			btn = "Steer"
		}
		if ui.PrimaryButton(c.Key("send"), btn).Label(btn).MinHeight(hmin).MinWidth(hmin).
			Disabled(!a.canSubmit()).Clicked() {
			a.submit()
		}
		if running && ui.Button(c.Key("interrupt"), "Interrupt").Label("Interrupt").MinHeight(hmin).MinWidth(hmin).Clicked() {
			a.interrupt()
		}
	})
}

func (a *App) entry(c *ui.Context, it *item, streaming bool) {
	t := c.Theme()
	ui.Column(c).Gap(2).Children(func() {
		if it.T == backend.EvTool {
			ui.Collapsible(c, fmt.Sprintf("tool %s: %s", it.Name, it.Summary), &it.toolOpen, func() {
				ui.Text(c, it.Out).Font(mono).FontSize(12).TextColor(t.TextMuted)
			})
			return
		}
		who, col := it.Role, t.TextMuted
		switch it.Role {
		case backend.RoleUser:
			who, col = "you", t.Accent
		case backend.RoleAssistant:
			col = t.Success
		}
		ui.Text(c, who).FontSize(11).Bold().TextColor(col)
		if it.ImageMime != "" {
			a.thumbView(c, it)
		}
		body := shownText(it)
		if streaming {
			body += Cursor
		}
		if it.Role == backend.RoleUser {
			a.sel(ui.RichText(c)).Children(func() { a.linkified(c, body, false, 0) })
			return
		}
		a.markdown(c, body)
	})
}

// markdown renders markdown-lite: paragraphs with bold and inline code,
// and fenced code blocks in a monospace box. URLs and workspace paths in
// paragraphs, and inline code that is wholly one, are clickable links.
func (a *App) markdown(c *ui.Context, s string) {
	t := c.Theme()
	for i, b := range ParseMarkdown(s) {
		k := c.Key(i)
		if b.Code {
			ui.Column(k).Padding(8).Radius(6).Background(t.Surface).Border(1, t.Border).Children(func() {
				a.sel(ui.Text(k, b.Text).Font(mono).FontSize(12))
			})
			continue
		}
		a.sel(ui.RichText(k)).Children(func() {
			for j, in := range b.Inline {
				kj := c.Key([2]int{j, -1})
				if in.Code {
					if kind, target := classify(in.Text); kind != LinkPlain {
						a.linkText(kj, LinkSpan{Kind: kind, Text: in.Text, Target: target}, in.Bold, true)
						continue
					}
					ui.Text(kj, in.Text).Font(mono).Background(t.Surface)
					continue
				}
				a.linkified(c, in.Text, in.Bold, j)
			}
		})
	}
}

func (a *App) statusLine(c *ui.Context) {
	t := c.Theme()
	parts := []string{a.link}
	if a.hasSel {
		parts = append(parts, a.selected.String())
		if g := a.group(a.selected.Group); g != nil && g.Model != "" {
			parts = append(parts, g.Model)
		}
	}
	if a.running() {
		parts = append(parts, "running")
	} else {
		parts = append(parts, "idle")
	}
	if a.errText != "" {
		parts = append(parts, "error: "+a.errText)
	}
	var hmin float32
	if a.mobile {
		hmin = TouchTarget
	}
	if a.logout != nil && a.menuOpen {
		ui.Row(c).PaddingX(12).PaddingY(4).Gap(8).Background(t.Surface).AlignItems(ui.Center).Children(func() {
			ui.Text(c, "").Grow(1)
			if ui.Button(c.Key("menu/logout"), "Log out").Label("Log out").MinHeight(hmin).MinWidth(hmin).Clicked() {
				a.menuOpen = false
				a.logout()
			}
		})
	}
	ui.Row(c).PaddingX(12).PaddingY(4).Gap(8).Background(t.Surface).AlignItems(ui.Center).Children(func() {
		ui.Text(c, strings.Join(parts, " | ")).FontSize(11).TextColor(t.TextMuted).NoWrap().Grow(1)
		a.zoomControl(c, hmin)
		if a.logout != nil && ui.Button(c.Key("menu"), "Menu").Label("Menu").MinHeight(hmin).MinWidth(hmin).Clicked() {
			a.menuOpen = !a.menuOpen
		}
	})
}

// zoomControl is the status line's "- 100% +": out, reset, in.
func (a *App) zoomControl(c *ui.Context, hmin float32) {
	if ui.Button(c.Key("zoom/out"), "-").Label("Zoom out").MinHeight(hmin).MinWidth(hmin).Tooltip("Zoom out (ctrl -)").Clicked() {
		a.zoom.Out()
	}
	if ui.Button(c.Key("zoom/reset"), a.zoom.Percent()).Label("Reset zoom").MinHeight(hmin).MinWidth(hmin).Tooltip("Reset zoom (ctrl 0)").Clicked() {
		a.zoom.Reset()
	}
	if ui.Button(c.Key("zoom/in"), "+").Label("Zoom in").MinHeight(hmin).MinWidth(hmin).Tooltip("Zoom in (ctrl +)").Clicked() {
		a.zoom.In()
	}
}

// sel makes chat text selectable on desktop. On a phone a selectable
// paragraph takes the finger's press, so a drag over the log would select
// instead of scroll: there the log stays plain.
func (a *App) sel(e ui.Element) ui.Element {
	if a.mobile {
		return e
	}
	return e.Selectable()
}
