package shell

// panel.go: the desktop right panel, after T3 Code's: a context card with
// what the session runs on, then "Goals & jobs", the goals and jobs it started.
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

// rightPanel is the selected session's context and lineage.
func (a *App) rightPanel(c *ui.Context) {
	t := c.Theme()
	ui.Scroll(c.Key("panel")).Width(panelW).Background(panelBg).Border(1, t.Border).
		PaddingX(14).PaddingY(14).Gap(14).Children(func() {
		a.contextCard(c)
		a.lineage(c)
	})
}

// contextCard: the group VM and its state, the session, the model, the
// permission mode, open approvals and the context window.
func (a *App) contextCard(c *ui.Context) {
	t := c.Theme()
	ref := a.selected
	g := a.group(ref.Group)
	sn := a.node(ref)
	ui.Column(c.Key("ctxcard")).Gap(8).Padding(12).Radius(10).Background(t.Surface).Border(1, t.Border).Children(func() {
		ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
			groupChip(c, ref.Group, 18)
			ui.Text(c, ref.Group).FontSize(13).Bold().SingleLine().Shrink(1)
			ui.Spacer(c)
			st := a.State(ref)
			state, col := st.VMLabel(), t.TextMuted
			if st.VM {
				col = t.Success
			}
			ui.Box(c).Width(7).Height(7).Radius(4).Background(col)
			ui.Text(c, state).FontSize(11).TextColor(col).NoWrap()
		})
		panelRow(c, "vm", ref.Group)
		panelRow(c, "session", sessionName(ref.Session))
		// the three states of the status rule (state.go), each by name
		ps := a.State(ref)
		turn := "turn idle"
		if ps.Turn {
			turn = "turn running"
		}
		panelRow(c, "turn", turn)
		goal := "no goal running"
		if ps.Goal {
			goal = "goal running"
		}
		panelRow(c, "goal", goal)
		if g != nil && g.Model != "" {
			panelRow(c, "model", g.Model)
		}
		if sn != nil {
			mode := sn.s.Mode
			if mode == "" {
				mode = "yolo"
			}
			panelRow(c, "mode", mode)
			if sn.s.Pending > 0 {
				panelRow(c, "approve", fmt.Sprintf("%d tool call(s) waiting", sn.s.Pending))
			}
		}
		if ch := a.current(); ch != nil && ch.hasUse {
			panelRow(c, "ctx", CtxChip(ch.usage))
		}
	})
}

// lineage is "Goals & jobs · N running" and a row per goal (it opens the
// goal's session) and per job (its command in the tooltip).
func (a *App) lineage(c *ui.Context) {
	t := c.Theme()
	sn := a.node(a.selected)
	var goals []backend.Goal
	var jobs []backend.Job
	if sn != nil {
		goals, jobs = sn.s.Goals, append([]backend.Job(nil), sn.s.Jobs...) // copy: statuses are rewritten for display
	}
	running := 0
	for _, gl := range goals {
		if a.goalWorking(a.selected.Group, gl) {
			running++
		}
	}
	for i := range jobs {
		jobs[i].Status = a.shownStatus(a.selected.Group, jobs[i].Status)
		if jobs[i].Status == "running" {
			running++
		}
	}
	ui.Column(c.Key("lineage")).Gap(4).Children(func() {
		ui.Row(c).Gap(6).AlignItems(ui.Center).PaddingBottom(4).Children(func() {
			ui.Text(c, "Goals & jobs").FontSize(12).Bold()
			ui.Text(c, fmt.Sprintf("· %d running", running)).FontSize(12).TextColor(t.TextMuted)
		})
		if len(goals)+len(jobs) == 0 {
			ui.Text(c, "no goals or jobs").FontSize(12).TextColor(t.TextMuted)
			return
		}
		for _, gl := range goals {
			a.goalRow(c.Key("lin"), a.selected.Group, gl, false, 0)
		}
		for _, j := range jobs {
			col := t.TextMuted
			if j.Status == "running" {
				col = t.Warning
			}
			ui.Row(c.Key("job/" + j.ID)).Gap(6).PaddingX(6).PaddingY(4).AlignItems(ui.Center).Tooltip(j.Cmd).Children(func() {
				if j.Status == "running" {
					spinner(c, "js/"+j.ID, 12, col, true)
				} else {
					ui.Icon(c, icJob).Width(12).Height(12).TextColor(col)
				}
				ui.Text(c, "job "+j.ID).FontSize(12).SingleLine().Shrink(1)
				ui.Spacer(c)
				ui.Text(c, j.Status).FontSize(11).TextColor(col).NoWrap()
			})
		}
	})
}
