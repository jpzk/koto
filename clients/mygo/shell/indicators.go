package shell

// indicators.go: koto-tui's live status in the GUI. The chat header's right
// side has the group's phase with its clocks (or idle) and tok/s · Σ tok/s;
// the tree marks the groups that are working. The gauges are in usage.go.

import (
	"fmt"
	"strings"
	"time"

	"github.com/egoist/mygo/ui"

	"koto/clients/mygo/backend"
)

// actInfo is a group's live phase. since starts the phase, turnSince the
// turn: a turn cycling llm, stream, work restarts the first clock every few
// seconds, and only the second says whether it is stuck.
type actInfo struct {
	phase, detail, session string
	since, turnSince       time.Time
}

func (a *App) applyActivity(ev backend.Event) {
	if ev.Phase == "" {
		delete(a.activity, ev.Group)
		return
	}
	now := a.now()
	since := now
	if ev.Since > 0 {
		if t := time.Unix(0, int64(ev.Since*float64(time.Second))); t.Before(now) {
			since = t
		}
	}
	turn := since
	if prev, ok := a.activity[ev.Group]; ok {
		turn = prev.turnSince
	}
	a.activity[ev.Group] = actInfo{phase: ev.Phase, detail: ev.Detail, session: ev.Session, since: since, turnSince: turn}
}

func (a *App) now() time.Time {
	if a.clock != nil {
		return a.clock()
	}
	return time.Now()
}

// Working reports whether group has a turn in flight.
func (a *App) Working(group string) bool { _, ok := a.activity[group]; return ok }

// activityLabel is koto-tui's wording of a daemon phase; an unknown phase
// (a newer daemon) shows by its name.
func activityLabel(phase string) string {
	switch phase {
	case "boot":
		return "booting microVM"
	case "send":
		return "starting turn"
	case "llm":
		return "waiting for model"
	case "retry":
		return "provider retry"
	case "stream":
		return "receiving"
	case "work":
		return "running tools"
	case "convert":
		return "converting image"
	case "sysimg":
		return "building sys.img"
	}
	return phase
}

// fmtElapsed is 9s, 1m05s, 1h02m.
func fmtElapsed(d time.Duration) string {
	s := int(d.Seconds())
	switch {
	case s < 60:
		return fmt.Sprintf("%ds", max(s, 0))
	case s < 3600:
		return fmt.Sprintf("%dm%02ds", s/60, s%60)
	}
	return fmt.Sprintf("%dh%02dm", s/3600, s%3600/60)
}

// ActivityText is the header's phase line: "waiting for model… 12s · turn
// 1m05s (detail)", or "idle".
func (a *App) ActivityText(group string) string {
	act, ok := a.activity[group]
	if !ok {
		return "idle"
	}
	now := a.now()
	txt := activityLabel(act.phase) + "… " + fmtElapsed(now.Sub(act.since))
	if turn := now.Sub(act.turnSince); turn-now.Sub(act.since) >= time.Second {
		txt += " · turn " + fmtElapsed(turn)
	}
	if act.detail != "" {
		txt += " (" + act.detail + ")"
	}
	return txt
}

// treeBusy is the tree's clock for a working group: "1m05s", its turn
// clock; "" when idle.
func (a *App) treeBusy(group string) string {
	act, ok := a.activity[group]
	if !ok {
		return ""
	}
	return fmtElapsed(a.now().Sub(act.turnSince))
}

// tick keeps the clocks moving: a frame a second while anything works.
func (a *App) tick(c *ui.Context) {
	if len(a.activity) > 0 {
		c.After(time.Second)
	}
}

// phaseColor: green at work; coral while the provider retries; muted
// when idle.
func (a *App) phaseColor(t *ui.Theme, group string) ui.Color {
	act, ok := a.activity[group]
	switch {
	case !ok:
		return t.TextMuted
	case act.phase == "retry":
		return t.Danger
	}
	return t.Success
}

// SessionStatus is the selected session's own state for the header, not
// its group's or the fleet's, by the status rule in state.go: "decision N",
// the running phase with its clocks, "turn idle · goal running",
// "VM stopped", else "turn idle · <age>".
func (a *App) SessionStatus(ref Ref) (txt string, working bool) {
	st := a.State(ref)
	_, txt = a.statusText(ref, st)
	return txt, st.Turn
}

// headerStatus is the chat header's right side: a spinner and the phase
// with its clocks, then the group's tok/s as a sparkline, and the fleet's.
func (a *App) headerStatus(c *ui.Context, ch *chat, compact bool) {
	t := c.Theme()
	if !a.hasSel {
		return
	}
	g := a.selected.Group
	txt, working := a.SessionStatus(a.selected)
	col := t.TextMuted
	switch {
	case working:
		col = a.phaseColor(t, g)
	case strings.HasPrefix(txt, "decision"):
		col = t.Warning
	}
	if compact && working {
		txt = activityLabel(a.activity[g].phase)
	}
	ui.Row(c).Gap(6).AlignItems(ui.Center).Shrink(1).MinWidth(0).Children(func() {
		spinner(c, "act/spin", 14, col, working)
		ui.Text(c, txt).FontSize(12).TextColor(col).SingleLine().Shrink(1).
			Tooltip("state of " + a.selected.String())
	})
	if compact || ch == nil || !ch.hasStats {
		return
	}
	ui.Row(c).Gap(6).AlignItems(ui.Center).Children(func() {
		sparkline(c, "act/tok", 56, 16, ch.tokHist, 10, t.Success).Tooltip("this group's output tokens/s, last 2 minutes")
		ui.Text(c, fmt.Sprintf("%.0f tok/s", ch.stats.TokS)).FontSize(12).Font(mono).TextColor(t.Success).NoWrap()
		ui.Text(c, fmt.Sprintf("Σ %.0f", ch.stats.TokSAll)).FontSize(12).Font(mono).TextColor(t.TextMuted).NoWrap().
			Tooltip("all groups' output tokens/s")
	})
}
