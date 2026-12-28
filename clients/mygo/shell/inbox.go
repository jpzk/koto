package shell

// inbox.go: the operator inbox, as the TUI's. What waits for a decision
// (tool approvals, asks, goal plans) and the notifications, behind a
// button with a count; answers go back through backend.InboxBackend.

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/egoist/mygo/ui"

	"koto/clients/mygo/backend"
)

// inboxCounts is the items waiting for a decision and the notes.
func (a *App) inboxCounts() (decide, notes int) {
	for _, it := range a.inbox {
		if it.Kind == "note" {
			notes++
		} else {
			decide++
		}
	}
	return
}

// CanInbox reports whether the backend has an inbox.
func (a *App) CanInbox() bool {
	_, ok := a.be.(backend.InboxBackend)
	return ok
}

// inboxButton is the inbox toggle with its count on the icon's corner:
// amber while something waits for a decision, quiet when only notes are
// there.
func (a *App) inboxButton(c *ui.Context, key string, min float32) {
	if !a.CanInbox() {
		return
	}
	t := c.Theme()
	dec, notes := a.inboxCounts()
	sz := max(btnH, min)
	ui.Box(c.Key(key + "/box")).Shrink(0).Children(func() {
		tip := fmt.Sprintf("Inbox: %d to decide, %d notes", dec, notes)
		if iconButtonMin(c, key, "Inbox", tip, icInbox, a.inboxOpen, min) {
			a.ToggleInbox()
		}
		n, fill, col := dec, t.Warning, ink
		if dec == 0 {
			n, fill, col = notes, t.SurfacePressed, t.Text
		}
		if n == 0 {
			return
		}
		// Its lower left corner just off the icon's centre.
		a.mark("inbox/badge", ui.Row(c).Absolute().Left(sz/2+2).Top(sz/2-17).Height(16).MinWidth(16).PaddingX(sp1).Radius(8).
			Background(fill).Justify(ui.Center).AlignItems(ui.Center).PassThrough().Children(func() {
			ui.Text(c, fmt.Sprint(n)).FontSize(txtS).FontWeight(wtMedium).TextColor(col).NoWrap()
		}))
	})
}

// inboxAct sends one answer; the bridge's next snapshot drops the item.
func (a *App) inboxAct(act backend.InboxAct) {
	ib, ok := a.be.(backend.InboxBackend)
	if !ok {
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(a.ctx, 10*time.Second)
		defer cancel()
		if err := ib.InboxAct(ctx, act); err != nil {
			a.post(func() { a.errText = "inbox: " + err.Error() })
		}
	}()
}

// The inbox is a view, not a dialog: on the desktop it takes the center
// column in place of the chat (the sidebar stays live, the top bar says
// Inbox), on the phone it is a screen of its own over the list or the
// thread it was opened from. inboxOpen only says which view shows: what is
// under it (the selected session, the draft, the phone's screen, an open
// terminal) is left alone, so closing it returns there.

// OpenInbox shows the inbox view.
func (a *App) OpenInbox() {
	if a.CanInbox() {
		a.inboxOpen = true
	}
}

// CloseInbox leaves the inbox for what was shown before it.
func (a *App) CloseInbox() { a.inboxOpen = false }

// ToggleInbox opens or closes the inbox view, as the inbox button does.
func (a *App) ToggleInbox() {
	if a.inboxOpen {
		a.CloseInbox()
		return
	}
	a.OpenInbox()
}

// inboxSummary is the line next to the title.
func (a *App) inboxSummary() string {
	dec, notes := a.inboxCounts()
	return fmt.Sprintf("%d to decide · %d notes", dec, notes)
}

// inboxClear is the header's "Dismiss notes", all of them at once.
func (a *App) inboxClear(c *ui.Context) {
	if _, notes := a.inboxCounts(); notes == 0 {
		return
	}
	if ui.Button(c.Key("inbox/clear"), "Dismiss notes").Label("Dismiss notes").MinHeight(a.touchMin()).Clicked() {
		var ids []string
		for _, it := range a.inbox {
			if it.Kind == "note" {
				ids = append(ids, it.ID)
			}
		}
		a.inboxAct(backend.InboxAct{Kind: "note", IDs: ids})
	}
}

// inboxBar is the desktop top bar's content while the inbox shows.
func (a *App) inboxBar(c *ui.Context) {
	if iconButton(c, "top/inboxback", "Back", "Back to the chat (Esc)", icBack, false) {
		a.CloseInbox()
	}
	ui.Text(c, "Inbox").FontSize(txtL).Bold().NoWrap()
	ui.Text(c, a.inboxSummary()).FontSize(txtS).TextColor(c.Theme().TextMuted).SingleLine().Shrink(1).MinWidth(0)
	ui.Spacer(c)
	a.inboxClear(c)
	a.inboxButton(c, "top/inbox", 0)
}

// inboxCenter is the desktop's center column.
func (a *App) inboxCenter(c *ui.Context) {
	a.inboxView(c, func() { a.inboxList(c, sp6, sp4) })
}

// mobileInbox is the phone's inbox screen: the round back button and the
// title as on the thread screen, then the list.
func (a *App) mobileInbox(c *ui.Context) {
	t := c.Theme()
	a.inboxView(c, func() {
		// The bar of the thread screen (threadHeader).
		ui.Row(c).Height(56).PaddingX(phoneIconEnd).Gap(sp2).AlignItems(ui.Center).Children(func() {
			if iconButtonMin(c, "m/inboxback", "Back", "Back to where you were", icBack, false, TouchTarget) {
				a.CloseInbox()
			}
			ui.Column(c).Grow(1).Shrink(1).MinWidth(0).Children(func() {
				ui.Text(c, "Inbox").FontSize(txtL).Bold().NoWrap()
				ui.Text(c, a.inboxSummary()).FontSize(txtS).TextColor(t.TextMuted).SingleLine().Shrink(1)
			})
			a.inboxClear(c)
		})
		a.inboxList(c, listInset, sp2)
	})
}

// inboxView is the view's box, whose place Snapshot reports.
func (a *App) inboxView(c *ui.Context, fn func()) {
	a.composerBox = ui.Rect{} // no message box in this view
	a.inboxHits = map[string]map[string]ui.Rect{}
	box := ui.Column(c.Key("inbox/view")).Grow(1).Shrink(1).MinWidth(0).AlignItems(ui.Stretch).Children(fn)
	if a.inboxBox = box.Bounds(); a.inboxBox.W == 0 {
		c.AnimationFrame() // just opened: lay out once more for the bounds
	}
}

// inboxList is the error line, if any, and the cards in a scroll of their
// own, decisions first, then notes, each oldest first (as they arrived).
func (a *App) inboxList(c *ui.Context, padX, padY float32) {
	t := c.Theme()
	hmin := a.touchMin()
	if a.errText != "" {
		ui.Column(c).MaxWidth(colW).FillWidth().AlignSelf(ui.Center).PaddingX(padX).Children(func() { a.errLine(c) })
	}
	pos := map[string]cardPos{}
	var order []string
	sc := ui.Scroll(c.Key("inbox/list")).Grow(1).Shrink(1).AlignItems(ui.Stretch).Children(func() {
		body := ui.Column(c).MaxWidth(colW).FillWidth().AlignSelf(ui.Center).PaddingX(padX).PaddingY(padY).Gap(sp2).AlignItems(ui.Stretch)
		top := body.Bounds().Y
		body.Children(func() {
			if len(a.inbox) == 0 {
				ui.Text(c, "Nothing waits for you.").TextColor(t.TextMuted).Padding(sp4, rowPad)
				return
			}
			seen := map[string]int{}
			for _, notes := range []bool{false, true} {
				head := false
				for _, it := range a.inbox {
					if (it.Kind == "note") != notes {
						continue
					}
					if !head {
						head = true
						a.inboxHead(c, notes, len(order) > 0)
					}
					// Keyed by what the item is, not by its place: an item
					// that comes or goes above must not reset this card,
					// where an answer may be half typed.
					k := inboxKey(it)
					if seen[k]++; seen[k] > 1 {
						k = fmt.Sprintf("%s#%d", k, seen[k])
					}
					order = append(order, k)
					if r := a.inboxCard(c.Key("in/"+k), it, hmin).Bounds(); r.H > 0 {
						pos[k] = cardPos{r.Y - top, r.H}
					}
				}
			}
		})
	})
	a.inboxHold(c, order, pos)
	if a.mobile {
		a.inboxScroll.attach(c, sc)
	} else {
		a.inboxScroll.track(sc)
	}
}

// inboxKey names an item across snapshots.
func inboxKey(it backend.InboxItem) string {
	return it.Kind + "\x00" + it.Group + "\x00" + it.Session + "\x00" + it.ID
}

// cardPos is a card's place in the list's content.
type cardPos struct{ y, h float32 }

// inboxHold keeps the cards the operator looks at in place when a snapshot
// adds or drops items above them. pos is last frame's layout: in the frame
// where the items change it still tells where the first visible card that
// stays was; one frame later, where it went, and the scroll follows by the
// difference. At the top nothing is held.
func (a *App) inboxHold(c *ui.Context, order []string, pos map[string]cardPos) {
	st := &a.inboxScroll.st
	if a.inboxAnchor != "" {
		if p, ok := pos[a.inboxAnchor]; ok {
			if d := p.y - a.inboxAnchorY; d != 0 {
				st.Y = max(min(st.Y, st.MaxY)+d, 0)
			}
		}
		a.inboxAnchor = ""
	}
	if slices.Equal(order, a.inboxOrder) {
		return
	}
	a.inboxOrder = order
	if st.Y <= 0 {
		return
	}
	for _, k := range order {
		if p, ok := pos[k]; ok && p.y+p.h > st.Y {
			a.inboxAnchor, a.inboxAnchorY = k, p.y
			c.AnimationFrame()
			return
		}
	}
}

// inboxTap reports a tap on one of a card's buttons and notes where the
// button is (Snapshot). On the phone a drag that starts on it scrolls the
// list, and its release is not a tap: a swipe must never answer.
func (a *App) inboxTap(c *ui.Context, it backend.InboxItem, name string, b ui.Element) bool {
	k := inboxKey(it)
	if a.inboxHits[k] == nil {
		a.inboxHits[k] = map[string]ui.Rect{}
	}
	a.inboxHits[k][name] = b.Bounds()
	if !a.mobile {
		return b.Clicked()
	}
	a.inboxScroll.grab(c, b)
	return b.Clicked() && !a.inboxScroll.justDragged(c)
}

// inboxHead names a section of the list, as the session list's bucket heads
// do; gap keeps it off the section above.
func (a *App) inboxHead(c *ui.Context, notes, gap bool) {
	name := "To decide"
	if notes {
		name = "Notes"
	}
	top := float32(0)
	if gap {
		top = sp4
	}
	a.mark("inbox/"+name, ui.Text(c, name).FontSize(txtS).FontWeight(wtMedium).TextColor(c.Theme().TextMuted).NoWrap().Padding(top, rowPad, 0, rowPad))
}

// inboxFill is a card's surface: what waits for a decision is raised off
// the page, a note is a step quieter.
func inboxFill(kind string) ui.Color {
	if kind == "note" {
		return panelBg
	}
	return colRaised
}

func (a *App) inboxCard(c *ui.Context, it backend.InboxItem, hmin float32) ui.Element {
	t := c.Theme()
	m := a.metrics()
	ref := Ref{Group: it.Group, Session: it.Session}
	kind, col := it.Kind, t.Warning
	switch it.Kind {
	case "approval":
		kind = "approve tool"
	case "ask":
		kind = "decide"
	case "plan":
		kind = "goal plan"
	case "note":
		col = t.TextMuted
		if it.Severity == "high" {
			kind, col = "alert", t.Danger
		}
	}
	return ui.Column(c).Gap(sp2).Padding(rowPad).Radius(radM).Background(inboxFill(it.Kind)).Children(func() {
		ui.Row(c).Gap(sp2).AlignItems(ui.Center).Children(func() {
			k := ui.Text(c, kind).FontSize(txtS).NoWrap()
			if it.Kind == "note" {
				k.TextColor(col)
			} else {
				k.TextColor(ink).Background(col).PaddingX(sp2).Radius(radS)
			}
			where := ref.String()
			if it.Session == "" && it.Kind == "note" {
				where = it.Group
			}
			l := ui.Text(c, where).FontSize(txtS).TextColor(info).SingleLine().Shrink(1).Cursor(ui.CursorPointer).
				Tooltip("open this session")
			if a.inboxTap(c, it, "session", l) {
				a.Select(ref) // leaves the inbox
				if a.mobile {
					a.OpenChat()
				}
			}
			ui.Spacer(c)
			if it.Deadline > 0 {
				if left := time.Unix(int64(it.Deadline), 0).Sub(a.now()); left > 0 {
					ui.Text(c, "denied in "+fmtElapsed(left)).FontSize(txtS).TextColor(t.TextMuted).NoWrap()
				}
			} else if it.TS > 0 {
				ui.Text(c, ago(a.now(), it.TS)).FontSize(txtS).TextColor(t.TextMuted).NoWrap()
			}
		})
		a.prose(c, ui.RichText(c.Key("title")).FontSize(m.title).Bold(), it.Title)
		if it.Body != "" {
			if it.Kind == "approval" { // a command
				a.sel(a.codeText(c.Key("body"), it.Body).FontSize(m.sub).TextColor(t.TextMuted)).Padding(sp2).Radius(radS).Background(termBg)
			} else {
				a.prose(c, a.sel(ui.RichText(c.Key("body")).FontSize(m.sub).TextColor(t.TextMuted)), it.Body)
			}
		}
		act := backend.InboxAct{Kind: it.Kind, ID: it.ID, Group: it.Group, Session: it.Session}
		ui.Row(c).Gap(sp2).Wrap().Children(func() {
			switch it.Kind {
			case "approval":
				if a.inboxTap(c, it, "allow", ui.PrimaryButton(c.Key("allow"), "Allow").Label("Allow").MinHeight(hmin)) {
					act.Allow = true
					a.inboxAct(act)
				}
				if a.inboxTap(c, it, "deny", ui.Button(c.Key("deny"), "Deny").Label("Deny").MinHeight(hmin)) {
					a.inboxAct(act)
				}
			case "ask":
				for i, o := range it.Options {
					// A long option wraps inside the card instead of
					// running past its edge (the stock label is one line).
					opt := ui.Button(c.Key(fmt.Sprintf("opt/%d", i)), "").Label(o).MinHeight(hmin).MinWidth(0).Shrink(1).
						Children(func() { ui.Text(c, o).MinWidth(0).Shrink(1) })
					if a.inboxTap(c, it, fmt.Sprintf("opt/%d", i+1), opt) {
						act.Allow, act.Option = true, i+1
						a.inboxAct(act)
					}
				}
				if a.inboxTap(c, it, "decline", ui.Button(c.Key("decline"), "Decline").Label("Decline").MinHeight(hmin)) {
					a.inboxAct(act)
				}
			}
		})
		if it.Kind == "ask" {
			// Free-text answer: the only way to answer an ask without
			// options, and "other" for one with options.
			txt := a.askDraft(it)
			ui.Row(c).Gap(sp2).AlignItems(ui.Center).Children(func() {
				in := ui.TextInput(c.Key("answer"), txt).Placeholder("type an answer").Label("Answer").Grow(1).MinHeight(hmin)
				send := a.inboxTap(c, it, "answer", ui.PrimaryButton(c.Key("send"), "Answer").Label("Answer").MinHeight(hmin).
					Disabled(strings.TrimSpace(*txt) == ""))
				if send || in.Submitted() {
					if ta, ok := askTextAct(act, *txt); ok {
						a.inboxAct(ta)
						*txt = ""
					}
				}
			})
		}
		ui.Row(c).Gap(sp2).Wrap().Children(func() {
			switch it.Kind {
			case "plan":
				if a.inboxTap(c, it, "approve", ui.PrimaryButton(c.Key("approve"), "Approve plan").Label("Approve plan").MinHeight(hmin)) {
					act.Allow = true
					a.inboxAct(act)
				}
				if a.inboxTap(c, it, "replan", ui.Button(c.Key("replan"), "Re-plan").Label("Re-plan").MinHeight(hmin)) {
					act.Text = "re-plan requested from koto web"
					a.inboxAct(act)
				}
			case "note":
				if a.inboxTap(c, it, "dismiss", ui.Button(c.Key("dismiss"), "Dismiss").Label("Dismiss").MinHeight(hmin)) {
					a.inboxAct(act)
				}
			}
		})
	})
}

// askDraft is the ask card's free-text answer buffer, kept per item across
// frames (the card is rebuilt every frame).
func (a *App) askDraft(it backend.InboxItem) *string {
	k := it.Group + "\x00" + it.Session + "\x00" + it.ID
	if a.inboxText == nil {
		a.inboxText = map[string]*string{}
	}
	p := a.inboxText[k]
	if p == nil {
		p = new(string)
		a.inboxText[k] = p
	}
	return p
}

// askTextAct turns a typed answer into the Approve call for an ask: allow
// with the text as the answer, no option. Blank text answers nothing.
func askTextAct(act backend.InboxAct, text string) (backend.InboxAct, bool) {
	t := strings.TrimSpace(text)
	if act.Kind != "ask" || t == "" {
		return act, false
	}
	act.Allow, act.Option, act.Text = true, 0, t
	return act, true
}
