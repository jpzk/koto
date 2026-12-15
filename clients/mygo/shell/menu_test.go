package shell

import "testing"

// "Log out" sits in the footer only once a logout hook is installed, and
// runs the hook once.
func TestStatusMenuLogout(t *testing.T) {
	h := newHarness(t, 0)
	h.wantNoLabel("Log out")
	calls := 0
	h.app.SetLogout(func() { calls++ })
	h.tt.Frame()
	h.click("Log out")
	h.tt.Frame()
	if calls != 1 {
		t.Fatalf("logout hook ran %d times, want 1", calls)
	}
}
