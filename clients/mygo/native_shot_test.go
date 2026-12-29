//go:build !js

package main

import (
	"image/png"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// TestNativeShots renders the native app over the test's koto-web to PNGs in
// $KOTO_SHOTS, for eyes. Skipped without KOTO_SHOTS.
func TestNativeShots(t *testing.T) {
	dir := os.Getenv("KOTO_SHOTS")
	if dir == "" {
		t.Skip("KOTO_SHOTS not set")
	}
	web := &kotoWeb{t: t, addr: "127.0.0.1:8444", sessions: filepath.Join(t.TempDir(), "sessions")}
	web.start("good")
	save := func(x *page, name string, w, h int) {
		t.Helper()
		x.tt.SetSize(w, h)
		x.tt.Frame()
		f, err := os.Create(filepath.Join(dir, name+".png"))
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		if err := png.Encode(f, x.tt.Image()); err != nil {
			t.Fatal(err)
		}
	}
	x := openApp(t, &brokenStore{})
	x.login()
	save(x, "after-phone-no-store", 390, 844)
	store := &cell{}
	x = openApp(t, store)
	x.login()
	save(x, "after-phone-first-start", 390, 844)
	save(x, "after-desktop-first-start", 1100, 720)
	x.tt.SetSize(390, 844)
	x.enter(web.origin()+"/#pair="+web.code, "")
	x.connected()
	x.tt.SetSize(1100, 720)
	x.until("the chat", 5*time.Second, func() bool { return x.shows("Both checks passed.") })
	save(x, "after-desktop-connected", 1100, 720)
	x.quit()
	web.stop()
	x = openApp(t, store)
	x.until("the retrying screen", 5*time.Second, func() bool { return x.shows(retrying) })
	save(x, "after-phone-server-away", 390, 844)
}
