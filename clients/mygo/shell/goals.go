package shell

// goals.go: a session's goals as children of its card in the sidebar (and
// the phone list), as the TUI tree nests them: one row per goal with its
// iteration and status, folded away with the chevron. A row opens the
// goal's own session (goal-<name>).

import (
	"fmt"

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

// goalStatusColor: moving amber, waiting for a human yellow, met green,
// the rest muted.
func goalStatusColor(t *ui.Theme, status string) ui.Color {
	switch status {
	case "running", "planning":
		return t.Warning
	case "awaiting_approval":
		return ui.Hex("#e0913a")
	case "met":
		return t.Success
	}
	return t.TextMuted
}

// goalChildren draws the fold toggle and, unless folded, a row per goal of
// card cd's session.
func (a *App) goalChildren(c *ui.Context, cd card, mobile bool) {
	goals := cd.s.s.Goals
	if len(goals) == 0 || a.search != "" {
		return
	}
	t := c.Theme()
	parent := cd.s.ref
	folded := a.goalFold[parent]
	hmin := float32(0)
	if mobile {
		hmin = goalRowMinMobile
	}
	k := c.Key("goals/" + parent.String())
	ui.Column(k).PaddingStart(18).Gap(1).Children(func() {
		head := fmt.Sprintf("%d goals", len(goals))
		if len(goals) == 1 {
			head = "1 goal"
		}
		ic := icChevDown
		if folded {
			ic = icChevron
		}
		fb := ui.ButtonBase(k.Key("fold")).Label(head).Tooltip("Show or hide the goals this session set").
			Gap(6).PaddingX(6).PaddingY(2).Radius(6).MinHeight(min(hmin, goalFoldMinMobile)).Justify(ui.Start).AlignItems(ui.Center).Children(func() {
			// As the bucket headers: the label left, count and chevron right, muted.
			ui.Text(k, "Goals").FontSize(11).TextColor(t.TextMuted).NoWrap()
			if folded && cd.kids {
				spinner(k, "gspin/"+parent.String(), 10, t.Warning, true)
			}
			ui.Spacer(k)
			ui.Text(k, fmt.Sprint(len(goals))).FontSize(11).Font(mono).TextColor(t.TextMuted).NoWrap()
			ui.Icon(k, ic).Width(12).Height(12).TextColor(t.TextMuted)
		})
		if mobile {
			a.treeScroll.grab(c, fb)
		}
		if fb.Hovered() {
			fb.Background(ui.Hex("#111111"))
		}
		if fb.Clicked() && !(mobile && a.treeScroll.justDragged(c)) {
			if a.goalFold == nil {
				a.goalFold = map[Ref]bool{}
			}
			a.goalFold[parent] = !folded
		}
		if folded {
			return
		}
		for _, gl := range goals {
			a.goalRow(k, parent.Group, gl, mobile, hmin)
		}
	})
}

func (a *App) goalRow(c *ui.Context, group string, gl backend.Goal, mobile bool, hmin float32) {
	t := c.Theme()
	ref := Ref{Group: group, Session: "goal-" + gl.Name}
	sel := a.hasSel && a.selected == ref
	working := a.goalWorking(group, gl)
	status := a.shownStatus(group, gl.Status)
	col := goalStatusColor(t, status)
	b := ui.ButtonBase(c.Key("goal/" + gl.Name)).Label("goal " + gl.Name).Tooltip("goal · " + status + " · opens " + ref.String()).
		Gap(6).PaddingX(6).PaddingY(4).Radius(6).MinHeight(hmin).AlignItems(ui.Center).Children(func() {
		if working {
			spinner(c, "gs/"+ref.String(), 12, col, true)
		} else {
			ui.Icon(c, icGoal).Width(12).Height(12).TextColor(col)
		}
		ui.Text(c, gl.Name).FontSize(12).SingleLine().Shrink(1)
		ui.Spacer(c)
		if gl.Max > 0 {
			ui.Text(c, fmt.Sprintf("%d/%d", gl.Iteration, gl.Max)).FontSize(11).Font(mono).TextColor(t.TextMuted).NoWrap()
		}
		ui.Text(c, status).FontSize(11).TextColor(col).NoWrap()
	})
	switch {
	case sel:
		b.Background(t.Surface)
	case b.Hovered():
		b.Background(ui.Hex("#111111"))
	}
	if mobile {
		a.treeScroll.grab(c, b)
	}
	if b.Clicked() && !(mobile && a.treeScroll.justDragged(c)) {
		a.Select(ref)
		if mobile {
			a.OpenChat()
		}
	}
}
