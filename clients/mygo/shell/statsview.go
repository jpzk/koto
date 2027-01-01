package shell

// statsview.go: the phone's Stats tab (#320). On top a card for all groups
// with the limits and the host, under it the menu, then a short card for each
// group, or the one picked in the menu in full. Groups only: the numbers of a
// session are in its usage card (usage.go). What is not known has no row.

import (
	"fmt"
	"math"
	"slices"
	"strings"

	"github.com/egoist/mygo/ui"

	"koto/clients/mygo/backend"
)

const allGroups = "All groups"

// statsNames are the groups of the Stats view, by name.
func (a *App) statsNames() []string {
	names := make([]string, 0, len(a.groups))
	for _, g := range a.groups {
		names = append(names, g.g.Name)
	}
	slices.Sort(names)
	return names
}

// statsRefs are the sessions to ask the bridge for: one of every group, its
// default one, else the first. Above backend.MaxWatched the last groups have
// no numbers, but never the picked one.
func (a *App) statsRefs() []backend.SessionRef {
	names := a.statsNames()
	if i := slices.Index(names, a.statsPick); i >= backend.MaxWatched {
		names[backend.MaxWatched-1] = a.statsPick
	}
	names = names[:min(len(names), backend.MaxWatched)]
	refs := make([]backend.SessionRef, 0, len(names))
	for _, name := range names {
		ref, found := backend.SessionRef{Group: name}, false
		for _, s := range a.groupNode(name).sessions {
			def := sessionName(s.ref.Session) == "default"
			if !s.s.Gone && (def || !found) {
				ref.Session, found = s.ref.Session, true
			}
			if def {
				break
			}
		}
		refs = append(refs, ref)
	}
	return refs
}

// statsMenuShows: the menu of the Stats tab is open and on the screen.
func (a *App) statsMenuShows() bool {
	return a.statsMenu && a.mobile && !a.mobileChat && !a.inboxOpen && a.view == nil && a.MobileTab() == "stats"
}

// pickStats has the Stats view show one group, or all for "". UI thread.
func (a *App) pickStats(group string) {
	a.statsMenu = false
	if group != a.statsPick {
		a.statsPick, a.statsScroll = group, dragScroll{}
	}
}

// ---- drawing ----

// mobileStats is the stats tab, live while it is open.
func (a *App) mobileStats(c *ui.Context) {
	screenTitle(c, "Stats", nil)
	a.statsScroll.before()
	sc := ui.Scroll(c.Key("m/stats/" + a.statsPick)).Grow(1).PaddingX(listInset).PaddingY(sp1).Gap(sp2).AlignItems(ui.Stretch).Children(func() {
		a.fleetCard(c)
		if !a.loaded {
			return
		}
		a.statsPicker(c)
		switch {
		case a.statsMenu: // in the place of the cards
		case a.statsPick != "":
			a.groupDetail(c, a.groupNode(a.statsPick))
		default:
			for _, name := range a.statsNames() {
				a.groupCard(c, name)
			}
		}
	})
	a.statsScroll.attach(c, sc)
}

func statsCard(c *ui.Context, key string, rows func()) ui.Element {
	return ui.Column(c.Key(key)).Gap(sp2).Padding(rowPad).Radius(radM).Background(c.Theme().Surface).Shrink(0).Children(rows)
}

// statsTitle is a card's first row: its name, "old" if so, then right.
func statsTitle(c *ui.Context, name string, old bool, right func()) {
	ui.Row(c).Gap(sp2).AlignItems(ui.Center).Children(func() {
		ui.Text(c, name).FontSize(txtM).Bold().SingleLine().Shrink(1).MinWidth(0)
		ui.Spacer(c)
		if old {
			oldMark(c)
		}
		if right != nil {
			right()
		}
	})
}

// speedText is a speed in large, muted once it is old.
func speedText(c *ui.Context, tokS float64, old bool) {
	col := c.Theme().Success
	if old {
		col = c.Theme().TextMuted
	}
	ui.Text(c, tokSText(tokS)).FontSize(txtL).Bold().Font(mono).TextColor(col).NoWrap().Shrink(0)
}

func tokSText(v float64) string { return fmt.Sprintf("%.0f tok/s", v) }

// fleetCard is what all groups share: the output, the account's limits, and
// the host. A part that is older than the speed says so itself.
func (a *App) fleetCard(c *ui.Context) {
	f, l, h := a.fleet, a.limits, a.host
	old := f.has && a.old(c, f.at)
	a.mark("stats/fleet", statsCard(c, "m/fleet", func() {
		statsTitle(c, allGroups, old, func() {
			if f.has {
				speedText(c, f.tokS, old)
			}
		})
		if !f.has {
			ui.Text(c, "no data yet").FontSize(txtS).TextColor(c.Theme().TextMuted)
		}
		part := func(name string, old bool, rows func()) {
			ui.Column(c.Key("use/" + name)).Gap(sp2).Children(func() {
				if old {
					ui.Row(c).Gap(sp2).AlignItems(ui.Center).Children(func() {
						ui.Text(c, name).FontSize(txtS).TextColor(c.Theme().TextMuted).NoWrap()
						ui.Spacer(c)
						oldMark(c)
					})
				}
				rows()
			})
		}
		// A reading from before the window was reset says nothing any more.
		left := a.resetsIn(l.s)
		if l.s.RL5hEnds > 0 && left == "" {
			l.s.RL5h = -1
		}
		if l.has() {
			part("limits", a.old(c, l.at) && !old, func() {
				usageBar(c, "5h limit", percent(l.s.RL5h), true)
				if left != "" {
					usageText(c, "5h resets in", left)
				}
				usageBar(c, "7d limit", percent(l.s.RL7d), true)
			})
		}
		if h.has {
			part("host", a.old(c, h.at) && !old, func() {
				if h.DiskTotal > 0 {
					usageBar(c, "host disk", percent(float64(h.DiskTotal-h.DiskFree)/float64(h.DiskTotal)), true)
					usageNote(c, "host disk free", bytesText(h.DiskFree)+" free")
				}
				switch {
				case h.Groups == 0: // the host says nothing but its disk
				case h.MemCap > 0:
					usageBar(c, "VM memory", percent(float64(h.MemCommitted)/float64(h.MemCap)), true)
					usageNote(c, "VM memory of", ofText(h.MemCommitted, h.MemCap)+" committed")
				default:
					usageText(c, "VM memory committed", bytesText(h.MemCommitted))
				}
				if h.Groups > 0 {
					usageText(c, "groups running", fmt.Sprintf("%d of %d", h.Running, h.Groups))
				}
			})
		}
	}))
}

// has: there is a reading at all.
func (l limits) has() bool { return l.s != (backend.Stats{}) && (l.s.RL5h >= 0 || l.s.RL7d >= 0) }

// statsPicker is the menu that picks what is under it: "Show: builder", and
// open a row for all groups and each one with its speed.
func (a *App) statsPicker(c *ui.Context) {
	t := c.Theme()
	row := func(key, label string, fn func()) ui.Element {
		b := ui.ButtonBase(c.Key(key)).Label(label).MinHeight(TouchTarget).PaddingX(rowPad - sp1).Radius(radS).Gap(sp2).
			AlignItems(ui.Center).Shrink(0).Children(fn)
		a.statsScroll.grab(c, b)
		a.mark("stats/"+key, b)
		return b
	}
	tapped := func(b ui.Element) bool { return b.Clicked() && !a.statsScroll.justDragged(c) }
	shown := a.statsPick
	if shown == "" {
		shown = allGroups
	}
	ui.Column(c.Key("m/statspick")).Padding(sp1).Radius(radM).Background(t.Surface).AlignItems(ui.Stretch).Shrink(0).Children(func() {
		ic := icChevDown
		if a.statsMenu {
			ic = icChevUp
		}
		head := row("show", "Show: "+shown, func() {
			ui.Text(c, "Show:").FontSize(txtM).TextColor(t.TextMuted).NoWrap()
			ui.Text(c, shown).FontSize(txtM).FontWeight(wtMedium).SingleLine().Shrink(1).MinWidth(0)
			ui.Spacer(c)
			ui.Icon(c, ic).Width(iconM).Height(iconM).TextColor(t.TextMuted).Shrink(0)
		}).Expanded(a.statsMenu)
		open := a.statsMenu
		if tapped(head) {
			a.statsMenu = !a.statsMenu
		}
		if !open {
			return
		}
		ui.Box(c).Height(1).Background(t.Border).Shrink(0)
		pick := func(name, group, speed string) {
			on := group == a.statsPick
			label := "Show " + name
			if speed != "" {
				label += ", " + speed
			}
			b := row("pick/"+group, label, func() {
				ui.Row(c).Width(iconM).Shrink(0).Children(func() {
					if on {
						ui.Icon(c, icCheck).Width(iconM).Height(iconM).TextColor(t.Accent)
					}
				})
				ui.Text(c, name).FontSize(txtM).TextColor(t.Text).SingleLine().Shrink(1).MinWidth(0)
				ui.Spacer(c)
				if speed != "" {
					ui.Text(c, speed).FontSize(txtS).Font(mono).TextColor(t.TextMuted).NoWrap().Shrink(0)
				}
			}).Selected(on)
			if on {
				b.Background(t.SurfaceHover)
			}
			if tapped(b) {
				a.pickStats(group)
			}
		}
		// A speed that is old has no place for the word here: it is left out.
		speed := ""
		if a.fleet.has && !a.old(c, a.fleet.at) {
			speed = tokSText(a.fleet.tokS)
		}
		pick(allGroups, "", speed)
		for _, name := range a.statsNames() {
			speed = ""
			if g := a.groupStats[name]; g != nil && !a.old(c, g.at) {
				speed = tokSText(g.s.TokS)
			}
			pick(name, name, speed)
		}
	})
}

// groupCard is the short card of a group.
func (a *App) groupCard(c *ui.Context, name string) {
	t := c.Theme()
	g := a.groupStats[name]
	a.mark("stats/card/"+name, statsCard(c, "m/st/"+name, func() {
		statsTitle(c, name, g != nil && a.old(c, g.at), func() {
			if word, col := a.groupState(c, name); word != "running" { // as the tree, which says only what is not as usual
				ui.Text(c, word).FontSize(txtS).TextColor(col).NoWrap().Shrink(0)
			}
		})
		if g == nil {
			ui.Text(c, "no data yet").FontSize(txtS).TextColor(t.TextMuted)
			return
		}
		ui.Row(c.Key("use/output")).Gap(sp2).AlignItems(ui.Center).Children(func() {
			ui.Text(c, "output").FontSize(txtS).TextColor(t.TextMuted).NoWrap()
			ui.Spacer(c)
			sparkline(c, "use/speed", 64, 16, g.hist, 10, t.TextMuted).Tooltip("output tokens/s, last 2 minutes")
			ui.Text(c, tokSText(g.s.TokS)).FontSize(txtS).NoWrap()
		})
		usageBar(c, "cpu", percent(g.s.CPU), false)
		usageBar(c, "memory", percent(g.s.Mem), true)
		usageBar(c, "disk", percent(g.s.Space), true)
		usageBar(c, "rootfs", rootPercent(g.s), true)
	}))
}

// groupState is whether a group's VM runs, and if its turn is stuck.
func (a *App) groupState(c *ui.Context, name string) (string, ui.Color) {
	t := c.Theme()
	g := a.groupStats[name]
	switch {
	case !a.vmUp(name):
		return "stopped", t.Danger
	case g != nil && g.s.Info != nil && g.s.Info.Stalled:
		return "stalled", t.Warning
	}
	return "running", t.Success
}

// groupDetail is everything about one group.
func (a *App) groupDetail(c *ui.Context, n *groupNode) {
	if n == nil {
		return
	}
	t := c.Theme()
	name := n.g.Name
	g := a.groupStats[name]
	a.mark("stats/detail", statsCard(c, "m/detail/"+name, func() {
		old := g != nil && a.old(c, g.at)
		info := &backend.GroupStats{}
		if g != nil && g.s.Info != nil {
			info = g.s.Info
		}
		statsTitle(c, name, old, func() {
			word, col := a.groupState(c, name)
			ui.Text(c, word).FontSize(txtS).TextColor(col).NoWrap().Shrink(0)
		})
		if g == nil {
			ui.Text(c, "no data yet").FontSize(txtS).TextColor(t.TextMuted)
		} else {
			ui.Row(c.Key("use/output")).Gap(sp3).AlignItems(ui.Center).Children(func() {
				speedText(c, g.s.TokS, old)
				sparkline(c, "use/speed", 0, 24, g.hist, 10, t.TextMuted).Grow(1).Tooltip("output tokens/s, last 2 minutes")
			})
			a.vmRows(c, g.s)
		}
		ui.Column(c).Gap(sp4).PaddingTop(sp2).Children(func() {
			effort, model := n.g.Effort, n.g.Model
			usageGroup(c, "Agent", info.Provider != "" || model != "" || effort != "" || info.Network != "", func() {
				known(c, "provider", info.Provider)
				known(c, "model", model)
				known(c, "effort", effort)
				if info.Network == "" {
					return // the daemon does not say, so the rest means nothing
				}
				usageText(c, "network", info.Network)
				switch {
				case info.AllowBad:
					usageText(c, "allowlist", "unreadable, all denied")
				case info.Allow == 0:
					usageText(c, "allowlist", "none")
				case info.Allow == 1:
					usageText(c, "allowlist", "1 entry")
				default:
					usageText(c, "allowlist", fmt.Sprintf("%d entries", info.Allow))
				}
				usageText(c, "sudo", map[bool]string{true: "yes", false: "no"}[info.Sudo])
			})
			w := a.workCounts(n)
			usageGroup(c, "Work", true, func() {
				usageText(c, "goals running", fmt.Sprint(w.goals))
				usageText(c, "jobs running", fmt.Sprint(w.jobs))
				usageText(c, "prompts waiting", fmt.Sprint(w.prompts))
				usageText(c, "approvals waiting", fmt.Sprint(w.approvals))
			})
		})
	}))
}

// vmRows are the group's VM and what it costs the host, with the sizes.
func (a *App) vmRows(c *ui.Context, s backend.Stats) {
	v := s.VM
	if v == nil { // an older bridge: the percentages alone
		v = &backend.VMStats{}
	}
	sized := func(label string, pct int, used, total int64) {
		usageBar(c, label, pct, true)
		if pct >= 0 && total > 0 {
			usageNote(c, label+" of", ofText(used, total))
		}
	}
	root := rootPercent(s)
	ui.Column(c).Gap(sp4).PaddingTop(sp2).Children(func() {
		usageGroup(c, "VM", s.CPU >= 0 || s.Mem >= 0 || s.Space >= 0 || root >= 0, func() {
			usageBar(c, "cpu", percent(s.CPU), false)
			if s.CPU >= 0 && v.VCPUs > 0 {
				usageNote(c, "cpu of", "of "+plural(v.VCPUs, "vCPU"))
			}
			sized("memory", percent(s.Mem), v.MemUsed, v.MemTotal)
			sized("/workspace", percent(s.Space), v.DiskUsed, v.DiskTotal)
			if v.GrowthSpan > 0 {
				usageText(c, "growth", growthText(v.Growth))
			}
			sized("rootfs", root, v.RootUsed, v.RootTotal)
		})
		usageGroup(c, "Host cost", v.Alloc > 0 || v.RSS > 0, func() {
			if v.Alloc > 0 {
				usageText(c, "disk allocated", bytesText(v.Alloc))
			}
			if v.RSS > 0 {
				usageText(c, "VM process memory, peak", bytesText(v.RSS))
			}
		})
	})
}

// workCounts are what a group does and what waits in it, over all its sessions.
type workCounts struct{ goals, jobs, prompts, approvals int }

func (a *App) workCounts(n *groupNode) (w workCounts) {
	for _, s := range n.sessions {
		for _, gl := range s.s.Goals {
			if a.goalWorking(n.g.Name, gl) {
				w.goals++
			}
		}
		for _, j := range s.s.Jobs {
			if a.shownStatus(n.g.Name, j.Status) == "running" {
				w.jobs++
			}
		}
		w.prompts += a.queued(s)
		w.approvals += s.s.Pending
	}
	return w
}

// known is a usageText, and nothing for a value that is not known.
func known(c *ui.Context, label, val string) {
	if val != "" {
		usageText(c, label, val)
	}
}

// usageNote is the line under a usageBar, in line with the bar.
func usageNote(c *ui.Context, key, text string) {
	ui.Text(c.Key("use/"+key), text).FontSize(txtS).TextColor(c.Theme().TextMuted).NoWrap().PaddingStart(usageLabelW + sp2).MarginTop(-sp1)
}

// ---- numbers ----

// bytesText is a size in GB, a small one in MB.
func bytesText(n int64) string {
	if n < 1<<30/10 {
		return fmt.Sprintf("%.0f MB", float64(n)/(1<<20))
	}
	return gbText(n) + " GB"
}

func gbText(n int64) string {
	v := float64(n) / (1 << 30)
	if v >= 100 {
		return fmt.Sprintf("%.0f", v)
	}
	return strings.TrimSuffix(fmt.Sprintf("%.1f", v), ".0")
}

// ofText is "1.7 of 4 GB".
func ofText(used, total int64) string { return gbText(used) + " of " + gbText(total) + " GB" }

// growthText is a disk's growth per hour, "+0.4 GB/h".
func growthText(n int64) string {
	size := bytesText(int64(math.Abs(float64(n))))
	switch {
	case strings.HasPrefix(size, "0 "):
		return "none"
	case n < 0:
		return "-" + size + "/h"
	}
	return "+" + size + "/h"
}
