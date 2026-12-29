package shell

// inbox.go: the operator inbox, as the TUI's. What waits for a decision
// (tool approvals, asks, goal plans) and the notifications, behind a
// button with a count; answers go back through backend.InboxBackend.

import (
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

// The inbox is a view, not a dialog: on the desktop it takes the center
// column in place of the chat (the sidebar stays live, the top bar says
// Inbox), on the phone it is a screen of its own over the list or the
// thread it was opened from. inboxOpen only says which view shows: what is
// under it (the selected session, the draft, the phone's screen, an open
// terminal) is left alone, so closing it returns there.

// OpenInbox shows the inbox view, unfiltered: what the last visit filtered
// out must not stay hidden. Only coming back from a session opened out of
// the inbox keeps the filters.
func (a *App) OpenInbox() {
	if !a.CanInbox() || a.inboxOpen {
		return
	}
	if !a.inboxBack {
		a.setInboxFilter(inboxFilter{})
		a.inboxMore = false
	}
	a.inboxOpen, a.inboxBack, a.inboxAt = true, false, nil
}

// CloseInbox leaves the inbox for what was shown before it.
func (a *App) CloseInbox() {
	if a.inboxOpen {
		a.inboxOpen, a.inboxNotice = false, ""
	}
}

// ToggleInbox opens or closes the inbox view, as the inbox button does.
func (a *App) ToggleInbox() {
	if a.inboxOpen {
		a.CloseInbox()
		return
	}
	a.OpenInbox()
}

// inboxSummary is the line next to the title: whatever is filtered out counts,
// a note just dismissed does not.
func (a *App) inboxSummary() string {
	dec, notes := a.inboxCount(inboxFilter{kind: kindDecide}), a.inboxCount(inboxFilter{kind: kindNote})
	return fmt.Sprintf("%d to decide · %d notes", dec, notes)
}

// inboxClear is the header's button that dismisses the notes shown, all of
// them at once: while filtered only those, and it says how many. Decisions
// are not dismissed, they are answered.
func (a *App) inboxClear(c *ui.Context) {
	var ids []string
	for _, it := range a.inbox {
		if it.Kind == "note" && a.inboxShown(it) {
			ids = append(ids, it.ID)
		}
	}
	if len(ids) == 0 {
		return
	}
	label, tip := "Dismiss notes", "Dismiss "+plural(len(ids), "note")
	if f := a.inboxFilter(); f != (inboxFilter{}) {
		f.kind = kindNote // the decisions it shows stay
		tip = fmt.Sprintf("Clear %d %s", len(ids), f.what(len(ids)))
		if label = tip; f.sev != "" || f.group != "" { // short: they are notes anyway
			label = fmt.Sprintf("Clear %d", len(ids))
			if f.sev != "" {
				label += " " + f.sev
			}
			if f.group != "" {
				label += " in " + f.group
			}
		}
	}
	b := ui.Button(c.Key("inbox/clear"), "").Label(label).Tooltip(tip).MinHeight(a.touchMin()).Shrink(0).Disabled(a.inboxClearing).
		Children(func() { ui.Text(c, label).SingleLine().MaxWidth(chipMax) })
	a.chipHit("clear", b)
	if b.Clicked() && !a.inboxClearing {
		a.inboxClearing, a.inboxNotice = true, ""
		a.inboxAct(backend.InboxAct{Kind: "note", IDs: ids}, func(err error) {
			a.inboxClearing = false
			if err != nil {
				a.inboxNotice = "Failed: the notes were not cleared: " + err.Error()
			}
		})
	}
}

// inboxBar is the desktop top bar's content while the inbox shows.
func (a *App) inboxBar(c *ui.Context) {
	if iconButton(c, "top/inboxback", "Back", "Back to the chat (Esc)", icBack, false) {
		a.Back()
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
				a.Back()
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

// inboxList is the filters and the cards in a scroll of their own,
// decisions first, then notes (setInbox has the order). Errors and notices
// go below the list: above it they would move the cards.
func (a *App) inboxList(c *ui.Context, padX, padY float32) {
	hmin := a.touchMin()
	a.inboxFilterBar(c, padX)
	pos := map[string]cardPos{}
	var order []string
	a.inboxAtNext = map[string]cardAt{}
	sc := ui.Scroll(c.Key("inbox/list")).Grow(1).Shrink(1).AlignItems(ui.Stretch)
	listY := sc.Bounds().Y
	viewMoved := differs(listY, a.inboxListY)
	a.inboxListY = listY
	sc.Children(func() {
		body := ui.Column(c).MaxWidth(colW).FillWidth().AlignSelf(ui.Center).PaddingX(padX).PaddingY(padY).Gap(sp2).AlignItems(ui.Stretch)
		top := body.Bounds().Y
		body.Children(func() {
			seen := map[string]int{}
			for _, notes := range []bool{false, true} {
				head := false
				for _, it := range a.inbox {
					if (it.Kind == "note") != notes || !a.inboxShown(it) {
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
					card := ui.Column(c.Key("in/" + k))
					r := card.Bounds()
					a.inboxWatch(c, k, r, top, viewMoved)
					if a.inboxFolded(k) {
						a.inboxRow(c, card, k, it)
					} else {
						a.inboxCard(c, card, k, it, hmin)
					}
					if r.H > 0 {
						pos[k] = cardPos{r.Y - top, r.H}
					}
				}
			}
			if len(order) == 0 {
				a.inboxNothing(c, hmin)
			}
		})
	})
	if len(a.inboxAtNext) > 0 || a.inboxAt != nil {
		a.inboxAt = a.inboxAtNext
	}
	a.inboxLift(c)
	a.inboxHold(c, order, pos)
	if a.mobile {
		a.inboxScroll.attach(c, sc)
	} else {
		a.inboxScroll.track(sc)
	}
	a.inboxUndoBar(c, padX)
	if a.errText != "" || a.inboxNotice != "" {
		ui.Column(c.Key("inbox/notice")).MaxWidth(colW).FillWidth().AlignSelf(ui.Center).PaddingX(padX).PaddingY(sp2).Gap(sp1).Shrink(0).Children(func() {
			if m := a.metrics(); a.inboxNotice != "" {
				ui.Text(c, a.inboxNotice).FontSize(m.sub).MinWidth(0)
			}
			a.errLine(c)
		})
	}
	a.inboxClock(c)
}

// inboxClock keeps the waits and deadlines on the cards going.
func (a *App) inboxClock(c *ui.Context) {
	next := time.Duration(0)
	for _, it := range a.inbox {
		switch {
		case it.Kind == "note" || !a.inboxShown(it):
		case it.Deadline > 0:
			next = time.Second
		case next == 0:
			next = 30 * time.Second
		}
	}
	if next > 0 {
		c.After(next)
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

// inboxTap reports a tap on one of card k's buttons and notes where the
// button is (Snapshot). On the phone a drag that starts on it scrolls the
// list or moves the row, and its release is not a tap: a swipe must never
// answer. Nor does a tap on a card the list has just moved under the finger
// (inboxWatch), or whose buttons were just uncovered.
func (a *App) inboxTap(c *ui.Context, k, name string, b ui.Element) bool {
	a.inboxHit(k, name, b)
	if a.mobile {
		a.inboxGrab(c, k, b)
		if a.inboxSwipe.slid(c.Now()) || a.inboxScroll.justDragged(c) {
			return false
		}
	}
	return b.Clicked() && !a.inboxMoved(c, k)
}

// inboxHit notes where one of card k's controls is.
func (a *App) inboxHit(k, name string, e ui.Element) {
	if a.inboxHits[k] == nil {
		a.inboxHits[k] = map[string]ui.Rect{}
	}
	a.inboxHits[k][name] = e.Bounds()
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

// inboxCard fills card with item it. Whatever is tapped answers it, the item
// this very frame draws: act is built from it, not looked up later.
func (a *App) inboxCard(c *ui.Context, card ui.Element, k string, it backend.InboxItem, hmin float32) {
	t := c.Theme()
	m := a.metrics()
	st := a.inboxState(c, it)
	behind := a.inboxBehind(it)
	off := st.locked() || behind
	act := backend.InboxAct{Kind: it.Kind, ID: it.ID, Group: it.Group, Session: it.Session}
	tap := func(name string, b ui.Element) bool {
		return a.inboxTap(c, k, name, b.MinHeight(hmin).Disabled(off)) && !off
	}
	button := func(key, label string) ui.Element { return ui.Button(c.Key(key), label).Label(label) }
	primary := func(key, label string) ui.Element { return ui.PrimaryButton(c.Key(key), label).Label(label) }
	field := func(txt *string, hint, label string) ui.Element {
		in := ui.TextInput(c.Key("answer"), txt).Placeholder(hint).Label(label).Grow(1).Shrink(1).MinWidth(0).MinHeight(hmin).ReadOnly(off)
		a.inboxHit(k, "text", in)
		return in
	}
	card.Gap(sp2).Padding(rowPad).Radius(radM).Background(inboxFill(it.Kind)).Children(func() {
		ui.Row(c).Gap(sp2).AlignItems(ui.Center).Children(func() {
			a.inboxFrom(c, k, it)
			if a.mobile {
				fold := iconButtonEl(c, "fold", "Fold", "Fold", icChevUp, false, TouchTarget).Expanded(true)
				if a.inboxTap(c, k, "fold", fold) {
					a.inboxUnfold(k, c.Now())
					c.AnimationFrame()
				}
			}
		})
		if w := a.inboxWait(it); w != "" {
			ui.Text(c, w).FontSize(txtS).TextColor(t.TextMuted).MinWidth(0)
		}
		a.prose(c, ui.RichText(c.Key("title")).FontSize(m.title).Bold().MinWidth(0), ParseLinks(it.Title))
		if it.Kind == "approval" {
			a.inboxTool(c, k, it, hmin)
		} else if it.Body != "" {
			a.prose(c, a.sel(ui.RichText(c.Key("body")).FontSize(m.sub).TextColor(t.TextMuted)), ParseLinks(it.Body))
		}
		if it.Kind == "plan" {
			a.inboxPlan(c, k, it, hmin)
		}
		switch it.Kind {
		case "approval":
			ui.Row(c).Gap(sp2).Wrap().Children(func() {
				if tap("allow", primary("allow", "Allow")) {
					act.Allow = true
					a.inboxAnswer(it, act, "Allowed")
				}
				if tap("deny", button("deny", "Deny")) {
					a.inboxAnswer(it, act, "Denied")
				}
			})
		case "ask":
			ui.Row(c).Gap(sp2).Wrap().Children(func() {
				for i, o := range it.Options {
					// A long option wraps inside the card instead of
					// running past its edge (the stock label is one line).
					opt := ui.Button(c.Key(fmt.Sprintf("opt/%d", i)), "").Label(o).MinWidth(0).Shrink(1).
						Children(func() { ui.Text(c, o).MinWidth(0).Shrink(1) })
					if tap(fmt.Sprintf("opt/%d", i+1), opt) {
						act.Allow, act.Option = true, i+1
						a.inboxAnswer(it, act, "Answered: "+o)
					}
				}
				if tap("decline", button("decline", "Decline")) {
					a.inboxAnswer(it, act, "Declined")
				}
			})
			// Free-text answer: the only way to answer an ask without
			// options, and "other" for one with options.
			txt := a.askDraft(it)
			ui.Row(c).Gap(sp2).AlignItems(ui.Center).Children(func() {
				in := field(txt, "type an answer", "Answer")
				blank := strings.TrimSpace(*txt) == ""
				send := a.inboxTap(c, k, "answer", primary("send", "Answer").MinHeight(hmin).Disabled(off || blank))
				if ta, ok := askTextAct(act, *txt); ok && !off && (send || in.Submitted()) {
					a.inboxAnswer(it, ta, "Answered: "+ta.Text)
				}
			})
		case "plan":
			// What to change goes back with Re-plan; with Approve it goes
			// along as a note. Enter does neither: it could mean both.
			txt := a.askDraft(it)
			ui.Row(c).Children(func() { field(txt, "what to change, or a note", "Comment on the plan") })
			ui.Row(c).Gap(sp2).Wrap().Children(func() {
				act.Text = strings.TrimSpace(*txt)
				if tap("approve", primary("approve", "Approve plan")) {
					act.Allow = true
					a.inboxAnswer(it, act, "Approved")
				}
				if tap("replan", button("replan", "Re-plan")) {
					if act.Text == "" {
						act.Text = "re-plan requested from koto web"
					}
					a.inboxAnswer(it, act, "Sent back")
				}
			})
		case "note":
			ui.Row(c).Gap(sp2).Children(func() {
				if tap("dismiss", button("dismiss", "Dismiss")) {
					if a.mobile {
						a.inboxDismiss(c, it) // can be undone there
					} else {
						a.inboxAnswer(it, act, "Dismissed")
					}
				}
				if to, ok := a.noteSession(it); ok && a.mobile && tap("visit", button("visit", "Open session")) {
					a.inboxVisit(to)
				}
			})
		}
		if behind {
			ui.Text(c, "Answer the older tool call of this session first").FontSize(txtS).TextColor(t.TextMuted).MinWidth(0)
		}
		a.inboxStatus(c, st)
	})
}

// inboxVisit leaves the inbox for ref; back returns to it.
func (a *App) inboxVisit(ref Ref) {
	a.Select(ref)
	a.inboxBack = true
	if a.mobile {
		a.OpenChat()
	}
}

// noteSource says who raised a note: what the agent wrote must not pass for
// an alert of koto's. "" where the daemon does not know.
func noteSource(it backend.InboxItem) string {
	switch {
	case it.Kind != "note":
		return ""
	case it.Source == "guest":
		return "from the agent"
	case it.Source == "daemon":
		return "from koto"
	}
	return ""
}

// inboxPlan is what a plan card cannot show, and where it is: the card has
// the goal and its criteria, the agent wrote the plan into its session.
func (a *App) inboxPlan(c *ui.Context, k string, it backend.InboxItem, hmin float32) {
	t := c.Theme()
	var runs []string
	if it.Mode != "" {
		runs = append(runs, modeTip(it.Mode))
	}
	if it.MaxIter > 0 {
		runs = append(runs, fmt.Sprintf("at most %d iterations", it.MaxIter))
	}
	if len(runs) > 0 {
		ui.Text(c, "Runs as "+strings.Join(runs, " · ")).FontSize(txtS).TextColor(t.TextMuted).MinWidth(0)
	}
	ui.Text(c, "This is the goal. The plan itself is in the goal's session.").FontSize(txtS).TextColor(t.TextMuted).MinWidth(0)
	ui.Row(c).Children(func() {
		if a.inboxTap(c, k, "plan", ui.Button(c.Key("plan"), "Read the plan").Label("Read the plan").MinHeight(hmin)) {
			a.inboxVisit(Ref{Group: it.Group, Session: it.Session})
		}
	})
}

// inboxWait is how long a decision has waited and until when it can.
func (a *App) inboxWait(it backend.InboxItem) string {
	if it.Kind == "note" {
		return ""
	}
	var w []string
	if it.TS > 0 {
		if s := ago(a.now(), it.TS); s == "now" {
			w = append(w, "just asked")
		} else {
			w = append(w, "waits "+s)
		}
	}
	if it.Deadline > 0 {
		if left := time.Unix(int64(it.Deadline), 0).Sub(a.now()); left > 0 {
			w = append(w, "denied in "+fmtElapsed(left))
		} else {
			w = append(w, "deadline passed")
		}
	}
	return strings.Join(w, " · ")
}

// inboxTool is a tool call: its summary, which the daemon cuts at 256 bytes,
// and the whole input on request.
func (a *App) inboxTool(c *ui.Context, k string, it backend.InboxItem, hmin float32) {
	m := a.metrics()
	code := func(key, s string) {
		a.sel(a.codeText(c.Key(key), s).FontSize(m.sub).TextColor(c.Theme().TextMuted)).Padding(sp2).Radius(radS).Background(termBg)
	}
	full := toolInput(it.Input, it.Body)
	if it.Body != "" {
		code("body", visible(it.Body))
	}
	switch {
	case full == "":
		return
	case it.Body == "":
		code("full", full) // no summary: the input is all there is to go by
		return
	}
	open := a.inboxFull[k]
	label := "Show the full input"
	if open {
		label = "Hide the full input"
		code("full", full)
	}
	ui.Row(c).Children(func() {
		if a.inboxTap(c, k, "input", ui.Button(c.Key("input"), label).Label(label).MinHeight(hmin)) {
			if a.inboxFull == nil {
				a.inboxFull = map[string]bool{}
			}
			a.inboxFull[k] = !open
		}
	})
}

// askDraft is the card's typed text, kept per item across frames (the card
// is rebuilt every frame), visits to the inbox and to sessions, until the
// answer is taken or the item goes.
func (a *App) askDraft(it backend.InboxItem) *string {
	k := inboxKey(it)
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

// sessionGone: the group is there and does not list the session. A message
// sent from it would create the session again, so a note of it is no link.
func (a *App) sessionGone(ref Ref) bool {
	g := a.group(ref.Group)
	if g == nil || ref.Session == "" || ref.Session == "default" || strings.HasPrefix(ref.Session, "goal-") {
		return false
	}
	return !slices.ContainsFunc(g.Sessions, func(s backend.Session) bool { return s.Name == ref.Session })
}

// inboxFrom is the first line of a card or row: what it is, whose, and for a
// note how old. The session is a link.
func (a *App) inboxFrom(c *ui.Context, k string, it backend.InboxItem) {
	t := c.Theme()
	ref := Ref{Group: it.Group, Session: it.Session}
	note := it.Kind == "note"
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
	tag := ui.Text(c, kind).FontSize(txtS).NoWrap()
	if note {
		tag.TextColor(col)
	} else {
		tag.TextColor(ink).Background(col).PaddingX(sp2).Radius(radS)
	}
	where := ref.String()
	if it.Session == "" && note {
		where = it.Group
	}
	if note && a.sessionGone(ref) {
		ui.Text(c, where+" (deleted)").FontSize(txtS).TextColor(t.TextMuted).SingleLine().Shrink(1)
	} else {
		l := ui.Text(c, where).FontSize(txtS).TextColor(info).SingleLine().Shrink(1).Cursor(ui.CursorPointer).
			Tooltip("open this session")
		if a.inboxTap(c, k, "session", l) {
			a.inboxVisit(ref)
		}
	}
	if from := noteSource(it); from != "" {
		ui.Text(c, from).FontSize(txtS).TextColor(t.TextMuted).NoWrap().Shrink(0)
	}
	ui.Spacer(c)
	if note && it.TS > 0 {
		ui.Text(c, ago(a.now(), it.TS)).FontSize(txtS).TextColor(t.TextMuted).NoWrap()
	}
}
