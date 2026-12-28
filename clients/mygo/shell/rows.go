package shell

// rows.go: the session list, the desktop sidebar's and the phone's alike:
// two folding buckets of session rows, each row two lines with one status
// on the right, its goals and running jobs straight under it. The sizes and
// edges are in layout.go, the reasons in docs/DESIGN.md.

import (
	"fmt"
	"strings"

	"github.com/egoist/mygo/ui"

	"koto/clients/mygo/backend"
)

// sessionCard is a session's block: its row, two lines with the title and
// one status, then where it runs and on what, and its goals and running jobs
// under it. The chevron on the second line folds those.
//
// On the phone the whole block is one target that opens the session: child
// rows are closer than a finger is wide, so they take no taps of their own
// (a goal opens from the context sheet, whose rows are a finger high). On
// the desktop a goal's row opens the goal.
func (a *App) sessionCard(c *ui.Context, cd card, mobile bool) {
	s := cd.s
	ref := s.ref.String()
	sel := a.hasSel && a.selected == s.ref && !a.inboxOpen
	kids := a.hasChildren(cd)
	ui.Column(c.Key("row/" + ref)).AlignItems(ui.Stretch).Children(func() {
		b := ui.ButtonBase(c.Key("card/" + ref)).Label(SessionLabel(s.s)).Tooltip(a.rowTip(cd)).Column(). // the label tests click
															Radius(radS).AlignItems(ui.Stretch).Children(func() {
			a.rowLines(c, cd, kids)
			if mobile && kids && !a.goalFold[s.ref] {
				a.sessionChildren(c, cd, mobile)
				ui.Box(c).Height(sp2) // the block's own end, inside it
			}
		})
		a.mark("block/"+ref, b)
		switch {
		case sel:
			b.Background(selBg)
		case b.Hovered():
			b.Background(hoverBg)
		}
		if mobile {
			a.treeScroll.grab(c, b)
		}
		if b.Clicked() && !(mobile && a.treeScroll.justDragged(c)) {
			a.Select(s.ref)
			if mobile {
				a.OpenChat()
			}
		}
		if kids {
			a.foldButton(c, cd, mobile)
		}
	})
	if !mobile {
		a.sessionChildren(c, cd, mobile)
	}
}

// rowLines are the row's two lines.
func (a *App) rowLines(c *ui.Context, cd card, kids bool) {
	t := c.Theme()
	m := a.metrics()
	s := cd.s
	ref := s.ref.String()
	a.mark("row/"+ref, ui.Column(c).PaddingX(rowPad).PaddingY(m.padY).AlignItems(ui.Stretch).Children(func() {
		ui.Row(c).Height(m.titleH).Gap(slotGap).AlignItems(ui.Center).Children(func() {
			wt := wtMedium
			if s.s.Unread > 0 {
				wt = wtBold
			}
			a.mark("title/"+ref, ui.Text(c, cd.title).FontSize(m.title).FontWeight(wt).SingleLine().Shrink(1).MinWidth(0))
			ui.Spacer(c)
			a.statusSlot(c, cd)
		})
		ui.Row(c).Height(m.subH).Gap(sp2).AlignItems(ui.Center).Children(func() {
			a.mark("sub/"+ref, ui.Text(c, a.rowSub(cd)).FontSize(m.sub).TextColor(t.TextMuted).SingleLine().Shrink(1).MinWidth(0))
			ui.Spacer(c)
			if kids {
				// The chevron's place; foldButton draws it over this.
				a.mark("chev/"+ref, ui.Box(c).Width(iconS).Height(iconS).Shrink(0))
			}
			if col, ok := modeColor(t, s.s.Mode); ok {
				a.mark("mode/"+ref, ui.Text(c, s.s.Mode).FontSize(m.sub).TextColor(col).NoWrap().Shrink(0))
			}
		})
	}))
}

// foldButton is the chevron on a row's second line, before the mode if the
// row shows one, else at the end. It is laid over the row, a finger wide on
// the phone, so it moves neither line.
func (a *App) foldButton(c *ui.Context, cd card, mobile bool) {
	m := a.metrics()
	ref := cd.s.ref
	folded := a.goalFold[ref]
	ic := icChevDown
	if folded {
		ic = icChevron
	}
	end := float32(rowPad) // from the glyph's end to the row's
	if _, ok := modeColor(c.Theme(), cd.s.s.Mode); ok {
		w, _ := c.MeasureText(0, ui.Span{Text: cd.s.s.Mode, Size: m.sub})
		end += w + sp2
	}
	// Centred on the glyph where that fits.
	right := max(0, end-(m.foldW-iconS)/2)
	b := ui.ButtonBase(c.Key("fold/" + ref.String())).Label("Fold " + ref.String()).Tooltip("Show or hide the goals and jobs of this session").
		Absolute().Right(right).Top(m.rowH() - m.foldW - m.foldBot).Width(m.foldW).Height(m.foldW).Radius(radS).PaddingEnd(end - right).
		Justify(ui.End).AlignItems(ui.Center).Children(func() {
		ui.Icon(c, ic).Width(iconS).Height(iconS).TextColor(c.Theme().TextMuted)
	})
	a.mark("fold/"+ref.String(), b)
	if b.Hovered() && !mobile {
		b.Background(c.Theme().SurfacePressed)
	}
	if mobile {
		a.treeScroll.grab(c, b)
	}
	if b.Clicked() && !(mobile && a.treeScroll.justDragged(c)) {
		if a.goalFold == nil {
			a.goalFold = map[Ref]bool{}
		}
		a.goalFold[ref] = !folded
	}
}

// rowSub is a row's second line: the group (with the session's name, unless
// that is the title already), then the model and effort.
func (a *App) rowSub(cd card) string {
	ref := cd.s.ref
	sub := ref.String()
	if cd.title == sessionName(ref.Session) {
		sub = ref.Group
	}
	if me := ModelEffort(a.group(ref.Group)); me != "" {
		sub += " · " + me
	}
	return sub
}

// rowTip is the row's tooltip: everything the two lines leave out.
func (a *App) rowTip(cd card) string {
	s := cd.s.s
	tip := []string{cd.title, cd.s.ref.String()}
	if n := s.Pending; n > 0 {
		tip = append(tip, plural(n, "tool call")+" waiting for your decision")
	}
	switch {
	case !cd.st.VM:
		tip = append(tip, "VM stopped")
	case cd.working:
		tip = append(tip, a.ActivityText(cd.s.ref.Group))
	case cd.kids:
		tip = append(tip, "a goal this session set is running")
	}
	if len(s.Goals)+len(s.Jobs) > 0 {
		tip = append(tip, plural(len(s.Goals), "goal")+", "+plural(len(s.Jobs), "job"))
	}
	if s.Unread > 0 {
		tip = append(tip, fmt.Sprintf("%d unread", s.Unread))
	}
	if cd.last > 0 {
		tip = append(tip, "last message "+ago(a.now(), cd.last))
	}
	return strings.Join(append(tip, modeTip(s.Mode)), "\n")
}

func plural(n int, what string) string {
	if n == 1 {
		return "1 " + what
	}
	return fmt.Sprintf("%d %ss", n, what)
}

// rowStatus is the one status a row shows, by priority: an open decision,
// then trouble (the VM is stopped, the provider retries), then what runs
// (the session's turn with its clock, else a goal it set), then unread
// messages, else the age of the last message.
func (a *App) rowStatus(cd card) (kind, txt string) {
	s := cd.s
	switch {
	case s.s.Pending > 0:
		return "decision", fmt.Sprintf("Decision %d", s.s.Pending)
	case !cd.st.VM:
		return "vm", "VM stopped"
	case cd.working && a.activity[s.ref.Group].phase == "retry":
		return "retry", "retrying"
	case cd.working:
		if clock := a.treeBusy(s.ref.Group); clock != "" {
			return "running", clock
		}
		return "running", "running"
	case cd.kids:
		return "goal", "goal"
	case s.s.Unread > 0:
		return "unread", fmt.Sprint(s.s.Unread)
	case cd.last > 0:
		return "age", ago(a.now(), cd.last)
	}
	return "new", "new"
}

// statusSlot draws rowStatus: a solid pill for a decision only, coloured
// text for the rest.
func (a *App) statusSlot(c *ui.Context, cd card) {
	t := c.Theme()
	kind, txt := a.rowStatus(cd)
	slot := ui.Row(c.Key("slot")).Gap(sp1 + 2).AlignItems(ui.Center).Shrink(0)
	a.mark("slot/"+cd.s.ref.String()+"/"+kind, slot)
	text := func(col ui.Color) ui.Element { return ui.Text(c, txt).FontSize(txtS).TextColor(col).NoWrap() }
	slot.Children(func() {
		switch kind {
		case "decision":
			slot.Height(20).PaddingX(sp2).Radius(10).Background(t.Warning)
			text(ink).FontWeight(wtMedium)
		case "vm", "retry":
			text(t.Danger)
		case "running":
			spinner(c, "cspin", 12, t.Success, true)
			text(t.Success)
		case "goal":
			dot(c, t.Success)
			text(t.Success)
		case "unread":
			dot(c, t.Accent)
			text(t.Accent)
		default:
			text(t.TextMuted)
		}
	})
}

// dot is a small filled circle before a status.
func dot(c *ui.Context, col ui.Color) { ui.Box(c).Width(8).Height(8).Radius(4).Background(col) }

// modeColor is the colour of a session's permission mode on its row, which
// shows it when it is not the default (yolo, tools run unasked): plan blue,
// confirm amber.
func modeColor(t *ui.Theme, mode string) (ui.Color, bool) {
	switch mode {
	case "plan":
		return info, true
	case "confirm":
		return t.Warning, true
	}
	return ui.Color{}, false
}

// modeTip says what a permission mode means.
func modeTip(mode string) string {
	switch mode {
	case "plan":
		return "plan: read-only, nothing runs"
	case "confirm":
		return "confirm: you approve each tool"
	}
	return "yolo: tools run unasked"
}

// buckets lays the rows out in two folding groups, "Working N" and
// "Settled N"; a session whose goal moves counts as working. Each row
// keeps its goals and jobs under it.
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
	if len(work) > 0 {
		ui.Box(c).Height(sp2)
	}
	a.bucket(c, "Settled", done, &a.foldDone, mobile)
}

func (a *App) bucket(c *ui.Context, name string, cards []card, folded *bool, mobile bool) {
	if len(cards) == 0 {
		return
	}
	t := c.Theme()
	m := a.metrics()
	ic := icChevDown
	if *folded {
		ic = icChevron
	}
	// The label left, the count and the chevron right, all muted.
	b := ui.ButtonBase(c.Key("bucket/" + name)).Label(fmt.Sprintf("%s %d", name, len(cards))).
		Tooltip("Fold or unfold the " + strings.ToLower(name) + " sessions").
		Gap(sp1).PaddingX(rowPad).Radius(radS).MinHeight(m.ctl).AlignItems(ui.Center).Children(func() {
		ui.Text(c, name).FontSize(txtS).FontWeight(wtMedium).TextColor(t.TextMuted).NoWrap()
		ui.Spacer(c)
		ui.Text(c, fmt.Sprint(len(cards))).FontSize(txtS).TextColor(t.TextMuted).NoWrap()
		ui.Icon(c, ic).Width(iconS).Height(iconS).TextColor(t.TextMuted)
	})
	a.mark("bucket/"+name, b)
	if mobile {
		a.treeScroll.grab(c, b)
	}
	if b.Hovered() && !mobile {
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
	}
}

// groupFilter narrows the session list to one group: a quiet row, in line
// with the search above it, that opens the choices. The desktop sidebar and
// the phone list share it, so the filter is never hidden state.
func (a *App) groupFilter(c *ui.Context, key string) {
	t := c.Theme()
	m := a.metrics()
	ui.Column(c).PaddingX(listInset).AlignItems(ui.Stretch).Children(func() {
		name, col := "All groups", t.TextMuted
		if a.groupOnly != "" {
			name, col = a.groupOnly, t.Text
		}
		ic := icChevron
		if a.filterMenu {
			ic = icChevDown
		}
		b := ui.ButtonBase(c.Key(key + "filter")).Label("Group filter").Tooltip("Show one group's sessions only").
			Gap(sp2).PaddingX(rowPad).Radius(radS).MinHeight(m.ctl).AlignItems(ui.Center).Children(func() {
			ui.Icon(c, icFilter).Width(iconS).Height(iconS).TextColor(t.TextMuted)
			ui.Text(c, name).FontSize(m.sub).TextColor(col).SingleLine().Shrink(1)
			ui.Spacer(c)
			ui.Icon(c, ic).Width(iconS).Height(iconS).TextColor(t.TextMuted)
		})
		a.mark("filter", b)
		if b.Hovered() && !a.mobile {
			b.Background(hoverBg)
		}
		if b.Clicked() {
			a.filterMenu = !a.filterMenu
		}
		if !a.filterMenu {
			return
		}
		ui.Row(c.Key(key + "filters")).PaddingY(sp1).Gap(sp1).Wrap().Children(func() {
			opt := func(g, text string) {
				b := ui.ButtonBase(c.Key(key + "f/" + g)).Label("Only " + text).MinHeight(m.ctl).PaddingX(rowPad).
					Radius(radS).AlignItems(ui.Center).Children(func() {
					ui.Text(c, text).FontSize(m.sub).SingleLine().Shrink(1)
				})
				if a.groupOnly == g {
					b.Background(t.Selection)
				} else {
					b.Background(t.SurfaceHover)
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
	})
}

// searchField is the list's search, in line with the rows.
func (a *App) searchField(c *ui.Context, key string) {
	m := a.metrics()
	ui.Row(c).PaddingX(listInset).Children(func() {
		a.mark("search", ui.SearchField(c.Key(key), &a.search).Placeholder("Search").Label("Search sessions").
			FontSize(m.title).Padding(0, rowPad).Radius(radS).Grow(1).MinHeight(max(m.ctl, 36)))
	})
}

// runningJobs are the jobs of a session that run now, as shown (a stopped
// VM runs none).
func (a *App) runningJobs(cd card) []backend.Job {
	var out []backend.Job
	for _, j := range cd.s.s.Jobs {
		if a.shownStatus(cd.s.ref.Group, j.Status) == "running" {
			out = append(out, j)
		}
	}
	return out
}
