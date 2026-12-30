package shell

// queue.go: the prompts that wait for the running turn, between the chat and
// the message box (docs/DESIGN.md, "Queued prompts"). The backend sends the
// whole list on each change (EvQueue). A prompt whose turn has begun is not
// in the list any more but at the end of the chat, as the message it will
// be, until that message comes and names it (Event.QID): so it is in one of
// the two places at any time, and never in both.

import (
	"fmt"
	"slices"
	"strings"

	"github.com/egoist/mygo/ui"

	"koto/clients/mygo/backend"
	"koto/clients/mygo/telemetry"
)

// queueState is a chat's waiting prompts.
type queueState struct {
	list    []backend.Queued // as they run; without the one that starts
	more    int              // wait past the ones listed
	known   bool             // the daemon told
	start   *backend.Queued  // the one that starts: its message comes next
	arrived string           // the id of the last one whose message came
	open    map[string]bool  // shown in full
	sending map[string]bool  // "Send now" is under way
}

// count is how many wait.
func (q *queueState) count() int { return len(q.list) + q.more }

// setQueue takes a new list. UI thread.
func (a *App) setQueue(ch *chat, ev backend.Event) {
	if a.subRef != (Ref{ev.Group, ev.Session}) {
		return // late: that session is not followed any more
	}
	q := &ch.queue
	was := q.list
	q.list, q.start, q.more, q.known = nil, nil, ev.More, true
	left := map[string]bool{}
	for _, p := range ev.Queue {
		if left[p.ID] = true; p.ID == q.arrived {
			continue // its message is in the chat already
		}
		if p.Starting {
			q.start = &p
			continue
		}
		q.list = append(q.list, p)
	}
	// An image that will not run (a drain) must not go to the next message
	// with one.
	n := 0
	for _, p := range was {
		if !p.Image {
			continue
		}
		if !left[p.ID] && p.ID != q.arrived && n < len(ch.sentImgs) {
			ch.sentImgs = slices.Delete(slices.Clone(ch.sentImgs), n, n+1)
			continue
		}
		n++
	}
	for id := range q.open {
		if !left[id] {
			delete(q.open, id)
		}
	}
}

// queueArrived: the message of a waiting prompt is in the chat. UI thread.
func (a *App) queueArrived(ch *chat, qid string) {
	q := &ch.queue
	q.arrived = qid
	if q.start != nil && q.start.ID == qid {
		q.start = nil
	}
	q.list = slices.DeleteFunc(slices.Clone(q.list), func(p backend.Queued) bool { return p.ID == qid })
}

// loseQueue forgets a list that nothing keeps true: the session is not
// followed any more, or the connection dropped. UI thread.
func (ch *chat) loseQueue() { ch.queue = queueState{arrived: ch.queue.arrived} }

// queued is how many prompts wait in a session: of the one shown the list
// knows, which is ahead of the tree.
func (a *App) queued(s *sessionNode) int {
	if s == nil {
		return 0
	}
	if ch := a.chats[s.ref]; ch != nil && ch.queue.known {
		return ch.queue.count()
	}
	return s.s.Queued
}

// nodeQueued is what waits in row n, and folded in what it hides too.
func (a *App) nodeQueued(n *treeNode) int {
	sum := a.queued(n.sess)
	if a.folded(n.key) {
		for _, k := range n.kids {
			sum += a.queuedUnder(k)
		}
	}
	return sum
}

func (a *App) queuedUnder(n *treeNode) int {
	sum := a.queued(n.sess)
	for _, k := range n.kids {
		sum += a.queuedUnder(k)
	}
	return sum
}

// queueCount is a row's "2 queued"; nothing when none waits.
func (a *App) queueCount(c *ui.Context, name string, n int) {
	if n > 0 {
		a.mark("queued/"+name, ui.Text(c, fmt.Sprintf("%d queued", n)).FontSize(txtS).TextColor(info).NoWrap().Shrink(0).
			Tooltip(plural(n, "prompt")+" waiting for the running turn"))
	}
}

// ---- send now ----

// canSendNow: a waiting text can cut the running turn. An attachment stays in the
// queue, a steer goes first anyway, and goal sessions take no steer.
func (a *App) canSendNow(ref Ref, p backend.Queued) bool {
	_, ok := a.be.(backend.QueueBackend)
	return ok && !p.Steer && !p.Image && !p.Video && !strings.HasPrefix(ref.Session, goalPrefix)
}

func (a *App) sendNow(ref Ref, ch *chat, p backend.Queued) {
	q := &ch.queue
	if q.sending[p.ID] || !a.canSendNow(ref, p) {
		return
	}
	if q.sending == nil {
		q.sending = map[string]bool{}
	}
	q.sending[p.ID] = true
	be, ctx := a.be.(backend.QueueBackend), a.ctx
	go func() {
		err := be.SendNow(ctx, ref.Group, ref.Session, p)
		a.post(func() {
			delete(ch.queue.sending, p.ID)
			if err != nil {
				a.errText = err.Error()
				a.tel.fail(telemetry.SendFailed, err)
			}
		})
	}()
}

// ---- view ----

// queueRows is how many rows the list shows before it scrolls.
const queueRows = 3

// queueList is the waiting prompts above the message box: one or two lines
// each, all of a prompt after a tap. The text is what somebody else may have
// written: it is drawn as text, with no links and no markdown.
func (a *App) queueList(c *ui.Context, ch *chat) {
	if ch == nil || ch.queue.count() == 0 {
		return
	}
	t := c.Theme()
	q := &ch.queue
	ref := a.selected
	box := ui.Column(c.Key("queue")).Gap(sp1).PaddingY(sp1).Shrink(0).AlignItems(ui.Stretch).Children(func() {
		ui.Row(c).PaddingX(sp2).AlignItems(ui.Center).Children(func() {
			ui.Text(c, fmt.Sprintf("Queued · %d", q.count())).FontSize(txtS).FontWeight(wtBold).TextColor(t.TextMuted).NoWrap()
		})
		sc := ui.Scroll(c.Key("queue/list")).MaxHeight(queueRows * a.queueRowH()).AlignItems(ui.Stretch).Children(func() {
			ui.Column(c).FillWidth().Gap(sp1).AlignItems(ui.Stretch).Children(func() {
				for _, p := range q.list {
					a.queueRow(c.Key("q/"+p.ID), ref, ch, p)
				}
				if q.more > 0 {
					ui.Text(c, fmt.Sprintf("and %d more", q.more)).FontSize(txtS).TextColor(t.TextMuted).PaddingX(sp2)
				}
			})
		})
		if a.mobile {
			a.queueScroll.attach(c, sc)
		} else {
			a.queueScroll.track(sc)
		}
	})
	a.mark("queue", box)
}

// queueRowH is about a row of two lines, what the list's height goes by.
func (a *App) queueRowH() float32 {
	return max(a.touchMin(), 2*a.metrics().sub*bodyLine+float32(txtS)*bodyLine+2*sp2)
}

func (a *App) queueRow(c *ui.Context, ref Ref, ch *chat, p backend.Queued) {
	t, m := c.Theme(), a.metrics()
	q := &ch.queue
	open := q.open[p.ID]
	ui.Row(c).Gap(sp1).Radius(radS).Background(t.Surface).PaddingEnd(sp1).AlignItems(ui.Center).Children(func() {
		b := ui.ButtonBase(c.Key("text")).Label("Queued prompt " + firstLine(p.Text)).Expanded(open).Column().Grow(1).Shrink(1).MinWidth(0).MinHeight(a.touchMin()).
			PaddingX(sp3).PaddingY(sp2).AlignItems(ui.Stretch).Justify(ui.Center).Radius(radS).Children(func() {
			if p.Text != "" {
				tx := ui.Text(c, p.Text).FontSize(m.sub).MinWidth(0)
				if !open {
					tx.MaxLines(2)
				}
			}
			ui.Text(c, a.queueMeta(p, open)).FontSize(txtS).TextColor(t.TextMuted).SingleLine().Shrink(1).MinWidth(0)
		})
		if a.queueHit(c, "row/"+p.ID, b) {
			if q.open == nil {
				q.open = map[string]bool{}
			}
			q.open[p.ID] = !open
		}
		if !a.canSendNow(ref, p) {
			return
		}
		busy := q.sending[p.ID]
		s := ui.ButtonBase(c.Key("now")).Label("Send now " + firstLine(p.Text)).Tooltip("Cut the running turn and send this prompt").
			Disabled(busy).Shrink(0).PaddingX(sp3).MinHeight(max(btnH, a.touchMin())).Radius(radS).AlignItems(ui.Center).Children(func() {
			txt := "Send now"
			if busy {
				txt = "Sending"
			}
			ui.Text(c, txt).FontSize(txtS).FontWeight(wtMedium).NoWrap()
		})
		if a.queueHit(c, "now/"+p.ID, s) {
			a.sendNow(ref, ch, p)
		}
	})
}

// queueHit is a click on b, a part of the list, that is no drag of it.
func (a *App) queueHit(c *ui.Context, name string, b ui.Element) bool {
	if !a.mobile && b.Hovered() {
		b.Background(c.Theme().SurfaceHover)
	}
	a.keepKeyboard(c, "queue/"+name, b)
	if a.mobile {
		a.queueScroll.grab(c, b)
	}
	return b.Clicked() && !(a.mobile && a.queueScroll.justDragged(c))
}

// queueMeta is a row's small line: what it is, who queued it and when.
func (a *App) queueMeta(p backend.Queued, open bool) string {
	var s []string
	if p.Steer {
		s = append(s, "goes next")
	}
	if p.Image {
		s = append(s, "image")
	}
	if p.Video {
		s = append(s, "video")
	}
	if p.By != "" {
		s = append(s, "from "+firstLine(p.By))
	}
	if p.TS > 0 {
		s = append(s, "queued "+msgClock(a.now(), p.TS))
	}
	if p.Cut {
		if open {
			s = append(s, fmt.Sprintf("the start of %s", kBytes(int(p.Bytes))))
		} else {
			s = append(s, "cut")
		}
	}
	return strings.Join(s, " · ")
}

// startingBubble is the prompt whose turn has begun, at the end of the chat,
// where its message comes.
func (a *App) startingBubble(c *ui.Context, ch *chat) {
	p := ch.queue.start
	if p == nil {
		return
	}
	t := c.Theme()
	ui.Column(c.Key("starting/" + p.ID)).Gap(sp1).AlignItems(ui.End).Children(func() {
		ui.Column(c).MaxWidthPercent(80).PaddingX(sp4).PaddingY(sp3).Radius(radL).Background(t.Surface).Opacity(0.7).Children(func() {
			text := p.Text
			if text == "" {
				text = "image"
				if p.Video {
					text = "video"
				}
			}
			ui.Text(c, text).FontSize(a.metrics().body).LineHeight(bodyLine)
		})
		ui.Text(c, "starting").FontSize(txtS).TextColor(t.TextMuted)
	})
}

// ---- what was refused ----

// refused is a message that did not go: its text, image and place.
type refused struct {
	text string
	at   *attachment
	pl   *place
}

// takeBack puts the oldest refused message of the selected session in the
// message box once that is empty. UI thread.
func (a *App) takeBack() {
	k := a.kept[a.selected]
	if !a.hasSel || a.checking != nil || len(k) == 0 || a.draft != "" || a.attach != nil || a.place != nil {
		return
	}
	if len(k) == 1 {
		delete(a.kept, a.selected)
	} else {
		a.kept[a.selected] = k[1:]
	}
	a.draft, a.attach, a.place, a.caretEnd = k[0].text, k[0].at, k[0].pl, true
}
