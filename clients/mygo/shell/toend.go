package shell

import "github.com/egoist/mygo/ui"

// toend.go: the round button above the message box that goes back to the end
// of the chat, there while the log is scrolled up.

const (
	// toEndMin is how far from its end the log is when the button comes: with
	// less there is a line or two below, a finger's slip.
	toEndMin = 64
	// toEndSize is the circle; on the phone the finger has touchMin around it.
	toEndSize = 36
	toEndDot  = 10
)

// logEnd is how far a chat went: its entries and the length of the last one,
// which grows while a reply streams.
type logEnd struct{ entries, text int }

func (ch *chat) end() (e logEnd) {
	if e.entries = len(ch.items); e.entries > 0 {
		e.text = len(ch.items[e.entries-1].Text)
	}
	return e
}

// awayFromEnd reports whether the user scrolled the log of ch up, and whether
// something came in below since it last followed the end. Every frame, after
// beforeLog.
func (d *dragScroll) awayFromEnd(ch *chat) (away, news bool) {
	if d.pinned || !d.seen {
		d.readTo = ch.end()
		return false, false
	}
	return d.st.MaxY-d.st.Y >= toEndMin, d.readTo != ch.end()
}

// toEndButton is built first in the column under the log and hangs over the
// log's lower right corner: it takes no room, so nothing moves when it comes
// or goes, and replies, which start at the left, keep their first words. A tap
// goes to the end, which the log then follows, and leaves the keyboard as it is.
func (a *App) toEndButton(c *ui.Context, ch *chat) {
	if ch == nil {
		return
	}
	d := a.chatLog()
	away, news := d.awayFromEnd(ch)
	if !away {
		return
	}
	t := c.Theme()
	label := "To the end of the chat"
	if news {
		label = "New messages, to the end of the chat"
	}
	sz := max(toEndSize, a.touchMin())
	edge := (sz - toEndSize) / 2
	ui.Box(c.Key("toend")).Height(0).Shrink(0).Children(func() {
		b := ui.ButtonBase(c.Key("toend/go")).Absolute().Right(0).Top(-sz - sp1).Width(sz).Height(sz).Radius(sz / 2).
			Label(label).Tooltip(label).Justify(ui.Center).AlignItems(ui.Center)
		fill := t.Surface
		if b.Hovered() {
			fill = t.SurfaceHover
		}
		b.Children(func() {
			ui.Row(c).Width(toEndSize).Height(toEndSize).Radius(toEndSize/2).Background(fill).Border(1, t.Border).
				Justify(ui.Center).AlignItems(ui.Center).Children(func() {
				ui.Icon(c, icDown).Width(iconM).Height(iconM).TextColor(t.Text)
			})
			if news {
				ui.Box(c.Key("dot")).Absolute().Right(edge).Top(edge).Width(toEndDot).Height(toEndDot).Radius(toEndDot / 2).
					Background(t.Accent).PassThrough()
			}
		})
		if a.keepKeyboard(c, "toend", b).Clicked() {
			d.toEnd()
			c.AnimationFrame() // the log of this frame is built already
		}
	})
}
