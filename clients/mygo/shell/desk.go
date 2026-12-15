package shell

// desk.go is the desktop layout, after the orchestrator apps (T3 Code): a
// sidebar of session cards, a top bar with the breadcrumb and the panel
// toggles, the chat in a centered column with each turn's tool calls
// folded, a composer card, and a right panel with the session's lineage
// (goals, jobs, peer groups) and its gauges. The terminal opens below the
// chat.

import (
	"fmt"
	"hash/fnv"
	"sort"
	"strings"
	"time"

	"github.com/egoist/mygo/ui"

	"koto/clients/mygo/backend"
)

const colW = 760 // the chat column's width at most

// koTheme is the near-black theme of both layouts.
func koTheme() *ui.Theme {
	t := ui.DarkTheme()
	t.Background = ui.Hex("#0a0a0a")
	t.Surface = ui.Hex("#161616")
	t.SurfaceHover = ui.Hex("#1f1f1f")
	t.SurfacePressed = ui.Hex("#262626")
	t.Border = ui.Hex("#262626")
	t.Text = ui.Hex("#ececec")
	t.TextMuted = ui.Hex("#8b8b8b")
	t.Accent = ui.Hex("#e7e7e7")
	t.AccentHover = ui.Hex("#ffffff")
	t.AccentPressed = ui.Hex("#cfcfcf")
	t.AccentText = ui.Hex("#0a0a0a")
	t.Warning = ui.Hex("#f0883e")
	t.Success = ui.Hex("#3fb950")
	t.Danger = ui.Hex("#f85149")
	t.Selection = ui.RGBA(120, 140, 255, 0.35)
	t.Focus = ui.RGBA(255, 255, 255, 0.25)
	t.Scrollbar = ui.RGBA(255, 255, 255, 0.18)
	t.Radius = 8
	return t
}

var (
	sideBg  = ui.Hex("#050505")
	panelBg = ui.Hex("#101010")
)

// deskView is the desktop window.
func (a *App) deskView(c *ui.Context) {
	t := c.Theme()
	ui.Row(c).Fill().AlignItems(ui.Stretch).Background(t.Background).Children(func() {
		if !a.hideSide {
			a.sidebar(c)
		}
		ui.Column(c).Grow(1).Shrink(1).Children(func() {
			a.topBar(c)
			ui.Row(c).Grow(1).Shrink(1).AlignItems(ui.Stretch).Children(func() {
				ui.Column(c).Grow(1).Shrink(1).Children(func() {
					if !a.termOpen {
						a.centerPane(c)
						return
					}
					ui.SplitVerticalPercent(c, &a.termSplit,
						func() { ui.Column(c).Fill().Children(func() { a.centerPane(c) }) },
						func() {
							ui.Column(c).Fill().Background(termBg).Children(func() { a.termView(c, false) })
						}).Grow(1)
				})
				if a.showPanel && a.hasSel {
					a.rightPanel(c)
				}
			})
		})
	})
}

// iconButton is a quiet square button with an icon.
func iconButton(c *ui.Context, key, label, tip string, ic *ui.SVG, on bool) bool {
	return iconButtonMin(c, key, label, tip, ic, on, 0)
}

// iconButtonMin is iconButton at least min square (a finger on the phone).
func iconButtonMin(c *ui.Context, key, label, tip string, ic *ui.SVG, on bool, min float32) bool {
	t := c.Theme()
	b := ui.ButtonBase(c.Key(key)).Padding(6).Radius(6).Label(label).Tooltip(tip).MinWidth(min).MinHeight(min).
		Justify(ui.Center).AlignItems(ui.Center).Children(func() {
		col := t.TextMuted
		if on {
			col = t.Text
		}
		ui.Icon(c, ic).Width(17).Height(17).TextColor(col)
	})
	if on || b.Hovered() {
		b.Background(t.SurfaceHover)
	}
	return b.Clicked()
}

// ---- top bar ----

func (a *App) topBar(c *ui.Context) {
	t := c.Theme()
	ui.Row(c).Height(46).PaddingX(12).Gap(10).AlignItems(ui.Center).Children(func() {
		if a.hideSide && iconButton(c, "top/side", "Show sidebar", "Show the sessions", icSidebar, false) {
			a.hideSide = false
		}
		if a.hasSel {
			groupChip(c, a.selected.Group, 18)
			ui.Text(c, a.selected.Group).FontSize(13).TextColor(t.TextMuted).NoWrap()
			ui.Text(c, "/").FontSize(13).TextColor(t.TextMuted)
			ui.Text(c, a.sessionTitle(a.selected)).FontSize(13).Bold().NoWrap().Ellipsis("…").Shrink(1)
		} else {
			ui.Text(c, "koto").FontSize(13).Bold()
		}
		ui.Spacer(c)
		if a.hasSel {
			a.headerStatus(c, a.current(), false)
		}
		if a.CanShell() && a.hasSel && iconButton(c, "top/term", "Terminal", "The shared terminal of this session ("+backend.TmuxSession(a.selected.Session)+")", icTerminal, a.termOpen) {
			a.ToggleShell()
			a.termFocus = a.termOpen
		}
		if iconButton(c, "top/panel", "Right panel", "Lineage and gauges", icPanel, a.showPanel) {
			a.showPanel = !a.showPanel
		}
		if !a.hideSide && iconButton(c, "top/hide", "Hide sidebar", "Hide the sessions", icSidebar, true) {
			a.hideSide = true
		}
	})
}

// groupChip is a group's badge: its initials on a color of its own.
func groupChip(c *ui.Context, group string, size float32) {
	h := fnv.New32a()
	h.Write([]byte(group))
	hues := []ui.Color{ui.Hex("#b4552f"), ui.Hex("#2f6db4"), ui.Hex("#7a4bb4"), ui.Hex("#2f9a6b"), ui.Hex("#b48a2f"), ui.Hex("#b42f62")}
	bg := hues[h.Sum32()%uint32(len(hues))]
	ini := strings.ToUpper(group)
	if len(ini) > 2 {
		ini = ini[:2]
	}
	ui.Row(c).Width(size).Height(size).Radius(4).Background(bg).Justify(ui.Center).AlignItems(ui.Center).Children(func() {
		ui.Text(c, ini).FontSize(size * 0.45).Bold().TextColor(ui.Hex("#ffffff"))
	})
}

// ---- sidebar ----

// card is one session in the sidebar.
type card struct {
	s       *sessionNode
	title   string
	last    float64
	working bool
}

func (a *App) cards() []card {
	var out []card
	q := strings.ToLower(strings.TrimSpace(a.search))
	for _, g := range a.groups {
		for _, s := range g.sessions {
			cd := card{s: s, title: a.sessionTitle(s.ref), last: a.sessionLast(s), working: a.sessionWorking(s.ref)}
			if q != "" && !strings.Contains(strings.ToLower(cd.title+" "+s.ref.String()), q) {
				continue
			}
			out = append(out, cd)
		}
	}
	// Working first, then the most recent; main's default session leads
	// its peers, as the root of the fleet.
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].working != out[j].working {
			return out[i].working
		}
		if out[i].last != out[j].last {
			return out[i].last > out[j].last
		}
		return out[i].s.ref == Ref{Group: "main"} && out[j].s.ref != Ref{Group: "main"}
	})
	return out
}

func (a *App) sidebar(c *ui.Context) {
	t := c.Theme()
	cards := a.cards()
	ui.Column(c).Width(a.sidebarW).Background(sideBg).Children(func() {
		ui.Row(c).Height(46).PaddingX(14).Gap(8).AlignItems(ui.Center).Children(func() {
			ui.Text(c, "koto").FontSize(15).Bold()
			ui.Text(c, "web").FontSize(15).TextColor(t.TextMuted)
		})
		ui.Row(c).PaddingX(10).PaddingY(4).Children(func() {
			ui.SearchField(c.Key("search"), &a.search).Placeholder("Search").Label("Search sessions").Grow(1)
		})
		ui.Scroll(c.Key("cards")).Grow(1).PaddingX(6).PaddingY(6).Gap(2).Children(func() {
			if !a.loaded {
				ui.Text(c, "connecting…").FontSize(12).TextColor(t.TextMuted).Padding(8)
			}
			for _, cd := range cards {
				a.sessionCard(c, cd, false)
			}
		})
		working, settled := 0, 0
		for _, cd := range cards {
			if cd.working {
				working++
			} else {
				settled++
			}
		}
		ui.Column(c).PaddingX(14).PaddingY(8).Gap(6).Children(func() {
			ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
				ui.Text(c, "Working").FontSize(12).TextColor(t.TextMuted)
				ui.Spacer(c)
				ui.Text(c, fmt.Sprint(working)).FontSize(12).Font(mono).TextColor(t.Warning)
			})
			ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
				ui.Text(c, "Settled").FontSize(12).TextColor(t.TextMuted)
				ui.Spacer(c)
				ui.Text(c, fmt.Sprint(settled)).FontSize(12).Font(mono).TextColor(t.TextMuted)
			})
		})
		ui.Row(c).PaddingX(10).PaddingY(8).Gap(6).AlignItems(ui.Center).Children(func() {
			dot := t.Success
			if a.link != "bridge connected" && a.link != "mock backend" {
				dot = t.Warning
			}
			ui.Box(c).Width(7).Height(7).Radius(4).Background(dot)
			ui.Text(c, a.link).FontSize(11).TextColor(t.TextMuted).NoWrap().Ellipsis("…").Shrink(1)
			ui.Spacer(c)
			a.zoomChips(c, 0)
			if a.logout != nil && iconButton(c, "side/logout", "Log out", "Log out", icLogout, false) {
				a.logout()
			}
		})
	})
}

func (a *App) sessionCard(c *ui.Context, cd card, mobile bool) {
	t := c.Theme()
	s := cd.s
	sel := a.hasSel && a.selected == s.ref
	b := ui.ButtonBase(c.Key("card/" + s.ref.String())).Label(SessionLabel(s.s)).Column(). // the label tests click
												PaddingX(10).PaddingY(8).Gap(3).Radius(8).AlignItems(ui.Stretch).Children(func() {
		ui.Row(c).Gap(6).AlignItems(ui.Center).Children(func() {
			groupChip(c, s.ref.Group, 14)
			ui.Text(c, s.ref.Group).FontSize(11).TextColor(t.TextMuted).NoWrap()
			ui.Spacer(c)
			if s.s.Unread > 0 {
				ui.Text(c, fmt.Sprint(s.s.Unread)).FontSize(10).Bold().TextColor(t.AccentText).
					Background(t.Accent).PaddingX(5).Radius(8)
			}
			if cd.working {
				ui.Text(c, a.treeBusy(s.ref.Group)).FontSize(11).Font(mono).TextColor(t.Warning)
			} else if cd.last > 0 {
				ui.Text(c, ago(a.now(), cd.last)).FontSize(11).TextColor(t.TextMuted)
			}
		})
		ui.Text(c, cd.title).FontSize(13).NoWrap().Ellipsis("…")
		ui.Row(c).Gap(6).AlignItems(ui.Center).Children(func() {
			ui.Text(c, s.ref.String()).FontSize(11).TextColor(t.TextMuted).NoWrap().Ellipsis("…").Shrink(1)
			ui.Spacer(c)
			n := len(s.s.Goals) + len(s.s.Jobs)
			if n > 0 {
				ui.Text(c, fmt.Sprintf("%d·", n)).FontSize(10).TextColor(t.TextMuted)
			}
			if cd.working {
				spinner(c, "cspin/"+s.ref.String(), 12, a.phaseColor(t, s.ref.Group), true)
			} else {
				ui.Icon(c, icCheck).Width(12).Height(12).TextColor(fade(t.TextMuted, 140))
			}
		})
	})
	switch {
	case sel:
		b.Background(t.Surface)
	case b.Hovered():
		b.Background(ui.Hex("#111111"))
	}
	if mobile {
		b.MinHeight(TouchTarget)
		a.treeScroll.grab(c, b)
	}
	if b.Clicked() && !(mobile && a.treeScroll.justDragged(c)) {
		a.Select(s.ref)
		if mobile {
			a.OpenChat()
		}
	}
}

// ago is "now", "7m", "2h", "3d".
func ago(now time.Time, ts float64) string {
	d := now.Sub(time.Unix(0, int64(ts*1e9)))
	switch {
	case d < time.Minute:
		return "now"
	case d < time.Hour:
		return fmt.Sprintf("%dm", int(d.Minutes()))
	case d < 48*time.Hour:
		return fmt.Sprintf("%dh", int(d.Hours()))
	}
	return fmt.Sprintf("%dd", int(d.Hours()/24))
}

// sessionTitle is what a session is about: its latest prompt, else what
// the bridge says, else its name.
func (a *App) sessionTitle(ref Ref) string {
	if ch := a.chats[ref]; ch != nil {
		for i := len(ch.items) - 1; i >= 0; i-- {
			if it := ch.items[i]; it.T == backend.EvMsg && it.Role == backend.RoleUser {
				if s := firstLine(shownText(it)); s != "" {
					return s
				}
			}
		}
	}
	if sn := a.node(ref); sn != nil && sn.s.Title != "" {
		return firstLine(sn.s.Title)
	}
	if ref.Session == "" {
		return ref.Group
	}
	return ref.Session
}

func firstLine(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = s[:i]
	}
	if r := []rune(s); len(r) > 90 {
		s = string(r[:90]) + "…"
	}
	return s
}

// sessionLast is the time of a session's latest message (unix seconds).
func (a *App) sessionLast(s *sessionNode) float64 {
	last := s.s.Last
	if ch := a.chats[s.ref]; ch != nil {
		for i := len(ch.items) - 1; i >= 0; i-- {
			if ts := ch.items[i].TS; ts > 0 {
				last = max(last, ts)
				break
			}
		}
	}
	return last
}

// sessionWorking: the group works on this session (the daemon names it
// when one session's turn runs), or its turn is known to run.
func (a *App) sessionWorking(ref Ref) bool {
	if act, ok := a.activity[ref.Group]; ok && (act.session == ref.Session || act.session == "" && ref.Session == "") {
		return true
	}
	ch := a.chats[ref]
	return ch != nil && ch.turn == backend.TurnRunning
}

// ---- center ----

func (a *App) centerPane(c *ui.Context) {
	ch := a.current()
	col := ui.Column(c).Grow(1).Shrink(1).Children(func() {
		a.deskChat.beforeLog(logSig(ch))
		a.deskChat.track(ui.Scroll(c.Key("chat")).Grow(1).Children(func() {
			ui.Column(c).MaxWidth(colW).FillWidth().AlignSelf(ui.Center).PaddingX(24).PaddingY(20).Gap(16).
				Children(func() { a.turnLog(c, ch) })
		}))
		ui.Column(c).MaxWidth(colW).FillWidth().AlignSelf(ui.Center).PaddingX(24).PaddingY(14).
			Children(func() { a.composerCard(c) })
	})
	a.takeDrops(col)
}

// turnLog is the chat: the user's messages as bubbles on the right, the
// replies as text, each run of tool calls folded into one line.
func (a *App) turnLog(c *ui.Context, ch *chat) {
	t := c.Theme()
	if ch == nil {
		ui.Column(c).PaddingY(80).AlignItems(ui.Center).Gap(6).Children(func() {
			ui.Text(c, "koto").FontSize(22).Bold()
			ui.Text(c, "pick a session on the left").TextColor(t.TextMuted)
		})
		return
	}
	var tools []*item
	var turnStart float64
	flush := func(end float64) {
		if len(tools) > 0 {
			a.toolFold(c, tools, turnStart, end)
			tools = nil
		}
	}
	for _, it := range ch.items {
		if it.T == backend.EvTool {
			tools = append(tools, it)
			continue
		}
		flush(it.TS)
		k := c.Key(it.ID)
		switch it.Role {
		case backend.RoleUser:
			turnStart = it.TS
			a.bubble(k, it)
		case backend.RoleAssistant:
			body := shownText(it)
			if it.ID == ch.streamID {
				body += Cursor
			}
			ui.Column(k).Gap(4).Children(func() { a.markdown(k, body) })
		default:
			a.sel(ui.Text(k, shownText(it)).FontSize(12).TextColor(t.TextMuted))
		}
	}
	end := 0.0
	if !a.running() {
		end = -1
	}
	flush(end)
	if a.running() {
		a.liveLine(c)
	}
}

func (a *App) bubble(c *ui.Context, it *item) {
	t := c.Theme()
	ui.Row(c).Justify(ui.End).Children(func() {
		ui.Column(c).MaxWidth(colW*0.78).PaddingX(14).PaddingY(10).Radius(14).Background(t.Surface).
			Border(1, t.Border).Gap(6).Children(func() {
			if it.ImageMime != "" {
				a.thumbView(c, it)
			}
			a.sel(ui.RichText(c)).Children(func() { a.linkified(c, shownText(it), false, 0) })
		})
	})
}

// toolFold is a turn's run of tool calls as one line, "Worked for 20s ›"
// (or "3 tool calls ›"), that opens to the calls and their output.
func (a *App) toolFold(c *ui.Context, tools []*item, start, end float64) {
	t := c.Theme()
	first := tools[0]
	open := &first.toolOpen
	head := fmt.Sprintf("%d tool calls", len(tools))
	if len(tools) == 1 {
		head = "1 tool call"
	}
	if start > 0 && end > start {
		head = "Worked for " + fmtElapsed(time.Duration((end-start)*float64(time.Second))) + " · " + head
	}
	k := c.Key("fold/" + first.ID)
	ui.Column(k).Gap(6).Children(func() {
		// The head, and while folded the last call, open and close it.
		b := ui.ButtonBase(k.Key("head")).Label(head).Column().Gap(4).PaddingY(2).AlignItems(ui.Start).AlignSelf(ui.Stretch).Children(func() {
			ui.Row(k).Gap(6).AlignItems(ui.Center).Children(func() {
				ui.Text(k, head).FontSize(13).TextColor(t.TextMuted)
				ic := icChevron
				if *open {
					ic = icChevDown
				}
				ui.Icon(k, ic).Width(13).Height(13).TextColor(t.TextMuted)
			})
			if !*open {
				last := tools[len(tools)-1]
				ui.Text(k, toolLine(last)).FontSize(12).Font(mono).TextColor(fade(t.TextMuted, 170)).NoWrap().Ellipsis("…")
			}
		})
		if b.Clicked() {
			*open = !*open
		}
		if !*open {
			return
		}
		ui.Column(k).Gap(8).PaddingStart(12).Children(func() {
			for _, it := range tools {
				kk := k.Key(it.ID)
				ui.Column(kk).Gap(4).Children(func() {
					a.sel(ui.Text(kk, toolLine(it)).FontSize(12).Font(mono).TextColor(t.Text))
					if it.Out != "" {
						a.sel(ui.Text(kk, it.Out).FontSize(11).Font(mono).TextColor(t.TextMuted).MaxLines(14)).
							Padding(8).Radius(6).Background(panelBg)
					}
				})
			}
		})
	})
}

// liveLine is the running turn's state under the chat, with Stop.
func (a *App) liveLine(c *ui.Context) {
	t := c.Theme()
	g := a.selected.Group
	ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
		col := a.phaseColor(t, g)
		spinner(c, "live/spin", 14, col, true)
		ui.Text(c, a.ActivityText(g)).FontSize(13).TextColor(t.TextMuted).NoWrap().Ellipsis("…").Shrink(1)
		b := ui.ButtonBase(c.Key("live/stop")).Label("Interrupt").PaddingX(8).PaddingY(2).Radius(6).Children(func() {
			ui.Text(c, "Stop").FontSize(12).Bold()
		})
		if b.Hovered() {
			b.Background(t.SurfaceHover)
		}
		if b.Clicked() {
			a.interrupt()
		}
	})
}

// composerCard is the message box: the draft, then attach, the model and
// the round send button. Enter sends (steers a running turn), Shift+Enter
// breaks the line, as in composer.
func (a *App) composerCard(c *ui.Context) {
	t := c.Theme()
	running := a.running()
	a.attachChip(c, false)
	ui.Column(c).Radius(16).Border(1, t.Border).Background(ui.Hex("#121212")).PaddingX(14).PaddingY(10).Gap(6).Children(func() {
		ph := "Ask anything"
		if running {
			ph = "Steer the running turn"
		}
		ta := ui.TextAreaBase(c.Key("draft"), &a.draft).Placeholder(ph).Label("Message").Lines(1, 10).PaddingY(4).
			Disabled(!a.hasSel)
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
		ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
			if a.picker != nil && a.hasSel && iconButtonMin(c, "attach", "Attach", "Attach an image", icAttach, false, a.touchMin()) {
				a.pick()
			}
			ui.Spacer(c)
			if g := a.group(a.selected.Group); a.hasSel && g != nil && g.Model != "" {
				ui.Text(c, g.Model).FontSize(12).TextColor(t.TextMuted).NoWrap()
			}
			if running {
				if iconButtonMin(c, "interrupt", "Interrupt", "Stop the running turn", icStop, false, a.touchMin()) {
					a.interrupt()
				}
			}
			label := "Send"
			if running {
				label = "Steer"
			}
			ok := a.canSubmit()
			sz := max(30, a.touchMin())
			b := ui.ButtonBase(c.Key("send")).Label(label).Tooltip(label + " (Enter)").Width(sz).Height(sz).Radius(sz / 2).
				Justify(ui.Center).AlignItems(ui.Center).Disabled(!ok).Children(func() {
				col := t.AccentText
				ui.Icon(c, icSend).Width(16).Height(16).TextColor(col)
			})
			if ok {
				b.Background(t.Accent)
			} else {
				b.Background(t.SurfacePressed)
			}
			if b.Clicked() {
				a.submit()
			}
		})
	})
}

// ---- right panel ----

func (a *App) rightPanel(c *ui.Context) {
	t := c.Theme()
	ch := a.current()
	ui.Scroll(c.Key("panel")).Width(290).PaddingX(12).PaddingY(4).Children(func() {
		ui.Column(c).Radius(12).Border(1, t.Border).Background(panelBg).Padding(12).Gap(12).Children(func() {
			// Session.
			ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
				ui.Icon(c, icGroup).Width(15).Height(15).TextColor(t.TextMuted)
				ui.Text(c, a.selected.String()).FontSize(13).NoWrap().Ellipsis("…").Shrink(1)
			})
			if g := a.group(a.selected.Group); g != nil {
				state := "stopped"
				if g.Running {
					state = "running"
				}
				panelRow(c, "model", g.Model)
				panelRow(c, "vm", state)
				if ch != nil && ch.hasUse {
					panelRow(c, "usage", CtxChip(ch.usage))
				}
			}
			divider(c)

			// Lineage: what this session started, and the fleet under main.
			a.lineage(c)

			if ch != nil && ch.hasStats {
				divider(c)
				s := ch.stats
				sectionHead(c, "This session")
				ui.Row(c).Gap(14).Wrap().Children(func() {
					a.meter(c, "ctx", s.Ctx, false)
					a.meter(c, "cache", s.Cache, true)
				})
				sectionHead(c, "VM")
				ui.Row(c).Gap(14).Wrap().Children(func() {
					a.meter(c, "cpu", s.CPU, false)
					a.meter(c, "mem", s.Mem, false)
					a.meter(c, "space", s.Space, false)
				})
				if s.RL5h >= 0 || s.RL7d >= 0 {
					sectionHead(c, "Account")
					ui.Row(c).Gap(14).Wrap().AlignItems(ui.Center).Children(func() {
						a.meter(c, "5h", s.RL5h, false)
						a.meter(c, "7d", s.RL7d, false)
						if s.RL5hEnds > 0 {
							if left := time.Unix(s.RL5hEnds, 0).Sub(a.now()); left > 0 {
								ui.Text(c, "↻ "+fmtElapsed(left)).FontSize(11).Font(mono).TextColor(t.TextMuted).
									Tooltip("the 5h window resets in")
							}
						}
					})
				}
			}
		})
	})
}

func (a *App) lineage(c *ui.Context) {
	t := c.Theme()
	sn := a.node(a.selected)
	type row struct {
		icon    *ui.SVG
		name    string
		right   string
		working bool
		tip     string
		pick    *Ref
	}
	var rows []row
	if sn != nil {
		for _, gl := range sn.s.Goals {
			rows = append(rows, row{icon: icGoal, name: gl.Name, right: fmt.Sprintf("%d/%d", gl.Iteration, gl.Max),
				working: gl.Status == "running" || gl.Status == "planning", tip: "goal · " + gl.Status})
		}
		for _, j := range sn.s.Jobs {
			rows = append(rows, row{icon: icJob, name: j.Cmd, right: j.Status, working: j.Status == "running", tip: "job " + j.ID})
		}
	}
	if a.selected.Group == "main" {
		for _, g := range a.groups {
			if g.g.Name == "main" {
				continue
			}
			ref := Ref{Group: g.g.Name}
			right := "idle"
			if b := a.treeBusy(g.g.Name); b != "" {
				right = b
			} else if !g.g.Running {
				right = "stopped"
			}
			rows = append(rows, row{icon: icGroup, name: g.g.Name, right: right, working: a.Working(g.g.Name), tip: "peer group", pick: &ref})
		}
	}
	running := 0
	for _, r := range rows {
		if r.working {
			running++
		}
	}
	head := "Lineage"
	if running > 0 {
		head += fmt.Sprintf(" · %d running", running)
	}
	sectionHead(c, head)
	if len(rows) == 0 {
		ui.Text(c, "no goals, jobs or peers").FontSize(12).TextColor(fade(t.TextMuted, 160))
		return
	}
	for i, r := range rows {
		b := ui.ButtonBase(c.Key(fmt.Sprintf("lin/%d", i))).Label(r.name).Tooltip(r.tip).Gap(8).PaddingY(3).Radius(6).
			AlignItems(ui.Center).Children(func() {
			if r.working {
				spinner(c, fmt.Sprintf("linspin/%d", i), 14, t.Warning, true)
			} else {
				ui.Icon(c, r.icon).Width(14).Height(14).TextColor(t.TextMuted)
			}
			ui.Text(c, r.name).FontSize(13).NoWrap().Ellipsis("…").Shrink(1).Grow(1)
			ui.Text(c, r.right).FontSize(11).Font(mono).TextColor(t.TextMuted).NoWrap()
		})
		if r.pick != nil && b.Clicked() {
			a.Select(*r.pick)
		}
	}
}

func sectionHead(c *ui.Context, s string) {
	ui.Text(c, s).FontSize(11).TextColor(c.Theme().TextMuted)
}

func panelRow(c *ui.Context, k, v string) {
	t := c.Theme()
	ui.Row(c).Gap(8).Children(func() {
		ui.Text(c, k).FontSize(12).TextColor(t.TextMuted).Width(52)
		ui.Text(c, v).FontSize(12).NoWrap().Ellipsis("…").Shrink(1)
	})
}

func divider(c *ui.Context) {
	ui.Box(c).Height(1).Background(c.Theme().Border)
}

// theme is koTheme, made once.
var theme = koTheme()

// toolLine is a tool call as one line: "tool bash: go run ./backtest".
func toolLine(it *item) string { return fmt.Sprintf("tool %s: %s", it.Name, it.Summary) }

// zoomChips is the footer's "- 100% +": out, reset (the percentage), in;
// ctrl + - 0 and pinching zoom too. hmin makes them finger tall.
func (a *App) zoomChips(c *ui.Context, hmin float32) {
	t := c.Theme()
	chip := func(key, text, label, tip string, fn func()) {
		b := ui.ButtonBase(c.Key(key)).Label(label).Tooltip(tip).PaddingX(5).MinHeight(hmin).MinWidth(hmin).
			Radius(5).Justify(ui.Center).AlignItems(ui.Center).Children(func() {
			ui.Text(c, text).FontSize(11).Font(mono).TextColor(t.TextMuted)
		})
		if b.Hovered() {
			b.Background(t.SurfaceHover)
		}
		if b.Clicked() {
			fn()
		}
	}
	chip("zoom/out", "-", "Zoom out", "Zoom out (ctrl -)", a.zoom.Out)
	chip("zoom/reset", a.zoom.Percent(), "Reset zoom", "Reset zoom (ctrl 0)", a.zoom.Reset)
	chip("zoom/in", "+", "Zoom in", "Zoom in (ctrl +)", a.zoom.In)
}

// touchMin is the least size of a button: a finger on the phone, else 0.
func (a *App) touchMin() float32 {
	if a.mobile {
		return TouchTarget
	}
	return 0
}
