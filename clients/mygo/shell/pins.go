package shell

// pins.go: pinned groups and sessions (#298, #303). The daemon keeps them, so
// they are the same on every device; the client only asks for a change and
// draws what the list says. The desktop has a "Pinned" section above the
// groups. The phone has pinned groups first in its group menu (groupmenu.go)
// and pinned sessions first in their group. A daemon without pins gets no way
// to pin.

import (
	"context"
	"math"
	"slices"
	"time"

	"github.com/egoist/mygo/ui"

	"koto/clients/mygo/backend"
)

const (
	pinTimeout = 30 * time.Second
	pinHold    = 450 * time.Millisecond // a finger this long on a row opens its pin line
	holdSlop   = 8                      // DIPs it may move meanwhile
)

// pinState is what the pins need beyond the list itself.
type pinState struct {
	busy bool   // a change is on its way
	err  string // why the last one failed
	open string // the row (treeNode.key) whose pin line is open, "" for none
	hold rowHold
}

// rowHold is the press on a row of the phone's lists.
type rowHold struct {
	key   string // the row, "" for no press
	at    time.Time
	moved float32
	spent bool // it was held or dragged: letting go is no tap
}

// canPin: the daemon keeps pins, and ref (or with group its group) can have one.
func (a *App) canPin(ref Ref, group bool) bool {
	g := a.group(ref.Group)
	if _, ok := a.be.(backend.PinBackend); !ok || g == nil || !g.CanPin {
		return false
	}
	return group || a.listed(ref)
}

// pinned: ref, or with group its group, is pinned.
func (a *App) pinned(ref Ref, group bool) bool {
	if group {
		g := a.group(ref.Group)
		return g != nil && g.Pin > 0
	}
	n := a.node(ref)
	return n != nil && n.s.Pin > 0
}

// togglePin pins or unpins ref, or with group its group. The list has the
// change once the daemon has it. UI thread.
func (a *App) togglePin(ref Ref, group bool) {
	pb, _ := a.be.(backend.PinBackend)
	if a.pins.busy || !a.canPin(ref, group) {
		return
	}
	on := !a.pinned(ref, group)
	a.pins.busy, a.pins.err = true, ""
	go func() {
		ctx, cancel := context.WithTimeout(a.ctx, pinTimeout)
		defer cancel()
		var err error
		if group {
			err = pb.PinGroup(ctx, ref.Group, on)
		} else {
			err = pb.PinSession(ctx, ref.Group, ref.Session, on)
		}
		a.post(func() {
			a.pins.busy = false
			if err == nil {
				a.pins.open = ""
				return
			}
			a.pins.err = "Not changed: " + callText(err)
			if !a.mobile {
				a.errText = a.pins.err
			}
		})
	}()
}

func pinWord(on bool) string {
	if on {
		return "Unpin"
	}
	return "Pin"
}

// pinnedSessions are the sessions of the desktop's section, in the order in
// which they were pinned.
func (a *App) pinnedSessions() []*sessionNode {
	var out []*sessionNode
	for _, g := range a.groups {
		for _, s := range g.sessions {
			if s.s.Pin > 0 && a.listed(s.ref) {
				out = append(out, s)
			}
		}
	}
	slices.SortStableFunc(out, func(x, y *sessionNode) int { return byPin(x.s.Pin, y.s.Pin) })
	return out
}

// byPin orders by the place in the order of pinning, what has none last.
func byPin(x, y int64) int {
	last := func(n int64) int64 {
		if n <= 0 {
			return math.MaxInt64
		}
		return n
	}
	switch x, y = last(x), last(y); {
	case x < y:
		return -1
	case x > y:
		return 1
	}
	return 0
}

// pinnedSection is the desktop's, only there when something is pinned. Its
// rows name the group, as a search result does. They show no children, so
// their status counts what is under the session, as its folded row does.
func (a *App) pinnedSection(c *ui.Context, tree []*treeNode) {
	pins := a.pinnedSessions()
	if len(pins) == 0 {
		return
	}
	t, m := c.Theme(), a.metrics()
	nodes := map[Ref]*treeNode{}
	for _, g := range tree {
		for _, n := range g.kids {
			if n.kind == kindSession {
				nodes[n.ref] = n
			}
		}
	}
	ui.Column(c.Key("pinned")).AlignItems(ui.Stretch).PaddingBottom(sp2).Children(func() {
		a.mark("pinned", ui.Row(c.Key("head")).MinHeight(m.ctl).PaddingX(rowPad).Gap(sp2).AlignItems(ui.Center)).Children(func() {
			ui.Icon(c, icPin).Width(iconS).Height(iconS).TextColor(t.TextMuted).Shrink(0)
			ui.Text(c, "Pinned").FontSize(m.sub).FontWeight(wtBold).NoWrap()
		})
		for _, s := range pins {
			cd := a.cardOf(s)
			cd.pinned = true
			kind, txt := a.rowStatus(cd)
			st := nodeStatus{kind: kind, txt: txt}
			if n := nodes[s.ref]; n != nil && cd.st.VM { // there is no group row here to say that it is stopped
				st = a.rollUp(n, a.ownStatus(n))
			}
			a.sessionRow(c, cd, nil, 0, st)
		}
	})
}

// pinHeld follows the press on row b of the phone's lists, once a frame. A
// finger that stays opens the row's pin line; held says that this press is no
// tap any more.
func (a *App) pinHeld(c *ui.Context, b ui.Element, key string) (held bool) {
	h := &a.pins.hold
	down := b.Pressed()
	if down && h.key != key {
		*h = rowHold{key: key, at: c.Now()}
	}
	if h.key != key {
		return false
	}
	if dx, dy, ok := b.Dragged(); ok {
		h.moved += float32(math.Hypot(float64(dx), float64(dy)))
	}
	switch wait := pinHold - c.Now().Sub(h.at); {
	case !down:
		held = h.spent
		*h = rowHold{}
		return held
	case h.spent:
	case h.moved > holdSlop:
		h.spent = true
	case wait > 0:
		c.After(wait)
	default:
		h.spent = true
		a.openPinLine(key)
	}
	return h.spent
}

// openPinLine opens the pin line of row key, and closes it if it is open.
func (a *App) openPinLine(key string) {
	a.pins.err = ""
	if a.pins.open == key {
		key = ""
	}
	a.pins.open = key
}

// pinLine is the line under a held row that pins or unpins it.
func (a *App) pinLine(c *ui.Context, key, name string, ref Ref, group bool) {
	if a.pins.open != key {
		return
	}
	ui.Column(c.Key("pinline")).AlignItems(ui.Stretch).Children(func() {
		a.pinButton(c, "pinline/"+key, pinWord(a.pinned(ref, group)), name, ref, group)
	})
}

// pinRow is the panel's row that pins the selected session (the phone's
// sheet; the desktop has it in the header's menu).
func (a *App) pinRow(c *ui.Context) {
	if a.canPin(a.selected, false) {
		word := pinWord(a.pinned(a.selected, false)) + " session"
		a.pinButton(c, "panel/pin", word, "", a.selected, false)
	}
}

// pinButton is the button both share, with the error of the last try.
func (a *App) pinButton(c *ui.Context, mark, word, name string, ref Ref, group bool) {
	t, m := c.Theme(), a.metrics()
	label := word
	if name != "" {
		label += " " + name
	}
	b := ui.ButtonBase(c.Key("pin")).Label(label).PaddingX(rowPad).MinHeight(max(btnH, a.touchMin())).
		Radius(radS).Gap(sp2).AlignItems(ui.Center).Disabled(a.pins.busy).Children(func() {
		ui.Icon(c, icPin).Width(iconS).Height(iconS).TextColor(t.Accent).Shrink(0)
		ui.Text(c, word).FontSize(m.sub).NoWrap()
	})
	a.mark(mark, b)
	if b.Clicked() {
		a.togglePin(ref, group)
	}
	if a.pins.err != "" {
		ui.Text(c, a.pins.err).FontSize(txtS).TextColor(t.Danger).PaddingX(rowPad).PaddingBottom(sp2)
	}
}
