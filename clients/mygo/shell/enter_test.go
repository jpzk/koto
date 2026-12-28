package shell

import (
	"strings"
	"sync"
	"testing"

	"github.com/egoist/mygo/ui"

	"koto/clients/mygo/backend"
	"koto/clients/mygo/backend/mock"
)

// enterLayout puts h in the desktop layout, or opens the first session's
// chat in the mobile (touch) layout.
func enterLayout(t *testing.T, h *harness, mobile bool) *chat {
	t.Helper()
	if !mobile {
		if got := h.app.Layout(); got != "desktop" {
			t.Fatalf("layout %q, want desktop", got)
		}
		return h.app.current()
	}
	h.tt.SetSize(390, 844)
	h.tt.Frame()
	if got := h.app.Layout(); got != "mobile-tree" {
		t.Fatalf("390 wide: layout %q", got)
	}
	ref := h.app.Sessions()[0]
	h.click(SessionLabel(h.app.node(ref).s))
	h.tt.Frame()
	if got := h.app.Layout(); got != "mobile-chat" || h.app.selected != ref {
		t.Fatalf("after tap: layout %q selected %v", got, h.app.selected)
	}
	h.drainUntil("turn known", func() bool { ch := h.app.current(); return ch != nil && ch.turn != "" })
	return h.app.current()
}

// Enter sends and Shift+Enter breaks the line in both layouts; Enter on
// a blank draft sends nothing and leaves it as typed.
func TestEnterSendsBothLayouts(t *testing.T) {
	for _, tc := range []struct {
		name   string
		mobile bool
	}{{"desktop", false}, {"mobile", true}} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t, 0)
			ch := enterLayout(t, h, tc.mobile)
			h.drainUntil("turn idle", func() bool { return ch.turn == backend.TurnIdle })
			before := len(ch.items)

			// Blank draft: no-op.
			h.click("Message")
			h.tt.Type("  \t ")
			h.tt.Key(0, ui.KeyEnter)
			h.tt.Frame()
			if len(ch.items) != before || h.app.draft != "  \t " {
				t.Fatalf("blank Enter: %d items (want %d), draft %q", len(ch.items), before, h.app.draft)
			}
			h.app.draft = ""
			h.tt.Frame()

			// Shift+Enter breaks the line and sends nothing.
			h.click("Message")
			h.tt.Type("hello")
			h.tt.Key(ui.Shift, ui.KeyEnter)
			h.tt.Type("world")
			h.tt.Frame()
			if h.app.draft != "hello\nworld" {
				t.Fatalf("draft %q, want two lines", h.app.draft)
			}
			if len(ch.items) != before {
				t.Fatalf("Shift+Enter sent the draft")
			}

			// Enter sends the whole draft and clears it.
			h.tt.Key(0, ui.KeyEnter)
			h.tt.Frame()
			if h.app.draft != "" {
				t.Fatalf("draft not cleared: %q", h.app.draft)
			}
			h.drainUntil("user echo", func() bool { return len(ch.items) > before })
			if got := ch.items[before]; got.Role != backend.RoleUser || got.Text != "hello\nworld" {
				t.Fatalf("sent %+v", got.Event)
			}
			h.want("Send")
		})
	}
}

// Enter while a turn runs steers it, in both layouts.
func TestEnterSteersRunningTurn(t *testing.T) {
	for _, tc := range []struct {
		name   string
		mobile bool
	}{{"desktop", false}, {"mobile", true}} {
		t.Run(tc.name, func(t *testing.T) {
			// The turn runs until release, however slow the host is.
			hold := make(chan struct{})
			release := sync.OnceFunc(func() { close(hold) })
			t.Cleanup(release)
			h := newHarnessWith(t, mock.Options{Hold: hold})
			ch := enterLayout(t, h, tc.mobile)
			h.drainUntil("turn idle", func() bool { return ch.turn == backend.TurnIdle })
			before := len(ch.items)
			h.click("Message")
			h.tt.Type("long task")
			h.tt.Key(0, ui.KeyEnter)
			h.tt.Frame()
			h.drainUntil("running", func() bool { return ch.turn == backend.TurnRunning })
			h.want("Steer")
			h.click("Message")
			h.tt.Type("go left")
			h.tt.Key(0, ui.KeyEnter)
			h.tt.Frame()
			if h.app.draft != "" {
				t.Fatalf("draft not cleared after steer: %q", h.app.draft)
			}
			h.drainUntil("steer echo", func() bool {
				for _, it := range ch.items[before:] {
					if it.Role == backend.RoleSystem && strings.Contains(it.Text, "steer: go left") {
						return true
					}
				}
				return false
			})
			for _, it := range ch.items[before:] {
				if it.Role == backend.RoleUser && it.Text == "go left" {
					t.Fatalf("Enter while running sent a new message instead of steering")
				}
			}
			release()
			h.drainUntil("turn done", func() bool { return ch.turn == backend.TurnIdle })
		})
	}
}
