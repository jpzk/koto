package shell

// desk.go is the desktop layout, after the orchestrator apps (T3 Code): a
// sidebar of session cards, a top bar with the breadcrumb and the panel
// toggles, the chat in a centered column with each turn's tool calls
// folded, a composer card, and a right panel with the session's lineage
// (goals, jobs, peer groups) and its gauges. The terminal opens below the
// chat.

import (
	"fmt"
	"sort"
	"strings"
	"time"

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
		if a.inboxOpen {
			a.inboxBar(c)
			return
		}
		if a.hasSel {
			ui.Text(c, a.selected.Group).FontSize(13).TextColor(t.TextMuted).NoWrap()
			ui.Text(c, "/").FontSize(13).TextColor(t.TextMuted)
			ui.Text(c, a.sessionTitle(a.selected)).FontSize(13).Bold().SingleLine().Shrink(1)
		} else {
			ui.Text(c, "koto").FontSize(13).Bold()
		}
		ui.Spacer(c)
		if a.hasSel {
			a.headerStatus(c, a.current(), false)
		}
		a.inboxButton(c, "top/inbox", 0)
		if a.CanShell() && a.hasSel && iconButton(c, "top/term", "Terminal", "The shared terminal of this session ("+backend.TmuxSession(a.selected.Session)+")", icTerminal, a.termOpen) {
			a.ToggleShell()
			a.termFocus = a.termOpen
		}
		if a.hasSel && iconButton(c, "top/panel", "Context panel", "Show or hide the context and lineage of this session", icPanel, a.panelOpen) {
			a.panelOpen = !a.panelOpen
		}
	})
}

// ---- sidebar ----

// card is one session in the sidebar.
type card struct {
	s       *sessionNode
	title   string
	last    float64
	working bool // its own turn runs (SessState.Turn)
	kids    bool // a goal it set moves (SessState.Goal)
	st      SessState
}

func (a *App) cards() []card {
	var out []card
	q := strings.ToLower(strings.TrimSpace(a.search))
	// A goal's session (goal-<name>) hangs under the session that set the
	// goal, so it is not a card of its own; a search lists everything flat.
	child := map[Ref]bool{}
	if q == "" {
		for _, g := range a.groups {
			for _, s := range g.sessions {
				for _, gl := range s.s.Goals {
					if r := (Ref{Group: s.ref.Group, Session: "goal-" + gl.Name}); r != s.ref {
						child[r] = true
					}
				}
			}
		}
	}
	for _, g := range a.groups {
		for _, s := range g.sessions {
			if child[s.ref] || (a.groupOnly != "" && s.ref.Group != a.groupOnly) {
				continue
			}
			st := a.State(s.ref)
			cd := card{s: s, title: a.sessionTitle(s.ref), last: st.Last, working: st.Turn, kids: st.Goal, st: st}
			if q != "" && !strings.Contains(strings.ToLower(cd.title+" "+s.ref.String()), q) {
				continue
			}
			out = append(out, cd)
		}
	}
	// Working first, then the most recent; main's default session leads
	// its peers, as the root of the fleet.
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
	cards := a.cards()
	ui.Column(c).Width(a.sidebarW).Background(sideBg).Children(func() {
		ui.Row(c).Height(46).PaddingStart(14).PaddingEnd(8).Gap(8).AlignItems(ui.Center).Children(func() {
			ui.Text(c, "koto").FontSize(15).Bold()
			ui.Text(c, "web").FontSize(15).TextColor(t.TextMuted)
			ui.Spacer(c)
			if iconButton(c, "side/hide", "Hide sidebar", "Hide the sessions", icSidebar, false) {
				a.hideSide = true
			}
		})
		ui.Row(c).PaddingX(10).PaddingY(4).Children(func() {
			ui.SearchField(c.Key("search"), &a.search).Placeholder("Search").Label("Search sessions").Grow(1)
		})
		a.groupFilter(c, "side/", 0)
		ui.Scroll(c.Key("cards")).Grow(1).PaddingX(6).PaddingY(6).Gap(2).Children(func() {
			if !a.loaded {
				ui.Text(c, "connecting…").FontSize(12).TextColor(t.TextMuted).Padding(8)
			}
			a.buckets(c, cards, false)
		})
		ui.Row(c).PaddingX(10).PaddingY(8).Gap(6).AlignItems(ui.Center).Children(func() {
			dot := t.Success
			if a.link != "bridge connected" && a.link != "mock backend" {
				dot = t.Warning
			}
			ui.Box(c).Width(7).Height(7).Radius(4).Background(dot)
			ui.Text(c, a.link).FontSize(11).TextColor(t.TextMuted).SingleLine().Shrink(1)
			ui.Spacer(c)
			if a.logout != nil && iconButton(c, "side/logout", "Log out", "Log out", icLogout, false) {
				a.logout()
			}
		})
	})
}

func (a *App) sessionCard(c *ui.Context, cd card, mobile bool) {
	t := c.Theme()
	s := cd.s
	sel := a.hasSel && a.selected == s.ref && !a.inboxOpen
	b := ui.ButtonBase(c.Key("card/" + s.ref.String())).Label(SessionLabel(s.s)).Column(). // the label tests click
												PaddingX(10).PaddingY(7).Gap(2).Radius(8).AlignItems(ui.Stretch).Children(func() {
		ui.Row(c).Gap(6).AlignItems(ui.Center).Children(func() {
			ui.Text(c, s.ref.Group).FontSize(11).TextColor(t.TextMuted).NoWrap()
			if me := ModelEffort(a.group(s.ref.Group)); me != "" {
				ui.Text(c, me).FontSize(10).TextColor(fade(t.TextMuted, 200)).SingleLine().Shrink(1)
			}
			if g := a.group(s.ref.Group); g != nil && !g.Running {
				ui.Text(c, "VM stopped").FontSize(10).TextColor(t.Danger).NoWrap()
			}
			ui.Spacer(c)
			if s.s.Unread > 0 {
				ui.Text(c, fmt.Sprint(s.s.Unread)).FontSize(10).Bold().TextColor(t.AccentText).
					Background(t.Accent).PaddingX(5).Radius(8)
			}
			a.statusChip(c, cd)
		})
		ui.Text(c, cd.title).FontSize(13).SingleLine()
		ui.Row(c).Gap(6).AlignItems(ui.Center).Children(func() {
			ui.Text(c, s.ref.String()).FontSize(11).TextColor(t.TextMuted).SingleLine().Shrink(1)
			ui.Spacer(c)
			modeChip(c, s.s.Mode)
			model := ""
			if g := a.group(s.ref.Group); g != nil {
				model = g.Model
			}
			ui.Icon(c, agentIcon(model)).Width(12).Height(12).TextColor(t.TextMuted)
			countTag(c, icGoal, len(s.s.Goals), "goal")
			countTag(c, icJob, len(s.s.Jobs), "job")
			if cd.working {
				spinner(c, "cspin/"+s.ref.String(), 12, a.phaseColor(t, s.ref.Group), true)
			} else {
				ui.Icon(c, icCheck).Width(12).Height(12).TextColor(fade(t.TextMuted, 140))
			}
		})
	})
	switch {
	case sel:
		b.Background(selBg)
	case b.Hovered():
		b.Background(hoverBg)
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

// countTag is a card's goal or job count: its icon and the number, with
// the plural spelled out in the label and tooltip; nothing when n is 0.
func countTag(c *ui.Context, ic *ui.SVG, n int, what string) {
	if n == 0 {
		return
	}
	t := c.Theme()
	label := fmt.Sprintf("%d %s", n, what)
	if n != 1 {
		label += "s"
	}
	ui.Row(c).Gap(2).AlignItems(ui.Center).Label(label).Tooltip(label).Children(func() {
		ui.Icon(c, ic).Width(11).Height(11).TextColor(t.TextMuted)
		ui.Text(c, fmt.Sprint(n)).FontSize(10).Font(mono).TextColor(t.TextMuted).NoWrap()
	})
}

// rowStatus is what a card shows in its right column, so every row has
// one: an open decision first (amber, a pending operator decision), then
// a running turn (its clock, in the phase color), then a goal of the
// session that runs, then the age of the last message, else "new".
func (a *App) rowStatus(cd card) (kind, txt string) {
	s := cd.s
	switch {
	case s.s.Pending > 0:
		return "decision", fmt.Sprintf("Decision %d", s.s.Pending)
	case cd.working:
		return "running", a.treeBusy(s.ref.Group)
	case cd.kids:
		return "goal", "goal running"
	case cd.last > 0:
		return "age", ago(a.now(), cd.last)
	}
	return "new", "new"
}

// statusChip draws rowStatus on the right of the card's first line, as
// T3's thread rows have it.
func (a *App) statusChip(c *ui.Context, cd card) {
	t := c.Theme()
	kind, txt := a.rowStatus(cd)
	chip := func(col ui.Color) ui.Element {
		return ui.Text(c, txt).FontSize(10).TextColor(ink).Background(col).
			PaddingX(6).PaddingY(1).Radius(6).NoWrap()
	}
	switch kind {
	case "decision":
		chip(t.Warning).Bold().Tooltip(fmt.Sprintf("%d tool call(s) wait for your decision", cd.s.s.Pending))
	case "running":
		chip(a.phaseColor(t, cd.s.ref.Group)).Font(mono)
	case "goal":
		chip(t.Success).Tooltip("a goal this session set is running")
	default:
		ui.Text(c, txt).FontSize(11).TextColor(t.TextMuted).NoWrap()
	}
}

// buckets lays the cards out in T3's two folding groups, "Working N" and
// "Settled N"; a session whose goal moves counts as working. Each card
// keeps its goals nested under it.
func (a *App) buckets(c *ui.Context, cards []card, mobile bool) {
	var work, done []card
	for _, cd := range cards {
		if cd.st.Working() {
			work = append(work, cd)
		} else {
			done = append(done, cd)
		}
	}
	a.bucket(c, "Working", work, &a.foldWork, mobile)
	a.bucket(c, "Settled", done, &a.foldDone, mobile)
}

func (a *App) bucket(c *ui.Context, name string, cards []card, folded *bool, mobile bool) {
	if len(cards) == 0 {
		return
	}
	t := c.Theme()
	k := c.Key("bucket/" + name)
	head := fmt.Sprintf("%s %d", name, len(cards))
	ic := icChevDown
	if *folded {
		ic = icChevron
	}
	b := ui.ButtonBase(k).Label(head).Tooltip("Fold or unfold the " + strings.ToLower(name) + " sessions").
		Gap(6).PaddingX(10).PaddingY(4).Radius(6).MinHeight(a.bucketMin()).Justify(ui.Start).AlignItems(ui.Center).Children(func() {
		// T3: the label left, the count and the chevron right, all muted.
		ui.Text(c, name).FontSize(12).Bold().TextColor(t.TextMuted).NoWrap()
		ui.Spacer(c)
		ui.Text(c, fmt.Sprint(len(cards))).FontSize(12).Font(mono).TextColor(t.TextMuted).NoWrap()
		ui.Icon(c, ic).Width(12).Height(12).TextColor(t.TextMuted)
	})
	if mobile {
		a.treeScroll.grab(c, b)
	}
	if b.Hovered() {
		b.Background(hoverBg)
	}
	if b.Clicked() && !(mobile && a.treeScroll.justDragged(c)) {
		*folded = !*folded
	}
	if *folded {
		return
	}
	for _, cd := range cards {
		a.sessionCard(c, cd, mobile)
		a.goalChildren(c, cd, mobile)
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
			Children(func() { a.errLine(c); a.composerCard(c); a.usageStrip(c) })
	})
	a.takeDrops(col)
}

// errLine is the last backend error, above the composer.
func (a *App) errLine(c *ui.Context) {
	if a.errText == "" {
		return
	}
	ui.Text(c, "error: "+a.errText).FontSize(12).TextColor(c.Theme().Danger).PaddingX(4).PaddingY(4)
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
		ui.Column(c).MaxWidth(colW * 0.78).PaddingX(14).PaddingY(10).Radius(14).Background(t.Surface).
			Gap(6).Children(func() {
			if it.ImageMime != "" {
				a.thumbView(c, it)
			}
			a.sel(ui.RichText(c)).Children(func() { a.linkified(c, shownText(it), false, 0) })
		})
	})
	// The phone shows when it was sent under it, as T3's thread does.
	if a.mobile && it.TS > 0 {
		ui.Row(c.Key("ts/" + it.ID)).Justify(ui.End).PaddingX(6).Children(func() {
			ui.Text(c, msgClock(a.now(), it.TS)).FontSize(11).TextColor(t.TextMuted)
		})
	}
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
				ui.Text(k, toolLine(last)).FontSize(12).Font(mono).TextColor(fade(t.TextMuted, 170)).SingleLine()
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
		ui.Text(c, a.ActivityText(g)).FontSize(13).TextColor(t.TextMuted).SingleLine().Shrink(1)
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
func (a *App) composerCard(c *ui.Context) {
	t := c.Theme()
	running := a.running()
	a.attachChip(c, false)
	if a.mobile {
		a.composerPill(c, running)
		return
	}
	ui.Column(c).Radius(16).Background(t.Surface).PaddingX(14).PaddingY(10).Gap(6).Children(func() {
		a.draftBox(c, running).PaddingY(4)
		a.attachMenuRow(c)
		ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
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
	ui.Column(c.Key("pill")).Radius(24).Background(t.Surface).PaddingX(6).PaddingY(2).Gap(4).Children(func() {
		a.attachMenuRow(c)
		ui.Row(c).Gap(4).AlignItems(ui.Center).Children(func() {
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
	}
	ta := ui.TextAreaBase(c.Key("draft"), &a.draft).Placeholder(ph).Label("Message").Lines(1, 10).
		Disabled(!a.hasSel)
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
	return ta
}

// attachMenuRow is the phone's file-or-camera choice once "attach" is hit.
func (a *App) attachMenuRow(c *ui.Context) {
	if !a.attachMenu || a.camera == nil {
		return
	}
	ui.Row(c).Gap(8).Padding(4, 8, 0, 8).Children(func() {
		if ui.Button(c.Key("att/file"), "Photo or file").Label("Photo or file").MinHeight(a.touchMin()).Clicked() {
			a.pickWith(a.picker)
		}
		if ui.Button(c.Key("att/cam"), "Camera").Label("Camera").MinHeight(a.touchMin()).Clicked() {
			a.pickWith(a.camera)
		}
	})
}

func (a *App) attachButton(c *ui.Context, ic *ui.SVG) {
	if a.picker != nil && a.hasSel && iconButtonMin(c, "attach", "Attach", "Attach an image", ic, false, a.touchMin()) {
		if a.camera != nil && a.mobile {
			a.attachMenu = !a.attachMenu // file or camera
		} else {
			a.pick()
		}
	}
}

// modelLabel is the group's model, display only: the backend contract
// has no way to switch it.
func (a *App) modelLabel(c *ui.Context) {
	if g := a.group(a.selected.Group); a.hasSel && g != nil && g.Model != "" {
		ui.Text(c, g.Model).FontSize(12).TextColor(c.Theme().TextMuted).SingleLine().Shrink(1)
	}
}

// sendButtons is Interrupt while a turn runs, then the round send/steer.
func (a *App) sendButtons(c *ui.Context, running bool) {
	t := c.Theme()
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
		ui.Icon(c, icSend).Width(16).Height(16).TextColor(t.AccentText)
	})
	if ok {
		b.Background(t.Accent)
	} else {
		b.Background(t.SurfacePressed)
	}
	if b.Clicked() {
		a.submit()
	}
}

func sectionHead(c *ui.Context, s string) {
	ui.Text(c, s).FontSize(11).TextColor(c.Theme().TextMuted)
}

func panelRow(c *ui.Context, k, v string) {
	t := c.Theme()
	ui.Row(c).Gap(8).Children(func() {
		ui.Text(c, k).FontSize(12).TextColor(t.TextMuted).Width(52)
		ui.Text(c, v).FontSize(12).SingleLine().Shrink(1)
	})
}

func divider(c *ui.Context) {
	ui.Box(c).Height(6) // flat: space, not a hairline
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

// modeChip is a session's permission mode as a small pill: yolo (tools run
// unasked) gray, plan (read-only) blue, confirm (each tool approved) amber,
// each a fill with ink text.
func modeChip(c *ui.Context, mode string) {
	t := c.Theme()
	label, col, tip := "yolo", t.TextMuted, "yolo: tools run unasked"
	switch mode {
	case "plan":
		label, col, tip = "plan", info, "plan: read-only, nothing runs"
	case "confirm":
		label, col, tip = "confirm", t.Warning, "confirm: you approve each tool"
	}
	ui.Text(c, label).FontSize(10).Font(mono).TextColor(ink).Background(col).PaddingX(5).Radius(8).NoWrap().Tooltip(tip)
}

// Mobile list rhythm, after phone-threads: section headers and the goal
// rows are tighter than a full touch target (they stay easy to tap, the
// session rows keep TouchTarget).
const (
	bucketMinMobile   = 32
	goalFoldMinMobile = 28
	goalRowMinMobile  = 36
)

func (a *App) bucketMin() float32 {
	if a.mobile {
		return bucketMinMobile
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
