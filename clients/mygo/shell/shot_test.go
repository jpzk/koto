package shell

import (
	"image/png"
	"os"
	"path/filepath"
	"testing"
)

// TestShots renders the layouts headless to PNGs in $KOTO_SHOTS, for eyes:
// desktop with the mock's first session, with the terminal open, and the
// phone. Skipped without KOTO_SHOTS.
func TestShots(t *testing.T) {
	dir := os.Getenv("KOTO_SHOTS")
	if dir == "" {
		t.Skip("KOTO_SHOTS not set")
	}
	h := newHarness(t, 0)
	save := func(name string) {
		t.Helper()
		h.tt.Frame()
		f, err := os.Create(filepath.Join(dir, name+".png"))
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		if err := png.Encode(f, h.tt.Image()); err != nil {
			t.Fatal(err)
		}
	}
	h.tt.SetSize(1280, 800)
	h.tt.Frame()
	save("desk")
	for _, s := range []string{"Message", "Ask anything", "Send", "claude-opus-5"} {
		r, ok := h.tt.Find(s)
		t.Logf("%s: %v %v", s, r, ok)
	}
	h.app.ToggleShell()
	h.tt.Frame()
	h.drainUntil("shell", func() bool { return h.app.TermStatus() == "" })
	save("desk-term")
	h.app.ToggleShell()
	h.tt.SetSize(390, 844)
	h.tt.Frame()
	save("phone-tree")
	h.app.OpenChat()
	h.tt.Frame()
	save("phone-chat")
}
