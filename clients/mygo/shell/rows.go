package shell

// rows.go: the session list, the desktop sidebar's and the phone's alike:
// the tree of tree.go drawn as rows. A group is a head, a session two lines
// with one status on the right, a goal and a job one line; each level is
// indented by a step. A search lists the sessions that match flat instead.
// The sizes and edges are in layout.go, the reasons in docs/DESIGN.md.

import (
	"fmt"
	"strings"

	"github.com/egoist/mygo/ui"
)

// sessionList is the list's content: the pinned sessions and the tree, on the
// phone one group of it, or what the search finds in all groups.
func (a *App) sessionList(c *ui.Context) {
	m := a.metrics()
	a.listPressed = false
	if s := a.HistoryNote(); s != "" {
		ui.Text(c, s).FontSize(m.sub).TextColor(c.Theme().TextMuted).Padding(sp2, rowPad)
	}
	if strings.TrimSpace(a.search) != "" {
		cards := a.cards()
		if len(cards) == 0 {
			ui.Text(c, "no sessions").FontSize(m.sub).TextColor(c.Theme().TextMuted).Padding(sp3, rowPad)
		}
		for _, cd := range cards {
			kind, txt := a.rowStatus(cd)
			a.sessionRow(c, cd, nil, 0, nodeStatus{kind: kind, txt: txt})
		}
		return
	}
	if a.mobile {
		a.groupList(c)
		return
	}
	tree := a.tree()
	a.pinnedSection(c, tree)
	for i, g := range tree {
		if i > 0 {
			ui.Box(c).Height(sp2)
		}
		a.groupRow(c, g)
		if !a.folded(g.key) {
			a.rowsUnder(c, g, 0)
		}
	}
}

// holdList keeps the rows in place in the next frame while the operator is
// on the list e: the pointer is over it, or on the phone a finger presses
// it, drags it or has just flung it (App.ordered).
func (a *App) holdList(c *ui.Context, e ui.Element) {
	if a.mobile {
		a.treeHeld = a.listPressed || a.treeScroll.moving() || a.treeScroll.justDragged(c)
		return
	}
	a.treeHeld = e.Hovered()
}

// rowsUnder draws what is under n, whose own content is depth steps in: the
// running jobs, a line that counts the finished ones, then the rows that
// hold more. A group's sessions come first, what has no session after them.
func (a *App) rowsUnder(c *ui.Context, n *treeNode, depth int) {
	kids := func() {
		for _, k := range n.kids {
			a.nodeRow(c, k, depth+1)
		}
	}
	if n.kind == kindGroup {
		kids()
	}
	for _, j := range n.jobs {
		a.mark("job/"+n.key+"/"+j.ID, a.jobRow(c, j, a.indent(depth+1), a.metrics().job, true).Key("job/"+n.key+"/"+j.ID))
	}
	if s := tally(n.done); s != "" {
		t := c.Theme()
		a.mark("tally/"+n.key, ui.Row(c.Key("tally/"+n.key)).PaddingStart(rowPad+a.indent(depth+1)).PaddingEnd(rowPad).
			MinHeight(a.metrics().job).AlignItems(ui.Center)).Children(func() {
			ui.Text(c, s).FontSize(txtS).TextColor(t.TextMuted).SingleLine().Shrink(1).MinWidth(0).Tooltip("finished jobs, listed in the session's panel")
		})
	}
	if n.kind != kindGroup {
		kids()
	}
}

func (a *App) nodeRow(c *ui.Context, n *treeNode, depth int) {
	depth = min(depth, maxDepth)
	if n.kind == kindSession {
		cd := a.cardOf(n.sess)
		cd.title = a.treeTitle(n.ref)
		a.sessionRow(c, cd, n, depth, a.status(n))
	} else {
		a.lineRow(c, n, depth)
	}
	if !a.folded(n.key) {
		a.rowsUnder(c, n, depth)
	}
}

// indent is how far a level's content is in, inside the shared box.
func (a *App) indent(depth int) float32 { return float32(depth) * a.metrics().step }

// treeTitle is a session's title in the tree, where a default session
// without messages is not named after its group: that is the row above.
func (a *App) treeTitle(ref Ref) string {
	if t := a.sessionTitle(ref); t != ref.Group || sessionName(ref.Session) != "default" {
		return t
	}
	return sessionName(ref.Session)
}

// groupRow is a group's head: its name, how many sessions it has, one status
// and the chevron, all of it folding the group; then "+" for a new session.
func (a *App) groupRow(c *ui.Context, n *treeNode) {
	t := c.Theme()
	m := a.metrics()
	count := 0
	for _, k := range n.kids {
		if k.kind == kindSession {
			count++
		}
	}
	st := a.status(n)
	plus := a.sessionBackend() != nil
	end := float32(rowPad)
	if plus {
		end = 0 // the "+" follows
	}
	tip := []string{n.group, plural(count, "session")}
	if st.txt != "" {
		tip = append(tip, st.txt)
	}
	a.mark("group/"+n.group, ui.Row(c.Key(n.key)).AlignItems(ui.Center).Children(func() {
		b := ui.ButtonBase(c.Key("fold")).Label("Fold " + n.group).Tooltip(strings.Join(tip, "\n")).Expanded(!a.folded(n.key)).
			Grow(1).Shrink(1).MinWidth(0).MinHeight(m.ctl).PaddingStart(rowPad).PaddingEnd(end).Radius(radS).Gap(sp2).AlignItems(ui.Center).Children(func() {
			a.mark("title/"+n.key, ui.Text(c, n.group).FontSize(m.sub).FontWeight(wtBold).SingleLine().Shrink(1).MinWidth(0))
			ui.Text(c, fmt.Sprint(count)).FontSize(txtS).TextColor(t.TextMuted).NoWrap().Shrink(0)
			ui.Spacer(c)
			a.queueCount(c, n.key, a.nodeQueued(n))
			a.statusSlot(c, n.key, st)
			a.chevron(c, n.key)
		})
		a.mark("fold/"+n.key, b)
		if a.rowHit(c, b) {
			a.toggleFold(n.key)
		}
		if plus {
			a.plusButton(c, n.group)
		}
	}))
}

// rowHit makes b a target of the list: it lights up under the pointer, a
// finger's drag on it scrolls, and rowHit reports a click that is no drag.
func (a *App) rowHit(c *ui.Context, b ui.Element) bool {
	if !a.mobile {
		if b.Hovered() {
			b.Background(hoverBg)
		}
		return b.Clicked()
	}
	a.treeScroll.grab(c, b)
	a.listPressed = a.listPressed || b.Pressed()
	return b.Clicked() && !a.treeScroll.justDragged(c)
}

// openRow is rowHit for a row that opens a session, lit while that shows. held:
// the press on it is no tap (pinHeld).
func (a *App) openRow(c *ui.Context, b ui.Element, ref Ref, held bool) {
	hit := a.rowHit(c, b) && !held
	if a.hasSel && a.selected == ref && !a.inboxOpen {
		b.Background(selBg)
	}
	if hit {
		a.Select(ref)
		if a.mobile {
			a.OpenChat()
		}
	}
}

func (a *App) chevron(c *ui.Context, key string) ui.Element {
	ic := icChevDown
	if a.folded(key) {
		ic = icChevron
	}
	return ui.Icon(c, ic).Width(iconS).Height(iconS).TextColor(c.Theme().TextMuted).Shrink(0)
}

// sessionRow is a session's row, two lines: the title and one status, then
// the session and what it runs on. n is its node in the tree, nil in a
// search result, which names the group and holds nothing.
func (a *App) sessionRow(c *ui.Context, cd card, n *treeNode, depth int, st nodeStatus) {
	t := c.Theme()
	m := a.metrics()
	s := cd.s
	ref := s.ref.String()
	if cd.pinned {
		ref = "pin:" + ref
	}
	kids := n != nil && n.hasChildren()
	ui.Column(c.Key("row/" + ref)).AlignItems(ui.Stretch).Children(func() {
		b := ui.ButtonBase(c.Key("open")).Label(SessionLabel(s.s)).Tooltip(a.rowTip(cd)).Column(). // the label tests click
														PaddingStart(rowPad + a.indent(depth)).PaddingEnd(rowPad).PaddingY(m.padY).Radius(radS).AlignItems(ui.Stretch).Children(func() {
			ui.Row(c).Height(m.titleH).Gap(slotGap).AlignItems(ui.Center).Children(func() {
				wt := wtMedium
				if s.s.Unread > 0 {
					wt = wtBold
				}
				a.mark("title/"+ref, ui.Text(c, cd.title).FontSize(m.title).FontWeight(wt).SingleLine().Shrink(1).MinWidth(0))
				ui.Spacer(c)
				a.statusSlot(c, ref, st)
			})
			ui.Row(c).Height(m.subH).Gap(sp2).AlignItems(ui.Center).Children(func() {
				a.mark("sub/"+ref, ui.Text(c, a.rowSub(cd, n != nil)).FontSize(m.sub).TextColor(t.TextMuted).SingleLine().Shrink(1).MinWidth(0))
				ui.Spacer(c)
				if n != nil {
					a.queueCount(c, ref, a.nodeQueued(n))
				} else {
					a.queueCount(c, ref, a.queued(s))
				}
				if a.mobile && s.s.Pin > 0 {
					a.mark("pinned/"+ref, ui.Icon(c, icPin).Width(iconS).Height(iconS).TextColor(t.TextMuted).Shrink(0))
				}
				if kids {
					// The chevron's place; foldButton draws it over this.
					a.mark("chev/"+ref, ui.Box(c).Width(iconS).Height(iconS).Shrink(0))
				}
				a.modeBadge(c, ref, s.s.Mode)
			})
		})
		a.mark("row/"+ref, b)
		can := a.mobile && n != nil && a.canPin(s.ref, false)
		a.openRow(c, b, s.ref, can && a.pinHeld(c, b, n.key))
		if can {
			defer a.pinLine(c, n.key, "", s.ref, false)
		}
		if !kids {
			return
		}
		end := rowPad + m.subH + sp2 // from the glyph's end to the row's, past the mode
		a.foldButton(c, n, ref, m.rowH()-m.foldW-m.foldBot, end)
	})
}

// foldButton is the chevron of a row that opens something else: laid over
// the row, top down from its top, with the glyph end before the row's end.
// It is a finger wide on the phone and moves nothing on the row.
func (a *App) foldButton(c *ui.Context, n *treeNode, name string, top, end float32) {
	m := a.metrics()
	right := max(0, end-(m.foldW-iconS)/2) // centred on the glyph where that fits
	b := ui.ButtonBase(c.Key("fold")).Label("Fold " + name).Tooltip("Show or hide what " + name + " started").Expanded(!a.folded(n.key)).
		Absolute().Right(right).Top(top).Width(m.foldW).Height(m.foldW).Radius(radS).PaddingEnd(end - right).
		Justify(ui.End).AlignItems(ui.Center).Children(func() { a.chevron(c, n.key) })
	a.mark("fold/"+n.key, b)
	hit := a.rowHit(c, b)
	if !a.mobile && b.Hovered() {
		b.Background(c.Theme().SurfacePressed)
	}
	if hit {
		a.toggleFold(n.key)
	}
}

// lineRow is a goal, or the session its judge reviews in: one line that
// opens that session, with the name and one status.
func (a *App) lineRow(c *ui.Context, n *treeNode, depth int) {
	t := c.Theme()
	m := a.metrics()
	name, label, ic, col := "judge", "judge "+n.ref.Session, icCheck, t.TextMuted
	if n.kind == kindGoal {
		name, label, ic = n.goal.Name, "goal "+n.goal.Name, icGoal
		col = goalStatusColor(t, a.shownStatus(n.group, n.goal.Status))
	}
	kids := n.hasChildren()
	st := a.status(n)
	ui.Column(c.Key("line/" + n.key)).AlignItems(ui.Stretch).Children(func() {
		b := ui.ButtonBase(c.Key("open")).Label(label).Tooltip(a.lineTip(n)).
			Gap(sp2).PaddingStart(rowPad + a.indent(depth)).PaddingEnd(rowPad).Radius(radS).MinHeight(m.child).AlignItems(ui.Center).Children(func() {
			ui.Icon(c, ic).Width(12).Height(12).TextColor(col).Shrink(0)
			wt := wtNormal
			if n.sess != nil && n.sess.s.Unread > 0 {
				wt = wtBold
			}
			a.mark("title/"+n.key, ui.Text(c, name).FontSize(m.sub).FontWeight(wt).SingleLine().Shrink(1).MinWidth(0))
			ui.Spacer(c)
			a.queueCount(c, n.key, a.nodeQueued(n))
			a.statusSlot(c, n.key, st)
			if kids {
				ui.Box(c).Width(iconS).Height(iconS).Shrink(0)
			}
		})
		a.mark("line/"+n.key, b)
		a.openRow(c, b, n.ref, false)
		if kids {
			a.foldButton(c, n, label, (m.child-m.foldW)/2, rowPad)
		}
	})
}

// lineTip is a goal's or a judge's tooltip.
func (a *App) lineTip(n *treeNode) string {
	if n.kind == kindJudge {
		return "the goal's judge\nopens " + n.ref.String()
	}
	tip := []string{"goal " + n.goal.Name, strings.ReplaceAll(a.shownStatus(n.group, n.goal.Status), "_", " ")}
	if n.goal.Max > 0 {
		tip = append(tip, fmt.Sprintf("iteration %d of %d", n.goal.Iteration, n.goal.Max))
	}
	if jobs := len(n.jobs) + len(n.done); jobs > 0 {
		tip = append(tip, plural(jobs, "job"))
	}
	return strings.Join(append(tip, "opens "+n.ref.String()), "\n")
}

// rowSub is a session row's second line: the session's name, unless that is
// the title already, then the model and effort. Outside the tree the group
// is in it too.
func (a *App) rowSub(cd card, inTree bool) string {
	ref := cd.s.ref
	name := sessionName(ref.Session)
	var sub []string
	switch {
	case !inTree && cd.title == name:
		sub = append(sub, ref.Group)
	case !inTree:
		sub = append(sub, ref.String())
	case cd.title != name:
		sub = append(sub, name)
	}
	if me := ModelEffort(a.group(ref.Group)); me != "" {
		sub = append(sub, me)
	}
	return strings.Join(sub, " · ")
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
	if n := len(s.Goals); n > 0 {
		tip = append(tip, plural(n, "goal"))
	}
	if n := len(shownJobs(s)); n > 0 {
		tip = append(tip, plural(n, "job"))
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

// dot is a small filled circle before a status.
func dot(c *ui.Context, col ui.Color) { ui.Box(c).Width(8).Height(8).Radius(4).Background(col) }

// modeBadge is a session's permission mode on its row: Y, C or P in a small
// square, each in its colour on a faint tint of it. Most rows are yolo, and
// coral and amber also mean an error and a decision, so it is no pill and no
// dot and does not sit where the status does.
func (a *App) modeBadge(c *ui.Context, ref, mode string) {
	a.mark("mode/"+ref, a.modeLetter(c, mode, a.metrics().subH).Label(modeTip(mode)))
}

// modeLetter is the square itself.
func (a *App) modeLetter(c *ui.Context, mode string, side float32) ui.Element {
	letter, col := modeLook(c.Theme(), mode)
	return ui.Row(c).Width(side).Height(side).Radius(sp1).Shrink(0).
		Justify(ui.Center).AlignItems(ui.Center).Background(col.Alpha(modeTint)).Children(func() {
		ui.Text(c, letter).FontSize(txtS).FontWeight(wtBold).TextColor(col).NoWrap()
	})
}

// modeTint is how much of its colour a mode's badge is filled with.
const modeTint = 0.12

// modeLook is a mode's letter and colour. The bridge leaves yolo, the
// default, out; a mode this client does not know must not pass for it.
func modeLook(t *ui.Theme, mode string) (string, ui.Color) {
	switch mode {
	case "", "yolo":
		return "Y", t.Danger
	case "confirm":
		return "C", t.Warning
	case "plan":
		return "P", info
	}
	return "?", t.Text
}

// modeTip says what a permission mode means.
func modeTip(mode string) string {
	switch mode {
	case "", "yolo":
		return "yolo: tools run without asking"
	case "confirm":
		return "confirm: asks before tools"
	case "plan":
		return "plan: plans only"
	}
	return mode + ": a mode this client does not know"
}

// searchField is the list's search, in line with the rows.
func (a *App) searchField(c *ui.Context, key string) {
	m := a.metrics()
	ui.Row(c).PaddingX(listInset).Children(func() {
		a.mark("search", ui.SearchField(c.Key(key), &a.search).Placeholder("Search").Label("Search sessions").
			FontSize(m.title).Padding(0, rowPad).Radius(radS).Grow(1).MinHeight(max(m.ctl, 36)))
	})
}

// statusSlot draws a row's status: a solid pill for a decision only,
// coloured text for the rest, nothing for a group that has none.
func (a *App) statusSlot(c *ui.Context, name string, st nodeStatus) {
	if st.kind == "" {
		return
	}
	t := c.Theme()
	slot := ui.Row(c.Key("slot")).Gap(sp1 + 2).AlignItems(ui.Center).Shrink(0)
	a.mark("slot/"+name+"/"+st.kind, slot)
	text := func(col ui.Color) ui.Element { return ui.Text(c, st.txt).FontSize(txtS).TextColor(col).NoWrap() }
	slot.Children(func() {
		switch st.kind {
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
		case "state":
			text(goalStatusColor(t, st.txt))
		default:
			text(t.TextMuted)
		}
	})
}
