package shell

import (
	"image/png"
	"os"
	"path/filepath"
	"testing"

	"github.com/egoist/mygo/ui"
)

// TestPinShots draws the pins and the phone's group menu over mock data to
// $KOTO_SHOTS/298 and /303, for eyes. Skipped without KOTO_SHOTS.
func TestPinShots(t *testing.T) {
	dir := os.Getenv("KOTO_SHOTS")
	if dir == "" {
		t.Skip("KOTO_SHOTS not set")
	}
	h := layoutHarness(t, 1280, 800)
	size := func(w, hh int) {
		h.tt = ui.NewTester(h.app.View, w, hh)
		h.tt.SetScale(2)
		h.tt.SetDark(true)
	}
	save := func(name string) {
		t.Helper()
		h.measure()
		p := filepath.Join(dir, name+".png")
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		f, err := os.Create(p)
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		if err := png.Encode(f, h.tt.Image()); err != nil {
			t.Fatal(err)
		}
	}
	papers := Ref{"researcher", "papers"}
	size(1280, 800)
	save("298/desktop-1-without-pins")
	h.app.Select(papers)
	h.measure()
	h.click("Session menu")
	save("298/desktop-2-menu")
	h.app.sessMenu = false
	h.pin(papers, false, true)
	h.pin(Ref{"infrastructure-nightly-sweeps", "disk"}, false, true)
	h.pin(Ref{"main", "triage"}, false, true)
	save("298/desktop-3-pinned")

	size(390, 780)
	save("298/phone-1-pinned")
	h.app.OpenChat()
	h.app.OpenSheet()
	h.measure()
	h.tt.Wheel(160, 400, 0, 4000)
	save("298/phone-2-sheet")
	h.app.mobileChat, h.app.mSheet = false, false
	h.measure()
	h.app.openPinLine("s/researcher/sol-mev")
	save("298/phone-3-hold")
	h.app.openPinLine("s/researcher/sol-mev")

	save("303/phone-1-group")
	h.tapMark("m/group")
	save("303/phone-2-menu")
	h.tapMark("more/codex")
	save("303/phone-3-pin")
	h.pin(Ref{Group: "builder"}, true, true)
	h.pin(Ref{Group: "codex"}, true, true)
	save("303/phone-4-menu-pinned")
	h.tapMark("menu/builder")
	save("303/phone-5-stopped")
	h.app.mSearch, h.app.search = true, "sweep"
	save("303/phone-6-search")
	h.app.mSearch, h.app.search = false, ""
	h.app.showGroup("infrastructure-nightly-sweeps")
	size(320, 568)
	save("303/phone-7-small")
	h.tapMark("m/group")
	save("303/phone-8-small-menu")
}
