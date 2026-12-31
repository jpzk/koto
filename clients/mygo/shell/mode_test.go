package shell

import (
	"slices"
	"strings"
	"testing"

	"github.com/egoist/mygo/ui"
)

// Every session row, and no other, has one letter for its permission mode;
// a mode this client does not know is never drawn as yolo.
func TestModeLetter(t *testing.T) {
	for _, tc := range []struct{ mode, letter, tip string }{
		{"", "Y", "yolo: tools run without asking"}, {"yolo", "Y", "yolo: tools run without asking"},
		{"confirm", "C", "confirm: asks before tools"}, {"plan", "P", "plan: plans only"},
		{"audit", "?", "audit: a mode this client does not know"}, {"Plan", "?", "Plan: a mode this client does not know"},
	} {
		if letter, _ := modeLook(theme, tc.mode); letter != tc.letter {
			t.Errorf("%q: letter %q, want %q", tc.mode, letter, tc.letter)
		}
		if tip := modeTip(tc.mode); tip != tc.tip {
			t.Errorf("%q: %q, want %q", tc.mode, tip, tc.tip)
		}
	}
	for _, sz := range layoutSizes {
		h := layoutHarness(t, sz.w, sz.h)
		sessions, badges := 0, 0
		h.parts(func() { // the phone shows one group at a time
			for name := range h.app.rects {
				switch {
				case strings.HasPrefix(name, "row/"):
					sessions++
				case strings.HasPrefix(name, "mode/"):
					badges++
				}
			}
		})
		if sessions < 30 || badges != sessions {
			t.Errorf("%d: %d badges on %d session rows", sz.w, badges, sessions)
		}
	}
}

// The letter follows a mode that changes, on the next list.
func TestModeLetterLive(t *testing.T) {
	h := newHarness(t, 0)
	h.app.search = "triage" // one row
	h.measure()
	for _, tc := range []struct{ mode, letter string }{{"plan", "P"}, {"confirm", "C"}, {"", "Y"}, {"audit", "?"}} {
		gs := h.app.rawGroups()
		for i := range gs {
			for j := range gs[i].Sessions {
				if gs[i].Sessions[j].Name == "triage" {
					gs[i].Sessions[j].Mode = tc.mode
				}
			}
		}
		h.app.setGroups(gs)
		h.measure()
		texts := h.tt.Texts()
		for _, l := range []string{"Y", "C", "P", "?"} {
			if got := slices.Contains(texts, l); got != (l == tc.letter) {
				t.Errorf("mode %q: letter %s shown %v", tc.mode, l, got)
			}
		}
		h.want(modeTip(tc.mode))
	}
}

// The letters are readable on their tint, on every ground a row has.
func TestModeLetterContrast(t *testing.T) {
	for _, mode := range []string{"yolo", "confirm", "plan", "audit"} {
		for name, bg := range map[string]ui.Color{"page": colBg, "panel": colPanel, "hovered": colSurface, "raised": colRaised, "pressed": colPressed} {
			letter, col := modeLook(theme, mode)
			if r := contrast(col, over(col.Alpha(modeTint), bg)); r < 4.5 {
				t.Errorf("%s on a %s row: contrast %.2f, want 4.5", letter, name, r)
			}
		}
	}
}
