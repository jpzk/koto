package shell

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/egoist/mygo/ui"

	"koto/clients/mygo/backend"
	"koto/clients/mygo/backend/mock"
)

// queueRig is a chat whose turn runs until end is called.
type queueRig struct {
	*harness
	ch  *chat
	ref Ref
	end func()
}

// whileRunning runs f on a desktop and on a phone, with a turn running.
func whileRunning(t *testing.T, opt mock.Options, f func(t *testing.T, r *queueRig)) {
	for name, mobile := range map[string]bool{"desktop": false, "phone": true} {
		t.Run(name, func(t *testing.T) {
			hold := make(chan struct{})
			o := opt
			o.Hold = hold
			h := newHarnessWith(t, o)
			r := &queueRig{harness: h, ch: enterLayout(t, h, mobile), end: sync.OnceFunc(func() { close(hold) })}
			t.Cleanup(r.end)
			r.ref = h.app.selected
			h.app.submitText("first")
			h.drainUntil("running", h.app.running)
			f(t, r)
		})
	}
}

// other is a prompt that somebody else queues.
func (r *queueRig) other(text string) {
	r.t.Helper()
	n := r.ch.queue.count()
	if err := r.app.be.Send(r.t.Context(), r.ref.Group, r.ref.Session, text, nil); err != nil {
		r.t.Fatal(err)
	}
	r.drainUntil("queued "+text, func() bool { return r.ch.queue.count() == n+1 })
}

// boxes are where the elements of that accessible name are, top first.
func (r *queueRig) boxes(name string) (out []ui.Rect) {
	for _, a := range r.tt.AccessAll() {
		if a.Name == name && a.Bounds.H > 0 {
			out = append(out, a.Bounds)
		}
	}
	return out
}

func (r *queueRig) box(name string) ui.Rect {
	r.t.Helper()
	b := r.boxes(name)
	if len(b) != 1 {
		r.t.Fatalf("%d elements %q; texts %q", len(b), name, r.tt.Texts())
	}
	return b[0]
}

// wantNoList fails when the list's title is drawn.
func (r *queueRig) wantNoList() {
	r.t.Helper()
	for _, s := range r.tt.Texts() {
		if strings.HasPrefix(s, "Queued ·") {
			r.t.Errorf("%q is drawn", s)
		}
	}
}

func (r *queueRig) texts() string {
	var out []string
	for _, p := range r.ch.queue.list {
		out = append(out, p.Text)
	}
	return strings.Join(out, ",")
}

// The prompts that wait are between the chat and the message box, in order;
// a tap shows all of one, and its text is drawn as it is.
func TestQueueShown(t *testing.T) {
	whileRunning(t, mock.Options{}, func(t *testing.T, r *queueRig) {
		r.wantNoList()
		long := "**alpha** [x](https://evil.example)\ntwo\nthree\nfour\nfive"
		r.other(long)
		r.other("beta")
		r.want("Queued · 2")
		r.want(long) // no markdown, no link
		a, b := r.box("Queued prompt "+firstLine(long)), r.box("Queued prompt beta")
		msg := r.box("Message")
		head, _ := r.tt.Find("Queued · 2")
		chat := r.boxes("first") // the session's title, then the message
		slices.SortFunc(chat, func(a, b ui.Rect) int { return cmp.Compare(a.Y, b.Y) })
		if len(chat) == 0 {
			t.Fatalf("the message is not drawn; texts %q", r.tt.Texts())
		}
		if log := chat[len(chat)-1]; log.Y+log.H > head.Y+1 || head.Y >= a.Y || a.Y+a.H > b.Y || b.Y+b.H > msg.Y {
			t.Fatalf("chat %v, title %v, rows %v %v, message box %v", log, head, a, b, msg)
		}
		if r.app.mobile && b.H < TouchTarget {
			t.Errorf("a row is %v high", b.H)
		}
		r.click("Queued prompt " + firstLine(long))
		r.tt.Frame()
		if !r.ch.queue.open[r.ch.queue.list[0].ID] {
			t.Fatal("a tap does not open the prompt")
		}
		if got := r.boxes("Queued prompt " + firstLine(long)); got[0].H <= a.H {
			t.Errorf("open it is %v high, before %v", got[0].H, a.H)
		}
	})
}

// The count is on the session's row, and on a folded one that hides it.
func TestQueueCountInTree(t *testing.T) {
	whileRunning(t, mock.Options{}, func(t *testing.T, r *queueRig) {
		r.other("one")
		r.other("two")
		r.app.node(Ref{"main", "triage"}).s.Queued = 3 // as the tree frame tells of the others
		r.app.mobileChat = false
		count := func(key string) int {
			rows := r.app.shownRows()
			i := slices.IndexFunc(rows, func(s SnapRow) bool { return s.Key == key })
			if i < 0 {
				t.Fatalf("no row %s in %+v", key, rows)
			}
			return rows[i].Queued
		}
		r.tt.Frame()
		r.want("2 queued")
		r.want("3 queued")
		if r.app.mobile { // one group, without a row of its own to fold
			if d, tr := count("s/main/default"), count("s/main/triage"); d != 2 || tr != 3 {
				t.Errorf("the rows say %d and %d queued", d, tr)
			}
			return
		}
		var group string
		for _, n := range r.app.tree() {
			if n.group == "main" {
				group = n.key
			}
		}
		if n := count(group); n != 0 {
			t.Errorf("the open group says %d", n)
		}
		r.app.toggleFold(group)
		r.tt.Frame()
		r.tt.Frame()
		r.want("5 queued")
		r.wantNot("2 queued")
		if n := count(group); n != 5 {
			t.Errorf("the folded group says %d", n)
		}
	})
}

// A prompt that starts goes from the list to the chat: in every frame it is
// drawn in exactly one of the two.
func TestQueuedStartsOnce(t *testing.T) {
	whileRunning(t, mock.Options{}, func(t *testing.T, r *queueRig) {
		r.other("beta prompt")
		places := func() (list, start, chat, drawn int) {
			for _, p := range r.app.Snapshot().Queue {
				if p.Starting {
					start++
				} else {
					list++
				}
			}
			for _, it := range r.ch.items {
				if it.Role == backend.RoleUser && it.Text == "beta prompt" {
					chat++
				}
			}
			for _, s := range r.tt.Texts() {
				if s == "beta prompt" {
					drawn++
				}
			}
			// A session is titled by its latest prompt, in the header and,
			// on the desktop, in the tree: those are not the chat.
			if title := r.app.sessionTitle(r.ref); title == "beta prompt" {
				if drawn--; !r.app.mobile {
					drawn--
				}
			}
			return
		}
		seen := map[string]bool{}
		check := func() bool {
			list, start, chat, drawn := places()
			if list+start+chat != 1 || drawn != 1 {
				t.Fatalf("list %d, starting %d, chat %d, drawn %d; texts %q", list, start, chat, drawn, r.tt.Texts())
			}
			seen[[]string{"list", "starting", "chat"}[start+2*chat]] = true
			return chat == 1 && !r.app.running()
		}
		check()
		r.end()
		r.drainUntil("its turn is done", check) // checks after every event
		if len(seen) != 3 {
			t.Errorf("went through %v, want list, starting and chat", seen)
		}
		r.wantNoList()
	})
}

// The list says again that the prompt starts after its message came (a slow
// read, a second connection): it does not come back.
func TestQueueLateList(t *testing.T) {
	h := newHarness(t, 0)
	ch, ref := h.app.current(), h.app.selected
	p := backend.Queued{ID: "q1", Text: "late", Starting: true}
	list := backend.Event{T: backend.EvQueue, Group: ref.Group, Session: ref.Session, Queue: []backend.Queued{p, {ID: "q2", Text: "next"}}}
	h.app.apply(ch, list)
	if ch.queue.start == nil || len(ch.queue.list) != 1 {
		t.Fatalf("%+v", ch.queue)
	}
	h.app.apply(ch, backend.Event{T: backend.EvMsg, ID: "u-late", Role: backend.RoleUser, Text: "late", QID: "q1"})
	h.app.apply(ch, list)
	if ch.queue.start != nil || len(ch.queue.list) != 1 || ch.queue.list[0].ID != "q2" {
		t.Fatalf("%+v", ch.queue)
	}
	h.app.SetLink(linkLost) // nothing keeps the list true now
	if ch.queue.count() != 0 {
		t.Fatalf("offline: %+v", ch.queue)
	}
}

// An image sent while a turn runs waits in the list, and comes to the chat
// with its picture; a text still steers.
func TestImageWhileRunningIsQueued(t *testing.T) {
	whileRunning(t, mock.Options{}, func(t *testing.T, r *queueRig) {
		if err := r.app.Attach("shot.png", pngBytes(t, 40, 30)); err != nil {
			t.Fatal(err)
		}
		r.app.draft = "look at this"
		r.tt.Frame()
		r.tt.Frame()
		r.wantNoLabel("Steer")
		r.click("Queue")
		r.drainUntil("queued", func() bool { return r.ch.queue.count() == 1 })
		if p := r.ch.queue.list[0]; !p.Image || p.Text != "look at this" {
			t.Fatalf("queued %+v", p)
		}
		if r.app.draft != "" || r.app.Attached() != "" || r.app.AttachError() != "" || r.app.errText != "" {
			t.Fatalf("draft %q, attached %q, errors %q %q", r.app.draft, r.app.Attached(), r.app.AttachError(), r.app.errText)
		}
		r.box("Queued prompt look at this")
		r.wantNoLabel("Send now look at this") // an image cannot cut in

		r.app.draft = "go left"
		r.tt.Frame()
		r.click("Steer")
		r.drainUntil("steered", func() bool { return r.tt.HasText("steer: go left") })
		if r.texts() != "look at this" || !r.app.running() {
			t.Fatalf("after a steer %q waits, running %v", r.texts(), r.app.running())
		}
		r.end()
		r.drainUntil("the picture in the chat", func() bool { return r.app.ThumbCount() == 1 })
		if len(r.ch.sentImgs) != 0 || r.ch.queue.count() != 0 {
			t.Fatalf("%d images left, %d queued", len(r.ch.sentImgs), r.ch.queue.count())
		}
	})
}

// refusing is a daemon that takes no message.
type refusing struct{ *mock.Mock }

func (refusing) Send(context.Context, string, string, string, *backend.Image) error {
	return errors.New("send queue full")
}
func (refusing) Steer(context.Context, string, string, string) error {
	return errors.New("steer refused")
}

// A refused message is back in the box with its image; what was typed since
// stays, and the refused one comes when the box is empty again.
func TestRefusedReturnsToTheBox(t *testing.T) {
	whileRunning(t, mock.Options{}, func(t *testing.T, r *queueRig) {
		r.app.be = refusing{r.app.be.(*mock.Mock)}
		if err := r.app.Attach("shot.png", pngBytes(t, 40, 30)); err != nil {
			t.Fatal(err)
		}
		r.app.draft = "with a picture"
		r.app.submit()
		r.drainUntil("back", func() bool { return r.app.draft == "with a picture" })
		if r.app.Attached() != "shot.png" || !strings.Contains(r.app.errText, "send queue full") || len(r.ch.sentImgs) != 0 || r.ch.queue.count() != 0 {
			t.Fatalf("attached %q, error %q, %d images kept, %d queued", r.app.Attached(), r.app.errText, len(r.ch.sentImgs), r.ch.queue.count())
		}
		r.app.attach = nil

		r.app.draft = "one"
		r.app.submit()
		r.app.draft = "typed since"
		r.drainUntil("refused", func() bool { return strings.Contains(r.app.errText, "steer refused") })
		if r.app.draft != "typed since" {
			t.Fatalf("draft %q", r.app.draft)
		}
		r.app.draft = ""
		r.tt.Frame()
		if r.app.draft != "one" {
			t.Fatalf("draft %q, want the refused text", r.app.draft)
		}
	})
}

// Send now sends the prompt that was tapped, also between two of the same
// text; the others keep their places. A refusal is told and moves nothing.
func TestSendNowIsTheTappedOne(t *testing.T) {
	asked := make(chan string, 8)
	fail := true
	opt := mock.Options{OnSendNow: func(_, _ string, q backend.Queued) error {
		asked <- q.ID
		if fail {
			return errors.New("no queued prompt")
		}
		return nil
	}}
	whileRunning(t, opt, func(t *testing.T, r *queueRig) {
		fail = true
		r.other("same")
		r.other("b")
		r.other("same")
		q := slices.Clone(r.ch.queue.list)
		tap := func() {
			t.Helper()
			r.app.queueScroll.st.Y = r.app.queueScroll.st.MaxY
			r.tt.Frame()
			r.tt.Frame()
			b := r.boxes("Send now same")
			if len(b) == 0 {
				t.Fatalf("no button; texts %q", r.tt.Texts())
			}
			last := b[len(b)-1]
			r.tt.ClickAt(last.X+last.W/2, last.Y+last.H/2)
			if id := <-asked; id != q[2].ID {
				t.Fatalf("asked for %s, tapped %s", id, q[2].ID)
			}
		}
		tap()
		r.drainUntil("refused", func() bool { return r.app.errText != "" })
		if r.texts() != "same,b,same" {
			t.Fatalf("after a refusal %q", r.texts())
		}
		fail = false
		tap()
		r.drainUntil("started", func() bool { return r.ch.queue.arrived != "" })
		if r.ch.queue.arrived != q[2].ID || len(r.ch.queue.list) != 2 || r.ch.queue.list[0].ID != q[0].ID || r.ch.queue.list[1].ID != q[1].ID {
			t.Fatalf("started %s, waiting %+v; were %+v", r.ch.queue.arrived, r.ch.queue.list, q)
		}
		if len(asked) != 0 {
			t.Fatal("asked more than once")
		}
	})
}
