package shell

import (
	"math"
	"strings"
	"time"

	"github.com/egoist/mygo/ui"
)

// linkview.go: links as they are drawn, clicked and tapped.

// linkTap opens links and the like inside the event of the click or tap.
// The browser lets a page open a tab only as an answer to the user, and
// Safari counts just the event itself: a frame later is too late. So a tap
// is told apart here, from the pointer events as they come (ui's
// ObserveInput), not from Clicked in the next frame.
type linkTap struct {
	down   ui.Point  // where the pointer went down
	at     time.Time // and when
	id     string    // what it went down on, "" for nothing or no tap any more
	last   string    // what a pointer was last let go on, and when
	lastAt time.Time
}

// tapSlop is how far a pointer moves in a tap; more is a drag.
const tapSlop = 8

// watchTaps has the root see each press first. Call it in every frame.
func (a *App) watchTaps(root ui.Element) {
	root.ObserveInput(func(ev ui.InputEvent) {
		p := &a.tap
		switch ev.Kind {
		case ui.InputPointerDown:
			p.id, p.down, p.at = "", ui.Point{X: ev.X, Y: ev.Y}, ev.Time
		case ui.InputPointerUp:
			if ev.Canceled || math.Hypot(float64(ev.X-p.down.X), float64(ev.Y-p.down.Y)) > tapSlop {
				p.id = ""
			}
		}
	})
}

// scrolls are the containers that hold links.
func (a *App) scrolls() []*dragScroll {
	return []*dragScroll{&a.chatScroll, &a.deskChat, &a.inboxScroll}
}

// onTap runs fn when e, known as id, is clicked or tapped: in the event
// itself, with gesture true, or in this frame for a click by the keyboard
// or assistive technology. A drag, a scroll, a second click of a double
// click and a press that stops a fling are no taps.
func (a *App) onTap(c *ui.Context, e ui.Element, id string, fn func(gesture bool)) {
	p := &a.tap
	e.ObserveInput(func(ev ui.InputEvent) {
		switch ev.Kind {
		case ui.InputPointerDown:
			if ev.Button != 0 || ev.Clicks > 1 {
				return
			}
			for _, s := range a.scrolls() {
				if s.moving() {
					return
				}
			}
			p.id = id
		case ui.InputPointerUp:
			if ev.Button != 0 {
				return
			}
			p.last, p.lastAt = id, ev.Time
			if p.id != id {
				return
			}
			p.id = ""
			for _, s := range a.scrolls() {
				if s.movedAt.After(p.at) {
					return
				}
			}
			fn(true)
		}
	})
	if e.Clicked() && !(p.last == id && c.Now().Sub(p.lastAt) < time.Second) {
		fn(false)
		c.AnimationFrame()
	}
}

// SetOpener has open open web addresses in a new tab. gesture tells that
// it is called inside the pointer event of a click or tap. Without one
// (native) the window's Context does.
func (a *App) SetOpener(open func(url string, gesture bool)) { a.opener = open }

// openURL opens u in a new tab. UI thread only.
func (a *App) openURL(u string, gesture bool) {
	if !CanOpen(u) {
		return
	}
	if a.opener != nil {
		a.opener(u, gesture)
		return
	}
	a.pendingOpen = u // runPending
}

// followLink follows a clicked link, whose whole text is label: a web
// address opens in a new tab, after a question if it hides where it goes
// (linkReasons), a workspace path opens the viewer. UI thread only.
func (a *App) followLink(sp LinkSpan, label string, gesture bool) {
	switch sp.Kind {
	case LinkURL:
		if why := linkReasons(sp.Target, label); len(why) > 0 {
			a.confirmURL, a.confirmWhy, a.confirmOpen = sp.Target, why, true
			return
		}
		a.openURL(sp.Target, gesture)
	case LinkPath:
		a.OpenPath(sp.Target)
	}
}

// linkText shows a link inside a paragraph; label is the whole link's
// text, of which sp.Text may be a run.
func (a *App) linkText(c *ui.Context, sp LinkSpan, label string, bold, code bool) {
	e := ui.Text(c, sp.Text).TextColor(info).Underline().Cursor(ui.CursorPointer).Role(ui.RoleLink)
	if bold {
		e.Bold()
	}
	if code {
		e.Font(mono).Background(c.Theme().Surface)
	}
	address := sp.Target
	if sp.Kind == LinkPath {
		address = "/workspace/" + sp.Target
	} else {
		address = plainAddress(address)
	}
	if !a.mobile {
		tip := []rune(address)
		if len(tip) > 300 {
			tip = append(tip[:300], '…')
		}
		e.Tooltip(string(tip))
	}
	e.ContextMenu(func(m *ui.Menu) {
		if m.Item("Copy link address").Chosen() {
			c.WriteClipboard(address)
		}
		if !a.mobile { // a selection there is still copied from here
			m.Separator()
			m.EditItems()
		}
	})
	a.onTap(c, e, sp.Target+"\x00"+label, func(gesture bool) { a.followLink(sp, label, gesture) })
	b := e.Bounds()
	a.links = append(a.links, SnapLink{Text: sp.Text, Target: sp.Target, Box: [4]float32{b.X, b.Y, b.W, b.H}})
}

// inlineRuns shows the runs of a paragraph, in a RichText's Children.
func (a *App) inlineRuns(c *ui.Context, runs []Inline) {
	for j, in := range runs {
		k := c.Key([2]int{j, -1}) // keys are per parent, not nested
		if l := in.Link; l != nil {
			a.linkText(k, LinkSpan{Kind: l.Kind, Text: in.Text, Target: l.Target}, l.Label, in.Bold, in.Code)
			continue
		}
		if in.Code {
			if kind, target := classify(in.Text); kind != LinkPlain {
				a.linkText(k, LinkSpan{Kind: kind, Text: in.Text, Target: target}, in.Text, in.Bold, true)
				continue
			}
			ui.Text(k, in.Text).Font(mono).Background(c.Theme().Surface)
			continue
		}
		a.spans(c, DetectLinks(in.Text), in.Bold, j)
	}
}

// spans shows plain text and its bare links; run keeps the keys of several
// runs in one paragraph apart.
func (a *App) spans(c *ui.Context, sps []LinkSpan, bold bool, run int) {
	for i, sp := range sps {
		k := c.Key([2]int{run, i})
		if sp.Kind != LinkPlain {
			a.linkText(k, sp, sp.Text, bold, false)
			continue
		}
		e := ui.Text(k, sp.Text)
		if bold {
			e.Bold()
		}
	}
}

// prose fills e, an empty RichText, with text (ParseLinks) that is no markdown but for
// its links: the operator's messages, notices, questions.
func (a *App) prose(c *ui.Context, e ui.Element, runs []Inline) ui.Element {
	return e.Children(func() { a.inlineRuns(c, runs) })
}

// codeText is code or a tool's output: monospace, whole URLs are links.
func (a *App) codeText(c *ui.Context, s string) ui.Element {
	if !strings.Contains(s, "://") || len(s) > maxCodeLinks {
		return ui.Text(c, s).Font(mono).FontSize(txtS)
	}
	return ui.RichText(c).Font(mono).FontSize(txtS).Children(func() { a.spans(c, DetectURLs(s), false, 0) })
}

// maxCodeLinks: longer code (a large file in the viewer) shows no links.
const maxCodeLinks = 256 << 10
