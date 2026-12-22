package main

import (
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"
)

// chatAskReq is an ask from a plain (non-goal) chat session: the default
// session of alpha.
func chatAskReq(id string, ts float64, opts ...string) Event {
	return Event{Event: "approval_request", Group: "alpha", Session: "", ID: id,
		Name: "ask", Kind: "ask", Text: "deploy to staging or production?", Options: opts, Ts: ts}
}

// A non-goal ask opens the inline card on its session but never locks the
// prompt: esc puts it aside, the prompt keeps the keyboard (typing works),
// the card does not pop up again, and alt+a still answers it.
func TestChatAskDoesNotLockPrompt(t *testing.T) {
	adv := fakeApprovalClock(t)
	sent := recordApprovals(t)
	m := treeModel(t, map[string]GroupInfo{"alpha": {Running: true}}, "alpha", "", "")
	sm, _ := m.Update(tea.WindowSizeMsg{Width: 40, Height: 30})
	m = sm.(Model)
	m.exitTree()
	m = apFeed(t, m, chatAskReq("q1", 1000, "staging", "production"))
	if !m.approvalCard.open || !m.approvalCard.inline {
		t.Fatalf("chat ask: inline card not open: %+v", m.approvalCard)
	}
	if v := ansi.Strip(m.View()); !strings.Contains(v, "deploy to staging") {
		t.Fatalf("card lacks the question:\n%s", v)
	}
	if m.approvalInputLocked() {
		t.Fatal("an ask must not lock the prompt")
	}
	adv(time.Second)
	m, _ = dpress(t, m, keyEsc)
	if m.approvalCard.open || m.focus != focusInput {
		t.Fatalf("esc: card=%+v focus=%v, want closed card and the prompt focused", m.approvalCard, m.focus)
	}
	m = apType(t, m, "hi")
	if got := m.input.Value(); got != "hi" {
		t.Fatalf("prompt draft %q, want hi (prompt must take keys)", got)
	}
	m = apFeed(t, m, Event{Event: "notify", Group: "alpha", Text: "unrelated"})
	if m.approvalCard.open {
		t.Fatal("put-aside ask popped up again")
	}
	if n := m.pendingTotal(); n != 1 {
		t.Fatalf("inbox %d, want the ask still pending", n)
	}
	m, _ = dpress(t, m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'a'}, Alt: true})
	if !m.approvalCard.open {
		t.Fatal("alt+a did not reopen the put-aside ask")
	}
	m, _ = dpress(t, m, keyDownA)
	m, _ = dpress(t, m, keyEnter)
	if len(*sent) != 1 || !(*sent)[0].allow || (*sent)[0].msg != "staging" || (*sent)[0].a.session != "" {
		t.Fatalf("sent %+v, want allow staging for the default session", *sent)
	}
	m = apFeed(t, m, Event{Event: "approval_resolved", Group: "alpha", ID: "q1", Msg: "allowed", Name: "tui"})
	if len(m.approvalDeferred) != 0 || m.pendingTotal() != 0 {
		t.Fatalf("resolved ask left state: deferred=%v pending=%d", m.approvalDeferred, m.pendingTotal())
	}
}
