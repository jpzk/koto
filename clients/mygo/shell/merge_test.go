package shell

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"koto/clients/mygo/backend"
)

// countingBackend records Subscribe calls and their contexts.
type countingBackend struct {
	backend.Backend
	mu   sync.Mutex
	subs []struct {
		ref Ref
		ctx context.Context
	}
}

func (b *countingBackend) Subscribe(ctx context.Context, g, s string) (<-chan backend.Event, error) {
	b.mu.Lock()
	b.subs = append(b.subs, struct {
		ref Ref
		ctx context.Context
	}{Ref{g, s}, ctx})
	b.mu.Unlock()
	return b.Backend.Subscribe(ctx, g, s)
}

func (b *countingBackend) snapshot() (refs []Ref, live []bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, s := range b.subs {
		refs = append(refs, s.ref)
		live = append(live, s.ctx.Err() == nil)
	}
	return
}

// TestSelectResubscribes: one subscription at a time (the bridge allows one
// per socket); switching cancels the old one, coming back subscribes again
// and the replayed transcript does not duplicate entries.
func TestSelectResubscribes(t *testing.T) {
	h := newHarness(t, 0)
	cb := &countingBackend{Backend: h.app.be}
	h.app.be = cb
	first := h.app.selected
	n := len(h.app.current().items)

	h.selectSession("btc-signal", Ref{"researcher", "btc-signal"})
	h.app.Select(Ref{"researcher", "btc-signal"}) // same session: no new sub
	h.app.Select(first)
	h.drainUntil("first chat replayed", func() bool {
		refs, _ := cb.snapshot()
		return len(refs) == 2
	})
	time.Sleep(50 * time.Millisecond)
	h.drainUntil("queue empty", func() bool { return len(h.q) == 0 })
	refs, live := cb.snapshot()
	if len(refs) != 2 || refs[0] != (Ref{"researcher", "btc-signal"}) || refs[1] != first {
		t.Fatalf("subscriptions %v", refs)
	}
	if live[0] || !live[1] {
		t.Fatalf("live = %v, want only the current session subscribed", live)
	}
	if got := len(h.app.current().items); got != n {
		t.Fatalf("items after resubscribe = %d, want %d (no duplicates)", got, n)
	}
}

// TestApplyMergesByID covers the bridge's frame order: a reply streams as
// deltas to an id no msg announced, the final msg repeats the id with the
// full text, and a tool is sent again once its output arrives.
func TestApplyMergesByID(t *testing.T) {
	a := New(nil, func(fn func()) { fn() })
	ch := &chat{byID: map[string]*item{}}
	ev := func(e backend.Event) { e.Group, e.Session = "g", "s"; a.apply(ch, e) }
	ev(backend.Event{T: backend.EvTurn, State: backend.TurnRunning})
	ev(backend.Event{T: backend.EvMsg, ID: "u-1", Role: backend.RoleUser, Text: "hello"})
	ev(backend.Event{T: backend.EvDelta, ID: "a-1", Text: "Hi"})
	ev(backend.Event{T: backend.EvDelta, ID: "a-1", Text: " there"})
	if len(ch.items) != 2 || ch.items[1].Text != "Hi there" || ch.items[1].Role != backend.RoleAssistant || ch.streamID != "a-1" {
		t.Fatalf("after deltas: %d items, %+v, stream %q", len(ch.items), ch.items[len(ch.items)-1].Event, ch.streamID)
	}
	ev(backend.Event{T: backend.EvMsg, ID: "a-1", Role: backend.RoleAssistant, Text: "Hi there!"})
	ev(backend.Event{T: backend.EvTool, ID: "t-1", Name: "bash", Summary: "ls"})
	ch.byID["t-1"].toolOpen = true
	ev(backend.Event{T: backend.EvTool, ID: "t-1", Name: "bash", Summary: "ls", Out: "a.txt"})
	ev(backend.Event{T: "hologram", ID: "x"})
	ev(backend.Event{T: backend.EvTurn, State: backend.TurnIdle})
	if len(ch.items) != 3 {
		t.Fatalf("items = %d, want 3", len(ch.items))
	}
	if ch.items[1].Text != "Hi there!" {
		t.Fatalf("final msg did not replace the streamed text: %q", ch.items[1].Text)
	}
	if tl := ch.byID["t-1"]; tl.Out != "a.txt" || !tl.toolOpen {
		t.Fatalf("tool update = %+v open=%v", tl.Event, tl.toolOpen)
	}
	if ch.streamID != "" {
		t.Fatalf("streamID %q after idle", ch.streamID)
	}
}

// loginHarness is a login screen over a bridge that takes only good.
type loginHarness struct {
	*Login
	t    *testing.T
	tt   *ui.Tester
	q    chan func()
	got  []string
	done int
}

func newLoginHarness(t *testing.T, good string, w, h int) *loginHarness {
	x := &loginHarness{t: t, q: make(chan func(), 16)}
	x.Login = NewLogin(func(_ context.Context, code string) error {
		x.got = append(x.got, code)
		if code != good {
			return backend.ErrBadCode
		}
		return nil
	}, func(fn func()) { x.q <- fn }, func() { x.done++ })
	x.tt = ui.NewTester(x.View, w, h)
	x.tt.Frame()
	x.tt.Frame()
	return x
}

func (x *loginHarness) drain() {
	x.t.Helper()
	for x.Busy() {
		select {
		case fn := <-x.q:
			fn()
		case <-time.After(5 * time.Second):
			x.t.Fatal("login did not finish")
		}
	}
	x.tt.Frame()
}

func (x *loginHarness) focus() {
	r := x.Field()
	x.tt.ClickAt(r.X+r.W/2, r.Y+r.H/2)
	x.tt.Frame()
}

func TestLoginScreen(t *testing.T) {
	x := newLoginHarness(t, "a3f9c1", 390, 844)
	submit := func() {
		t.Helper()
		if err := x.tt.Click("Log in"); err != nil {
			t.Fatal(err)
		}
		x.drain()
	}
	for _, bad := range []string{"", "a3f9c", "a3f9c12", "a3f9cg", "a3-f9c1"} {
		x.SetCode(bad)
		submit()
		if x.Err() == "" || len(x.got) != 0 {
			t.Fatalf("%q: err %q, submitted %v; want a hint and no request", bad, x.Err(), x.got)
		}
	}
	hint := func() bool {
		for _, s := range x.tt.Texts() {
			if strings.Contains(s, "Make a new code") {
				return true
			}
		}
		return false
	}
	for i := 1; i <= refusedHint; i++ {
		x.SetCode("000000")
		submit()
		if x.done != 0 || !contains(x.tt.Texts(), backend.ErrBadCode.Error()) {
			t.Fatalf("refused code: done %d, texts %q", x.done, x.tt.Texts())
		}
		if hint() != (i == refusedHint) {
			t.Fatalf("new code hint after %d refusals: %v", i, hint())
		}
	}
	for i, good := range []string{"a3f9c1", " A3F 9C1 ", "a3f-9c1"} {
		x.SetCode(good)
		submit()
		if x.done != i+1 || x.Err() != "" || x.got[len(x.got)-1] != "a3f9c1" {
			t.Fatalf("%q: done %d err %q got %v", good, x.done, x.Err(), x.got)
		}
	}
}

// Typed or pasted into the field, Enter submits; at 320 px it all fits.
func TestLoginTypePasteNarrow(t *testing.T) {
	x := newLoginHarness(t, "a3f9c1", 320, 568)
	x.focus()
	x.tt.Type("A3f 9c1")
	x.tt.Key(0, ui.KeyEnter)
	x.drain()
	if x.done != 1 {
		t.Fatalf("typed + Enter: done %d err %q got %v", x.done, x.Err(), x.got)
	}
	x.focus()
	x.tt.SetClipboard("a3f 9c1\n")
	x.tt.Command("paste")
	x.tt.Frame()
	x.tt.Key(0, ui.KeyEnter)
	x.drain()
	if x.done != 2 {
		t.Fatalf("pasted + Enter: done %d err %q got %v", x.done, x.Err(), x.got)
	}
	for range refusedHint { // every line of the screen shown
		x.SetCode("000000")
		x.Submit()
		x.drain()
	}
	for _, s := range x.tt.Texts() {
		if r, ok := x.tt.Find(s); ok && (r.X < 0 || r.X+r.W > 320 || r.Y < 0 || r.Y+r.H > 568) {
			t.Errorf("%q at %v is off a 320x568 screen", s, r)
		}
	}
	if r := x.Field(); r.X < 16 || r.X+r.W > 304 || r.W < 200 || r.H < 32 {
		t.Errorf("code field at %v", r)
	}
}

func contains(xs []string, s string) bool {
	for _, x := range xs {
		if x == s {
			return true
		}
	}
	return false
}
