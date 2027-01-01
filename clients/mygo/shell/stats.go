package shell

// stats.go: the newest numbers, how fresh they are, and when the bridge is
// asked for them. The Stats view is in statsview.go.

import (
	"slices"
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

// limits are the account's 5h and 7d windows. Every group is on the same
// account, so the newest reading, of whichever group, is the one that counts.
type limits struct {
	s  backend.Stats // only the RL fields
	at time.Time
}

// host is the machine under the groups, as the Stats view got it last.
type host struct {
	backend.HostStats
	has bool
	at  time.Time
}

// groupStats are the newest numbers of a group's VM, with whichever of its
// sessions they came.
type groupStats struct {
	s    backend.Stats
	at   time.Time
	hist []float64 // output tokens/s, as chat.tokHist
	last time.Time // of the last sample of hist
}

// speedSample adds tokS to hist unless the sample before it is too fresh.
func speedSample(hist []float64, last *time.Time, now time.Time, tokS float64) []float64 {
	if d := now.Sub(*last); d >= 0 && d < speedEvery {
		return hist
	}
	*last = now
	hist = append(hist, tokS)
	return hist[max(0, len(hist)-40):]
}

// setGroupStats takes what of s is not about a session. UI thread.
func (a *App) setGroupStats(group string, s backend.Stats) {
	if a.groupNode(group) == nil {
		return
	}
	g := a.groupStats[group]
	if g == nil {
		g = &groupStats{}
		if a.groupStats == nil {
			a.groupStats = map[string]*groupStats{}
		}
		a.groupStats[group] = g
	}
	g.s, g.at = s, a.arrival()
	g.hist = speedSample(g.hist, &g.last, a.now(), s.TokS)
	if s.RL5h >= 0 || s.RL7d >= 0 {
		a.limits = limits{backend.Stats{RL5h: s.RL5h, RL5hEnds: s.RL5hEnds, RL7d: s.RL7d}, a.arrival()}
	}
}

// statsGroupsGone forgets the numbers of groups that are not listed any more.
// If the one the Stats view shows is among them, it shows all groups again.
func (a *App) statsGroupsGone() {
	for name := range a.groupStats {
		if a.groupNode(name) == nil {
			delete(a.groupStats, name)
		}
	}
	if a.statsPick != "" && a.groupNode(a.statsPick) == nil {
		a.statsPick = ""
	}
}

// setStats takes a session's stats as the newest. UI thread.
func (a *App) setStats(ch *chat, s backend.Stats) {
	ch.stats, ch.hasStats, ch.statsAt = s, true, a.arrival()
	ch.ctxStats = s.Ctx >= 0
	ch.tokHist = speedSample(ch.tokHist, &ch.speedAt, a.now(), s.TokS)
}

// applyFleet takes the numbers of all cards of the Stats view.
func (a *App) applyFleet(ev backend.Event) {
	a.setFleet(ev.TokS)
	if ev.Host != nil {
		a.host = host{*ev.Host, true, a.arrival()}
	}
	for _, s := range ev.Cards {
		a.setGroupStats(s.Group, s.Stats)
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
	a.fleet.at, a.limits.at, a.host.at = time.Time{}, time.Time{}, time.Time{}
	for _, g := range a.groupStats {
		g.at = time.Time{}
	}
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

// chatShown reports whether the open session's chat is on the screen, with
// the line under it, the usage panel or the phone's sheet.
func (a *App) chatShown() bool {
	l := a.Layout()
	return a.hasSel && (l == "desktop" || l == "mobile-chat")
}

// watchStats asks the bridge for the open session's numbers while its chat
// is on screen, for those of every group while the Stats view is, and for none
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
		want = a.statsRefs()
	}
	if !slices.Equal(want, a.watched) {
		a.watched = want
		sb.WatchStats(slices.Clone(want))
	}
}
