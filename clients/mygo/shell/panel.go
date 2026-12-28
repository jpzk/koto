package shell

// panel.go: the desktop right panel, after T3 Code's: a context card with
// what the session runs on, the usage card (usage.go), then "Goals",
// the goals it started (and its jobs, showJobs).
// The top bar's panel icon shows and hides it; it starts hidden, so the
// chat keeps the width by default. Only real data shows: T3's branch,
// commit and changes have no source in the backend contract and are left
// out (docs/t3-features.md).

import (
	"fmt"

	"github.com/egoist/mygo/ui"

	"koto/clients/mygo/backend"
)

const panelW = 300

// rightPanel is the selected session's context, usage and lineage. Its cards
// and rows share one box and padding, as the session list's do.
func (a *App) rightPanel(c *ui.Context) {
	ui.Scroll(c.Key("panel")).Width(panelW).Shrink(0).Background(panelBg).
		PaddingX(listInset).PaddingY(sp2).Gap(sp4).AlignItems(ui.Stretch).Children(func() {
		a.contextCard(c)
		a.usageCard(c, "usagecard", "Usage", a.current())
		a.lineage(c)
		a.configRow(c)
		a.deleteRow(c)
	})
}

// contextCard: the group with its VM's state, then the session, its turn,
// model, permission mode and open approvals. The context window and the speed
// are in the usage card, goals in the list under it.
func (a *App) contextCard(c *ui.Context) {
	t := c.Theme()
	ref := a.selected
	g := a.group(ref.Group)
	sn := a.node(ref)
	st := a.State(ref)
	a.mark("panel/card", ui.Column(c.Key("ctxcard")).Gap(sp1).Padding(rowPad).Radius(radM).Background(t.Surface).Children(func() {
		ui.Row(c).Gap(sp2).AlignItems(ui.Center).PaddingBottom(sp1).Children(func() {
			ui.Text(c, ref.Group).FontSize(txtM).Bold().SingleLine().Shrink(1).MinWidth(0)
			ui.Spacer(c)
			col := t.Danger
			if st.VM {
				col = t.Success
			}
			dot(c, col)
			ui.Text(c, st.VMLabel()).FontSize(txtS).TextColor(col).NoWrap()
		})
		panelRow(c, "session", sessionName(ref.Session))
		turn := "idle"
		if st.Turn {
			turn = a.ActivityText(ref.Group)
			if !a.Working(ref.Group) {
				turn = "running"
			}
		} else if st.Last > 0 {
			turn += ", last message " + ago(a.now(), st.Last)
		}
		panelRow(c, "turn", turn)
		if me := ModelEffort(g); me != "" {
			panelRowEl(c, "model", func() {
				ui.Icon(c, agentIcon(g.Model)).Width(12).Height(12).TextColor(t.TextMuted)
				panelVal(c, me)
			})
		}
		if sn != nil {
			mode := sn.s.Mode
			if mode == "" {
				mode = "yolo"
			}
			panelRowEl(c, "mode", func() { panelVal(c, mode).Tooltip(modeTip(mode)) })
			if sn.s.Pending > 0 {
				panelRowEl(c, "approve", func() { panelVal(c, plural(sn.s.Pending, "tool call")+" waiting").TextColor(t.Warning) })
			}
		}
	}))
}

// lineage is "Goals · N running" and a row per goal (it opens the goal's
// session), with showJobs also one per job (its command in the tooltip).
func (a *App) lineage(c *ui.Context) {
	t := c.Theme()
	sn := a.node(a.selected)
	group := a.selected.Group
	var goals []backend.Goal
	var jobs []backend.Job
	if sn != nil {
		goals, jobs = sn.s.Goals, append([]backend.Job(nil), shownJobs(sn.s)...) // copy: statuses are rewritten for display
	}
	title, running := "Goals", 0
	if showJobs {
		title = "Goals & jobs"
	}
	for _, gl := range goals {
		if a.goalWorking(group, gl) {
			running++
		}
	}
	for i := range jobs {
		jobs[i].Status = a.shownStatus(group, jobs[i].Status)
		if jobs[i].Status == "running" {
			running++
		}
	}
	ui.Column(c.Key("lineage")).AlignItems(ui.Stretch).Children(func() {
		ui.Row(c).Height(28).Gap(sp2).PaddingX(rowPad).AlignItems(ui.Center).Children(func() {
			ui.Text(c, title).FontSize(txtS).FontWeight(wtMedium).TextColor(t.TextMuted)
			ui.Spacer(c)
			ui.Text(c, fmt.Sprintf("%d running", running)).FontSize(txtS).TextColor(t.TextMuted)
		})
		if len(goals)+len(jobs) == 0 {
			ui.Text(c, "none").FontSize(txtS).TextColor(t.TextMuted).PaddingX(rowPad)
			return
		}
		for _, gl := range goals {
			b := a.goalRow(c.Key("lin"), group, gl, 0, a.metrics().panelChild, true)
			a.mark("panel/child/"+gl.Name, b)
			if b.Clicked() {
				a.Select(Ref{Group: group, Session: "goal-" + gl.Name})
			}
		}
		for _, j := range jobs {
			a.mark("panel/child/"+j.ID, a.jobRow(c, j, 0, a.metrics().panelChild, true))
		}
	})
}
