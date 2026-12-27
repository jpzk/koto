package shell

// inbox.go: the operator inbox, as the TUI's. What waits for a decision
// (tool approvals, asks, goal plans) and the notifications, behind a
// button with a count; answers go back through backend.InboxBackend.

import (
	"context"
	"fmt"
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
			a.inboxOpen = !a.inboxOpen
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

// Inbox dialog geometry: 560 wide at most, inside the window less a
// margin on each side; on a phone the margin and the padding are smaller,
// so the cards keep room. The list scrolls inside the dialog, under a
// header that always shows.
const (
	inboxW      = 560
	inboxListH  = 560
	inboxHeadH  = 64 // the header row (a touch target) and the gap under it
	inboxMargin = 20
	inboxPad    = 20
	phoneMargin = 8
	phonePad    = 12
)

// inboxFit returns the dialog's margin, padding, content width and the
// list's height at most for a w x h window.
func inboxFit(w, h float32) (margin, pad, cw, listH float32) {
	margin, pad = float32(inboxMargin), float32(inboxPad)
	if w < inboxW+2*(inboxMargin+inboxPad) {
		margin, pad = phoneMargin, phonePad
	}
	cw = min(inboxW, max(w-2*(margin+pad), 0))
	listH = min(inboxListH, max(h-2*(margin+pad)-inboxHeadH, 0))
	return
}
func (a *App) inboxModal(c *ui.Context) {
	if !a.inboxOpen {
		return
	}
	t := c.Theme()
	hmin := a.touchMin()
	dec, notes := a.inboxCounts()
	w, h := c.Size()
	margin, pad, cw, listH := inboxFit(w, h)
	ui.Modal(c.Key("inbox"), &a.inboxOpen, func() {
		box := ui.Column(c).Gap(10).Width(cw).MaxWidth(cw).MaxHeight(max(h-2*(margin+pad), 0))
		defer func() {
			if a.inboxBox = box.Bounds(); a.inboxBox.W == 0 {
				c.AnimationFrame() // just opened: lay out once more for the bounds
			}
		}()
		box.Children(func() {
			ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
				ui.Icon(c, icInbox).Width(17).Height(17).TextColor(t.Text)
				ui.Text(c, "Inbox").Bold().NoWrap()
				ui.Text(c, fmt.Sprintf("%d to decide · %d notes", dec, notes)).FontSize(12).TextColor(t.TextMuted).
					SingleLine().Shrink(1)
				ui.Spacer(c)
				if notes > 0 && ui.Button(c.Key("inbox/clear"), "Dismiss notes").Label("Dismiss notes").MinHeight(hmin).Clicked() {
					var ids []string
					for _, it := range a.inbox {
						if it.Kind == "note" {
							ids = append(ids, it.ID)
						}
					}
					a.inboxAct(backend.InboxAct{Kind: "note", IDs: ids})
				}
				if iconButtonMin(c, "inbox/close", "Close", "Close the inbox", icChevDown, false, hmin) {
					a.inboxOpen = false
				}
			})
			if len(a.inbox) == 0 {
				ui.Text(c, "Nothing waits for you.").TextColor(t.TextMuted).PaddingY(16)
				return
			}
			ui.Scroll(c.Key("inbox/list")).MaxHeight(listH).Shrink(1).Gap(8).AlignItems(ui.Stretch).Children(func() {
				// decisions first, then notes, each oldest first (as they arrived)
				for _, notes := range []bool{false, true} {
					for i, it := range a.inbox {
						if (it.Kind == "note") == notes {
							a.inboxCard(c.Key(fmt.Sprintf("in/%d/%s/%s", i, it.Kind, it.ID)), it, hmin)
						}
					}
				}
			})
		})
	}).Padding(pad).MaxWidth(max(w-2*margin, 0)).MaxHeight(max(h-2*margin, 0)).NoShadow().Background(panelBg)
}

func (a *App) inboxCard(c *ui.Context, it backend.InboxItem, hmin float32) {
	t := c.Theme()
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
	ui.Column(c).Gap(6).Padding(10).Radius(10).Background(fade(col, 40)).Background(panelBg).Children(func() {
		ui.Row(c).Gap(6).AlignItems(ui.Center).Children(func() {
			ui.Text(c, kind).FontSize(10).Font(mono).TextColor(ink).Background(col).PaddingX(5).Radius(8).NoWrap()
			where := ref.String()
			if it.Session == "" && it.Kind == "note" {
				where = it.Group
			}
			l := ui.Text(c, where).FontSize(11).TextColor(info).SingleLine().Shrink(1).Cursor(ui.CursorPointer).
				Tooltip("open this session")
			if l.Clicked() {
				a.Select(ref)
				a.inboxOpen = false
				if a.mobile {
					a.OpenChat()
				}
			}
			ui.Spacer(c)
			if it.Deadline > 0 {
				if left := time.Unix(int64(it.Deadline), 0).Sub(a.now()); left > 0 {
					ui.Text(c, "denied in "+fmtElapsed(left)).FontSize(11).Font(mono).TextColor(t.TextMuted).NoWrap()
				}
			} else if it.TS > 0 {
				ui.Text(c, ago(a.now(), it.TS)).FontSize(11).TextColor(t.TextMuted).NoWrap()
			}
		})
		ui.Text(c, it.Title).FontSize(13).Bold()
		if it.Body != "" {
			isTool := it.Kind == "approval"
			b := a.sel(ui.Text(c, it.Body).FontSize(12).TextColor(t.TextMuted).MaxLines(8))
			if isTool {
				b.Font(mono).Padding(8).Radius(6).Background(termBg)
			}
		}
		act := backend.InboxAct{Kind: it.Kind, ID: it.ID, Group: it.Group, Session: it.Session}
		ui.Row(c).Gap(8).Wrap().Children(func() {
			switch it.Kind {
			case "approval":
				if ui.PrimaryButton(c.Key("allow"), "Allow").Label("Allow").MinHeight(hmin).Clicked() {
					act.Allow = true
					a.inboxAct(act)
				}
				if ui.Button(c.Key("deny"), "Deny").Label("Deny").MinHeight(hmin).Clicked() {
					a.inboxAct(act)
				}
			case "ask":
				for i, o := range it.Options {
					// A long option wraps inside the dialog instead of
					// running past its edge (the stock label is one line).
					opt := ui.Button(c.Key(fmt.Sprintf("opt/%d", i)), "").Label(o).MinHeight(hmin).Shrink(1).
						Children(func() { ui.Text(c, o).Shrink(1) })
					if opt.Clicked() {
						act.Allow, act.Option = true, i+1
						a.inboxAct(act)
					}
				}
				if ui.Button(c.Key("decline"), "Decline").Label("Decline").MinHeight(hmin).Clicked() {
					a.inboxAct(act)
				}
			}
		})
		if it.Kind == "ask" {
			// Free-text answer: the only way to answer an ask without
			// options, and "other" for one with options.
			txt := a.askDraft(it)
			ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
				in := ui.TextInput(c.Key("answer"), txt).Placeholder("type an answer").Label("Answer").Grow(1)
				send := ui.PrimaryButton(c.Key("send"), "Answer").Label("Answer").MinHeight(hmin).
					Disabled(strings.TrimSpace(*txt) == "").Clicked()
				if send || in.Submitted() {
					if ta, ok := askTextAct(act, *txt); ok {
						a.inboxAct(ta)
						*txt = ""
					}
				}
			})
		}
		ui.Row(c).Gap(8).Wrap().Children(func() {
			switch it.Kind {
			case "plan":
				if ui.PrimaryButton(c.Key("approve"), "Approve plan").Label("Approve plan").MinHeight(hmin).Clicked() {
					act.Allow = true
					a.inboxAct(act)
				}
				if ui.Button(c.Key("replan"), "Re-plan").Label("Re-plan").MinHeight(hmin).Clicked() {
					act.Text = "re-plan requested from koto web"
					a.inboxAct(act)
				}
			case "note":
				if ui.Button(c.Key("dismiss"), "Dismiss").Label("Dismiss").MinHeight(hmin).Clicked() {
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

// ToggleInbox opens or closes the inbox dialog, as the inbox button does
// (e2e driver).
func (a *App) ToggleInbox() { a.inboxOpen = !a.inboxOpen }
