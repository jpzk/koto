package shell

// sessions.go: create a session in a group, from the "+" on the group's row,
// and delete one (clear.go clears one), from the session's menu or its panel, after a dialog that
// says what goes. The daemon decides both: a row comes or goes once it has
// confirmed, and on an error everything stays as it was.

import (
	"context"
	"errors"
	"regexp"
	"strings"
	"time"

	"github.com/egoist/mygo/ui"

	"koto/clients/mygo/backend"
	"koto/clients/mygo/telemetry"
)

// newSession is the open form.
type newSession struct {
	open  bool
	group string
	name  string // kept when the create fails
	err   string
	busy  bool
	focus bool // the field takes the focus in the next frame
}

// delSession is the open dialog.
type delSession struct {
	open  bool
	ref   Ref
	err   string
	inUse bool // the daemon found live work: err names it
	busy  bool
	focus bool // Cancel takes the focus in the next frame
}

// change is a session created, deleted or cleared here, kept for settleAfter:
// a list that was on its way when the daemon answered must not undo it. It
// also holds the row of a session that is being cleared, which an older daemon
// takes off its list for a moment.
type change struct {
	dead  bool
	empty bool            // cleared: the list's title and time are from before
	s     backend.Session // the session, if not dead
}

const (
	settleAfter   = 5 * time.Second
	createTimeout = 30 * time.Second
	deleteTimeout = 4 * time.Minute // the bridge gives up after 3
)

var sessionNameRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,31}$`)

// nameProblem says why group cannot have a new session of that name, "" if
// it can: the TUI's rules (tui/newsession.go), and the name must be free.
func (a *App) nameProblem(group, name string) string {
	switch {
	case name == "":
		return "Enter a name."
	case name == "default" || name == "-":
		return "Every group has its default session already."
	case strings.HasPrefix(name, goalPrefix):
		return "Names with goal- belong to the goal loop."
	case !sessionNameRE.MatchString(name):
		return "Use 1 to 32 letters, digits, - and _, starting with a letter or digit."
	}
	if n := a.node(Ref{group, name}); n != nil && !n.s.Gone {
		return group + " already has a session " + name + "."
	}
	return ""
}

func (a *App) sessionBackend() backend.SessionBackend {
	sb, _ := a.be.(backend.SessionBackend)
	return sb
}

// deletable: a session the client offers to delete at all. Not the default
// one, a goal's, or one of main (the TUI's rule).
func (a *App) deletable(ref Ref) bool {
	if a.sessionBackend() == nil || ref.Group == "main" || sessionName(ref.Session) == "default" || strings.HasPrefix(ref.Session, goalPrefix) {
		return false
	}
	n := a.node(ref)
	return n != nil && !n.s.Gone
}

// liveWork names what a delete of ref would end or leave without a session, as far as the
// client sees it. The bridge asks the daemon again and also knows the queue.
func (a *App) liveWork(ref Ref) []string {
	live := a.busyWith(ref)
	for _, id := range a.runningJobs(ref) {
		live = append(live, "job "+id+" is running")
	}
	return live
}

func (a *App) runningJobs(ref Ref) (ids []string) {
	if n := a.node(ref); n != nil {
		for _, j := range n.s.Jobs {
			if a.shownStatus(ref.Group, j.Status) == "running" {
				ids = append(ids, j.ID)
			}
		}
	}
	return ids
}

// busyWith is liveWork without the jobs, which only need the session to stay.
func (a *App) busyWith(ref Ref) (live []string) {
	n := a.node(ref)
	if n == nil {
		return nil
	}
	if n.s.Pending > 0 {
		live = append(live, "a decision is open")
	}
	if a.vmUp(ref.Group) && a.sessionWorking(ref) {
		live = append(live, "its turn is running")
	}
	for _, g := range n.s.Goals {
		if !goalOver(g.Status) {
			live = append(live, "goal "+g.Name+" is "+strings.ReplaceAll(g.Status, "_", " "))
		}
	}
	return live
}

// NewSession opens the form for a session in group. UI thread.
func (a *App) NewSession(group string) {
	if a.sessionBackend() == nil || a.group(group) == nil {
		return
	}
	a.newSess = newSession{open: true, group: group, focus: true}
}

// AskDelete opens the dialog for ref. UI thread.
func (a *App) AskDelete(ref Ref) {
	if a.deletable(ref) {
		a.delSess = delSession{open: true, ref: ref, focus: true}
	}
}

func (a *App) dialogOpen() bool {
	return a.newSess.open || a.delSess.open || a.clr.open || a.confirmOpen || a.conf != nil || a.mode.open || a.mode.ask
}

// createSession sends the form. The new session is selected, and so can be
// written to, only once the daemon has it: a first message that got there
// before the create would start the session in yolo.
func (a *App) createSession() {
	f := &a.newSess
	f.name = strings.TrimSpace(f.name)
	if f.busy {
		return
	}
	if f.err = a.nameProblem(f.group, f.name); f.err != "" {
		f.focus = true
		return
	}
	f.busy = true
	ref, sb := Ref{f.group, f.name}, a.sessionBackend()
	go func() {
		ctx, cancel := context.WithTimeout(a.ctx, createTimeout)
		defer cancel()
		made, err := sb.CreateSession(ctx, ref.Group, ref.Session)
		a.post(func() {
			a.tel.fail(telemetry.SessionFailed, err)
			// Closed, or opened again for another one, in the meantime?
			mine := f.open && f.busy && f.group == ref.Group && f.name == ref.Session
			if err != nil {
				if mine {
					f.busy, f.err, f.focus = false, callText(err), true
				} else {
					a.errText = "create " + ref.String() + ": " + callText(err)
				}
				return
			}
			a.created(ref, made)
			if !mine {
				return
			}
			*f = newSession{}
			a.Select(ref)
			a.focusDraft = true
			if a.mobile {
				a.OpenChat()
			}
		})
	}()
}

// created puts the new session in the tree.
func (a *App) created(ref Ref, made backend.Created) {
	delete(a.chats, ref) // of an earlier one of that name
	if a.born == nil {
		a.born = map[Ref]float64{}
	}
	a.born[ref] = float64(a.now().UnixMilli()) / 1000
	a.changed(ref, &change{s: backend.Session{Name: ref.Session, Mode: made.Mode}})
	a.setGroups(a.rawGroups())
	if g := a.group(ref.Group); made.Notice != "" && g != nil && made.Mode != g.NewMode { // else the form said so
		a.errText = ref.String() + ": " + made.Notice
	}
}

// deleteSession sends the delete the dialog shows.
func (a *App) deleteSession() {
	d := &a.delSess
	if d.busy || !a.deletable(d.ref) {
		return
	}
	force := d.inUse || len(a.liveWork(d.ref)) > 0 // the dialog says so
	d.busy, d.err, d.inUse = true, "", false
	ref, sb := d.ref, a.sessionBackend()
	go func() {
		ctx, cancel := context.WithTimeout(a.ctx, deleteTimeout)
		defer cancel()
		err := sb.DeleteSession(ctx, ref.Group, ref.Session, force)
		a.post(func() {
			a.tel.fail(telemetry.SessionFailed, err)
			mine := d.open && d.ref == ref
			if err != nil {
				if mine {
					d.busy, d.err, d.focus = false, callText(err), true
					d.inUse = errors.As(err, new(backend.ErrBusy))
				} else {
					a.errText = "delete " + ref.String() + ": " + callText(err)
				}
				return
			}
			if mine {
				*d = delSession{}
			}
			a.changed(ref, &change{dead: true})
			a.setGroups(a.rawGroups())
		})
	}()
}

func callText(err error) string {
	if errors.Is(err, context.DeadlineExceeded) {
		return "no answer in time; the list shows what came of it"
	}
	return err.Error()
}

// changed records a change and, when lists from before it can no longer
// arrive, forgets it and asks for the list as it is then.
func (a *App) changed(ref Ref, ch *change) {
	if a.changes == nil {
		a.changes = map[Ref]*change{}
	}
	a.changes[ref] = ch
	go func() {
		select {
		case <-a.settle(settleAfter):
		case <-a.ctx.Done():
			return
		}
		groups, err := a.be.Groups(a.ctx)
		a.post(func() {
			if a.changes[ref] != ch {
				return // a newer one is waiting
			}
			delete(a.changes, ref)
			if err == nil {
				a.setGroups(groups)
			}
		})
	}()
}

// rawGroups is the list as last shown.
func (a *App) rawGroups() []backend.Group {
	out := make([]backend.Group, 0, len(a.groups))
	for _, n := range a.groups {
		g := n.g
		g.Sessions = nil
		for _, s := range n.sessions {
			g.Sessions = append(g.Sessions, s.s)
		}
		out = append(out, g)
	}
	return out
}

// amend is group g's sessions with the changes made here: a deleted one is
// at most still there for the goals and jobs that name it, a new one is in.
func (a *App) amend(g backend.Group) []backend.Session {
	if len(a.changes) == 0 {
		return g.Sessions
	}
	var out []backend.Session
	have := map[string]bool{}
	for _, s := range g.Sessions {
		ch := a.changes[Ref{g.Name, s.Name}]
		switch {
		case ch == nil:
		case ch.dead:
			if len(s.Goals)+len(s.Jobs) == 0 {
				continue
			}
			s = backend.Session{Name: s.Name, Goals: s.Goals, Jobs: s.Jobs, Gone: true}
		case s.Gone:
			s.Gone, s.Mode = false, ch.s.Mode
		}
		if ch != nil && ch.empty {
			s.Title, s.Last, s.Unread = "", 0, 0
		}
		have[s.Name] = true
		out = append(out, s)
	}
	for ref, ch := range a.changes {
		if ref.Group == g.Name && !ch.dead && !have[ref.Session] {
			out = append(out, ch.s)
		}
	}
	return out
}

// listed: the daemon lists ref (a goal's sessions come and go with it).
func (a *App) listed(ref Ref) bool {
	n := a.node(ref)
	return n != nil && !n.s.Gone && !strings.HasPrefix(ref.Session, goalPrefix)
}

// forgetSession drops what the client kept of a session that is gone, here
// or in another browser. If it was selected the group's default session is
// now, without leaving the inbox; on the phone its thread closes.
func (a *App) forgetSession(ref Ref) {
	ch := a.changes[ref]
	mine := ch != nil && ch.dead || a.delSess.busy && a.delSess.ref == ref
	if a.selected == ref && a.hasSel {
		if mine {
			a.draft = "" // it was for this session
		}
		if to := a.homeSession(ref.Group); to != nil {
			a.show(to.ref)
		}
		a.mobileChat, a.mSheet = false, false
		if !mine {
			a.errText = ref.String() + " was deleted"
		}
	}
	if a.delSess.ref == ref && !a.delSess.busy {
		a.delSess = delSession{}
	}
	delete(a.chats, ref)
	delete(a.born, ref)
	delete(a.kept, ref)
	if key := "s/" + ref.String(); !a.folded(key) {
		a.toggleFold(key)
	}
}

// homeSession is the group's default session, else its first one.
func (a *App) homeSession(group string) (home *sessionNode) {
	g := a.groupNode(group)
	if g == nil {
		return nil
	}
	for _, s := range g.sessions {
		if sessionName(s.ref.Session) == "default" {
			return s
		}
		if home == nil && !s.s.Gone {
			home = s
		}
	}
	return home
}

// ---- drawing ----

// plusButton is the "+" at the end of a group's row, its glyph on the list's
// edge, beside the target that folds the group.
func (a *App) plusButton(c *ui.Context, group string) {
	m := a.metrics()
	b := ui.ButtonBase(c.Key("new")).Label("New session in " + group).Tooltip("New session in " + group).
		Width(m.foldW).Height(max(m.ctl, m.foldW)).Radius(radS).PaddingEnd(rowPad).Shrink(0).Justify(ui.End).AlignItems(ui.Center).Children(func() {
		ui.Icon(c, icPlus).Width(iconS).Height(iconS).TextColor(c.Theme().TextMuted).Shrink(0)
	})
	a.mark("plus/"+group, b)
	if a.rowHit(c, b) {
		a.NewSession(group)
	}
}

// moreButton is the desktop header's menu of the selected session. The
// phone has the same in the session's sheet.
func (a *App) moreButton(c *ui.Context) {
	if a.sessionBackend() == nil {
		return
	}
	ref := a.selected
	b := ui.ButtonBase(c.Key("top/more")).Radius(radS).Label("Session menu").Tooltip("What else to do with this session").
		Width(btnH).Height(btnH).Shrink(0).Justify(ui.Center).AlignItems(ui.Center).Children(func() {
		ui.Icon(c, icMore).Width(iconM).Height(iconM).TextColor(c.Theme().TextMuted)
	})
	if b.Hovered() {
		b.Background(c.Theme().SurfaceHover)
	}
	a.mark("top/more", b)
	b.PopoverMenuButton(func(m *ui.Menu) {
		if m.Item("New session in " + ref.Group).Chosen() {
			a.NewSession(ref.Group)
		}
		if a.configBackend() != nil && m.Item("Configure "+ref.Group).Chosen() {
			a.EditGroup(ref.Group)
		}
		if a.canPin(ref, false) && m.Item(pinWord(a.pinned(ref, false))+" session").Chosen() {
			a.togglePin(ref, false)
		}
		if a.clearable(ref) && m.Item("Clear session").Danger().Chosen() {
			a.AskClear(ref)
		}
		if a.deletable(ref) && m.Item("Delete session").Danger().Chosen() {
			a.AskDelete(ref)
		}
	}, ui.PopoverMenuButtonOptions{At: ui.AnchorBottomEnd, Self: ui.AnchorTopEnd, Open: &a.sessMenu})
}

// endRows are the panel's last rows: clear the session, and delete it.
func (a *App) endRows(c *ui.Context) {
	clr, del := a.clearable(a.selected), a.deletable(a.selected)
	if !clr && !del {
		return
	}
	ui.Column(c.Key("panel/end")).AlignItems(ui.Stretch).Children(func() {
		if clr && a.dangerRow(c, "panel/clear", "Clear session") {
			a.AskClear(a.selected)
		}
		if del && a.dangerRow(c, "panel/delete", "Delete session") {
			a.AskDelete(a.selected)
		}
	})
}

func (a *App) dangerRow(c *ui.Context, key, label string) bool {
	t, m := c.Theme(), a.metrics()
	b := ui.ButtonBase(c.Key(key)).Label(label).PaddingX(rowPad).MinHeight(max(btnH, a.touchMin())).
		Radius(radS).AlignItems(ui.Center).Children(func() {
		ui.Text(c, label).FontSize(m.sub).TextColor(t.Danger)
	})
	if b.Hovered() {
		b.Background(t.SurfaceHover)
	}
	a.mark(key, b)
	return b.Clicked()
}

// sessionDialogs draws the form and the dialog, over either layout.
func (a *App) sessionDialogs(c *ui.Context) {
	a.newSessionForm(c)
	a.deleteDialog(c)
	a.clearDialog(c)
	a.groupForm(c)
	a.modeDialogs(c)
}

// dialogColumn is a dialog's content: as wide as the phone allows.
func (a *App) dialogColumn(c *ui.Context, name string, fn func()) {
	a.mark("dialog/"+name, ui.Column(c).Width(min(400, a.width-2*sp4-40)).Gap(sp3).AlignItems(ui.Stretch).Children(fn))
}

func (a *App) newSessionForm(c *ui.Context) {
	f := &a.newSess
	if !f.open {
		return
	}
	t := c.Theme()
	ui.Modal(c.Key("newsession"), &f.open, func() {
		a.dialogColumn(c, "new", func() {
			ui.Text(c, "New session in "+f.group).FontSize(txtL).Bold()
			was := f.name
			in := ui.TextInput(c.Key("name"), &f.name).Label("Session name").Placeholder("review").FontSize(a.metrics().body).
				MaxLength(32).MinHeight(max(36, a.touchMin())).Disabled(f.busy)
			a.mark("new/name", in)
			if f.focus && !f.busy {
				f.focus = false
				in.Focus()
			}
			if f.name != was {
				f.err = "" // typing answers the last error
			}
			if in.Submitted() {
				a.createSession()
			}
			mode := ""
			if g := a.group(f.group); g != nil {
				mode = g.NewMode
			}
			note := "Starts in " + modeTip(mode) + "."
			if mode == "" {
				note += " This group has no plan mode yet."
			}
			ui.Text(c, note).FontSize(txtS).TextColor(t.TextMuted)
			if f.err != "" {
				a.mark("new/error", ui.Text(c, f.err).FontSize(txtS).TextColor(t.Danger))
			}
			ok := "Create"
			if f.busy {
				ok = "Creating"
			}
			ui.Row(c).Gap(sp2).Justify(ui.End).Children(func() {
				if a.dialogButton(c, "new/cancel", "Cancel", nil, false).Clicked() {
					f.open = false
				}
				if a.dialogButton(c, "new/create", ok, &t.Accent, f.busy).Clicked() {
					a.createSession()
				}
			})
		})
	})
}

func (a *App) deleteDialog(c *ui.Context) {
	d := &a.delSess
	if !d.open {
		return
	}
	t := c.Theme()
	ui.Modal(c.Key("delsession"), &d.open, func() {
		a.dialogColumn(c, "delete", func() {
			ui.Text(c, "Delete "+d.ref.String()+"?").FontSize(txtL).Bold()
			ui.Text(c, "The conversation and its transcript go for good. Files in the workspace stay.").FontSize(txtM)
			if !a.vmUp(d.ref.Group) {
				ui.Text(c, "The VM of "+d.ref.Group+" is stopped. Deleting may start it.").FontSize(txtM).TextColor(t.TextMuted)
			}
			live := a.liveWork(d.ref)
			msg := d.err
			if len(live) > 0 && !d.busy {
				msg = "Still in use: " + strings.Join(live, ", ") + "."
			}
			if msg != "" {
				a.mark("del/error", ui.Text(c, msg).FontSize(txtS).TextColor(t.Danger))
			}
			ok, cancel := "Delete", "Cancel"
			if len(live) > 0 || d.inUse {
				ok = "Delete anyway"
				if !d.busy {
					ui.Text(c, "Deleting stops its turn and drops what it has waiting. Its jobs and goals go on.").FontSize(txtM).TextColor(t.TextMuted)
				}
			}
			if d.busy {
				ok, cancel = "Deleting", "Close"
			}
			ui.Row(c).Gap(sp2).Justify(ui.End).Children(func() {
				b := a.dialogButton(c, "del/cancel", cancel, nil, false)
				if d.focus {
					d.focus = false
					b.Focus()
				}
				if b.Clicked() {
					d.open = false
				}
				if a.dialogButton(c, "del/delete", ok, &t.Danger, d.busy).Clicked() {
					a.deleteSession()
				}
			})
		})
	})
}

// dialogButton is a dialog's button, filled with a colour or quiet.
func (a *App) dialogButton(c *ui.Context, name, label string, fill *ui.Color, off bool) ui.Element {
	t := c.Theme()
	bg, fg := t.SurfaceHover, t.Text
	if fill != nil {
		bg, fg = *fill, ink
	}
	b := ui.ButtonBase(c.Key(name)).Label(label).PaddingX(sp4).MinHeight(max(btnH, a.touchMin())).Radius(radS).
		Justify(ui.Center).AlignItems(ui.Center).Background(bg).Disabled(off).Children(func() {
		ui.Text(c, label).FontSize(txtM).FontWeight(wtMedium).TextColor(fg).NoWrap()
	})
	a.mark(name, b)
	return b
}
