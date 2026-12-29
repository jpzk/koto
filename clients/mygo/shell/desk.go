package shell

// desk.go is the desktop layout, after the orchestrator apps (T3 Code): a
// sidebar with the session tree, a top bar with the breadcrumb and the panel
// toggles, the chat in a centered column with each turn's tool calls
// folded, a composer card, and a right panel with the session's lineage
// (goals, jobs, peer groups) and its usage. The terminal opens below the
// chat.

import (
	"fmt"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/egoist/mygo/ui"

	"koto/clients/mygo/backend"
)

const colW = 760 // the chat column's width at most

// The operator palette: the only hex colours in the shell. Pages and
// surfaces are near-black and flat; body text stays near-white; the six
// accents carry meaning, and a fill of one carries ink text.
var (
	colBg      = ui.Hex("#0F0F0F") // the page
	colPanel   = ui.Hex("#161616") // sidebar, panel, dialogs
	colSurface = ui.Hex("#1A1A1A") // cards, composer, a row under the pointer
	colRaised  = ui.Hex("#202020") // a selected row
	colPressed = ui.Hex("#262626")
	colText    = ui.Hex("#ECECEC") // body text
	colMuted   = ui.Hex("#8B8B8B") // secondary text

	colLavender      = ui.Hex("#D6ADF2") // accent: selection, send, unread, you
	colLavenderHover = ui.Hex("#E2C4F6")
	colLavenderPress = ui.Hex("#C796EA")
	colGreen         = ui.Hex("#61C985") // success, running
	colAmber         = ui.Hex("#E3B866") // warning, a decision, waiting
	colBlue          = ui.Hex("#74B9FF") // links, info
	colCoral         = ui.Hex("#EE9A7D") // danger, stopped, error
	colMint          = ui.Hex("#8FD4A4") // done, settled

	colInk       = ui.Hex("#141414")         // text on an accent fill
	colInkMuted  = ui.RGBA(20, 20, 20, 0.68) // secondary text on an accent fill
	colBadgeFill = ui.RGBA(20, 20, 20, 0.10) // a badge inside an accent fill

	colTermBg = ui.Hex("#16181D") // the shared terminal's grid
	colTermFg = ui.Hex("#D8DEE9")
)

// koTheme is the near-black theme of both layouts.
func koTheme() *ui.Theme {
	t := ui.DarkTheme()
	t.Background = colBg
	t.Surface = colSurface
	t.SurfaceHover = colRaised
	t.SurfacePressed = colPressed
	t.Border = ui.Color{} // flat: no hairlines anywhere, surfaces part by fill
	t.Text = colText
	t.TextMuted = colMuted
	t.Accent = colLavender
	t.AccentHover = colLavenderHover
	t.AccentPressed = colLavenderPress
	t.AccentText = colInk
	t.Warning = colAmber
	t.Success = colGreen
	t.Danger = colCoral
	t.Selection = ui.RGBA(214, 173, 242, 0.30) // lavender
	t.Focus = ui.RGBA(255, 255, 255, 0.25)
	t.Scrollbar = ui.RGBA(255, 255, 255, 0.18)
	t.Radius = 8
	return t
}

var (
	// Flat: the page is the darkest; raised surfaces step up from it.
	sideBg  = colPanel
	ink     = colInk // text on accent, warning and status fills
	panelBg = colPanel
	selBg   = colRaised  // a selected row
	hoverBg = colSurface // a row under the pointer
	info    = colBlue    // links and where-to-go text
	settled = colMint    // done: a met goal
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
				if a.inboxOpen {
					// In place of the chat, its terminal and its panel; an
					// open terminal stays attached underneath.
					a.inboxCenter(c)
					return
				}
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
				if a.panelOpen && a.hasSel {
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
	return iconButtonEl(c, key, label, tip, ic, on, min).Clicked()
}

// iconButtonEl is the element of iconButtonMin.
func iconButtonEl(c *ui.Context, key, label, tip string, ic *ui.SVG, on bool, min float32) ui.Element {
	t := c.Theme()
	sz := max(btnH, min)
	b := ui.ButtonBase(c.Key(key)).Radius(radS).Label(label).Tooltip(tip).Width(sz).Height(sz).Shrink(0).
		Justify(ui.Center).AlignItems(ui.Center).Children(func() {
		col := t.TextMuted
		if on {
			col = t.Text
		}
		ui.Icon(c, ic).Width(iconM).Height(iconM).TextColor(col)
	})
	if on || b.Hovered() {
		b.Background(t.SurfaceHover)
	}
	return b
}

// ---- top bar ----

// topBar is the title, one short status and the panel toggles. The group
// shows only while the sidebar, whose selected row has it, is hidden.
func (a *App) topBar(c *ui.Context) {
	t := c.Theme()
	ui.Row(c).Height(headerH).PaddingStart(edge).PaddingEnd(edge - (btnH-iconM)/2).Gap(sp1).AlignItems(ui.Center).Children(func() {
		if a.hideSide && iconButton(c, "top/side", "Show sidebar", "Show the sessions", icSidebar, false) {
			a.hideSide = false
		}
		if a.inboxOpen {
			a.inboxBar(c)
			return
		}
		if a.hasSel {
			a.mark("top/head", ui.Row(c).Gap(sp4).AlignItems(ui.Center).Grow(1).Shrink(1).MinWidth(0).PaddingEnd(sp4)).Children(func() {
				a.mark("top/title", ui.Text(c, a.sessionTitle(a.selected)).FontSize(txtL).Bold().SingleLine().Shrink(1).MinWidth(0).MaxWidth(titleMax)).Tooltip(a.sessionTitle(a.selected))
				if a.hideSide {
					ui.Text(c, a.selected.Group).FontSize(txtS).TextColor(t.TextMuted).NoWrap().Shrink(0)
				}
				a.headerStatus(c)
			})
		} else {
			ui.Text(c, "koto").FontSize(txtL).Bold()
			ui.Spacer(c)
		}
		a.inboxButton(c, "top/inbox", 0)
		if a.CanShell() && a.hasSel && iconButton(c, "top/term", "Terminal", "The shared terminal of this session ("+backend.TmuxSession(a.selected.Session)+")", icTerminal, a.termOpen) {
			a.ToggleShell()
			a.termFocus = a.termOpen
		}
		if a.hasSel {
			a.moreButton(c)
		}
		if a.hasSel && iconButton(c, "top/panel", "Context panel", "Show or hide the context and lineage of this session", icPanel, a.panelOpen) {
			a.panelOpen = !a.panelOpen
		}
	})
}

// ---- sidebar ----

// card is one session as the list shows it.
type card struct {
	s       *sessionNode
	title   string
	last    float64
	working bool // its own turn runs (SessState.Turn)
	kids    bool // a goal it set moves (SessState.Goal)
	st      SessState
}

func (a *App) cardOf(s *sessionNode) card {
	st := a.State(s.ref)
	return card{s: s, title: a.sessionTitle(s.ref), last: st.Last, working: st.Turn, kids: st.Goal, st: st}
}

// cards are the sessions a search shows, all of them without one: flat, at
// work first, then the most recent; main's default session leads its peers.
func (a *App) cards() []card {
	var out []card
	q := strings.ToLower(strings.TrimSpace(a.search))
	for _, g := range a.groups {
		for _, s := range g.sessions {
			if s.s.Gone {
				continue
			}
			cd := a.cardOf(s)
			if q != "" && !strings.Contains(strings.ToLower(cd.title+" "+s.ref.String()), q) {
				continue
			}
			out = append(out, cd)
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		wi, wj := out[i].st.Working(), out[j].st.Working()
		if wi != wj {
			return wi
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
	const iconEnd = edge - (btnH-iconM)/2 // a header icon's glyph ends on the edge
	ui.Column(c).Width(a.sidebarW).Shrink(0).Background(sideBg).Children(func() {
		ui.Row(c).Height(headerH).PaddingStart(edge).PaddingEnd(iconEnd).Gap(sp2).AlignItems(ui.Center).Children(func() {
			ui.Text(c, "koto").FontSize(txtL).Bold()
			ui.Text(c, "web").FontSize(txtL).TextColor(t.TextMuted)
			ui.Spacer(c)
			if iconButton(c, "side/hide", "Hide sidebar", "Hide the sessions", icSidebar, false) {
				a.hideSide = true
			}
		})
		a.searchField(c, "search")
		ui.Box(c).Height(sp1)
		list := ui.Scroll(c.Key("cards")).Grow(1).PaddingX(listInset).PaddingY(sp1).AlignItems(ui.Stretch).Children(func() {
			if !a.loaded {
				ui.Text(c, "connecting…").FontSize(txtS).TextColor(t.TextMuted).Padding(sp2, rowPad)
			}
			a.sessionList(c)
		})
		a.holdList(c, list)
		a.mark("footer", ui.Row(c).Height(headerH).PaddingStart(edge).PaddingEnd(iconEnd).Gap(sp2).AlignItems(ui.Center).Children(func() {
			a.linkState(c, txtS)
			if a.logout != nil && iconButton(c, "side/logout", "Log out", "Log out", icLogout, false) {
				a.logout()
			}
		}))
	})
}

// linkState is the connection: a dot and the state.
func (a *App) linkState(c *ui.Context, size float32) {
	t := c.Theme()
	col := t.Success
	if a.link != "bridge connected" && a.link != "mock backend" {
		col = t.Warning
	}
	dot(c, col)
	ui.Text(c, a.link).FontSize(size).TextColor(t.TextMuted).SingleLine().Grow(1).Shrink(1).MinWidth(0)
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
// the bridge says, else its name; a default session goes by its group, or
// every group's would look alike.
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
	if sessionName(ref.Session) == "default" {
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
		a.settleImages(c, ch, &a.deskChat)
		a.deskChat.beforeLog(logSig(ch))
		a.deskChat.track(ui.Scroll(c.Key("chat")).Grow(1).Children(func() {
			ui.Column(c).MaxWidth(colW).FillWidth().AlignSelf(ui.Center).PaddingX(sp6).PaddingY(sp4).Gap(sp4).
				Children(func() { a.turnLog(c, ch) })
		}))
		ui.Column(c).MaxWidth(colW).FillWidth().AlignSelf(ui.Center).PaddingX(sp6).PaddingY(sp3).
			Children(func() { a.errLine(c); a.queueList(c, ch); a.composerCard(c); a.usageStrip(c) })
	})
	a.takeDrops(col)
}

// errLine is the last backend error, above the composer.
func (a *App) errLine(c *ui.Context) {
	if a.errText == "" {
		return
	}
	ui.Text(c, "error: "+a.errText).FontSize(txtS).TextColor(c.Theme().Danger).PaddingX(sp1).PaddingY(sp1)
}

// turnLog is the chat: the user's messages as bubbles on the right, the
// replies as text, each run of tool calls folded into one line.
func (a *App) turnLog(c *ui.Context, ch *chat) {
	t := c.Theme()
	if ch == nil {
		ui.Column(c).PaddingY(80).AlignItems(ui.Center).Gap(sp2).Children(func() {
			ui.Text(c, "koto").FontSize(txtXL).Bold()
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
			ui.Column(k).Gap(sp3).Children(func() { a.blocks(k, ParseChat(body), it) })
		default:
			a.prose(k, a.sel(ui.RichText(k).FontSize(txtS).TextColor(t.TextMuted)), shownText(it))
		}
	}
	end := 0.0
	if !a.running() {
		end = -1
	}
	flush(end)
	a.loadImages()
	if a.running() {
		a.liveLine(c)
	}
	a.startingBubble(c, ch)
}

func (a *App) bubble(c *ui.Context, it *item) {
	t := c.Theme()
	ui.Column(c).Gap(sp1).AlignItems(ui.Stretch).Children(func() {
		ui.Row(c).Justify(ui.End).Children(func() {
			ui.Column(c).MaxWidthPercent(80).PaddingX(sp4).PaddingY(sp3).Radius(radL).Background(t.Surface).
				Gap(sp2).Children(func() {
				if it.ImageMime != "" {
					a.thumbView(c, it)
				}
				text, at, placed := splitPlace(shownText(it))
				if text != "" || !placed {
					a.prose(c, a.sel(ui.RichText(c).FontSize(a.metrics().body).LineHeight(bodyLine)), text)
				}
				if placed {
					a.placeBlock(c, at)
				}
			})
		})
		// The phone shows when it was sent under it, as T3's thread does.
		if a.mobile && it.TS > 0 {
			ui.Row(c.Key("ts/" + it.ID)).Justify(ui.End).PaddingX(sp1).Children(func() {
				ui.Text(c, msgClock(a.now(), it.TS)).FontSize(txtS).TextColor(t.TextMuted)
			})
		}
	})
}

// msgClock is a message's time: "14:05" today, "Mon 14:05" this week,
// else "Dec 3 14:05".
func msgClock(now time.Time, ts float64) string {
	at := time.Unix(0, int64(ts*1e9)).In(now.Location())
	switch {
	case at.YearDay() == now.YearDay() && at.Year() == now.Year():
		return at.Format("15:04")
	case now.Sub(at) < 6*24*time.Hour:
		return at.Format("Mon 15:04")
	}
	return at.Format("Jan 2 15:04")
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
	ui.Column(k).Gap(sp2).Children(func() {
		// The head, and while folded the last call, open and close it.
		b := ui.ButtonBase(k.Key("head")).Label(head).Column().Gap(sp1).PaddingY(2).AlignItems(ui.Start).AlignSelf(ui.Stretch).Children(func() {
			ui.Row(k).Gap(sp2).AlignItems(ui.Center).Children(func() {
				ui.Text(k, head).FontSize(txtM).TextColor(t.TextMuted)
				ic := icChevron
				if *open {
					ic = icChevDown
				}
				ui.Icon(k, ic).Width(iconS).Height(iconS).TextColor(t.TextMuted)
			})
			if !*open {
				last := tools[len(tools)-1]
				ui.Text(k, toolLine(last)).FontSize(txtS).Font(mono).TextColor(fade(t.TextMuted, 170)).SingleLine()
			}
		})
		if b.Clicked() {
			*open = !*open
		}
		if !*open {
			return
		}
		ui.Column(k).Gap(sp2).PaddingStart(sp3).Children(func() {
			for _, it := range tools {
				kk := k.Key(it.ID)
				ui.Column(kk).Gap(sp1).Children(func() {
					a.sel(a.codeText(kk.Key("line"), toolLine(it)).TextColor(t.Text))
					if it.Out != "" {
						a.sel(a.codeText(kk.Key("out"), it.Out).TextColor(t.TextMuted).MaxLines(14)).
							Padding(sp2, sp3).Radius(radS).Background(panelBg)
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
	ui.Row(c).Gap(sp2).AlignItems(ui.Center).Children(func() {
		col := a.phaseColor(t, g)
		doing := a.ActivityText(g)
		if doing == "idle" { // the turn runs, the daemon has no word on what it does
			doing = "working"
		}
		spinner(c, "live/spin", 14, col, true)
		ui.Text(c, doing).FontSize(txtM).TextColor(t.TextMuted).SingleLine().Shrink(1)
		b := ui.ButtonBase(c.Key("live/stop")).Label("Interrupt").PaddingX(sp2).MinHeight(a.touchMin()).AlignItems(ui.Center).PaddingY(2).Radius(radS).Children(func() {
			ui.Text(c, "Stop").FontSize(txtS).Bold()
		})
		if b.Hovered() {
			b.Background(t.SurfaceHover)
		}
		if a.keepKeyboard(c, "stop", b).Clicked() {
			a.interrupt()
		}
	})
}

// composerCard is the message box: the draft, then attach, the model and
func (a *App) composerCard(c *ui.Context) {
	t := c.Theme()
	running := a.running()
	a.attachChip(c, false)
	a.placeChip(c)
	if a.mobile {
		a.composerPill(c, running)
		return
	}
	ui.Column(c.Key("card")).Radius(radL).Background(t.Surface).PaddingX(sp4).PaddingY(sp3).Gap(sp2).Children(func() {
		a.draftBox(c, running).PaddingY(sp1)
		a.attachMenuRow(c)
		ui.Row(c).Gap(sp2).AlignItems(ui.Center).Children(func() {
			a.attachButton(c, icAttach)
			ui.Spacer(c)
			a.modelLabel(c)
			a.sendButtons(c, running)
		})
	})
}

// composerPill is the phone's message box, after T3's: one rounded pill,
// "+" (attach) on the left, the draft, then the model and send.
func (a *App) composerPill(c *ui.Context, running bool) {
	t := c.Theme()
	ui.Column(c.Key("pill")).Radius(24).Background(t.Surface).PaddingX(sp1).PaddingY(2).Gap(sp1).Children(func() {
		a.attachMenuRow(c)
		// Keyed, as the pill and what holds it are: a row coming or going
		// above would else make the draft another element, without the focus.
		ui.Row(c.Key("pill/row")).Gap(sp1).AlignItems(ui.Center).Children(func() {
			a.attachButton(c, icPlus)
			a.draftBox(c, running).Grow(1).Shrink(1).PaddingY(10).MinHeight(TouchTarget)
			a.modelLabel(c)
			a.sendButtons(c, running)
		})
	})
}

// draftBox is the draft. Enter sends (steers a running turn), Shift+Enter
// breaks the line.
func (a *App) draftBox(c *ui.Context, running bool) ui.Element {
	ph := "Ask anything"
	if running {
		ph = "Steer the running turn"
		if a.mobile {
			ph = "Steer" // the narrow box cuts more
		}
	}
	ta := ui.TextAreaBase(c.Key("draft"), &a.draft).Placeholder(ph).Label("Message").Lines(1, 10).FontSize(a.metrics().body).LineHeight(bodyLine).
		Disabled(!a.hasSel)
	a.composerBox = ta.Bounds()
	if a.caretEnd {
		n := utf8.RuneCountInString(a.draft)
		ta.SetTextSelection(n, n)
		a.caretEnd = false
	}
	if a.focusDraft {
		a.focusDraft = false
		ta.Focus()
	}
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
	return ta
}

// hasAttachMenu: "attach" has more to offer than the file dialog.
func (a *App) hasAttachMenu() bool { return a.locate != nil || a.camera != nil && a.mobile }

// attachMenuRow is the choice of file, camera (phone) or location once
// "attach" is hit.
func (a *App) attachMenuRow(c *ui.Context) {
	if !a.attachMenu || !a.hasAttachMenu() {
		return
	}
	ui.Row(c).Gap(sp2).Wrap().Padding(sp1, sp2, 0, sp2).Children(func() {
		if a.picker != nil && a.keepKeyboard(c, "file", ui.Button(c.Key("att/file"), "Photo or file").Label("Photo or file").MinHeight(a.touchMin())).Clicked() {
			a.pickWith(a.picker)
		}
		if a.camera != nil && a.mobile && a.keepKeyboard(c, "camera", ui.Button(c.Key("att/cam"), "Camera").Label("Camera").MinHeight(a.touchMin())).Clicked() {
			a.pickWith(a.camera)
		}
		if a.locate != nil && a.keepKeyboard(c, "location", ui.Button(c.Key("att/loc"), "Location").Label("Location").MinHeight(a.touchMin())).Clicked() {
			a.askPlace()
		}
	})
}

func (a *App) attachButton(c *ui.Context, ic *ui.SVG) {
	tip := "Attach an image"
	if a.locate != nil {
		tip = "Attach an image or your location"
	}
	if (a.picker != nil || a.locate != nil) && a.hasSel && a.keepKeyboard(c, "attach", iconButtonEl(c, "attach", "Attach", tip, ic, false, a.touchMin())).Clicked() {
		if a.hasAttachMenu() {
			a.attachMenu = !a.attachMenu
		} else {
			a.pick()
		}
	}
}

// modelLabel is the group's model, display only: the backend contract
// has no way to switch it.
func (a *App) modelLabel(c *ui.Context) {
	if g := a.group(a.selected.Group); a.hasSel && g != nil && g.Model != "" {
		ui.Text(c, g.Model).FontSize(txtS).TextColor(c.Theme().TextMuted).SingleLine().Shrink(1)
	}
}

// sendButtons is Interrupt while a turn runs, then the round send, steer or
// (with an image while a turn runs) queue.
func (a *App) sendButtons(c *ui.Context, running bool) {
	t := c.Theme()
	if running {
		if a.keepKeyboard(c, "interrupt", iconButtonEl(c, "interrupt", "Interrupt", "Stop the running turn", icStop, false, a.touchMin())).Clicked() {
			a.interrupt()
		}
	}
	label, tip := "Send", "Send"
	if running {
		label, tip = "Steer", "Steer the running turn"
		if a.attach != nil { // an image cannot steer
			label, tip = "Queue", "Send when the running turn is done"
		}
	}
	ok := a.canSubmit()
	sz := max(btnH, a.touchMin())
	b := ui.ButtonBase(c.Key("send")).Label(label).Tooltip(tip + " (Enter)").Width(sz).Height(sz).Radius(sz / 2).
		Justify(ui.Center).AlignItems(ui.Center).Disabled(!ok).Children(func() {
		ui.Icon(c, icSend).Width(iconM).Height(iconM).TextColor(t.AccentText)
	})
	if ok {
		b.Background(t.Accent)
	} else {
		b.Background(t.SurfacePressed)
	}
	if a.keepKeyboard(c, "send", b).Clicked() {
		a.submit()
	}
}

// panelRow is a line of the info card: a muted key and its value.
func panelRow(c *ui.Context, k, v string) { panelRowEl(c, k, func() { panelVal(c, v) }) }

func panelVal(c *ui.Context, v string) ui.Element {
	return ui.Text(c, v).FontSize(txtS).SingleLine().Shrink(1).MinWidth(0)
}

func panelRowEl(c *ui.Context, k string, val func()) {
	ui.Row(c).MinHeight(20).Gap(sp2).AlignItems(ui.Center).Children(func() {
		ui.Text(c, k).FontSize(txtS).TextColor(c.Theme().TextMuted).Width(64).NoWrap()
		val()
	})
}

// theme is koTheme, made once.
var theme = koTheme()

// toolLine is a tool call as one line: "tool bash: go run ./backtest".
func toolLine(it *item) string { return fmt.Sprintf("tool %s: %s", it.Name, it.Summary) }

// touchMin is the least size of a button: a finger on the phone, else 0.
func (a *App) touchMin() float32 {
	if a.mobile {
		return TouchTarget
	}
	return 0
}

// ModelEffort is a group's model and reasoning effort as a row shows
// them, "claude-opus-5 · high"; the model alone when no effort is set
// (never a made-up default), "" when neither is known.
func ModelEffort(g *backend.Group) string {
	if g == nil {
		return ""
	}
	switch {
	case g.Model != "" && g.Effort != "":
		return g.Model + " · " + g.Effort
	case g.Effort != "":
		return g.Effort
	}
	return g.Model
}
