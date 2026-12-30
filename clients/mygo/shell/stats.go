package shell

// stats.go: how fresh the numbers are, and which sessions the Stats view
// has the bridge send them for.

import (
	"fmt"
	"slices"
	"sort"
	"time"

	"github.com/egoist/mygo/ui"

	"koto/clients/mygo/backend"
)

// statsOld is the age from which a number is marked old. The bridge sends
// one every 3 s, so this is a few that did not come.
const statsOld = 15 * time.Second

// speedEvery is the least time between two samples of a sparkline. The Stats
// view gets the open session's numbers twice a tick.
const speedEvery = 2 * time.Second

// fleet is all groups' output tokens/s, the last value sent, with whichever
// session's stats it came.
type fleet struct {
	tokS float64
	has  bool
	at   time.Time
}

func (a *App) setFleet(tokS float64) { a.fleet = fleet{tokS, true, a.arrival()} }

// arrival is the time of a number that comes now: none while the connection
// is lost, for that one was still under way when it dropped.
func (a *App) arrival() time.Time {
	if a.link == linkLost {
		return time.Time{}
	}
	return a.now()
}

// setStats takes a session's stats as the newest. UI thread.
func (a *App) setStats(ch *chat, s backend.Stats) {
	now := a.now()
	ch.stats, ch.hasStats, ch.statsAt = s, true, a.arrival()
	ch.ctxStats = s.Ctx >= 0
	if d := now.Sub(ch.speedAt); d >= 0 && d < speedEvery {
		return
	}
	ch.speedAt = now
	ch.tokHist = append(ch.tokHist, s.TokS)
	ch.tokHist = ch.tokHist[max(0, len(ch.tokHist)-40):]
}

// applyFleet takes the numbers of all cards of the Stats view.
func (a *App) applyFleet(ev backend.Event) {
	a.setFleet(ev.TokS)
	for _, s := range ev.Cards {
		if ref := (Ref{s.Group, s.Session}); a.node(ref) != nil {
			a.setStats(a.chatOf(ref), s.Stats)
		}
	}
}

// chatOf is ref's chat, a new one if it was never opened.
func (a *App) chatOf(ref Ref) *chat {
	ch := a.chats[ref]
	if ch == nil {
		ch = &chat{byID: map[string]*item{}}
		a.chats[ref] = ch
	}
	return ch
}

// loseStats marks every number old: the connection dropped, and none is
// fresh again before the bridge sends it.
func (a *App) loseStats() {
	a.fleet.at = time.Time{}
	for _, ch := range a.chats {
		ch.statsAt, ch.usageAt = time.Time{}, time.Time{}
	}
}

// old reports whether a value of at is too old to pass for live. While it is
// not, it has the window drawn again when it gets so: no event comes then.
func (a *App) old(c *ui.Context, at time.Time) bool {
	left := statsOld - a.now().Sub(at)
	if at.IsZero() || left <= 0 {
		return true
	}
	c.After(left)
	return false
}

// numbersAt is when ch's numbers came.
func (ch *chat) numbersAt() time.Time {
	if ch.hasStats {
		return ch.statsAt
	}
	return ch.usageAt
}

// oldMark is the word next to a number that is not live any more.
func oldMark(c *ui.Context) {
	ui.Text(c, "old").Tooltip("No new value for a while").FontSize(txtS).TextColor(c.Theme().Warning).NoWrap()
}

// statsCards are the cards of the Stats view: one session of every group,
// opened before or not (the default one, else the first), and each other that
// has sent stats. The groups come first where backend.MaxWatched cuts them;
// more is what it left out.
func (a *App) statsCards() (refs []Ref, more int) {
	var rest []Ref
	for _, g := range a.groups {
		var here []*sessionNode
		for _, s := range g.sessions {
			if !s.s.Gone {
				here = append(here, s)
			}
		}
		if len(here) == 0 {
			continue
		}
		lead := max(0, slices.IndexFunc(here, func(s *sessionNode) bool { return sessionName(s.ref.Session) == "default" }))
		refs = append(refs, here[lead].ref)
		for i, s := range here {
			if ch := a.chats[s.ref]; i != lead && ch != nil && ch.hasStats {
				rest = append(rest, s.ref)
			}
		}
	}
	refs = append(refs, rest...)
	more = max(0, len(refs)-backend.MaxWatched)
	refs = refs[:len(refs)-more]
	sort.Slice(refs, func(i, j int) bool { return refs[i].String() < refs[j].String() })
	return refs, more
}

// chatShown reports whether the open session's chat is on the screen, with
// the line under it, the usage panel or the phone's sheet.
func (a *App) chatShown() bool {
	l := a.Layout()
	return a.hasSel && (l == "desktop" || l == "mobile-chat")
}

// watchStats asks the bridge for the open session's numbers while its chat
// is on screen, for those of the cards while the Stats view is, and for none
// otherwise. Every frame.
func (a *App) watchStats(c *ui.Context) {
	if cs, ok := a.be.(backend.ChatStatsBackend); ok {
		want := int8(-1)
		if a.chatShown() && !c.WindowHidden() {
			want = 1
		}
		if want != a.chatStats {
			a.chatStats = want
			cs.ShowStats(want == 1)
		}
	}
	sb, ok := a.be.(backend.StatsBackend)
	if !ok {
		return
	}
	var want []backend.SessionRef
	if a.Layout() == "mobile-tree" && a.MobileTab() == "stats" && !c.WindowHidden() {
		refs, _ := a.statsCards()
		for _, r := range refs {
			want = append(want, backend.SessionRef{Group: r.Group, Session: r.Session})
		}
	}
	if !slices.Equal(want, a.watched) {
		a.watched = want
		sb.WatchStats(slices.Clone(want))
	}
}

// mobileStats is the stats tab: the fleet's output tokens/s and the usage
// card of every group, live while it is open.
func (a *App) mobileStats(c *ui.Context) {
	t := c.Theme()
	screenTitle(c, "Stats", nil)
	refs, more := a.statsCards()
	ui.Scroll(c.Key("m/stats")).Grow(1).PaddingX(listInset).PaddingY(sp1).Gap(sp2).AlignItems(ui.Stretch).Children(func() {
		ui.Column(c.Key("m/fleet")).Padding(rowPad).Radius(radM).Background(t.Surface).Gap(sp1).Children(func() {
			old := a.fleet.has && a.old(c, a.fleet.at)
			ui.Row(c).Gap(sp2).AlignItems(ui.Center).Children(func() {
				ui.Text(c, "Fleet").FontSize(txtS).TextColor(t.TextMuted)
				ui.Spacer(c)
				if old {
					oldMark(c)
				}
			})
			if !a.fleet.has {
				ui.Text(c, "no data yet").TextColor(t.TextMuted)
				return
			}
			col := t.Success
			if old {
				col = t.TextMuted
			}
			ui.Text(c, fmt.Sprintf("%.0f tok/s", a.fleet.tokS)).FontSize(txtXL).Bold().Font(mono).TextColor(col)
		})
		for _, r := range refs {
			key := "m/st/" + r.String()
			if ch := a.chats[r]; ch != nil && (ch.hasStats || ch.hasUse) {
				a.usageCard(c, key, r.String(), ch)
				continue
			}
			ui.Column(c.Key(key)).Gap(sp1).Padding(rowPad).Radius(radM).Background(t.Surface).Children(func() {
				ui.Text(c, r.String()).FontSize(txtM).Bold().SingleLine().Shrink(1)
				ui.Text(c, "no data yet").FontSize(txtS).TextColor(t.TextMuted)
			})
		}
		if more > 0 {
			ui.Text(c, fmt.Sprintf("%d more not shown", more)).FontSize(txtS).TextColor(t.TextMuted).Padding(sp1, rowPad)
		}
	})
}
