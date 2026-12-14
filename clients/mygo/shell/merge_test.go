package shell

import (
	"context"
	"errors"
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

func TestLoginScreen(t *testing.T) {
	q := make(chan func(), 16)
	done := 0
	var got []string
	l := NewLogin(func(_ context.Context, code string) error {
		got = append(got, code)
		if code != "ABCD-1234" {
			return errors.New("code rejected")
		}
		return nil
	}, func(fn func()) { q <- fn }, func() { done++ })
	tt := ui.NewTester(l.View, 390, 844)
	drain := func() {
		for l.Busy() {
			select {
			case fn := <-q:
				fn()
			case <-time.After(5 * time.Second):
				t.Fatal("login did not finish")
			}
		}
		tt.Frame()
	}
	tt.Frame()
	if err := tt.Click("Log in"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if l.Err() == "" || len(got) != 0 {
		t.Fatalf("empty code: err %q, submitted %v", l.Err(), got)
	}
	l.code = "nope"
	l.Submit()
	drain()
	if l.Err() != "code rejected" || done != 0 {
		t.Fatalf("bad code: err %q done %d", l.Err(), done)
	}
	if !contains(tt.Texts(), "code rejected") {
		t.Fatalf("error not shown: %q", tt.Texts())
	}
	l.code = " ABCD-1234 "
	if err := tt.Click("Log in"); err != nil {
		t.Fatal(err)
	}
	drain()
	if done != 1 || l.Err() != "" || got[len(got)-1] != "ABCD-1234" {
		t.Fatalf("good code: done %d err %q got %v", done, l.Err(), got)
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
