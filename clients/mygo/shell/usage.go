package shell

// usage.go: what the session has used. Under the message box there is one
// quiet line, the context fill, on the phone also the VM's cpu, memory and
// disk, joined by a metric only when it needs attention; every number is in
// the usage card, which the right panel and the phone's context
// sheet share. The Stats tab has the numbers of the groups (statsview.go).

import (
	"fmt"
	"math"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/egoist/mygo/ui"

	"koto/clients/mygo/backend"
)

// A metric at usageWarn percent is amber, at usageCrit coral.
const (
	usageWarn = 80
	usageCrit = 95
	// usageMaxWarn is how many metrics past usageWarn the line shows.
	usageMaxWarn = 2
)

// usageLineH is the line's height on the desktop, reserved whether or not
// there is anything to show, so the message box never moves. On the phone
// it is a TouchTarget: the line is a button.
const usageLineH = sp6

// percent is frac in whole percent, -1 when unknown (< 0).
func percent(frac float64) int {
	if frac < 0 {
		return -1
	}
	return int(math.Round(frac * 100))
}

// ctxPercent is the context fill, the newer one of the last usage event's, which
// comes at a turn's end, and the stats'.
func (ch *chat) ctxPercent() int {
	switch {
	case ch.hasUse && !ch.ctxStats:
		return percent(ch.usage.CtxPct / 100)
	case ch.hasStats:
		return percent(ch.stats.Ctx)
	}
	return -1
}

// rootPercent is how full the VM's root filesystem is, which installed
// packages fill; -1 when unknown.
func rootPercent(s backend.Stats) int {
	if s.VM == nil || s.VM.RootTotal <= 0 {
		return -1
	}
	return percent(s.VM.Root)
}

// usageColor is normal below usageWarn, then amber, then coral.
func usageColor(t *ui.Theme, pct int, normal ui.Color) ui.Color {
	switch {
	case pct >= usageCrit:
		return t.Danger
	case pct >= usageWarn:
		return t.Warning
	}
	return normal
}

// usagePart is one text of the usage line; pct sets its color, and is 0
// for one that is not a warning. note follows text where there is room.
type usagePart struct {
	text, note string
	pct        int
}

// usageParts is the usage line: the context fill, then what needs
// attention, worst first. The context counts as one of the usageMaxWarn
// when it is among the worst. The cpu and the cache never warn: a busy cpu
// is work, and a cold cache is not a limit. The phone has the VM's numbers
// after the context in any case (vmParts).
func (a *App) usageParts(ch *chat) []usagePart {
	ctx := ch.ctxPercent()
	const ctxName = "context"
	type metric struct {
		name, note string
		pct        int
	}
	ms := []metric{{name: ctxName, pct: ctx}}
	if s := ch.stats; ch.hasStats {
		note := ""
		if left := a.resetsIn(s); left != "" {
			note = ", resets in " + left
		}
		ms = append(ms, metric{"5h limit", note, percent(s.RL5h)}, metric{"7d limit", "", percent(s.RL7d)},
			metric{"memory", "", percent(s.Mem)}, metric{"disk", "", percent(s.Space)})
	}
	sort.SliceStable(ms, func(i, j int) bool { return ms[i].pct > ms[j].pct })
	lead := usagePart{text: fmt.Sprintf("%d%% context", ctx)}
	var warn []usagePart
	for _, m := range ms[:min(len(ms), usageMaxWarn)] {
		switch {
		case m.pct < usageWarn:
		case m.name == ctxName:
			lead.pct = m.pct
		case a.mobile && (m.name == "memory" || m.name == "disk"): // vmParts has it
		default:
			warn = append(warn, usagePart{fmt.Sprintf("%s %d%%", m.name, m.pct), m.note, m.pct})
		}
	}
	parts := slices.Concat(a.vmParts(ch), warn)
	if ctx < 0 {
		return parts
	}
	return append([]usagePart{lead}, parts...)
}

// vmParts are the cpu, memory and disk of the group's VM, which the phone's
// line always has: there the usage card is a screen away. What is not known
// is left out. Plain they are the first to go when the line is full (-1).
func (a *App) vmParts(ch *chat) (out []usagePart) {
	if !a.mobile || !ch.hasStats {
		return nil
	}
	add := func(name string, pct int, warns bool) {
		if pct < 0 {
			return
		}
		p := usagePart{text: fmt.Sprintf("%s %d%%", name, pct), pct: -1}
		if warns && pct >= usageWarn {
			p.pct = pct
		}
		out = append(out, p)
	}
	add("cpu", percent(ch.stats.CPU), false)
	add("memory", percent(ch.stats.Mem), true)
	add("disk", percent(ch.stats.Space), true)
	return out
}

// fitPhone is fitUsage with shorter names before a number has to go.
func fitPhone(parts []usagePart, room, sep float32, width func(string) float32) []usagePart {
	out := fitUsage(parts, room, sep, width)
	if len(out) == len(parts) {
		return out
	}
	brief := slices.Clone(parts)
	for i := range brief {
		brief[i].text = strings.NewReplacer("context", "ctx", "memory", "mem").Replace(brief[i].text)
	}
	return fitUsage(brief, room, sep, width)
}

// resetsIn is the time to the 5h window's reset, "1h 12m"; "" when it is
// unknown or past.
func (a *App) resetsIn(s backend.Stats) string {
	if s.RL5h < 0 || s.RL5hEnds <= 0 {
		return ""
	}
	left := time.Unix(s.RL5hEnds, 0).Sub(a.now())
	switch m := int(left.Minutes()); {
	case left <= 0:
		return ""
	case m < 1:
		return "under 1m"
	case m < 60:
		return fmt.Sprintf("%dm", m)
	default:
		return fmt.Sprintf("%dh %02dm", m/60, m%60)
	}
}

// fitUsage is what of parts fits in room, each text measured by width and
// sep the space between two. No number is ever cut: first the notes go (they
// are in the card), then the lowest metric, the plain context (0) before
// the second warning. The worst one always stays.
func fitUsage(parts []usagePart, room, sep float32, width func(string) float32) []usagePart {
	fits := func(ps []usagePart) bool {
		need := sep*float32(len(ps)-1) + 1 // 1 for rounding
		for _, p := range ps {
			need += width(p.text + p.note)
		}
		return need <= room
	}
	if fits(parts) {
		return parts
	}
	out := slices.Clone(parts)
	for i := range out {
		out[i].note = ""
	}
	for len(out) > 1 && !fits(out) {
		low := 0
		for i, p := range out {
			if p.pct < out[low].pct || p.pct == out[low].pct && p.pct > 0 {
				low = i
			}
		}
		out = slices.Delete(out, low, low+1)
	}
	return out
}

// usageStrip is the line under the message box, desktop and phone alike.
// It never wraps and never cuts a number (fitUsage). A click opens the
// usage card: the right panel, on the phone the context sheet.
func (a *App) usageStrip(c *ui.Context) {
	a.usageLine = a.usageLine[:0]
	ch := a.current()
	if ch == nil {
		return
	}
	h := max(usageLineH, a.touchMin())
	parts := a.usageParts(ch)
	if len(parts) == 0 {
		ui.Box(c.Key("usage")).Height(h)
		return
	}
	t := c.Theme()
	const pad, gap = sp2, sp1
	var all []string
	for _, p := range parts {
		all = append(all, p.text+p.note)
	}
	old := a.old(c, ch.numbersAt())
	if old {
		all = append(all, "old")
	}
	width := func(s string) float32 {
		w, _ := c.MeasureText(0, ui.Span{Text: s, Size: txtS})
		return w
	}
	row := ui.Row(c.Key("usage")).Height(h).PaddingX(pad).AlignItems(ui.Stretch)
	room := row.Bounds().W - 2*pad
	if room <= 0 || a.usageW != a.width {
		a.usageW = a.width
		c.AnimationFrame() // the bounds are the last frame's: lay out once more
	}
	row.Children(func() {
		b := ui.ButtonBase(c.Key("usage/open")).Label("Usage: " + strings.Join(all, ", ")).
			Tooltip("Show all usage").Gap(gap).AlignItems(ui.Center).Children(func() {
			sep, left := width("·")+2*gap, room
			if old { // the mark always stays
				left -= width("old") + sep
			}
			fit := fitUsage
			if a.mobile {
				fit = fitPhone
			}
			for i, p := range fit(parts, left, sep, width) {
				if i > 0 {
					ui.Text(c, "·").FontSize(txtS).TextColor(t.TextMuted).NoWrap()
				}
				s := p.text + p.note
				el := ui.Text(c.Key("usage/"+p.text), s).FontSize(txtS).TextColor(usageColor(t, p.pct, t.TextMuted)).NoWrap()
				r := el.Bounds()
				a.usageLine = append(a.usageLine, SnapText{Text: s, Box: [4]float32{r.X, r.Y, r.W, r.H}, Need: width(s)})
			}
			if old {
				ui.Text(c, "·").FontSize(txtS).TextColor(t.TextMuted).NoWrap()
				oldMark(c)
			}
		})
		if b.Clicked() {
			if a.mobile {
				a.OpenSheet()
			} else {
				a.panelOpen = true
			}
		}
	})
}

// usageCard is every number of ch under title: speed, context, limits and
// the VM. Unknown ones (< 0) are left out, and so is a group of them.
func (a *App) usageCard(c *ui.Context, key, title string, ch *chat) {
	if ch == nil || !ch.hasStats && !ch.hasUse {
		return
	}
	t := c.Theme()
	s := ch.stats
	if !ch.hasStats {
		s = backend.Stats{Cache: -1, RL5h: -1, RL7d: -1, CPU: -1, Mem: -1, Space: -1}
	}
	a.mark("panel/"+key, ui.Column(c.Key(key)).Gap(sp4).Padding(rowPad).Radius(radM).Background(t.Surface).Children(func() {
		ui.Row(c).Gap(sp2).AlignItems(ui.Center).Children(func() {
			ui.Text(c, title).FontSize(txtM).Bold().SingleLine().Shrink(1)
			ui.Spacer(c)
			if a.old(c, ch.numbersAt()) {
				oldMark(c)
			}
		})
		usageGroup(c, "Context", ch.hasUse || ch.ctxPercent() >= 0 || s.Cache >= 0, func() {
			usageBar(c, "filled", ch.ctxPercent(), true)
			if ch.hasUse {
				usageText(c, "tokens in", kTokens(ch.usage.TokensIn))
				usageText(c, "tokens out", kTokens(ch.usage.TokensOut))
			}
			usageBar(c, "cache hit", percent(s.Cache), false)
		})
		usageGroup(c, "Limits", s.RL5h >= 0 || s.RL7d >= 0, func() {
			usageBar(c, "5h limit", percent(s.RL5h), true)
			if left := a.resetsIn(s); left != "" {
				usageText(c, "5h resets in", left)
			}
			usageBar(c, "7d limit", percent(s.RL7d), true)
		})
		root := rootPercent(s)
		usageGroup(c, "VM", s.CPU >= 0 || s.Mem >= 0 || s.Space >= 0 || root >= 0, func() {
			usageBar(c, "cpu", percent(s.CPU), false)
			usageBar(c, "memory", percent(s.Mem), true)
			usageBar(c, "disk", percent(s.Space), true)
			usageBar(c, "rootfs", root, true)
		})
		usageGroup(c, "Output", ch.hasStats, func() {
			ui.Row(c.Key("use/this group")).Gap(sp2).AlignItems(ui.Center).Children(func() {
				ui.Text(c, "this group").FontSize(txtS).TextColor(t.TextMuted).NoWrap()
				ui.Spacer(c)
				sparkline(c, "use/speed", 48, 16, ch.tokHist, 10, t.TextMuted).Tooltip("this group's output tokens/s, last 2 minutes")
				ui.Text(c, fmt.Sprintf("%.0f tok/s", s.TokS)).FontSize(txtS).NoWrap()
			})
			usageText(c, "all groups", fmt.Sprintf("%.0f tok/s", a.fleet.tokS))
		})
	}))
}

func usageGroup(c *ui.Context, name string, show bool, rows func()) {
	if !show {
		return
	}
	ui.Column(c.Key("use/" + name)).Gap(sp2).Children(func() {
		ui.Text(c, name).FontSize(txtS).FontWeight(wtMedium).TextColor(c.Theme().TextMuted).NoWrap()
		rows()
	})
}

// usageLabelW is the room of a label before its bar.
const usageLabelW = 84

// usageBar is a row: label, a thin flat bar, the percentage. warns colors
// it past the marks, as the line does. Unknown draws nothing.
func usageBar(c *ui.Context, label string, pct int, warns bool) {
	if pct < 0 {
		return
	}
	t := c.Theme()
	bar, val := t.TextMuted, t.Text
	if warns {
		bar, val = usageColor(t, pct, bar), usageColor(t, pct, val)
	}
	ui.Row(c.Key("use/" + label)).Gap(sp2).AlignItems(ui.Center).Children(func() {
		ui.Text(c, label).FontSize(txtS).TextColor(t.TextMuted).Width(usageLabelW).NoWrap()
		ui.Box(c).Grow(1).Height(4).Radius(2).Background(t.SurfacePressed).Draw(func(p *ui.Painter, r ui.Rect) {
			r.W *= float32(min(pct, 100)) / 100
			p.Fill(r, bar, 2)
		})
		ui.Text(c, fmt.Sprintf("%d%%", pct)).FontSize(txtS).TextColor(val).Width(40).TextAlign(ui.End).NoWrap()
	})
}

// usageText is a row without a bar: label left, value right.
func usageText(c *ui.Context, label, val string) {
	ui.Row(c.Key("use/" + label)).Gap(sp2).AlignItems(ui.Center).Children(func() {
		ui.Text(c, label).FontSize(txtS).TextColor(c.Theme().TextMuted).NoWrap()
		ui.Spacer(c)
		ui.Text(c, val).FontSize(txtS).NoWrap()
	})
}
