package shell

import (
	"fmt"
	"time"

	"github.com/egoist/mygo/ui"
)

// place.go: the place in the message box and in the chat. Private by
// default: the device is asked only by a tap on Location, once per tap, the
// answer stays in the message box until Send, and nothing keeps it.

// Locator reads the device's position once and calls done with it or a
// LocateError, from any goroutine.
type Locator func(done func(Position, error))

// SetLocator adds "Location" to the attach menu; nil (native) hides it.
func (a *App) SetLocator(l Locator) { a.locate = l }

// LocateError is why there is no position.
type LocateError string

// The reasons.
const (
	LocateDenied      LocateError = "denied"
	LocateUnavailable LocateError = "unavailable"
	LocateTimeout     LocateError = "timeout"
	LocateInsecure    LocateError = "insecure"
)

// LocateLimit is how long the device may look for its position, not
// counting the browser's question to the user.
const LocateLimit = 15 * time.Second

// askLimit ends the wait when the browser never answers at all: Firefox
// says nothing when its question is closed without a choice.
const askLimit = time.Minute

// staleAfter: a position older than this says its age before it goes.
const staleAfter = time.Minute

func (e LocateError) Error() string {
	switch e {
	case LocateDenied:
		return "Location is blocked for this page. Allow it in the browser's site settings, then try again. On an iPhone also look in Settings, Privacy, Location Services."
	case LocateTimeout:
		return "No position in time. Try again, best near a window."
	case LocateInsecure:
		return "Location needs a secure page: open koto over https or on localhost."
	}
	return "The device cannot tell where it is. Is its location switched on?"
}

// place is the place in the message box: asked for, there, or refused.
type place struct {
	asking bool
	err    LocateError // "" for none
	pos    Position
	approx bool
}

// placeReady: a position waits for Send.
func (a *App) placeReady() bool { return a.place != nil && !a.place.asking && a.place.err == "" }

// askPlace asks the device where it is, for the message being written. The
// answer counts only while its own chip is still there: Remove, Send,
// another session or a second try take the chip away. UI thread.
func (a *App) askPlace() {
	a.attachMenu = false
	if a.locate == nil || !a.hasSel {
		return
	}
	pl := &place{asking: true, approx: a.place != nil && a.place.approx}
	a.place = pl
	answer := func(p Position, err error) {
		a.post(func() {
			if a.place != pl || !pl.asking {
				return
			}
			pl.asking = false
			le, known := err.(LocateError)
			switch {
			case known:
				pl.err = le
			case err != nil || !p.valid():
				pl.err = LocateUnavailable
			default:
				pl.pos = p
			}
		})
	}
	a.locate(answer)
	time.AfterFunc(askLimit, func() { answer(Position{}, LocateTimeout) })
}

// placeState is the chip for tests and the e2e driver: "" for none,
// "asking", a LocateError, or the place as it would be sent.
func (a *App) placeState() string {
	switch pl := a.place; {
	case pl == nil:
		return ""
	case pl.asking:
		return "asking"
	case pl.err != "":
		return string(pl.err)
	default:
		return newPlaceLine(pl.pos, pl.approx).where()
	}
}

// placeChip shows the place as it will be sent, the choice of exact or
// approximate, and Remove; or why there is none.
func (a *App) placeChip(c *ui.Context) {
	pl := a.place
	if pl == nil {
		return
	}
	t := c.Theme()
	button := func(name, text, label string) ui.Element {
		return a.keepKeyboard(c, "place-"+name, ui.Button(c.Key("place/"+name), text).Label(label).MinHeight(a.touchMin()).MinWidth(a.touchMin()).Shrink(0))
	}
	ui.Column(c.Key("place")).PaddingX(sp3).PaddingY(sp1).Children(func() {
		ui.Column(c).Padding(sp2).Gap(sp2).Radius(radS).Background(t.Surface).Children(func() {
			ui.Row(c).Gap(sp2).AlignItems(ui.Center).Children(func() {
				ui.Icon(c, icPlace).Width(iconS).Height(iconS).Shrink(0).TextColor(t.TextMuted)
				text := a.placeState()
				switch {
				case pl.asking:
					text = "Asking for your location"
				case pl.err != "":
					text = pl.err.Error()
				}
				e := ui.Text(c, text).FontSize(txtS).Grow(1).Shrink(1).MinWidth(0)
				if pl.err != "" {
					e.TextColor(t.Danger)
				}
				if button("remove", "Remove", "Remove location").Clicked() {
					a.place = nil
				}
			})
			if pl.err != "" && pl.err != LocateInsecure {
				ui.Row(c).Children(func() {
					if button("retry", "Try again", "Try again").Clicked() {
						a.askPlace()
					}
				})
			}
			if !a.placeReady() {
				return
			}
			ui.Row(c).Gap(sp2).Wrap().AlignItems(ui.Center).Children(func() {
				choice := func(name, text string, approx bool) {
					on := pl.approx == approx
					b := button(name, text, text).Role(ui.RoleRadio).Checked(on)
					if on {
						b.Background(t.Selection)
					}
					if b.Clicked() {
						pl.approx = approx
					}
				}
				choice("exact", "Exact", false)
				choice("approx", "Approximate", true)
			})
			age := a.now().Sub(pl.pos.At)
			if age <= staleAfter {
				c.After(staleAfter - age + time.Second)
				return
			}
			c.After(time.Minute)
			ui.Row(c).Gap(sp2).Wrap().AlignItems(ui.Center).Children(func() {
				ui.Text(c, placeAge(age)).FontSize(txtS).TextColor(t.Warning)
				if button("retry", "Read again", "Read the location again").Clicked() {
					a.askPlace()
				}
			})
		})
	})
}

// placeAge says how old a position is, "Read 3 minutes ago".
func placeAge(d time.Duration) string {
	if d >= 2*time.Hour {
		return fmt.Sprintf("Read %d hours ago", int(d.Hours()))
	}
	return "Read " + plural(int(d.Minutes()), "minute") + " ago"
}

// placeBlock is the place of a user's message in the chat. A tap opens its
// map address, after the dialog: it hands the place to the map's makers.
// Nothing of the map is loaded before.
func (a *App) placeBlock(c *ui.Context, l placeLine) {
	t, m := c.Theme(), a.metrics()
	b := ui.ButtonBase(c.Key("place")).Label("Location " + l.where()).Role(ui.RoleLink).Cursor(ui.CursorPointer).MinHeight(max(btnH, a.touchMin())).
		Gap(sp2).AlignItems(ui.Center).Justify(ui.Start).Children(func() {
		ui.Icon(c, icPlace).Width(iconS).Height(iconS).Shrink(0).TextColor(info)
		ui.Column(c).Shrink(1).MinWidth(0).Children(func() {
			ui.Text(c, l.where()).FontSize(m.sub).TextColor(info).Underline()
			ui.Text(c, "Read at "+msgClock(a.now(), float64(l.at.Unix()))).FontSize(txtS).TextColor(t.TextMuted)
		})
	})
	u := l.mapURL()
	a.onTap(c, b, "place\x00"+u, func(bool) {
		a.confirmURL, a.confirmWhy, a.confirmOpen = u, []string{"It tells openstreetmap.org this place."}, true
	})
	r := b.Bounds()
	a.links = append(a.links, SnapLink{Text: l.where(), Target: u, Box: [4]float32{r.X, r.Y, r.W, r.H}})
}
