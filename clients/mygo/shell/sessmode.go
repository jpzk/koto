package shell

// sessmode.go: change a session's permission mode. The chip in the message
// box always shows the mode; it and the mode row of the session's panel open
// the same picker, a small popover on the desktop and a sheet from below on
// the phone. Yolo asks first, and so does any change while a turn runs, which
// the daemon stops and begins again. Nothing that shows the mode changes
// before the daemon has confirmed, which may take 10 s and more.

import (
	"context"
	"slices"
	"time"

	"github.com/egoist/mygo/ui"

	"koto/clients/mygo/backend"
	"koto/clients/mygo/telemetry"
)

// modeTimeout: the bridge gives up after a minute.
const modeTimeout = 75 * time.Second

// modeChoices are the picker's rows; a group has some of them.
var modeChoices = []struct{ mode, name, line string }{
	{"plan", "Plan", "Read and plan only"},
	{"confirm", "Confirm", "Ask before each tool"},
	{"yolo", "Yolo", "Run without asking"},
}

// modeState is the picker, the question and the changes under way.
type modeState struct {
	open  bool // the picker
	ref   Ref  // whose mode
	panel bool // desktop: opened at the panel's row, not at the chip
	drawn bool // desktop: its popover was drawn in this frame
	focus bool // the current mode takes the focus in the next frame

	ask      bool // the question before a change
	to       string
	askFocus bool // No takes the focus in the next frame

	calls map[Ref]*modeCall
}

// modeCall is a change. While it waits, shows is the old mode; then it is the
// new one for settleAfter, so that a list from before cannot undo it.
type modeCall struct {
	shows, to string
	waits     bool
}

// modeName is a mode as the chip shows it. One this client does not know is
// shown as it is, never as yolo.
func modeName(mode string) string {
	for _, m := range modeChoices {
		if m.mode == cmpMode(mode) {
			return m.name
		}
	}
	return mode
}

// cmpMode spells yolo out, which the list leaves empty.
func cmpMode(mode string) string {
	if mode == "" {
		return "yolo"
	}
	return mode
}

// canSetMode: the client offers to change ref's mode. Not a goal's sessions,
// which the goal loop owns, and not with a bridge that cannot.
func (a *App) canSetMode(ref Ref) bool {
	_, ok := a.be.(backend.ModeBackend)
	g := a.group(ref.Group)
	return ok && g != nil && len(g.Modes) > 0 && a.listed(ref)
}

// modeWaits is the mode ref is being changed to, "" if it is not.
func (a *App) modeWaits(ref Ref) string {
	if mc := a.mode.calls[ref]; mc != nil && mc.waits {
		return mc.to
	}
	return ""
}

// heldModes is a group's sessions with the modes that the list must not
// change yet.
func (a *App) heldModes(group string, ss []backend.Session) []backend.Session {
	if len(a.mode.calls) == 0 {
		return ss
	}
	ss = slices.Clone(ss)
	for i := range ss {
		if mc := a.mode.calls[Ref{group, ss[i].Name}]; mc != nil {
			ss[i].Mode = mc.shows
		}
	}
	return ss
}

// PickMode opens the picker for the selected session, at the panel's row or
// at the chip. UI thread.
func (a *App) PickMode(panel bool) {
	if ref := a.selected; a.hasSel && a.canSetMode(ref) && a.modeWaits(ref) == "" {
		a.mode.open, a.mode.ref, a.mode.panel, a.mode.drawn, a.mode.focus = true, ref, panel, true, true
	}
}

// modeCuts: a change now stops running work.
func (a *App) modeCuts(ref Ref) bool {
	st := a.State(ref)
	return st.Turn || st.Pending > 0
}

// chooseMode is a tap on a row of the picker.
func (a *App) chooseMode(to string) {
	m := &a.mode
	m.open = false
	n := a.node(m.ref)
	switch {
	case n == nil || cmpMode(n.s.Mode) == to:
	case to == "yolo" || a.modeCuts(m.ref):
		m.ask, m.to, m.askFocus = true, to, true
	default:
		a.setMode(m.ref, to)
	}
}

// setMode asks the daemon for the mode.
func (a *App) setMode(ref Ref, to string) {
	mb, ok := a.be.(backend.ModeBackend)
	n := a.node(ref)
	if !ok || n == nil || !a.canSetMode(ref) || a.modeWaits(ref) != "" {
		return
	}
	mc := &modeCall{shows: n.s.Mode, to: to, waits: true}
	if a.mode.calls == nil {
		a.mode.calls = map[Ref]*modeCall{}
	}
	a.mode.calls[ref] = mc
	a.errText = "" // of the last try
	go func() {
		ctx, cancel := context.WithTimeout(a.ctx, modeTimeout)
		defer cancel()
		got, err := mb.SetSessionMode(ctx, ref.Group, ref.Session, to)
		a.post(func() {
			a.tel.fail(telemetry.SessionFailed, err)
			mc.waits = false
			if err != nil {
				a.errText = "mode of " + ref.String() + ": " + callText(err)
				a.modeSettled(ref, mc, nil) // what the daemon has is on its list
				return
			}
			if mc.shows = got.Mode; got.Mode == "yolo" {
				mc.shows = "" // as the list has it
			}
			if got.Notice != "" {
				a.errText = ref.String() + ": " + got.Notice
			}
			a.setGroups(a.rawGroups())
			a.modeSettled(ref, mc, a.settle(settleAfter))
		})
	}()
}

// modeSettled lets go of a change after wait, when the daemon's list counts
// again.
func (a *App) modeSettled(ref Ref, mc *modeCall, wait <-chan time.Time) {
	go func() {
		if wait != nil {
			select {
			case <-wait:
			case <-a.ctx.Done():
				return
			}
		}
		groups, err := a.be.Groups(a.ctx)
		a.post(func() {
			if a.mode.calls[ref] != mc {
				return // a newer one
			}
			delete(a.mode.calls, ref)
			if err == nil {
				a.setGroups(groups)
			}
		})
	}()
}

// ---- drawing ----

// modeChip is the mode in the message box.
func (a *App) modeChip(c *ui.Context) {
	n := a.node(a.selected)
	if !a.hasSel || n == nil {
		return
	}
	b := a.modeButton(c, "mode/chip", n.s.Mode, max(28, a.touchMin()), sp2).Shrink(0)
	a.mark("composer/mode", b)
	a.modePopover(c, b, false)
}

// modeRow is the panel's line of it.
func (a *App) modeRow(c *ui.Context, mode string) {
	panelRowEl(c, "mode", func() {
		b := a.modeButton(c, "mode/row", mode, max(20, a.touchMin()), 0)
		a.mark("moderow", b)
		a.modePopover(c, b, true)
	})
}

// modeButton shows a mode of the selected session and, where it can be
// changed, opens the picker. While a change is under way it has the old mode
// and a spinner.
func (a *App) modeButton(c *ui.Context, key, mode string, h, pad float32) ui.Element {
	t := c.Theme()
	can, to := a.canSetMode(a.selected), a.modeWaits(a.selected)
	_, col := modeLook(t, mode)
	label, tip := "Mode: "+modeName(mode), modeTip(mode)
	switch {
	case to != "":
		label += ", changing to " + modeName(to)
	case !can:
		tip += "\nIt cannot be changed here"
	}
	b := ui.ButtonBase(c.Key(key)).Label(label).Tooltip(tip).Disabled(!can || to != "").MinHeight(h).PaddingX(pad).Gap(2).Radius(radS).
		AlignItems(ui.Center).Children(func() {
		ui.Text(c, modeName(mode)).FontSize(txtS).FontWeight(wtMedium).TextColor(col).NoWrap()
		switch {
		case to != "":
			spinner(c, key+"/spin", 12, t.TextMuted, true)
		case can:
			ui.Icon(c, icChevDown).Width(12).Height(12).TextColor(t.TextMuted).Shrink(0)
		}
	})
	if b.Hovered() {
		b.Background(t.SurfaceHover)
	}
	if b.Clicked() {
		if a.mode.open {
			a.mode.open = false
		} else {
			a.PickMode(key == "mode/row")
		}
	}
	return b
}

// modeWaitLine says in the message box that a change is under way.
func (a *App) modeWaitLine(c *ui.Context) {
	if to := a.modeWaits(a.selected); a.hasSel && to != "" {
		a.mark("composer/modewait", ui.Text(c, "Changing to "+modeName(to)+", waiting for the daemon").
			FontSize(txtS).TextColor(c.Theme().TextMuted).Padding(sp1, sp3, 0, sp3).SingleLine())
	}
}

// modePopover is the picker on the desktop, above the chip or at the panel's
// row.
func (a *App) modePopover(c *ui.Context, at ui.Element, panel bool) {
	m := &a.mode
	if a.mobile || !m.open || m.panel != panel || m.ref != a.selected {
		return
	}
	m.drawn = true
	ui.PopoverBase(c, at, &m.open, func(p ui.Element) {
		p.Width(260).Padding(sp1).Radius(radM).Background(c.Theme().SurfacePressed).Column().AlignItems(ui.Stretch).MarginTop(sp1).MarginBottom(sp1)
		if !panel {
			p.AttachTo(at, ui.AnchorTopStart, ui.AnchorBottomStart)
		}
		a.mark("modepick", p)
		a.modeRows(c)
	})
}

// modeDialogs draws the phone's picker and the question, over either layout.
func (a *App) modeDialogs(c *ui.Context) {
	m, t := &a.mode, c.Theme()
	if m.open && (m.ref != a.selected || !a.canSetMode(m.ref) || !a.mobile && !m.drawn) {
		m.open = false // what it belongs to is gone
	}
	m.drawn = false
	if a.mobile && m.open {
		ui.DialogBase(c.Key("modesheet"), &m.open, func(back, p ui.Element) {
			back.Column().Justify(ui.End).AlignItems(ui.Stretch).Background(t.Background.Alpha(0.72))
			p.Column().AlignItems(ui.Stretch).Padding(sp3, sp2, sp4, sp2).Radius(radL, radL, 0, 0).Background(t.Surface)
			a.mark("modepick", p)
			ui.Column(c).PaddingX(rowPad).PaddingBottom(sp2).Children(func() {
				ui.Text(c, "Mode").FontSize(txtL).Bold()
				ui.Text(c, "Only for "+m.ref.String()).FontSize(txtS).TextColor(t.TextMuted).SingleLine()
			})
			a.modeRows(c)
		})
	}
	if m.ask && a.node(m.ref) == nil {
		m.ask = false
	}
	if m.ask {
		a.modeQuestion(c)
	}
}

// modeRows are the modes the group has, a line on each.
func (a *App) modeRows(c *ui.Context) {
	t, st, m := c.Theme(), &a.mode, a.metrics()
	g, n := a.group(st.ref.Group), a.node(st.ref)
	if g == nil || n == nil {
		return
	}
	shown := 0
	for _, mc := range modeChoices {
		if !slices.Contains(g.Modes, mc.mode) {
			continue
		}
		shown++
		on := cmpMode(n.s.Mode) == mc.mode
		b := ui.ButtonBase(c.Key("mode/" + mc.mode)).Label(mc.name + ", " + mc.line).Selected(on).MinHeight(max(44, a.touchMin()+sp3)).
			PaddingX(rowPad).Gap(sp3).Radius(radS).AlignItems(ui.Center).Children(func() {
			a.modeLetter(c, mc.mode, m.subH)
			ui.Column(c).Grow(1).Shrink(1).MinWidth(0).Children(func() {
				ui.Text(c, mc.name).FontSize(m.title).FontWeight(wtMedium).TextColor(t.Text).SingleLine()
				ui.Text(c, mc.line).FontSize(txtS).TextColor(t.TextMuted).SingleLine()
			})
			if on {
				ui.Icon(c, icCheck).Width(iconM).Height(iconM).TextColor(t.Accent).Shrink(0)
			}
		})
		switch {
		case on: // over the theme's fill for a selected row
			b.Background(t.Text.Alpha(0.08))
		case b.Hovered():
			b.Background(t.SurfaceHover)
		}
		if on && st.focus {
			st.focus = false
			b.Focus()
		}
		a.mark("modepick/"+mc.mode, b)
		if b.Clicked() {
			a.chooseMode(mc.mode)
		}
	}
	if shown < len(modeChoices) {
		ui.Text(c, "The provider of "+st.ref.Group+" has no other mode yet.").FontSize(txtS).TextColor(t.TextMuted).Padding(sp2, rowPad)
	}
}

// modeQuestion asks before yolo, and before a change that stops running work.
func (a *App) modeQuestion(c *ui.Context) {
	m, t := &a.mode, c.Theme()
	ui.Modal(c.Key("modeask"), &m.ask, func() {
		a.dialogColumn(c, "mode", func() {
			title := "Change to " + m.to + " now?"
			if m.to == "yolo" {
				title = "Run tools without asking?"
			}
			ui.Text(c, title).FontSize(txtL).Bold()
			ui.Text(c, "Only for "+m.ref.String()+".").FontSize(txtM).TextColor(t.TextMuted)
			if a.modeCuts(m.ref) {
				a.mark("mode/cuts", ui.Text(c, "The running work is stopped and begun again in "+m.to+" mode. Open approvals are denied.").FontSize(txtM).TextColor(t.Warning))
			}
			ui.Row(c).Gap(sp2).Justify(ui.End).Children(func() {
				no := a.dialogButton(c, "modeask/no", "No", nil, false)
				if m.askFocus {
					m.askFocus = false
					no.Focus()
				}
				if no.Clicked() {
					m.ask = false
				}
				fill := &t.Accent
				if m.to == "yolo" {
					fill = &t.Danger
				}
				if a.dialogButton(c, "modeask/yes", "Yes", fill, false).Clicked() {
					m.ask = false
					a.setMode(m.ref, m.to)
				}
			})
		})
	})
}
