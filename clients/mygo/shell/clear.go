package shell

// clear.go: clear a session, from its menu or its panel, after a dialog that
// says what goes and what stays. The agent forgets the conversation and the
// chat is empty; the session keeps its row, name and mode. Nothing on the
// screen changes before the daemon has confirmed, and an error shows in the
// dialog.

import (
	"context"
	"errors"
	"strings"

	"github.com/egoist/mygo/ui"

	"koto/clients/mygo/backend"
	"koto/clients/mygo/telemetry"
)

// clrSession is the open dialog. Closing it does not stop a clear.
type clrSession struct {
	open  bool
	ref   Ref
	err   string
	gone  bool // cleared, and off the daemon's list: nothing is left to clear
	focus bool // Cancel takes the focus in the next frame
}

// clearable: a session the client offers to clear: any but a goal's.
func (a *App) clearable(ref Ref) bool {
	n := a.node(ref)
	return a.sessionBackend() != nil && !strings.HasPrefix(ref.Session, goalPrefix) && n != nil && !n.s.Gone
}

// AskClear opens the dialog for ref. UI thread.
func (a *App) AskClear(ref Ref) {
	if a.clearable(ref) {
		a.clr = clrSession{open: true, ref: ref, focus: true}
	}
}

// clearSession sends the clear the dialog shows.
func (a *App) clearSession() {
	d := &a.clr
	ref := d.ref
	if d.gone || a.clearing[ref] || !a.clearable(ref) || len(a.busyWith(ref)) > 0 {
		return
	}
	d.err = ""
	if a.clearing == nil {
		a.clearing = map[Ref]bool{}
	}
	if a.changes == nil {
		a.changes = map[Ref]*change{}
	}
	hold := &change{s: a.node(ref).s}
	a.clearing[ref], a.changes[ref] = true, hold
	sb := a.sessionBackend()
	go func() {
		ctx, cancel := context.WithTimeout(a.ctx, deleteTimeout)
		defer cancel()
		err := sb.ClearSession(ctx, ref.Group, ref.Session)
		a.post(func() {
			a.tel.fail(telemetry.SessionFailed, err)
			delete(a.clearing, ref)
			if a.changes[ref] == hold {
				delete(a.changes, ref)
			}
			mine := d.open && d.ref == ref
			var off backend.ErrNotListed
			gone := errors.As(err, &off)
			if gone { // the row goes, as the daemon's list says
				a.changed(ref, &change{dead: true})
				a.setGroups(a.rawGroups())
			}
			switch {
			case err == nil:
				if mine {
					*d = clrSession{}
					a.mSheet = false // the phone shows the empty chat
				}
				a.emptied(ref)
			case mine:
				d.err, d.gone, d.focus = clearText(err), gone, true
			default:
				a.errText = "clear " + ref.String() + ": " + clearText(err)
			}
		})
	}()
}

func clearText(err error) string {
	var off backend.ErrNotListed
	switch {
	case errors.As(err, &off):
		return "The conversation is cleared, but the session is off the list: " + strings.TrimSuffix(off.Why, ".") +
			". Create a session of the same name to have it back."
	case errors.Is(err, context.DeadlineExceeded):
		return "no answer in time; reload to see whether it was cleared"
	}
	return err.Error()
}

// emptied drops what the client has of ref's conversation, cleared here or in
// another client. The draft was never part of it and stays.
func (a *App) emptied(ref Ref) {
	n := a.node(ref)
	if n == nil {
		return
	}
	s := n.s
	s.Title, s.Last, s.Unread = "", 0, 0
	a.changed(ref, &change{empty: true, s: s})
	a.setGroups(a.rawGroups())
	delete(a.chats, ref)
	if a.born == nil {
		a.born = map[Ref]float64{}
	}
	a.born[ref] = float64(a.now().UnixMilli()) / 1000 // it keeps its place in the list
	if !a.hasSel || a.selected != ref {
		return
	}
	// The old subscription feeds the chat that is gone.
	if a.subCancel != nil {
		a.subCancel()
		a.subCancel = nil
	}
	a.chatScroll, a.deskChat, a.queueScroll = dragScroll{follow: true}, dragScroll{follow: true}, dragScroll{}
	a.show(ref)
}

func (a *App) clearDialog(c *ui.Context) {
	d := &a.clr
	if !d.open {
		return
	}
	t := c.Theme()
	ui.Modal(c.Key("clrsession"), &d.open, func() {
		a.dialogColumn(c, "clear", func() {
			busy := a.clearing[d.ref]
			ui.Text(c, "Clear "+d.ref.String()+"?").FontSize(txtL).Bold()
			ui.Text(c, "The agent forgets the conversation, and its messages are gone from the chat. This cannot be undone.").FontSize(txtM)
			stays := "The session stays in the list with its name and mode. Files in the workspace and the other sessions stay too."
			if d.gone {
				stays = "Files in the workspace and the other sessions stay."
			}
			ui.Text(c, stays).FontSize(txtM).TextColor(t.TextMuted)
			if len(a.runningJobs(d.ref)) > 0 {
				ui.Text(c, "Its background jobs keep running.").FontSize(txtM).TextColor(t.TextMuted)
			}
			if !a.vmUp(d.ref.Group) {
				ui.Text(c, "The VM of "+d.ref.Group+" is stopped. Clearing starts it, which takes a while.").FontSize(txtM).TextColor(t.TextMuted)
			}
			live := a.busyWith(d.ref)
			msg := d.err
			if len(live) > 0 && !busy {
				msg = "Still in use: " + strings.Join(live, ", ") + "."
			}
			if msg != "" {
				a.mark("clr/error", ui.Text(c, msg).FontSize(txtS).TextColor(t.Danger))
			}
			ok, cancel := "Clear session", "Cancel"
			if busy {
				ok, cancel = "Clearing", "Close"
			}
			if d.gone {
				cancel = "Close"
			}
			ui.Row(c).Gap(sp2).Justify(ui.End).Children(func() {
				b := a.dialogButton(c, "clr/cancel", cancel, nil, false)
				if d.focus {
					d.focus = false
					b.Focus()
				}
				if b.Clicked() {
					d.open = false
				}
				if !d.gone && a.dialogButton(c, "clr/clear", ok, &t.Danger, busy || len(live) > 0).Clicked() {
					a.clearSession()
				}
			})
		})
	})
}
