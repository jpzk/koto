package shell

import (
	"testing"

	"koto/clients/mygo/backend"
)

// main leads, and on the phone the peers nest under it, as in koto-tui,
// whatever order the bridge lists the groups in.
func TestTreeMainIsRoot(t *testing.T) {
	for _, mobile := range []bool{false, true} {
		h := newHarness(t, 0)
		if mobile {
			h.tt.SetSize(390, 844)
			h.app.Back()
		}
		h.app.setGroups([]backend.Group{
			{Name: "home", Running: true, Sessions: []backend.Session{{Name: "default"}}},
			{Name: "main", Running: true, Sessions: []backend.Session{{Name: "default"}}},
		})
		h.tt.Frame()
		if h.app.groups[0].g.Name != "main" {
			t.Fatalf("mobile=%v: first group %q, want main", mobile, h.app.groups[0].g.Name)
		}
		m, ok1 := h.tt.Find("main/default") // the row's second line
		p, ok2 := h.tt.Find("home/default")
		if !ok1 || !ok2 {
			t.Fatalf("mobile=%v: rows missing; texts %q", mobile, h.tt.Texts())
		}
		// A default session without messages goes by its group, so the
		// groups' default rows never look alike.
		if got := h.app.sessionTitle(Ref{"home", "default"}); got != "home" {
			t.Errorf("mobile=%v: title of home/default %q, want home", mobile, got)
		}
		if !(m.Y < p.Y) {
			t.Errorf("mobile=%v: main at y=%v not above home at y=%v", mobile, m.Y, p.Y)
		}
		if mobile {
			var mainD, homeD int = -1, -1
			root, peers := h.app.treeRoot()
			if root != nil && root.g.Name == "main" {
				mainD = 0
			}
			for _, g := range peers {
				if g.g.Name == "home" {
					homeD = 1
				}
			}
			if mainD != 0 || homeD != 1 {
				t.Errorf("mobile tree: main depth %d, home depth %d; want 0 and 1", mainD, homeD)
			}
		}
	}
}
