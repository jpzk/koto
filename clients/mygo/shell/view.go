package shell

import (
	"fmt"

	"github.com/egoist/mygo/ui"

	"koto/clients/mygo/backend"
)

// Cursor marks the assistant message streaming in the running turn.
const Cursor = " ▍"

const mono = "ui-monospace, SF Mono, Menlo, monospace"

// View builds the window. Give it to ui.View, or to ui.NewTester.
func (a *App) View(c *ui.Context) {
	a.tel.frameBegin()
	defer a.frameEnd(c) // the last one to run
	c.SetTheme(theme)
	clear(a.rects)
	a.links = a.links[:0]
	a.videoStart()
	defer a.videoEnd(c)
	a.watchTaps(c.Root())

	clear(a.inboxChips)
	t := c.Theme()
	// The zoom first: what follows is laid out at the content's size, so
	// a high zoom on a narrow window switches to the mobile layout.
	a.zoom.Frame(c)
	c.Root().HandleInput(a.zoomInput)
	// ctrl+o walks to the next session, as in koto-tui.
	// Not while the terminal shows: Ctrl+O is the guest's there.
	if (!a.termOpen || a.inboxOpen) && !a.dialogOpen() && c.Shortcut(ui.Ctrl, ui.KeyO) {
		a.NextSession()
	}
	// Escape is back (nav.go). What the library draws over the window, a
	// dialog or a menu, closes on it by itself; an open terminal keeps it.
	over := a.dialogOpen() || a.sessMenu || a.view != nil && !a.mobile || a.termOpen && !a.inboxOpen
	if a.canBack() && !over && c.Shortcut(0, ui.KeyEscape) {
		a.Back()
	}
	defer func() {
		a.navSync()
		if a.nav.move != nil {
			c.After(navTimeout)
		}
	}()
	w, h := c.Size()
	a.width = w
	a.keyboard.frame(w, h, c.FocusTakesText())
	a.runPending(c)
	a.takeBack()
	a.tick(c)
	a.mobile = w < MobileWidth
	a.inboxTick(c)
	defer a.watchStats(c) // after a tap of this frame
	if a.mobile {
		a.mobileView(c)
		return
	}
	_ = t
	a.deskView(c)
	a.viewerModal(c)
	a.confirmModal(c)
	a.sessionDialogs(c)
}

// SessionLabel is a session's tree label, with its unread count.
func SessionLabel(s backend.Session) string {
	if s.Unread > 0 {
		return fmt.Sprintf("%s [%d]", sessionName(s.Name), s.Unread)
	}
	return sessionName(s.Name)
}

// markdown renders markdown-lite: paragraphs with bold and inline code,
// and fenced code blocks in a monospace box. Links (mdlink.go), URLs and
// workspace paths in
// paragraphs, and inline code that is wholly one, are clickable links.
func (a *App) markdown(c *ui.Context, s string) { a.blocks(c, ParseMarkdown(s), nil) }

// blocks renders bs; its images load into it, the message they are from.
func (a *App) blocks(c *ui.Context, bs []Block, it *item) {
	t := c.Theme()
	n, videos := 0, 0
	for i, b := range bs {
		k := c.Key(i)
		if b.Image != nil && b.Image.Video() {
			ui.Column(k).Children(func() { a.chatVideo(k, it, videos, *b.Image) })
			videos++
			continue
		}
		if b.Image != nil {
			ui.Column(k).Children(func() { a.chatImage(k, it, n, *b.Image) })
			n++
			continue
		}
		if b.Code {
			ui.Column(k).Padding(sp3).Radius(radS).Background(t.Surface).Children(func() {
				a.sel(a.codeText(k, b.Text))
			})
			continue
		}
		a.sel(ui.RichText(k).FontSize(a.metrics().body).LineHeight(bodyLine)).Children(func() { a.inlineRuns(k, b.Inline) })
	}
}

// sel makes chat text selectable on desktop. On a phone a selectable
// paragraph takes the finger's press, so a drag over the log would select
// instead of scroll: there the log stays plain.
func (a *App) sel(e ui.Element) ui.Element {
	if a.mobile {
		return e
	}
	return e.Selectable()
}
