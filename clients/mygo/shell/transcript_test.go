package shell

import (
	"context"
	"strings"
	"testing"
	"time"

	"koto/clients/mygo/backend"
)

// heldBackend gives each subscription's events when the test does.
type heldBackend struct {
	backend.Backend
	ch    chan backend.Event
	older chan float64
}

func (b *heldBackend) History(_ context.Context, _, _ string, before float64) ([]backend.Msg, error) {
	b.older <- before
	return nil, nil
}

func (b *heldBackend) Subscribe(context.Context, string, string) (<-chan backend.Event, error) {
	return b.ch, nil
}

func hist(evs ...backend.Event) backend.Event {
	return backend.Event{T: backend.EvHistory, Events: evs}
}

func said(id, role, text string, ts float64) backend.Event {
	return backend.Event{T: backend.EvMsg, ID: id, Role: role, Text: text, TS: ts}
}

// TestFirstOpen: a session that opens for the first time shows nothing, then
// that it loads, then all of its transcript in one frame, at its end.
func TestFirstOpen(t *testing.T) {
	h := newHarness(t, 0)
	hb := &heldBackend{Backend: h.app.be, ch: make(chan backend.Event)}
	h.app.be = hb
	h.app.Select(Ref{"researcher", "btc-signal"})
	h.tt.Frame()
	h.wantNot("Loading messages")
	ch := h.app.current()
	h.drainUntil("loading", func() bool { return ch.slow })
	h.tt.Frame()
	h.want("Loading messages")
	var evs []backend.Event
	for i := range 60 {
		evs = append(evs, said("u"+string(rune('A'+i)), backend.RoleUser, "question", float64(i+1)))
	}
	evs = append(evs, said("last", backend.RoleAssistant, "the very last answer", 99))
	hb.ch <- hist(evs...)
	h.drainUntil("a step that brings messages", func() bool { return len(ch.items) > 0 })
	h.tt.Frame()
	h.tt.Frame()
	if len(ch.items) != 61 {
		t.Fatalf("%d entries after one step", len(ch.items))
	}
	h.wantNot("Loading messages")
	h.want("the very last answer")
}

// TestHistoryIsTheState: what the transcript has replaces what was there, older
// entries stay, and what did not change is not touched.
func TestHistoryIsTheState(t *testing.T) {
	a := New(nil, func(fn func()) { fn() })
	ch := &chat{byID: map[string]*item{}}
	ids := func() string {
		var s []string
		for _, it := range ch.items {
			s = append(s, it.ID+"="+it.Text)
			if ch.byID[it.ID] != it {
				t.Fatalf("%s is not in the index", it.ID)
			}
		}
		if len(ch.byID) != len(ch.items) {
			t.Fatalf("index %d, entries %d", len(ch.byID), len(ch.items))
		}
		return strings.Join(s, " ")
	}
	want := func(s string) {
		t.Helper()
		if got := ids(); got != s {
			t.Fatalf("entries %q, want %q", got, s)
		}
	}
	u, as := backend.RoleUser, backend.RoleAssistant
	a.apply(ch, hist(said("1", u, "a", 1), said("2", as, "b", 2), said("3", u, "c", 3)))
	a.apply(ch, backend.Event{T: backend.EvDelta, ID: "half", Text: "d"})
	want("1=a 2=b 3=c half=d")
	two := ch.byID["2"]
	a.apply(ch, hist(said("2", as, "b", 2), said("3", u, "c", 3), said("4", as, "dd", 4)))
	want("1=a 2=b 3=c 4=dd")
	if ch.byID["2"] != two {
		t.Fatal("an entry that did not change was made again")
	}
	a.apply(ch, hist())
	want("1=a 2=b 3=c 4=dd")
	a.apply(ch, hist(said("9", u, "z", 9)))
	want("1=a 2=b 3=c 4=dd 9=z")

	a.apply(ch, backend.Event{T: backend.EvTool, ID: "t", Name: "bash", Out: "o"})
	a.apply(ch, hist(said("9", u, "z", 9), backend.Event{T: backend.EvTool, ID: "t", Name: "bash2"}))
	if got := ch.byID["t"]; got.Out != "o" || got.Name != "bash2" {
		t.Fatalf("tool %+v", got.Event)
	}
	a.apply(ch, hist(said("9", u, "z", 9)))

	a.apply(ch, backend.Event{T: backend.EvHistory, Msg: "history: no"})
	if a.errText != "history: no" {
		t.Fatalf("error %q", a.errText)
	}
	a.apply(ch, hist(said("9", u, "z", 9)))
	if a.errText != "" {
		t.Fatalf("error %q stays", a.errText)
	}
	want("1=a 2=b 3=c 4=dd 9=z")

	// A gap between what is there and the transcript: only that stays.
	gap := hist(said("50", u, "new", 50))
	gap.Older = 50
	a.apply(ch, gap)
	want("50=new")
}

// TestOlderOnScroll: near the start of the log the messages before it are asked
// for, once, and the row being read stays where it is.
func TestOlderOnScroll(t *testing.T) {
	h := newHarness(t, 0)
	hb := &heldBackend{Backend: h.app.be, ch: make(chan backend.Event), older: make(chan float64, 9)}
	h.app.be = hb
	h.app.Select(Ref{"researcher", "btc-signal"})
	page := func(name string, from float64) (evs []backend.Event) {
		for i := range 60 {
			n := name + string(rune('a'+i/26)) + string(rune('a'+i%26))
			evs = append(evs, said(n, backend.RoleUser, "prompt "+n, from+float64(i)))
		}
		return
	}
	step := func(ev backend.Event) {
		n := len(h.app.current().items)
		hb.ch <- ev
		h.drainUntil("the messages", func() bool { return len(h.app.current().items) > n })
	}
	first := hist(page("new", 1000)...)
	first.Older = 1000
	step(first)
	h.frames(8)
	if len(hb.older) != 0 {
		t.Fatal("asked at the end of the log")
	}
	ch := h.app.current()
	for range 60 {
		if h.notch(false, -400); h.app.deskChat.st.Y < 600 {
			break
		}
	}
	h.frames(5)
	select {
	case b := <-hb.older:
		if b != 1000 {
			t.Fatalf("asked before %v", b)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("not asked")
	}
	h.frames(3)
	name, y := h.mark()
	older := hist(page("old", 500)...)
	older.Before = 1000
	step(older)
	h.frames(6)
	if len(ch.items) != 120 || ch.items[0].ID != "oldaa" || len(hb.older) != 0 {
		t.Fatalf("%d entries, first %s, asked %d more", len(ch.items), ch.items[0].ID, len(hb.older))
	}
	if n2, y2 := h.mark(); n2 != name || y2-y > 1 || y-y2 > 1 {
		t.Fatalf("the view moved: %s at %v, was %s at %v", n2, y2, name, y)
	}
	if _, news := h.app.deskChat.awayFromEnd(ch); news {
		t.Fatal("older messages count as new ones")
	}
}
