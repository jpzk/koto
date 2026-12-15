package shell

// indicators.go: koto-tui's live status in the GUI. The chat header's right
// side has the group's phase with its clocks (or idle) and tok/s · Σ tok/s;
// the bottom row has the VM's cpu/mem/space and ctx, cache and the 5h/7d
// rate-limit windows; the tree marks the groups that are working.

import (
	"fmt"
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

// treeBusy is the tree's mark for a working group: "● 1m05s", its turn
// clock; "" when idle.
func (a *App) treeBusy(group string) string {
	act, ok := a.activity[group]
	if !ok {
		return ""
	}
	return "● " + fmtElapsed(a.now().Sub(act.turnSince))
}

// tick keeps the clocks moving: a frame a second while anything works.
func (a *App) tick(c *ui.Context) {
	if len(a.activity) > 0 {
		c.After(time.Second)
	}
}

// headerStatus is the chat header's right side.
func (a *App) headerStatus(c *ui.Context, ch *chat, compact bool) {
	t := c.Theme()
	if !a.hasSel {
		return
	}
	g := a.selected.Group
	col := t.TextMuted
	if a.Working(g) {
		col = t.Warning
		if a.activity[g].phase == "retry" {
			col = t.Danger
		}
	}
	txt := a.ActivityText(g)
	if compact && a.Working(g) {
		txt = "● " + activityLabel(a.activity[g].phase)
	}
	ui.Text(c, txt).FontSize(12).TextColor(col).NoWrap().Shrink(1)
	if compact || ch == nil || !ch.hasStats {
		return
	}
	ui.Text(c, fmt.Sprintf("%.0f tok/s · Σ %.0f tok/s", ch.stats.TokS, ch.stats.TokSAll)).
		FontSize(12).TextColor(t.Warning).NoWrap()
}

// metricsRow is the bottom row: the VM on the left, the session and the
// account on the right, each a label, a bar and a percentage.
func (a *App) metricsRow(c *ui.Context) {
	ch := a.current()
	if ch == nil || !ch.hasStats {
		return
	}
	s := ch.stats
	t := c.Theme()
	bars := !a.mobile
	ui.Row(c).PaddingX(12).PaddingY(3).Gap(12).Background(t.Surface).AlignItems(ui.Center).Children(func() {
		a.meter(c, "cpu", s.CPU, false, bars)
		a.meter(c, "mem", s.Mem, false, bars)
		a.meter(c, "space", s.Space, false, bars)
		ui.Box(c).Grow(1)
		a.meter(c, "ctx", s.Ctx, false, bars)
		a.meter(c, "cache", s.Cache, true, bars)
		if s.RL5h >= 0 && s.RL5hEnds > 0 {
			if left := time.Unix(s.RL5hEnds, 0).Sub(a.now()); left > 0 {
				ui.Text(c, "↻ "+fmtElapsed(left)).FontSize(11).Font(mono).TextColor(t.TextMuted).NoWrap()
			}
		}
		a.meter(c, "5h", s.RL5h, false, bars)
		a.meter(c, "7d", s.RL7d, false, bars)
	})
}

// meter is one chip; frac < 0 (unknown) draws nothing. goodHigh flips
// the colors for the cache, where high is good.
func (a *App) meter(c *ui.Context, label string, frac float64, goodHigh, bar bool) {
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
	ui.Row(c).Gap(4).AlignItems(ui.Center).Children(func() {
		ui.Text(c, label).FontSize(11).Font(mono).TextColor(t.TextMuted).NoWrap()
		if bar {
			const w = 40
			ui.Box(c).Width(w).Height(6).Radius(3).Background(t.Border).Children(func() {
				ui.Box(c).Width(w * float32(min(frac, 1))).Height(6).Radius(3).Background(col)
			})
		}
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
