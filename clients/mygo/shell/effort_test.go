package shell

import (
	"strings"
	"testing"

	"koto/clients/mygo/backend"
)

func TestModelEffort(t *testing.T) {
	for _, c := range []struct {
		g    *backend.Group
		want string
	}{
		{nil, ""},
		{&backend.Group{Model: "claude-opus-5", Effort: "high"}, "claude-opus-5 · high"},
		{&backend.Group{Model: "claude-opus-5"}, "claude-opus-5"}, // no effort: model only, no default
		{&backend.Group{}, ""},
	} {
		if got := ModelEffort(c.g); got != c.want {
			t.Errorf("ModelEffort(%+v) = %q, want %q", c.g, got, c.want)
		}
	}
}

// The session rows show the group's model and effort, desktop and phone:
// TestModelEffort has the group without an effort.
func TestRowsShowModelEffort(t *testing.T) {
	h := newHarness(t, 0)
	check := func(where string, want ...string) {
		t.Helper()
		for _, s := range want {
			if !h.tt.HasText(s) {
				t.Errorf("%s: no row text %q; texts %q", where, s, h.tt.Texts())
			}
		}
		for _, s := range h.tt.Texts() {
			if strings.HasSuffix(s, "claude-opus-5 · ") || s == " · high" {
				t.Errorf("%s: broken model/effort text %q", where, s)
			}
		}
	}
	high, medium := "default · claude-opus-5 · high", "claude-opus-5 · medium"
	check("desktop", high, medium)
	h.phone()
	for group, want := range map[string]string{"main": high, "researcher": medium} { // one group at a time
		h.app.showGroup(group)
		h.tt.Frame()
		h.tt.Frame()
		check("phone, "+group, want)
	}
}
