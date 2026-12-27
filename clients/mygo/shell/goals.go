package shell

// goals.go: a session's goals and running jobs as children of its row in the
// list, as the TUI tree nests them: one row each, a goal with its
// iteration and status, folded away with the row's chevron. A goal opens its
// own session (goal-<name>).

import (
	"fmt"
	"strings"

	"github.com/egoist/mygo/ui"

	"koto/clients/mygo/backend"
)

// goalWorking reports whether a goal is moving: planning or running, or its
// session is in a turn.
func (a *App) goalWorking(group string, gl backend.Goal) bool {
	if !a.vmUp(group) {
		return false
	}
	switch gl.Status {
	case "running", "planning":
		return true
	}
	return a.sessionWorking(Ref{Group: group, Session: "goal-" + gl.Name})
}

// goalStatusColor: moving green, waiting for a human amber, met mint,
// the rest muted.
func goalStatusColor(t *ui.Theme, status string) ui.Color {
	switch status {
	case "running", "planning":
		return t.Success
	case "awaiting_approval":
		return t.Warning
	case "met":
		return settled
	}
	return t.TextMuted
}

// hasChildren: card cd's session set goals or has jobs running, and the
// list is not a flat search result.
func (a *App) hasChildren(cd card) bool {
	return a.search == "" && len(cd.s.s.Goals)+len(a.runningJobs(cd)) > 0
}

// sessionChildren draws, unless folded away with the row's chevron, a row
// per goal of card cd's session and then per running job. The finished jobs
// are in the panel's "Goals & jobs". On the phone they are plain parts of
// the session's block (sessionCard).
func (a *App) sessionChildren(c *ui.Context, cd card, mobile bool) {
	ref := cd.s.ref
	if !a.hasChildren(cd) || a.goalFold[ref] {
		return
	}
	h := a.metrics().child
	k := c.Key("goals/" + ref.String())
	ui.Column(k).AlignItems(ui.Stretch).Children(func() {
		for _, gl := range cd.s.s.Goals {
			b := a.goalRow(k, ref.Group, gl, childIndent, h, !mobile)
			a.mark("child/"+ref.String()+"/"+gl.Name, b)
			if !mobile && b.Clicked() {
				a.Select(Ref{Group: ref.Group, Session: "goal-" + gl.Name})
			}
		}
		for _, j := range a.runningJobs(cd) {
			a.mark("child/"+ref.String()+"/"+j.ID, a.jobRow(k, j, childIndent, h, !mobile))
		}
	})
}

// goalRow is a goal, h high: its name, iteration and status. With open it is
// a button whose click, which the caller handles, opens the goal's own
// session (goal-<name>).
func (a *App) goalRow(c *ui.Context, group string, gl backend.Goal, indent, h float32, open bool) ui.Element {
	t := c.Theme()
	m := a.metrics()
	ref := Ref{Group: group, Session: "goal-" + gl.Name}
	working := a.goalWorking(group, gl)
	status := a.shownStatus(group, gl.Status)
	col := goalStatusColor(t, status)
	txt := strings.ReplaceAll(status, "_", " ")
	k := c.Key("goal/" + gl.Name)
	var b ui.Element
	if open {
		b = ui.ButtonBase(k).Label("goal " + gl.Name).Tooltip("goal · " + txt + " · opens " + ref.String())
	} else {
		b = ui.Row(k)
	}
	b.Gap(sp2).PaddingStart(rowPad + indent).PaddingEnd(rowPad).Radius(radS).MinHeight(h).AlignItems(ui.Center).Children(func() {
		if working {
			spinner(c, "gs/"+ref.String(), 12, col, true)
		} else {
			ui.Icon(c, icGoal).Width(12).Height(12).TextColor(col)
		}
		ui.Text(c, gl.Name).FontSize(m.sub).SingleLine().Shrink(1).MinWidth(0)
		ui.Spacer(c)
		if gl.Max > 0 {
			ui.Text(c, fmt.Sprintf("%d/%d", gl.Iteration, gl.Max)).FontSize(txtS).TextColor(t.TextMuted).NoWrap()
		}
		ui.Text(c, txt).FontSize(txtS).TextColor(col).NoWrap()
	})
	switch {
	case open && a.hasSel && a.selected == ref && !a.inboxOpen:
		b.Background(selBg)
	case open && b.Hovered():
		b.Background(hoverBg)
	}
	return b
}

// jobRow is a background job, h high, its command in the tooltip if tip.
// j.Status is the status as shown (shownStatus).
func (a *App) jobRow(c *ui.Context, j backend.Job, indent, h float32, tip bool) ui.Element {
	t := c.Theme()
	m := a.metrics()
	col := t.TextMuted
	if j.Status == "running" {
		col = t.Success
	}
	r := ui.Row(c.Key("job/" + j.ID)).Gap(sp2).PaddingStart(rowPad + indent).PaddingEnd(rowPad).MinHeight(h).AlignItems(ui.Center)
	if tip {
		r.Tooltip(j.Cmd)
	}
	return r.Children(func() {
		if j.Status == "running" {
			spinner(c, "js/"+j.ID, 12, col, true)
		} else {
			ui.Icon(c, icJob).Width(12).Height(12).TextColor(col)
		}
		ui.Text(c, "job "+j.ID).FontSize(m.sub).SingleLine().Shrink(1).MinWidth(0)
		ui.Spacer(c)
		ui.Text(c, j.Status).FontSize(txtS).TextColor(col).NoWrap()
	})
}
