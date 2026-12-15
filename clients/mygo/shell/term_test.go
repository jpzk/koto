package shell

import (
	"strings"
	"testing"

	"github.com/egoist/mygo/ui"
)

// The Terminal toggle opens the session's terminal below the chat; it
// attaches to its tmux session, takes typing (echoed by the mock pty),
// and the toggle detaches it again.
func TestShellToggleAttachType(t *testing.T) {
	h := newHarness(t, 0)
	ref := h.app.selected
	h.click("Terminal")
	h.tt.Frame()
	h.drainUntil("shell greeting", func() bool { return strings.Contains(h.app.TermText(), "mock shell") })
	if !strings.Contains(h.app.TermText(), "mock shell") {
		t.Fatalf("no greeting: %q", h.app.TermText())
	}
	if h.app.term.tmux != "koto-shell" || h.app.term.ref != ref {
		t.Fatalf("attached %v %q", h.app.term.ref, h.app.term.tmux)
	}
	h.want("Message") // the chat stays beside the terminal

	h.app.termFocus = true
	h.tt.Frame()
	h.tt.Type("ls")
	h.tt.Key(0, ui.KeyEnter)
	h.drainUntil("echo", func() bool { return strings.Contains(h.app.TermText(), "$ ls") })

	h.click("Terminal")
	h.tt.Frame()
	if h.app.term != nil || h.app.ShellOpen() {
		t.Fatal("the toggle did not detach the terminal")
	}
	h.want("Message")
}

func TestTermKeys(t *testing.T) {
	for _, tc := range []struct {
		mods ui.Modifiers
		key  ui.Key
		seq  string
		code rune
		took bool
	}{
		{ui.Ctrl, ui.KeyC, "\x03", 0, true},
		{ui.Alt, ui.KeyB, "\x1bb", 0, true},
		{ui.Ctrl, ui.KeyLeft, "\x1b[1;5D", 0, true},
		{ui.Shift, ui.KeyTab, "\x1b[Z", 0, true},
		{0, ui.KeyEnter, "\r", 0, true},
		{0, ui.KeyA, "", 0, true},            // its text comes next
		{ui.Ctrl, ui.KeyEqual, "", 0, false}, // zoom
		{ui.Super, ui.KeyC, "", 0, false},    // the app's copy
		{ui.Ctrl, ui.KeyF5, "\x1b[15;5~", 0, true},
	} {
		seq, code, took := termKey(ui.InputEvent{Kind: ui.InputKeyDown, Key: tc.key, Mods: tc.mods})
		if seq != tc.seq || code != tc.code || took != tc.took {
			t.Errorf("mods %v key %v: got %q %d %v, want %q %d %v", tc.mods, tc.key, seq, code, took, tc.seq, tc.code, tc.took)
		}
	}
	if _, code, _ := termKey(ui.InputEvent{Kind: ui.InputKeyDown, Key: ui.KeyUp}); code == 0 {
		t.Error("plain Up should go through the emulator (cursor key mode)")
	}
}
