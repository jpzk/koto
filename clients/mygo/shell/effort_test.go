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

// The session rows show the group's model and effort, desktop and phone;
// a group with no effort shows its model alone.
func TestRowsShowModelEffort(t *testing.T) {
	h := newHarness(t, 0)
	check := func(where string) {
		t.Helper()
		for _, s := range []string{"· claude-opus-5 · high", "· claude-opus-5 · medium", "builder · claude-opus-5"} {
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
	check("desktop")
	h.phone()
	check("phone")
}
