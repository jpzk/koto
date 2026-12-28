package shell

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"koto/clients/mygo/backend"
	"koto/clients/mygo/backend/mock"
)

// harness runs the shell over the mock with a tester. post queues work for
// the "UI thread"; the test drains the queue, so every state change is
// applied on the test goroutine, as mygo.Window.Update does in the app.
type harness struct {
	t   *testing.T
	q   chan func()
	app *App
	tt  *ui.Tester
}

func newHarness(t *testing.T, delay time.Duration) *harness {
	t.Helper()
	return newHarnessWith(t, mock.Options{Delay: delay})
}

// newHarnessWith is newHarness with mock options (Files); Now is fixed.
func newHarnessWith(t *testing.T, opt mock.Options) *harness {
	t.Helper()
	h := &harness{t: t, q: make(chan func(), 4096)}
	opt.Now = func() time.Time { return time.Date(2026, 12, 14, 20, 0, 0, 0, time.UTC) }
	be := mock.New(opt)
	h.app = New(be, func(fn func()) { h.q <- fn })
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	h.tt = ui.NewTester(h.app.View, 1100, 720)
	h.app.Start(ctx)
	h.drainUntil("tree loaded and first session replayed", func() bool {
		ch := h.app.current()
		return h.app.loaded && ch != nil && ch.hasUse && ch.turn != ""
	})
	return h
}

// drainUntil applies queued UI work, a frame after each, until cond holds.
func (h *harness) drainUntil(what string, cond func() bool) {
	h.t.Helper()
	deadline := time.After(5 * time.Second)
	for !cond() {
		select {
		case fn := <-h.q:
			fn()
			h.tt.Frame()
		case <-deadline:
			h.t.Fatalf("timed out waiting for %s; texts %q", what, h.tt.Texts())
		}
	}
	h.tt.Frame()
}

func (h *harness) click(s string) {
	h.t.Helper()
	if err := h.tt.Click(s); err != nil {
		h.t.Fatalf("click %q: %v; texts %q", s, err, h.tt.Texts())
	}
}

func (h *harness) want(s string) {
	h.t.Helper()
	if !h.tt.HasText(s) {
		h.t.Errorf("missing %q; texts %q", s, h.tt.Texts())
	}
}

func (h *harness) wantNot(s string) {
	h.t.Helper()
	if h.tt.HasText(s) {
		h.t.Errorf("unexpected %q; texts %q", s, h.tt.Texts())
	}
}

// selectSession clicks a session and waits for its replay.
func (h *harness) selectSession(label string, ref Ref) *chat {
	h.t.Helper()
	h.click(label)
	h.drainUntil(ref.String()+" replayed", func() bool {
		ch := h.app.chats[ref]
		return h.app.selected == ref && ch != nil && ch.hasUse && ch.turn != ""
	})
	return h.app.chats[ref]
}

func TestTreeRender(t *testing.T) {
	h := newHarness(t, 0)
	// A card per session, its title its latest prompt.
	for _, s := range []string{
		"main/default · claude-opus-5 · high", "main · claude-opus-5 · high", "researcher · claude-opus-5 · medium", "builder · claude-opus-5",
		"sup, what is running right now?", "triage [1]",
		"researcher", "builder",
		"mock backend",
	} {
		h.want(s)
	}
	// A session whose goal moves sorts with the working cards, ahead of main.
	texts := strings.Join(h.tt.Texts(), "\n")
	if i, j := strings.Index(texts, "main/default"), strings.Index(texts, "researcher · claude"); i < 0 || j < 0 || j > i {
		t.Errorf("the parent of a running goal does not lead:\n%s", texts)
	}
	// Once the goals settle, main's default session leads its peers.
	h.settleGoals()
	texts = strings.Join(h.tt.Texts(), "\n")
	if i, j := strings.Index(texts, "main/default"), strings.Index(texts, "researcher · claude"); i < 0 || j < 0 || i > j {
		t.Errorf("main does not lead:\n%s", texts)
	}
	// Picking a card selects its session.
	h.selectSession("btc-signal", Ref{"researcher", "btc-signal"})
	h.want("btc-signal")
	h.wantNot("Lineage")
	h.wantNot("Goals & jobs")
}

// The sidebar's search keeps the cards that match.
func TestTreeFoldUnfold(t *testing.T) {
	h := newHarness(t, 0)
	h.want("researcher · claude")
	h.click("Search sessions")
	h.tt.Type("btc")
	h.tt.Frame()
	h.want("researcher · claude")
	h.wantNot("builder · claude")
	h.app.search = ""
	h.tt.Frame()
	h.want("builder · claude")
}

func TestSelectSessionSwitchesChatAndCtx(t *testing.T) {
	h := newHarness(t, 0)
	h.want("Two goals are active")
	h.want("21% context")
	h.wantNot("Early Sharpe")

	h.selectSession("btc-signal", Ref{"researcher", "btc-signal"})
	h.want("researcher/btc-signal")
	h.want("Early Sharpe on the 2024 split")
	h.want("76% context")
	h.wantNot("Two goals are active")
	h.wantNot("21% context")

	// Tool output is collapsed until opened.
	h.want("tool bash: go run ./backtest")
	h.wantNot("loaded 912 days")
	h.click("tool bash: go run ./backtest")
	h.tt.Advance(time.Second)
	h.want("loaded 912 days")

	// Selecting clears the unread count.
	h.selectSession("triage [1]", Ref{"main", "triage"})
	h.want("All 5 modules green")
	h.wantNot("triage [1]")

	// Back to the first session: its chat and context return; the replayed
	// transcript merges by id, nothing is duplicated.
	h.click("default")
	h.tt.Frame()
	h.want("Two goals are active")
	h.want("21% context")
	h.wantNot("Early Sharpe")
}

func TestSendAppendsAndStreamsReply(t *testing.T) {
	h := newHarness(t, 0)
	ref := Ref{"main", "triage"}
	ch := h.selectSession("triage [1]", ref)
	h.want("5% context")
	before := len(ch.items)

	h.click("Message")
	h.tt.Type("ship the wasm build")
	h.tt.Key(0, ui.KeyEnter)
	if h.app.draft != "" {
		t.Errorf("draft not cleared after send: %q", h.app.draft)
	}

	h.drainUntil("user echo", func() bool { return len(ch.items) > before })
	if m := ch.items[before]; m.Role != backend.RoleUser || m.Text != "ship the wasm build" {
		t.Fatalf("appended %+v, want the user message", m.Event)
	}
	h.want("ship the wasm build")

	// Mid-stream: the reply shows partially, with the cursor, and the
	// status line says the turn runs.
	h.drainUntil("partial reply", func() bool {
		return len(ch.items) > before+1 && strings.Contains(ch.items[before+1].Text, "Checking")
	})
	reply := ch.items[before+1]
	if reply.Role != backend.RoleAssistant || ch.streamID != reply.ID {
		t.Fatalf("reply %+v (streamID %q), want the streaming assistant message", reply.Event, ch.streamID)
	}
	full := strings.Join(mock.ReplyChunks("ship the wasm build"), "")
	if reply.Text == full {
		t.Fatalf("reply complete before streaming was observed")
	}
	h.want(reply.Text + Cursor)
	h.want("Stop") // the live line
	h.want("Steer")
	h.wantNot("wasm build.")

	// Done: full text, no cursor, tool call collapsed, usage bumped.
	h.drainUntil("turn idle", func() bool { return ch.turn == backend.TurnIdle })
	h.want(full)
	h.wantNot(Cursor)
	h.wantNot("Stop")
	h.want("tool bash: count open ledger items")
	h.wantNot("jq '.items")
	h.want("6% context")
	if in := kTokens(ch.usage.TokensIn); in != "11.1k" {
		t.Errorf("tokens in %s after the turn, want 11.1k", in)
	}
}

func TestInterruptStopsTurn(t *testing.T) {
	// Held: only the interrupt can end the turn.
	h := newHarnessWith(t, mock.Options{Hold: make(chan struct{})})
	ch := h.app.current()
	before := len(ch.items)
	h.click("Message")
	h.tt.Type("long task")
	h.click("Send")
	h.drainUntil("streaming", func() bool {
		return len(ch.items) > before+1 && ch.items[before+1].Text != ""
	})
	h.want("Interrupt")
	h.click("Interrupt")
	h.drainUntil("turn idle", func() bool { return ch.turn == backend.TurnIdle })
	h.want("interrupted")
	h.wantNot("wasm build.")
	h.wantNot("Interrupt")
}

func TestCtxChip(t *testing.T) {
	for _, c := range []struct {
		u    backend.Event
		want string
	}{
		{backend.Event{CtxPct: 20.6, TokensIn: 41200, TokensOut: 3100}, "ctx 21% | in 41.2k out 3.1k"},
		{backend.Event{TokensIn: 999}, "ctx 0% | in 999 out 0"},
		{backend.Event{CtxPct: 100, TokensIn: 1000000, TokensOut: 2000}, "ctx 100% | in 1000k out 2k"},
	} {
		if got := CtxChip(c.u); got != c.want {
			t.Errorf("CtxChip(%+v) = %q, want %q", c.u, got, c.want)
		}
	}
}

// wantNoLabel fails if an element shows exactly s (HasText matches substrings,
// which the chat's prose can contain).
func (h *harness) wantNoLabel(s string) {
	h.t.Helper()
	if _, ok := h.tt.Find(s); ok {
		h.t.Errorf("unexpected element %q; texts %q", s, h.tt.Texts())
	}
}
