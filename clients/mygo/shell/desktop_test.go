package shell

import (
	"testing"

	"github.com/egoist/mygo/ui"

	"koto/clients/mygo/backend"
)

// Shift+Enter breaks the line; Enter sends the whole multi-line draft.
func TestComposerShiftEnterNewline(t *testing.T) {
	h := newHarness(t, 0)
	ch := h.app.current()
	before := len(ch.items)
	h.click("Message")
	h.tt.Type("line one")
	h.tt.Key(ui.Shift, ui.KeyEnter)
	h.tt.Type("line two")
	h.tt.Frame()
	if h.app.draft != "line one\nline two" {
		t.Fatalf("draft %q, want two lines", h.app.draft)
	}
	if len(ch.items) != before {
		t.Fatalf("Shift+Enter sent the draft")
	}
	h.tt.Key(0, ui.KeyEnter)
	h.tt.Frame()
	if h.app.draft != "" {
		t.Errorf("draft not cleared: %q", h.app.draft)
	}
	h.drainUntil("user echo", func() bool { return len(ch.items) > before })
	if got := ch.items[before]; got.Role != backend.RoleUser || got.Text != "line one\nline two" {
		t.Errorf("sent %+v", got.Event)
	}
	// Enter on a blank draft sends nothing.
	h.drainUntil("turn idle", func() bool { return ch.turn == backend.TurnIdle })
	n := len(ch.items)
	h.click("Message")
	h.tt.Type("   ")
	h.tt.Key(0, ui.KeyEnter)
	h.tt.Frame()
	if len(ch.items) != n || h.app.draft != "   " {
		t.Errorf("blank draft sent")
	}
}

// ctrl+o walks the sessions in tree order and wraps.
func TestCtrlONextSession(t *testing.T) {
	h := newHarness(t, 0)
	all := h.app.Sessions()
	if len(all) < 2 {
		t.Fatalf("mock has %d sessions", len(all))
	}
	if h.app.selected != all[0] {
		t.Fatalf("selected %v, want %v", h.app.selected, all[0])
	}
	for i := 1; i <= len(all); i++ {
		h.tt.Key(ui.Ctrl, ui.KeyO)
		h.tt.Frame()
		want := all[i%len(all)]
		if h.app.selected != want {
			t.Fatalf("after %d ctrl+o: selected %v, want %v", i, h.app.selected, want)
		}
	}
	// It works with the focus in the composer too.
	h.click("Message")
	h.tt.Key(ui.Ctrl, ui.KeyO)
	h.tt.Frame()
	if h.app.selected != all[1] {
		t.Errorf("ctrl+o in composer: selected %v, want %v", h.app.selected, all[1])
	}
}

// Assistant text renders markdown-lite: code blocks and inline code show
// without their backticks, bold without its stars.
func TestMarkdownInChat(t *testing.T) {
	h := newHarness(t, 0)
	ch := h.app.current()
	h.app.apply(ch, backend.Event{T: backend.EvMsg, ID: "md1", Role: backend.RoleAssistant,
		Text: "Run **this** with `go test`:\n```sh\ngo test ./...\n```"})
	h.tt.Frame()
	h.want("Run this with go test:")
	h.want("go test ./...")
	h.wantNot("```")
	h.wantNot("**this**")
	// User text stays literal.
	h.app.apply(ch, backend.Event{T: backend.EvMsg, ID: "md2", Role: backend.RoleUser, Text: "keep **stars**"})
	h.tt.Frame()
	h.want("keep **stars**")
}

// A tool call shows collapsed; a click expands its output.
func TestToolExpand(t *testing.T) {
	h := newHarness(t, 0)
	ch := h.app.current()
	h.app.apply(ch, backend.Event{T: backend.EvTool, ID: "tl1", Name: "bash", Summary: "list files", Out: "a.go\nb.go"})
	h.tt.Frame()
	h.want("tool bash: list files")
	h.wantNot("a.go\nb.go")
	h.click("tool bash: list files")
	h.tt.Frame()
	h.want("a.go\nb.go")
}
