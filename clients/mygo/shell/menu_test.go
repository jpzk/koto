package shell

import "testing"

// The status line menu holds "Log out"; it is hidden until a logout hook
// is installed, opens on "Menu" and runs the hook once.
func TestStatusMenuLogout(t *testing.T) {
	h := newHarness(t, 0)
	h.wantNoLabel("Menu")
	calls := 0
	h.app.SetLogout(func() { calls++ })
	h.tt.Frame()
	h.wantNoLabel("Log out")
	h.click("Menu")
	h.tt.Frame()
	if !h.app.MenuOpen() {
		t.Fatal("menu did not open")
	}
	h.click("Log out")
	h.tt.Frame()
	if calls != 1 {
		t.Fatalf("logout hook ran %d times, want 1", calls)
	}
	if h.app.MenuOpen() {
		t.Fatal("menu still open after Log out")
	}
	h.wantNoLabel("Log out")
}
