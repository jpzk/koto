package shell

// indicators.go: koto-tui's live status in the GUI. The chat header's right
// side has the group's phase with its clocks (or idle) and tok/s · Σ tok/s;
// the bottom row has the VM's cpu/mem/space and ctx, cache and the 5h/7d
// rate-limit windows; the tree marks the groups that are working.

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

// phaseColor: amber at work, as koto-tui's running dot; red while the
// provider retries; muted when idle.
func (a *App) phaseColor(t *ui.Theme, group string) ui.Color {
	act, ok := a.activity[group]
	switch {
	case !ok:
		return t.TextMuted
	case act.phase == "retry":
		return t.Danger
	}
	return t.Warning
}

// amber marks a pending operator decision (cs-ask, tool approvals).
var amber = ui.Hex("#e0a23a")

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
		col = amber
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
		sparkline(c, "act/tok", 56, 16, ch.tokHist, 10, t.Warning).Tooltip("this group's output tokens/s, last 2 minutes")
		ui.Text(c, fmt.Sprintf("%.0f tok/s", ch.stats.TokS)).FontSize(12).Font(mono).TextColor(t.Warning).NoWrap()
		ui.Text(c, fmt.Sprintf("Σ %.0f", ch.stats.TokSAll)).FontSize(12).Font(mono).TextColor(t.TextMuted).NoWrap().
			Tooltip("all groups' output tokens/s")
	})
}

// meter is one chip: label, ring gauge, percentage; frac < 0 (unknown)
// draws nothing. goodHigh flips the colors for the cache, where high is
// good.
func (a *App) meter(c *ui.Context, label string, frac float64, goodHigh bool) {
	if frac < 0 {
		return
	}
	frac = min(frac, 10)
	t := c.Theme()
	bad := frac
	if goodHigh {
		bad = 1 - frac
	}
	col := t.Success
	switch {
	case bad >= 0.85:
		col = t.Danger
	case bad >= 0.6:
		col = t.Warning
	}
	shown := a.gauges[label]
	if shown == nil {
		shown = new(float32)
		a.gauges[label] = shown
	}
	ui.Row(c).Gap(5).AlignItems(ui.Center).Children(func() {
		ui.Text(c, label).FontSize(11).Font(mono).TextColor(t.TextMuted).NoWrap()
		gauge(c, "gauge/"+label, 16, frac, col, t.SurfacePressed, shown)
		ui.Text(c, fmt.Sprintf("%d%%", int(frac*100))).FontSize(11).Font(mono).Bold().TextColor(col).NoWrap()
	}).Tooltip(meterTip[label])
}

var meterTip = map[string]string{
	"cpu":   "the group VM's cpu, over all its vcpus",
	"mem":   "the group VM's memory, as the guest sees it",
	"space": "the group VM's /workspace filesystem",
	"ctx":   "context window filled by the last call",
	"cache": "prompt cache hit of the last call",
	"5h":    "5 hour rate-limit window used",
	"7d":    "7 day rate-limit window used",
}

// usageStrip sits under the message box, desktop and phone alike: the
// group VM's gauges on the left, the budget (context, cache, the 5h and
// 7d windows) on the right. It wraps on a narrow screen.
func (a *App) usageStrip(c *ui.Context) {
	ch := a.current()
	if ch == nil {
		return
	}
	if !ch.hasStats && !ch.hasUse {
		// Hold the strip's first line before data arrives, so the message
		// box does not jump up under the pointer when it does.
		ui.Box(c.Key("usage")).Height(usageLineH)
		return
	}
	s := ch.stats
	t := c.Theme()
	ui.Row(c.Key("usage")).MinHeight(usageLineH).Padding(6, 6, 0, 6).Gap(12).Wrap().AlignItems(ui.Center).Children(func() {
		if ch.hasStats {
			a.meter(c, "cpu", s.CPU, false)
			a.meter(c, "mem", s.Mem, false)
			a.meter(c, "space", s.Space, false)
		}
		ui.Box(c).Grow(1)
		if ch.hasUse {
			ui.Text(c, CtxChip(ch.usage)).FontSize(11).Font(mono).TextColor(t.TextMuted).NoWrap()
		}
		if !ch.hasStats {
			return
		}
		if !ch.hasUse {
			a.meter(c, "ctx", s.Ctx, false)
		}
		a.meter(c, "cache", s.Cache, true)
		a.meter(c, "5h", s.RL5h, false)
		if s.RL5h >= 0 && s.RL5hEnds > 0 {
			if left := time.Unix(s.RL5hEnds, 0).Sub(a.now()); left > 0 {
				ui.Text(c, "↻ "+fmtElapsed(left)).FontSize(11).Font(mono).TextColor(t.TextMuted).NoWrap().
					Tooltip("the 5h window resets in")
			}
		}
		a.meter(c, "7d", s.RL7d, false)
	})
}

// usageLineH is the usage strip's one-line height (6 top padding + a
// line of 11px mono), reserved before the first usage/stats event.
const usageLineH = 22
